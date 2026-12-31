package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// workspaceSourceLabel validates stable text identifiers that are longer than
// a workspace scope ID (for example, a Wiki slug).
func workspaceSourceLabel(value string, limit int) bool {
	return value != "" && len(value) <= limit && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func validateWorkspaceSourceRef(scope WorkspaceScope, ref types.WorkspaceSourceRef) error {
	if ref.TenantID != scope.TenantID || !workspaceID(ref.KnowledgeBaseID) || !workspaceHash.MatchString(ref.Digest) {
		return ErrWorkspaceManifest
	}
	if ref.SourceDocs != "" {
		if ref.Kind != types.WorkspaceSourceWiki {
			return ErrWorkspaceManifest
		}
		if ref.SourceDocs != types.WikiSourceDocsNone {
			ids, ok := types.ParseWikiSourceDocs(ref.SourceDocs)
			if !ok {
				return ErrWorkspaceManifest
			}
			for _, id := range ids {
				if !workspaceID(id) {
					return ErrWorkspaceManifest
				}
			}
		}
	}
	switch ref.Kind {
	case types.WorkspaceSourceDocument:
		if !workspaceID(ref.KnowledgeID) || !workspaceHash.MatchString(ref.Version) || ref.ChunkID != "" ||
			ref.WikiSlug != "" || ref.ContentRevision != 0 || ref.WikiVersion != 0 {
			return ErrWorkspaceManifest
		}
	case types.WorkspaceSourceChunk:
		if !workspaceID(ref.KnowledgeID) || !workspaceID(ref.ChunkID) || ref.Version != "" || ref.WikiSlug != "" ||
			ref.ContentRevision < 0 || ref.WikiVersion != 0 {
			return ErrWorkspaceManifest
		}
	case types.WorkspaceSourceWiki:
		if ref.KnowledgeID != "" || ref.ChunkID != "" || ref.Version != "" || ref.ContentRevision != 0 ||
			ref.WikiVersion <= 0 || !workspaceSourceLabel(ref.WikiSlug, 512) {
			return ErrWorkspaceManifest
		}
	default:
		return ErrWorkspaceManifest
	}
	return nil
}

func workspaceKnowledgeBaseCurrent(tx *gorm.DB, tenant uint64, id string, requireWiki bool) bool {
	if requireWiki {
		var row struct {
			ID               string
			TenantID         uint64
			DeletedAt        gorm.DeletedAt
			IndexingStrategy types.JSON
		}
		if err := tx.Table("knowledge_bases").Select("id, tenant_id, deleted_at, indexing_strategy").
			Where("id = ? AND tenant_id = ?", id, tenant).Take(&row).Error; err != nil ||
			row.ID != id || row.TenantID != tenant || row.DeletedAt.Valid {
			return false
		}
		var strategy types.IndexingStrategy
		return json.Unmarshal(row.IndexingStrategy, &strategy) == nil && strategy.WikiEnabled
	}
	var row struct {
		ID        string
		TenantID  uint64
		DeletedAt gorm.DeletedAt
	}
	if err := tx.Table("knowledge_bases").Select("id, tenant_id, deleted_at").
		Where("id = ? AND tenant_id = ?", id, tenant).Take(&row).Error; err != nil {
		return false
	}
	return row.ID == id && row.TenantID == tenant && !row.DeletedAt.Valid
}

func currentWorkspaceKnowledge(tx *gorm.DB, scope WorkspaceScope, ref types.WorkspaceSourceRef) (*types.Knowledge, bool) {
	var document types.Knowledge
	if err := tx.Where("id = ? AND tenant_id = ? AND knowledge_base_id = ?", ref.KnowledgeID, scope.TenantID, ref.KnowledgeBaseID).
		Take(&document).Error; err != nil {
		return nil, false
	}
	if document.TenantID != scope.TenantID || document.KnowledgeBaseID != ref.KnowledgeBaseID ||
		!types.IsCurrentReferenceDocument(&document) || !workspaceKnowledgeBaseCurrent(tx, scope.TenantID, ref.KnowledgeBaseID, false) {
		return nil, false
	}
	return &document, true
}

// VerifyWorkspaceSource rechecks one durable document, chunk or Wiki proof
// against the current rows and live IM knowledge scope. Original files keep
// using the existing release and byte verifier in workspaceAccess.
func VerifyWorkspaceSource(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, ref types.WorkspaceSourceRef) error {
	if ctx != nil && ctx.Err() != nil {
		return errors.Join(ErrWorkspaceUnavailable, ctx.Err())
	}
	if tx == nil || ctx == nil {
		return ErrWorkspaceUnavailable
	}
	if !scope.valid() || validateWorkspaceSourceRef(scope, ref) != nil {
		logger.Warnf(ctx, "[IMProjectSource] source ref rejected stage=validate kind=%s kb=%s", ref.Kind, ref.KnowledgeBaseID)
		return errWorkspaceProvenance()
	}
	if scope.Channel == "im" {
		if !types.HasIMKnowledgeScope(ctx) || !types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) {
			logger.Warnf(ctx, "[IMProjectSource] source ref rejected stage=im_scope kind=%s kb=%s", ref.Kind, ref.KnowledgeBaseID)
			return errWorkspaceProvenance()
		}
	}
	switch ref.Kind {
	case types.WorkspaceSourceDocument:
		document, ok := currentWorkspaceKnowledge(tx, scope, ref)
		if ctx.Err() != nil {
			return errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		if !ok || types.KnowledgeDistributionFingerprint(document) != ref.Version ||
			types.KnowledgeFingerprint(document) != ref.Digest {
			logger.Warnf(ctx, "[IMProjectSource] source ref rejected stage=document kb=%s doc=%s current=%t",
				ref.KnowledgeBaseID, ref.KnowledgeID, ok)
			return errWorkspaceProvenance()
		}
	case types.WorkspaceSourceChunk:
		document, ok := currentWorkspaceKnowledge(tx, scope, ref)
		if ctx.Err() != nil {
			return errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		if !ok {
			logger.Warnf(ctx, "[IMProjectSource] source ref rejected stage=chunk_doc kb=%s doc=%s",
				ref.KnowledgeBaseID, ref.KnowledgeID)
			return errWorkspaceProvenance()
		}
		var chunk types.Chunk
		if err := tx.Where("id = ? AND tenant_id = ? AND knowledge_id = ? AND knowledge_base_id = ?",
			ref.ChunkID, scope.TenantID, document.ID, ref.KnowledgeBaseID).Take(&chunk).Error; err != nil ||
			chunk.DeletedAt.Valid || !chunk.IsEnabled || (chunk.IndexStatus != "" && chunk.IndexStatus != "ready") ||
			chunk.Content == "" {
			if ctx.Err() != nil {
				return errors.Join(ErrWorkspaceUnavailable, ctx.Err())
			}
			logger.Warnf(ctx, "[IMProjectSource] source ref rejected stage=chunk kb=%s doc=%s chunk=%s",
				ref.KnowledgeBaseID, document.ID, ref.ChunkID)
			return errWorkspaceProvenance()
		}
	case types.WorkspaceSourceWiki:
		_, err := currentWorkspaceWiki(ctx, tx, scope, ref)
		return err
	default:
		return ErrWorkspaceManifest
	}
	return nil
}

func currentWorkspaceWiki(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, ref types.WorkspaceSourceRef) (*types.WikiPage, error) {
	kb, slug := ref.KnowledgeBaseID, ref.WikiSlug
	if !workspaceKnowledgeBaseCurrent(tx, scope.TenantID, kb, true) {
		if ctx.Err() != nil {
			return nil, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		logger.Warnf(ctx, "[IMProjectSource] wiki provenance rejected stage=kb_disabled kb=%s slug=%s", kb, slug)
		return nil, errWorkspaceProvenance()
	}
	var page types.WikiPage
	if err := tx.Where("tenant_id = ? AND knowledge_base_id = ? AND slug = ?", scope.TenantID, kb, slug).
		Take(&page).Error; err != nil {
		if ctx.Err() != nil {
			return nil, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		logger.Warnf(ctx, "[IMProjectSource] wiki provenance rejected stage=missing_page kb=%s slug=%s", kb, slug)
		return nil, errWorkspaceProvenance()
	}
	// Published zero-source Wiki pages (such as a KB's built-in "index" page or
	// unbacked concept pages) are explicitly stamped with WikiSourceDocsNone ("[]")
	// at live read time. Legacy untracked proofs ("") and pages whose previously
	// recorded source_refs were stripped still fail closed when SourceRefs is empty.
	if len(page.SourceRefs) == 0 && ref.SourceDocs != types.WikiSourceDocsNone {
		logger.Warnf(ctx, "[IMProjectSource] wiki provenance rejected stage=empty_source_refs kb=%s slug=%s has_docs=%t",
			kb, slug, ref.SourceDocs != "")
		return nil, errWorkspaceProvenance()
	}
	if !types.WikiEvidenceCurrent(ctx, tx, scope.TenantID, &page, ref.SourceDocs, ref.WikiVersion, ref.Digest) {
		if ctx.Err() != nil {
			return nil, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		logger.Warnf(ctx, "[IMProjectSource] wiki provenance rejected stage=evidence_not_current kb=%s slug=%s status=%s deleted=%t refs=%d",
			kb, slug, page.Status, page.DeletedAt.Valid, len(page.SourceRefs))
		return nil, errWorkspaceProvenance()
	}
	return &page, nil
}
