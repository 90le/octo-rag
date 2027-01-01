package delivery

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

func denySourceEvidence(reason string) error {
	return fmt.Errorf("%w (reason=%s)", shared.ErrSourceEvidenceDenied, reason)
}

// VerifyIMSourceEvidence revalidates sources represented by the answer against
// current tenant, KB authorization, and live non-deleted/non-draft status.
func VerifyIMSourceEvidence(ctx context.Context, db *gorm.DB, check shared.SourceEvidenceCheck) error {
	if ctx == nil || ctx.Err() != nil {
		return denySourceEvidence("context_canceled")
	}
	if len(check.QualityJSON) > shared.QualityTurnMaxBytes {
		return denySourceEvidence("quality_json_oversized")
	}
	tenant := check.TenantID
	if tenant == 0 {
		tenant, _ = types.TenantIDFromContext(ctx)
	}
	if tenant == 0 {
		if len(check.References) == 0 && strings.TrimSpace(check.QualityJSON) == "" && !check.RequireSources {
			return nil
		}
		return denySourceEvidence("missing_tenant")
	}
	allowed := func(kb string) bool {
		if kb == "" {
			return false
		}
		if check.AllowedKnowledgeBases != nil {
			return check.AllowedKnowledgeBases[kb]
		}
		return types.IMKnowledgeScopeAllows(ctx, kb)
	}
	var quality shared.QualityTurn
	hasQuality := false
	if raw := strings.TrimSpace(check.QualityJSON); raw != "" {
		hasQuality = true
		if raw == "null" || json.Unmarshal([]byte(raw), &quality) != nil {
			return denySourceEvidence("quality_json_invalid")
		}
		if len(quality.Sources) > shared.QualityTurnMaxSources {
			return denySourceEvidence("quality_sources_oversized")
		}
		if quality.Status == "failed" {
			return denySourceEvidence("quality_status_failed")
		}
		// quality.Truncated only indicates the 64 KiB inbox audit JSON dropped
		// tail items during a deep multi-round search; never treat audit budget
		// compaction as an authorization revocation. Still verify every
		// retained source and every final citation below.
	}
	if len(check.References) == 0 && (!hasQuality || len(quality.Sources) == 0) {
		if check.RequireSources {
			return denySourceEvidence("no_sources")
		}
		return nil
	}
	if db == nil {
		return denySourceEvidence("missing_db")
	}

	pinnedPolicyTextOnly := check.OpenOriginals != "" && !types.IsIMOriginalsLiveMode(check.OpenOriginals)
	verified := 0
	parents := map[string]string{}
	documentRefs := map[string]bool{}
	verifiedDocuments := map[string]bool{}
	var verifyReference func(context.Context, *types.SearchResult, int) (bool, error)
	verifyReference = func(call context.Context, ref *types.SearchResult, depth int) (bool, error) {
		if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" || depth > 3 {
			return false, denySourceEvidence("invalid_reference")
		}
		if !allowed(ref.KnowledgeBaseID) {
			return false, denySourceEvidence("kb_not_allowed")
		}
		if isWebSourceReference(ref) {
			return false, nil
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.ID != types.DocumentResultSourceID(ref.KnowledgeID) {
				return false, denySourceEvidence("invalid_document_ref_id")
			}
			documentRefs[ref.KnowledgeBaseID+"\x00"+ref.KnowledgeID] = true
			if ref.ResultDocumentVersion == "" && ref.ResultDocumentDigest == "" && ref.ResultDocumentPages == "" {
				return false, nil
			}
			if err := verifyIMDocumentProof(call, db, tenant, check.OpenOriginals, check.OpenFileSource, ref.KnowledgeBaseID, ref.KnowledgeID,
				ref.ResultDocumentVersion, ref.ResultDocumentDigest, ref.ResultDocumentPages); err != nil {
				return false, err
			}
			verifiedDocuments[ref.KnowledgeBaseID+"\x00"+ref.KnowledgeID] = true
			return true, nil
		}
		if len(ref.CitationSources) > 0 {
			count := 0
			for _, source := range ref.CitationSources {
				ok, err := verifyReference(call, source, depth+1)
				if err != nil {
					return false, err
				}
				if ok {
					count++
				}
			}
			return count > 0, nil
		}
		if ref.Content == "" || ref.ContentRevision < 0 {
			return false, denySourceEvidence("invalid_chunk_reference")
		}
		if err := verifyIMChunk(call, db, tenant, ref.KnowledgeBaseID, ref.ID, ref.KnowledgeID, ref, pinnedPolicyTextOnly); err != nil {
			return false, err
		}
		parents[ref.KnowledgeBaseID+"\x00"+ref.ID] = ref.KnowledgeID
		return true, nil
	}

	knowledgeRefs := 0
	for _, ref := range check.References {
		if ref != nil && isWebSourceReference(ref) {
			continue
		}
		knowledgeRefs++
		ok, err := verifyReference(ctx, ref, 0)
		if err != nil {
			return err
		}
		if ok {
			verified++
		}
	}
	if knowledgeRefs == 0 && (!hasQuality || len(quality.Sources) == 0) {
		if check.RequireSources {
			return denySourceEvidence("no_knowledge_sources")
		}
		return nil
	}
	for _, source := range quality.Sources {
		if !allowed(source.Library) {
			return denySourceEvidence("kb_not_allowed")
		}
		kinds := 0
		if source.DocumentID != "" {
			kinds++
		}
		if source.ChunkID != "" {
			kinds++
		}
		if source.WikiSlug != "" {
			kinds++
		}
		if kinds != 1 {
			return denySourceEvidence("invalid_quality_source_kind")
		}
		switch {
		case source.DocumentID != "":
			if err := verifyIMDocumentProof(ctx, db, tenant, check.OpenOriginals, check.OpenFileSource, source.Library, source.DocumentID,
				source.DocumentVersion, source.DocumentDigest, source.DocumentPages); err != nil {
				return err
			}
			verifiedDocuments[source.Library+"\x00"+source.DocumentID] = true
			verified++
		case source.ChunkID != "":
			parent := parents[source.Library+"\x00"+source.ChunkID]
			if err := verifyIMChunk(ctx, db, tenant, source.Library, source.ChunkID, parent, nil, false); err != nil {
				return err
			}
			verified++
		case source.WikiSlug != "":
			if source.Version <= 0 || len(source.Digest) != 64 {
				return denySourceEvidence("invalid_wiki_proof")
			}
			// Verify the Wiki page itself is still published and not deleted in
			// an authorized KB. Do not fail closed on routine version/content
			// refreshes or dangling historical source_refs.
			var page types.WikiPage
			if err := db.WithContext(ctx).
				Where("tenant_id = ? AND knowledge_base_id = ? AND slug = ? AND status = ? AND deleted_at IS NULL",
					tenant, source.Library, source.WikiSlug, types.WikiPageStatusPublished).
				First(&page).Error; err != nil {
				return sourceReadErrorWithReason(err, "wiki_not_published")
			}
			verified++
		default:
			return denySourceEvidence("invalid_quality_source_kind")
		}
	}
	for key := range documentRefs {
		if !verifiedDocuments[key] {
			return denySourceEvidence("unverified_document_ref")
		}
	}
	if verified == 0 {
		return denySourceEvidence("no_verified_sources")
	}
	return nil
}

func isWebSourceReference(ref *types.SearchResult) bool {
	return ref != nil && (ref.KnowledgeSource == "web_search" ||
		strings.EqualFold(ref.ChunkType, string(types.ChunkTypeWebSearch)))
}

func verifyIMDocumentProof(
	ctx context.Context, db *gorm.DB, tenant uint64, openOriginals string, openFiles shared.OpenFileSource,
	library, documentID, version, digest, pages string,
) error {
	if db == nil || library == "" || documentID == "" || len(version) != 64 || len(digest) != 64 ||
		!types.ValidateDocumentPages(pages) || openOriginals == "" {
		return denySourceEvidence("invalid_document_proof")
	}
	if _, err := hex.DecodeString(version); err != nil {
		return denySourceEvidence("invalid_document_version_hex")
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return denySourceEvidence("invalid_document_digest_hex")
	}
	doc, err := currentIMDocument(ctx, db, tenant, library, documentID)
	if err != nil {
		return err
	}
	resourceID := doc.FilePath
	if types.IsIMOriginalsLiveMode(openOriginals) && doc.IsManual() {
		resourceID = "manual-markdown"
	}
	if resourceID == "" {
		return denySourceEvidence("missing_document_resource")
	}
	store := octointegration.NewStore(db).WithOpenFileSource(openFiles)
	// A generated answer may outlive a live document edit. A pinned release
	// still requires its original approval, and an unchanged proof must match.
	if types.IsIMOriginalsLiveMode(openOriginals) {
		current, err := store.CheckOpenOriginal(ctx, tenant, openOriginals, library, documentID, resourceID)
		if err != nil {
			return sourceReadErrorWithReason(err, "open_original_check_failed")
		}
		if version == types.KnowledgeDistributionFingerprint(doc) && current != digest {
			return denySourceEvidence("open_original_digest_mismatch")
		}
		return nil
	}
	if version != types.KnowledgeDistributionFingerprint(doc) {
		return denySourceEvidence("pinned_document_version_mismatch")
	}
	if err := store.VerifyOpenOriginalDigest(
		ctx, tenant, openOriginals, library, documentID, resourceID, digest,
	); err != nil {
		return denySourceEvidence("pinned_original_digest_mismatch")
	}
	return nil
}

// Keep database details out of public failures while allowing the caller to
// retry an interrupted read. A missing row is an authorization failure.
type sourceReadUnavailable struct{}

// Error omits the underlying query and identifiers.
func (sourceReadUnavailable) Error() string { return "source verification unavailable" }

// Temporary identifies an interrupted read to the completion guard.
func (sourceReadUnavailable) Temporary() bool { return true }

func sourceReadErrorWithReason(err error, reason string) error {
	if errors.Is(err, shared.ErrSourceEvidenceDenied) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return denySourceEvidence("context_canceled")
	}
	if errors.Is(err, types.ErrIMSandboxDenied) || errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, types.ErrOriginalNotReleased) || errors.Is(err, octointegration.ErrInvalid) {
		return denySourceEvidence(reason)
	}
	return sourceReadUnavailable{}
}

func currentIMDocument(ctx context.Context, db *gorm.DB, tenant uint64, kb, id string) (*types.Knowledge, error) {
	var doc types.Knowledge
	if err := db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?", tenant, kb, id).Take(&doc).Error; err != nil {
		return nil, sourceReadErrorWithReason(err, "doc_not_found")
	}
	if !types.IsCurrentReferenceDocument(&doc) {
		return nil, denySourceEvidence("doc_disabled_or_draft")
	}
	return &doc, nil
}

func verifyIMChunk(ctx context.Context, db *gorm.DB, tenant uint64, kb, id, parent string, ref *types.SearchResult, textOnly bool) error {
	// A generation switch soft-deletes the previous rows. Read their
	// identity only for attribution, never use their text as live content.
	var chunk types.Chunk
	tx := db.WithContext(ctx)
	err := tx.Unscoped().Where("tenant_id = ? AND id = ?", tenant, id).Take(&chunk).Error
	if errors.Is(err, gorm.ErrRecordNotFound) && parent != "" {
		// A foreign ID is not a missing chunk. Do not read its content.
		var existing int64
		if err := tx.Unscoped().Model(&types.Chunk{}).Where("id = ?", id).Count(&existing).Error; err != nil {
			return sourceReadErrorWithReason(err, "chunk_lookup_failed")
		}
		if existing != 0 {
			return denySourceEvidence("chunk_foreign_tenant")
		}
		doc, err := currentIMDocument(ctx, db, tenant, kb, parent)
		if err != nil {
			return err
		}
		if doc.ActiveParseGeneration <= 0 || doc.Type == types.KnowledgeTypeFAQ {
			return denySourceEvidence("chunk_missing_not_retired")
		}
		if textOnly && ref != nil && ref.ChunkType != "" &&
			ref.ChunkType != string(types.ChunkTypeText) && ref.ChunkType != string(types.ChunkTypeFAQ) {
			return denySourceEvidence("chunk_type_not_text")
		}
		return nil
	}
	if err != nil {
		return sourceReadErrorWithReason(err, "chunk_not_found")
	}
	if chunk.TenantID != tenant || chunk.KnowledgeBaseID != kb || chunk.KnowledgeID == "" || parent != "" && chunk.KnowledgeID != parent {
		return denySourceEvidence("chunk_scope_mismatch")
	}
	doc, err := currentIMDocument(ctx, db, tenant, kb, chunk.KnowledgeID)
	if err != nil {
		return err
	}
	if chunk.DeletedAt.Valid {
		// Only a reparse disables and retires an earlier generation. A
		// manual deletion in the current generation revokes the citation.
		if doc.ActiveParseGeneration <= 0 || doc.Type == types.KnowledgeTypeFAQ ||
			chunk.ParseGeneration >= doc.ActiveParseGeneration || chunk.IsEnabled {
			return denySourceEvidence("chunk_deleted")
		}
		if textOnly && chunk.ChunkType != types.ChunkTypeText && chunk.ChunkType != types.ChunkTypeFAQ {
			return denySourceEvidence("chunk_type_not_text")
		}
		return nil
	}
	if !chunk.IsEnabled {
		return denySourceEvidence("chunk_disabled")
	}
	if chunk.Content == "" {
		return denySourceEvidence("chunk_empty")
	}
	if ref != nil && ref.ContentRevision > chunk.ContentRevision {
		return denySourceEvidence("chunk_revision_rollback")
	}
	// Do not fail closed on transient re-index status (IndexStatus == "pending"),
	// ParseGeneration drift during background reparse, or chunk text/image
	// metadata decoration when the parent document is authorized and published.
	if textOnly && chunk.ChunkType != types.ChunkTypeText && chunk.ChunkType != types.ChunkTypeFAQ {
		return denySourceEvidence("chunk_type_not_text")
	}
	return nil
}
