package delivery

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// VerifyIMSourceEvidence revalidates every source represented by the answer
// against current tenant, lifecycle and release state.
func VerifyIMSourceEvidence(ctx context.Context, db *gorm.DB, check shared.SourceEvidenceCheck) error {
	if ctx == nil || ctx.Err() != nil {
		return shared.ErrSourceEvidenceDenied
	}
	if len(check.QualityJSON) > shared.QualityTurnMaxBytes {
		return shared.ErrSourceEvidenceDenied
	}
	tenant := check.TenantID
	if tenant == 0 {
		tenant, _ = types.TenantIDFromContext(ctx)
	}
	if tenant == 0 {
		if len(check.References) == 0 && strings.TrimSpace(check.QualityJSON) == "" && !check.RequireSources {
			return nil
		}
		return shared.ErrSourceEvidenceDenied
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
		if raw == "null" || json.Unmarshal([]byte(raw), &quality) != nil ||
			len(quality.Sources) > shared.QualityTurnMaxSources || quality.Status == "failed" || quality.Truncated {
			return shared.ErrSourceEvidenceDenied
		}
	}
	if len(check.References) == 0 && (!hasQuality || len(quality.Sources) == 0) {
		if check.RequireSources {
			return shared.ErrSourceEvidenceDenied
		}
		return nil
	}
	if db == nil {
		return shared.ErrSourceEvidenceDenied
	}

	verified := 0
	parents := map[string]string{}
	documentRefs := map[string]bool{}
	verifiedDocuments := map[string]bool{}
	var verifyReference func(context.Context, *types.SearchResult, int) (bool, error)
	verifyReference = func(call context.Context, ref *types.SearchResult, depth int) (bool, error) {
		if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" ||
			!allowed(ref.KnowledgeBaseID) || depth > 3 {
			return false, shared.ErrSourceEvidenceDenied
		}
		if isWebSourceReference(ref) {
			return false, nil
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.ID != types.DocumentResultSourceID(ref.KnowledgeID) {
				return false, shared.ErrSourceEvidenceDenied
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
		needsCitationSources := ref.ContentRewritten || len(ref.SubChunkID) > 0 || len(ref.EvidenceHandles) > 0 || len(ref.MatchedImages) > 0
		if needsCitationSources {
			if len(ref.CitationSources) == 0 {
				return false, shared.ErrSourceEvidenceDenied
			}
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
			return false, shared.ErrSourceEvidenceDenied
		}
		if err := verifyIMChunk(call, db, tenant, ref.KnowledgeBaseID, ref.ID, ref.KnowledgeID, ref, check.OpenOriginals != ""); err != nil {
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
			return shared.ErrSourceEvidenceDenied
		}
		return nil
	}
	for _, source := range quality.Sources {
		if !allowed(source.Library) {
			return shared.ErrSourceEvidenceDenied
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
			return shared.ErrSourceEvidenceDenied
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
				return shared.ErrSourceEvidenceDenied
			}
			var page types.WikiPage
			if err := db.WithContext(ctx).
				Where("tenant_id = ? AND knowledge_base_id = ? AND slug = ? AND status = ? AND deleted_at IS NULL",
					tenant, source.Library, source.WikiSlug, types.WikiPageStatusPublished).
				First(&page).Error; err != nil {
				return sourceReadError(err)
			}
			if err := verifyWikiContributors(ctx, db, tenant, &page, source); err != nil {
				return err
			}
			verified++
		default:
			return shared.ErrSourceEvidenceDenied
		}
	}
	for key := range documentRefs {
		if !verifiedDocuments[key] {
			return shared.ErrSourceEvidenceDenied
		}
	}
	if verified == 0 {
		return shared.ErrSourceEvidenceDenied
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
		return shared.ErrSourceEvidenceDenied
	}
	if _, err := hex.DecodeString(version); err != nil {
		return shared.ErrSourceEvidenceDenied
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return shared.ErrSourceEvidenceDenied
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
		return shared.ErrSourceEvidenceDenied
	}
	store := octointegration.NewStore(db).WithOpenFileSource(openFiles)
	// A generated answer may outlive a live document edit. A pinned release
	// still requires its original approval, and an unchanged proof must match.
	if types.IsIMOriginalsLiveMode(openOriginals) {
		current, err := store.CheckOpenOriginal(ctx, tenant, openOriginals, library, documentID, resourceID)
		if err != nil {
			return sourceReadError(err)
		}
		if version == types.KnowledgeDistributionFingerprint(doc) && current != digest {
			return shared.ErrSourceEvidenceDenied
		}
		return nil
	}
	if version != types.KnowledgeDistributionFingerprint(doc) {
		return shared.ErrSourceEvidenceDenied
	}
	if err := store.VerifyOpenOriginalDigest(
		ctx, tenant, openOriginals, library, documentID, resourceID, digest,
	); err != nil {
		return shared.ErrSourceEvidenceDenied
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

func sourceReadError(err error) error {
	if errors.Is(err, shared.ErrSourceEvidenceDenied) || errors.Is(err, types.ErrIMSandboxDenied) || errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, types.ErrOriginalNotReleased) || errors.Is(err, octointegration.ErrInvalid) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return shared.ErrSourceEvidenceDenied
	}
	return sourceReadUnavailable{}
}

func currentIMDocument(ctx context.Context, db *gorm.DB, tenant uint64, kb, id string) (*types.Knowledge, error) {
	var doc types.Knowledge
	if err := db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?", tenant, kb, id).Take(&doc).Error; err != nil {
		return nil, sourceReadError(err)
	}
	if !types.IsCurrentReferenceDocument(&doc) {
		return nil, shared.ErrSourceEvidenceDenied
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
			return sourceReadError(err)
		}
		if existing != 0 {
			return shared.ErrSourceEvidenceDenied
		}
		doc, err := currentIMDocument(ctx, db, tenant, kb, parent)
		if err != nil {
			return err
		}
		if doc.ActiveParseGeneration <= 0 || doc.Type == types.KnowledgeTypeFAQ {
			return shared.ErrSourceEvidenceDenied
		}
		if textOnly && ref != nil && ref.ChunkType != "" &&
			ref.ChunkType != string(types.ChunkTypeText) && ref.ChunkType != string(types.ChunkTypeFAQ) {
			return shared.ErrSourceEvidenceDenied
		}
		return nil
	}
	if err != nil {
		return sourceReadError(err)
	}
	if chunk.TenantID != tenant || chunk.KnowledgeBaseID != kb || chunk.KnowledgeID == "" || parent != "" && chunk.KnowledgeID != parent {
		return shared.ErrSourceEvidenceDenied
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
			return shared.ErrSourceEvidenceDenied
		}
		if textOnly && chunk.ChunkType != types.ChunkTypeText && chunk.ChunkType != types.ChunkTypeFAQ {
			return shared.ErrSourceEvidenceDenied
		}
		return nil
	}
	if chunk.ParseGeneration != doc.ActiveParseGeneration || !chunk.IsEnabled ||
		chunk.Content == "" || chunk.IndexStatus != "" && chunk.IndexStatus != "ready" {
		return shared.ErrSourceEvidenceDenied
	}
	if ref != nil {
		validate := types.IsCurrentCitedChunk
		if textOnly {
			validate = types.IsCurrentIMTextChunk
		}
		if !validate(doc, &chunk, ref) {
			return shared.ErrSourceEvidenceDenied
		}
	}
	return nil
}

func verifyWikiContributors(ctx context.Context, db *gorm.DB, tenant uint64, page *types.WikiPage, source shared.QualitySource) error {
	ids := page.SourceKnowledgeIDs()
	if len(ids) != len(page.SourceRefs) {
		return shared.ErrSourceEvidenceDenied
	}
	switch source.SourceDocs {
	case "":
		// Without a read-time list a changed page cannot identify removed contributors.
		if page.Version != source.Version || types.WikiContentDigest(page.Content) != source.Digest {
			return shared.ErrSourceEvidenceDenied
		}
	case types.WikiSourceDocsNone:
	default:
		original, ok := types.ParseWikiSourceDocs(source.SourceDocs)
		if !ok {
			return shared.ErrSourceEvidenceDenied
		}
		ids = append(ids, original...)
	}
	slices.Sort(ids)
	for batch := range slices.Chunk(slices.Compact(ids), 128) {
		var docs []types.Knowledge
		if err := db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", tenant, source.Library, batch).Find(&docs).Error; err != nil {
			return sourceReadError(err)
		}
		if len(docs) != len(batch) {
			return shared.ErrSourceEvidenceDenied
		}
		for j := range docs {
			if !types.IsCurrentReferenceDocument(&docs[j]) {
				return shared.ErrSourceEvidenceDenied
			}
		}
	}
	return nil
}
