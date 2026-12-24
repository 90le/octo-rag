package octobusiness

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

var errSourceEvidenceDenied = errors.New("source evidence no longer authorized")

// SourceEvidenceCheck is the trusted, server-built provenance snapshot for one
// IM delivery. References come from server-retrieved results and QualityJSON
// comes from the turn-local retrieval trace, never from model output.
type SourceEvidenceCheck struct {
	TenantID              uint64
	AllowedKnowledgeBases map[string]bool
	OpenOriginals         string
	References            types.References
	QualityJSON           string
	RequireSources        bool
}

// VerifyIMSourceEvidence revalidates every source represented by the answer
// against current tenant, lifecycle and release state. It is shared by first
// delivery and durable recovery so both boundaries apply the same rules.
func VerifyIMSourceEvidence(ctx context.Context, db *gorm.DB, check SourceEvidenceCheck) error {
	if ctx == nil || ctx.Err() != nil {
		return errSourceEvidenceDenied
	}
	tenant := check.TenantID
	if tenant == 0 {
		tenant, _ = types.TenantIDFromContext(ctx)
	}
	if tenant == 0 {
		if len(check.References) == 0 && strings.TrimSpace(check.QualityJSON) == "" && !check.RequireSources {
			return nil
		}
		return errSourceEvidenceDenied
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
	var quality QualityTurn
	hasQuality := false
	if raw := strings.TrimSpace(check.QualityJSON); raw != "" {
		hasQuality = true
		if json.Unmarshal([]byte(raw), &quality) != nil || quality.Status == "failed" || quality.Truncated {
			return errSourceEvidenceDenied
		}
	}
	if len(check.References) == 0 && (!hasQuality || len(quality.Sources) == 0) {
		if check.RequireSources {
			return errSourceEvidenceDenied
		}
		return nil
	}
	if db == nil {
		return errSourceEvidenceDenied
	}

	verified := 0
	documentRefs := map[string]bool{}
	verifiedDocuments := map[string]bool{}
	var verifyReference func(context.Context, *types.SearchResult, int) (bool, error)
	verifyReference = func(call context.Context, ref *types.SearchResult, depth int) (bool, error) {
		if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" ||
			!allowed(ref.KnowledgeBaseID) || depth > 3 {
			return false, errSourceEvidenceDenied
		}
		if isWebSourceReference(ref) {
			return false, nil
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.ID != types.DocumentResultSourceID(ref.KnowledgeID) {
				return false, errSourceEvidenceDenied
			}
			documentRefs[ref.KnowledgeBaseID+"\x00"+ref.KnowledgeID] = true
			if ref.ResultDocumentVersion == "" && ref.ResultDocumentDigest == "" && ref.ResultDocumentPages == "" {
				return false, nil
			}
			if err := verifyIMDocumentProof(call, db, tenant, check.OpenOriginals, ref.KnowledgeBaseID, ref.KnowledgeID,
				ref.ResultDocumentVersion, ref.ResultDocumentDigest, ref.ResultDocumentPages); err != nil {
				return false, err
			}
			verifiedDocuments[ref.KnowledgeBaseID+"\x00"+ref.KnowledgeID] = true
			return true, nil
		}
		needsCitationSources := ref.ContentRewritten || len(ref.SubChunkID) > 0 || len(ref.EvidenceHandles) > 0 || len(ref.MatchedImages) > 0
		if needsCitationSources {
			if len(ref.CitationSources) == 0 {
				return false, errSourceEvidenceDenied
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
		var doc types.Knowledge
		if err := db.WithContext(call).Where("id = ? AND tenant_id = ?", ref.KnowledgeID, tenant).First(&doc).Error; err != nil ||
			doc.TenantID != tenant || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != ref.KnowledgeBaseID {
			return false, errSourceEvidenceDenied
		}
		var chunk types.Chunk
		if err := db.WithContext(call).Where("id = ? AND tenant_id = ?", ref.ID, tenant).First(&chunk).Error; err != nil ||
			chunk.KnowledgeBaseID != ref.KnowledgeBaseID || chunk.KnowledgeID != ref.KnowledgeID {
			return false, errSourceEvidenceDenied
		}
		candidate := *ref
		candidate.ContentRewritten = false
		candidate.SubChunkID = nil
		candidate.MatchedImages = nil
		candidate.EvidenceHandles = nil
		candidate.CitationSources = nil
		if !types.MatchesIMTextReference(&doc, &chunk, &candidate) {
			return false, errSourceEvidenceDenied
		}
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
			return errSourceEvidenceDenied
		}
		if ok {
			verified++
		}
	}
	if knowledgeRefs == 0 && (!hasQuality || len(quality.Sources) == 0) {
		if check.RequireSources {
			return errSourceEvidenceDenied
		}
		return nil
	}
	for _, source := range quality.Sources {
		if !allowed(source.Library) {
			return errSourceEvidenceDenied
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
			return errSourceEvidenceDenied
		}
		switch {
		case source.DocumentID != "":
			if err := verifyIMDocumentProof(ctx, db, tenant, check.OpenOriginals, source.Library, source.DocumentID,
				source.DocumentVersion, source.DocumentDigest, source.DocumentPages); err != nil {
				return errSourceEvidenceDenied
			}
			verifiedDocuments[source.Library+"\x00"+source.DocumentID] = true
			verified++
		case source.ChunkID != "":
			var chunk types.Chunk
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", source.ChunkID, tenant).First(&chunk).Error; err != nil ||
				chunk.KnowledgeBaseID != source.Library || chunk.DeletedAt.Valid || !chunk.IsEnabled ||
				(chunk.IndexStatus != "" && chunk.IndexStatus != "ready") {
				return errSourceEvidenceDenied
			}
			var doc types.Knowledge
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", chunk.KnowledgeID, tenant).First(&doc).Error; err != nil ||
				doc.TenantID != tenant || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != source.Library {
				return errSourceEvidenceDenied
			}
			verified++
		case source.WikiSlug != "":
			if source.Version <= 0 || len(source.Digest) != 64 {
				return errSourceEvidenceDenied
			}
			var page types.WikiPage
			if err := db.WithContext(ctx).
				Where("tenant_id = ? AND knowledge_base_id = ? AND slug = ? AND status = ? AND deleted_at IS NULL",
					tenant, source.Library, source.WikiSlug, types.WikiPageStatusPublished).
				First(&page).Error; err != nil || page.TenantID != tenant || page.KnowledgeBaseID != source.Library ||
				page.Status != types.WikiPageStatusPublished || page.DeletedAt.Valid || page.Version != source.Version ||
				types.WikiContentDigest(page.Content) != source.Digest || !WikiSourceDocsCurrent(ctx, db, tenant, &page) {
				return errSourceEvidenceDenied
			}
			verified++
		default:
			return errSourceEvidenceDenied
		}
	}
	for key := range documentRefs {
		if !verifiedDocuments[key] {
			return errSourceEvidenceDenied
		}
	}
	if verified == 0 {
		return errSourceEvidenceDenied
	}
	return nil
}

func isWebSourceReference(ref *types.SearchResult) bool {
	return ref != nil && (ref.KnowledgeSource == "web_search" ||
		strings.EqualFold(ref.ChunkType, string(types.ChunkTypeWebSearch)))
}

func verifyIMDocumentProof(
	ctx context.Context, db *gorm.DB, tenant uint64, openOriginals, library, documentID, version, digest, pages string,
) error {
	if db == nil || library == "" || documentID == "" || version == "" || len(digest) != 64 ||
		!types.ValidateDocumentPages(pages) || openOriginals == "" {
		return errSourceEvidenceDenied
	}
	var doc types.Knowledge
	if err := db.WithContext(ctx).
		Where("id = ? AND tenant_id = ?", documentID, tenant).
		First(&doc).Error; err != nil || doc.TenantID != tenant || doc.KnowledgeBaseID != library ||
		!types.IsCurrentReferenceDocument(&doc) || doc.FilePath == "" ||
		types.KnowledgeDistributionFingerprint(&doc) != version {
		return errSourceEvidenceDenied
	}
	if err := octointegration.NewStore(db).VerifyOpenOriginalDigest(
		ctx, tenant, openOriginals, library, documentID, doc.FilePath, digest,
	); err != nil {
		return errSourceEvidenceDenied
	}
	return nil
}

// WikiSourceDocsCurrent mirrors currentWikiPages for a persisted Wiki citation:
// a published page is unusable once one of its current source documents is
// removed, disabled, or reviewed against a newer version. Older pages with no
// recorded source_refs retain their legacy behavior here; project source
// checks require an explicit non-empty list before calling this helper.
func WikiSourceDocsCurrent(ctx context.Context, db *gorm.DB, tenant uint64, page *types.WikiPage) bool {
	if db == nil || page == nil || page.TenantID != tenant {
		return false
	}
	if len(page.SourceRefs) == 0 {
		return true
	}
	ids := page.SourceKnowledgeIDs()
	if len(ids) == 0 || len(ids) != len(page.SourceRefs) {
		return false
	}
	byID := make(map[string]*types.Knowledge, len(ids))
	for start := 0; start < len(ids); start += 128 {
		end := min(start+128, len(ids))
		var docs []types.Knowledge
		if err := db.WithContext(ctx).
			Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", tenant, page.KnowledgeBaseID, ids[start:end]).
			Find(&docs).Error; err != nil {
			return false
		}
		for i := range docs {
			byID[docs[i].ID] = &docs[i]
		}
	}
	for _, id := range ids {
		doc := byID[id]
		if doc == nil || !types.IsCurrentReferenceDocument(doc) {
			return false
		}
		if !page.UpdatedAt.IsZero() && !doc.UpdatedAt.IsZero() && page.UpdatedAt.Before(doc.UpdatedAt) {
			return false
		}
		if doc.OctoLifecycle != nil {
			var review types.KnowledgeLifecycle
			if json.Unmarshal([]byte(*doc.OctoLifecycle), &review) != nil ||
				(!page.UpdatedAt.IsZero() && !review.ReviewedAt.IsZero() && page.UpdatedAt.Before(review.ReviewedAt)) {
				return false
			}
		}
	}
	return true
}
