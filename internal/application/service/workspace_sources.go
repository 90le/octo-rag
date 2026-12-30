package service

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"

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
		ids, ok := types.ParseWikiSourceDocs(ref.SourceDocs)
		if ref.Kind != types.WorkspaceSourceWiki || !ok {
			return ErrWorkspaceManifest
		}
		for _, id := range ids {
			if !workspaceID(id) {
				return ErrWorkspaceManifest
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
	if tx == nil || ctx == nil || ctx.Err() != nil || !scope.valid() || validateWorkspaceSourceRef(scope, ref) != nil {
		return ErrWorkspaceUnavailable
	}
	if scope.Channel == "im" {
		if !types.HasIMKnowledgeScope(ctx) || !types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) {
			return ErrWorkspaceUnavailable
		}
	}
	switch ref.Kind {
	case types.WorkspaceSourceDocument:
		document, ok := currentWorkspaceKnowledge(tx, scope, ref)
		if !ok || types.KnowledgeDistributionFingerprint(document) != ref.Version ||
			types.KnowledgeFingerprint(document) != ref.Digest {
			return ErrWorkspaceUnavailable
		}
	case types.WorkspaceSourceChunk:
		document, ok := currentWorkspaceKnowledge(tx, scope, ref)
		if !ok {
			return ErrWorkspaceUnavailable
		}
		var chunk types.Chunk
		if err := tx.Where("id = ? AND tenant_id = ? AND knowledge_id = ? AND knowledge_base_id = ?",
			ref.ChunkID, scope.TenantID, document.ID, ref.KnowledgeBaseID).Take(&chunk).Error; err != nil ||
			chunk.DeletedAt.Valid || !chunk.IsEnabled || (chunk.IndexStatus != "" && chunk.IndexStatus != "ready") ||
			chunk.Content == "" {
			return ErrWorkspaceUnavailable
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
		return nil, ErrWorkspaceUnavailable
	}
	var page types.WikiPage
	if err := tx.Where("tenant_id = ? AND knowledge_base_id = ? AND slug = ?", scope.TenantID, kb, slug).
		Take(&page).Error; err != nil || len(page.SourceRefs) == 0 ||
		!types.WikiEvidenceCurrent(ctx, tx, scope.TenantID, &page, ref.SourceDocs, ref.WikiVersion, ref.Digest) {
		return nil, ErrWorkspaceUnavailable
	}
	return &page, nil
}
