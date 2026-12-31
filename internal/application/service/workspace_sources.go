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

// VerifyWorkspaceSource rechecks one durable source proof at the KB/document
// visibility level (authorized KB, non-deleted, non-draft). Legacy chunk and
// Wiki provenance entries already persisted in DB are verified at the same
// KB/document level for backward compatibility without re-hashing chunks or
// requiring unchanged Wiki page digests.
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
	case types.WorkspaceSourceDocument, types.WorkspaceSourceChunk:
		// Both document refs and legacy persisted chunk refs verify at the
		// KB + document visibility boundary (authorized KB, non-deleted, non-draft).
		_, ok := currentWorkspaceKnowledge(tx.WithContext(ctx), scope, ref)
		if ctx.Err() != nil {
			return errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		if !ok {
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
	if err := tx.WithContext(ctx).Where(
		"tenant_id = ? AND knowledge_base_id = ? AND slug = ? AND status = ? AND deleted_at IS NULL",
		scope.TenantID, kb, slug, types.WikiPageStatusPublished,
	).Take(&page).Error; err != nil {
		if ctx.Err() != nil {
			return nil, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		logger.Warnf(ctx, "[IMProjectSource] wiki provenance rejected stage=missing_page kb=%s slug=%s", kb, slug)
		return nil, errWorkspaceProvenance()
	}
	// Verify any contributing documents at the KB/document visibility level
	// (non-deleted, non-draft, enabled) without requiring an unchanged Wiki
	// page content SHA-256 or version number.
	ids := page.SourceKnowledgeIDs()
	if ref.SourceDocs != "" && ref.SourceDocs != types.WikiSourceDocsNone {
		if original, ok := types.ParseWikiSourceDocs(ref.SourceDocs); ok {
			ids = append(ids, original...)
		} else {
			return nil, errWorkspaceProvenance()
		}
	}
	seen := make(map[string]bool, len(ids))
	for _, docID := range ids {
		if docID == "" || seen[docID] {
			continue
		}
		seen[docID] = true
		if _, ok := currentWorkspaceKnowledge(tx.WithContext(ctx), scope, types.WorkspaceSourceRef{
			KnowledgeBaseID: kb, KnowledgeID: docID,
		}); !ok {
			if ctx.Err() != nil {
				return nil, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
			}
			logger.Warnf(ctx, "[IMProjectSource] wiki provenance rejected stage=contributor_revoked kb=%s slug=%s doc=%s", kb, slug, docID)
			return nil, errWorkspaceProvenance()
		}
	}
	return &page, nil
}

// A reparse disables and soft-deletes the previous generation. If cleanup
// already removed the row, a foreign chunk ID must still fail closed.
func retiredWorkspaceChunk(db *gorm.DB, doc *types.Knowledge, id string, chunk *types.Chunk) bool {
	if doc.ActiveParseGeneration <= 0 || doc.Type == types.KnowledgeTypeFAQ {
		return false
	}
	if chunk != nil {
		return chunk.DeletedAt.Valid && !chunk.IsEnabled && chunk.ParseGeneration < doc.ActiveParseGeneration
	}
	var existing int64
	return db.Unscoped().Model(&types.Chunk{}).Where("id = ?", id).Count(&existing).Error == nil && existing == 0
}

// workspaceCitationChunk resolves a citation against its verified parent.
// A nil chunk with no error denotes a purged row from a reparsed document.
func workspaceCitationChunk(ctx context.Context, tx *gorm.DB, doc *types.Knowledge, id string) (*types.Chunk, error) {
	var chunk types.Chunk
	db := tx.WithContext(ctx)
	err := db.Unscoped().Where("tenant_id = ? AND id = ?", doc.TenantID, id).Take(&chunk).Error
	if ctx.Err() != nil {
		return nil, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
	}
	if errors.Is(err, gorm.ErrRecordNotFound) && retiredWorkspaceChunk(db, doc, id, nil) {
		return nil, nil
	}
	if err != nil || chunk.TenantID != doc.TenantID || chunk.KnowledgeBaseID != doc.KnowledgeBaseID || chunk.KnowledgeID != doc.ID {
		return nil, errWorkspaceProvenance()
	}
	if chunk.DeletedAt.Valid {
		if !retiredWorkspaceChunk(db, doc, id, &chunk) {
			return nil, errWorkspaceProvenance()
		}
	} else if chunk.ParseGeneration != doc.ActiveParseGeneration || !chunk.IsEnabled ||
		chunk.Content == "" || chunk.IndexStatus != "" && chunk.IndexStatus != "ready" {
		return nil, errWorkspaceProvenance()
	}
	return &chunk, nil
}

func workspaceDocumentRef(doc *types.Knowledge) types.WorkspaceSourceRef {
	return types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceDocument, TenantID: doc.TenantID, KnowledgeBaseID: doc.KnowledgeBaseID, KnowledgeID: doc.ID,
		Version: types.KnowledgeDistributionFingerprint(doc), Digest: types.KnowledgeFingerprint(doc),
	}
}

func workspaceChunkRef(chunk *types.Chunk) types.WorkspaceSourceRef {
	return types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceChunk, TenantID: chunk.TenantID, KnowledgeBaseID: chunk.KnowledgeBaseID, KnowledgeID: chunk.KnowledgeID,
		ChunkID: chunk.ID, ContentRevision: chunk.ContentRevision, Digest: workspaceDigest([]byte(chunk.Content)),
	}
}
