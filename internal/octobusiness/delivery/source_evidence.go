package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
		if len(raw) > shared.QualityTurnMaxBytes || json.Unmarshal([]byte(raw), &quality) != nil ||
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
		var doc types.Knowledge
		if err := db.WithContext(call).Where("id = ? AND tenant_id = ?", ref.KnowledgeID, tenant).First(&doc).Error; err != nil ||
			doc.TenantID != tenant || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != ref.KnowledgeBaseID {
			return false, shared.ErrSourceEvidenceDenied
		}
		var chunk types.Chunk
		if err := db.WithContext(call).Where("id = ? AND tenant_id = ?", ref.ID, tenant).First(&chunk).Error; err != nil ||
			chunk.KnowledgeBaseID != ref.KnowledgeBaseID || chunk.KnowledgeID != ref.KnowledgeID {
			return false, shared.ErrSourceEvidenceDenied
		}
		candidate := *ref
		candidate.ContentRewritten = false
		candidate.SubChunkID = nil
		candidate.MatchedImages = nil
		candidate.EvidenceHandles = nil
		candidate.CitationSources = nil
		if !types.MatchesIMTextReference(&doc, &chunk, &candidate) {
			return false, shared.ErrSourceEvidenceDenied
		}
		return true, nil
	}

	// Final citations already have a stronger, recursive check above, including
	// rewritten references. Only skip an identical quality record.
	checked := make(map[shared.QualitySource]bool)
	knowledgeRefs := 0
	for _, ref := range check.References {
		if ref != nil && isWebSourceReference(ref) {
			continue
		}
		knowledgeRefs++
		ok, err := verifyReference(ctx, ref, 0)
		if err != nil {
			return shared.ErrSourceEvidenceDenied
		}
		if ok {
			checked[shared.ChunkQualitySource(ref)] = true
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
			if err := verifyIMDocumentProof(ctx, db, tenant, check.OpenOriginals, source.Library, source.DocumentID,
				source.DocumentVersion, source.DocumentDigest, source.DocumentPages); err != nil {
				return shared.ErrSourceEvidenceDenied
			}
			verifiedDocuments[source.Library+"\x00"+source.DocumentID] = true
			verified++
		case source.ChunkID != "":
			var chunk types.Chunk
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", source.ChunkID, tenant).First(&chunk).Error; err != nil ||
				chunk.KnowledgeBaseID != source.Library || chunk.DeletedAt.Valid || !chunk.IsEnabled ||
				(chunk.IndexStatus != "" && chunk.IndexStatus != "ready") {
				return shared.ErrSourceEvidenceDenied
			}
			var doc types.Knowledge
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", chunk.KnowledgeID, tenant).First(&doc).Error; err != nil ||
				doc.TenantID != tenant || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != source.Library {
				return shared.ErrSourceEvidenceDenied
			}
			if !checked[source] {
				if source.ContentRevision < 0 || chunk.ContentRevision != source.ContentRevision || chunk.Content == "" || len(source.ContentDigest) != sha256.Size*2 {
					return shared.ErrSourceEvidenceDenied
				}
				sum := sha256.Sum256([]byte(chunk.Content))
				if hex.EncodeToString(sum[:]) != source.ContentDigest {
					return shared.ErrSourceEvidenceDenied
				}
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
				First(&page).Error; err != nil || page.TenantID != tenant || page.KnowledgeBaseID != source.Library ||
				page.Status != types.WikiPageStatusPublished || page.DeletedAt.Valid || page.Version != source.Version ||
				types.WikiContentDigest(page.Content) != source.Digest || !types.WikiSourceDocsCurrent(ctx, db, tenant, &page) {
				return shared.ErrSourceEvidenceDenied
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
	ctx context.Context, db *gorm.DB, tenant uint64, openOriginals, library, documentID, version, digest, pages string,
) error {
	if db == nil || library == "" || documentID == "" || version == "" || len(digest) != 64 ||
		!types.ValidateDocumentPages(pages) || openOriginals == "" {
		return shared.ErrSourceEvidenceDenied
	}
	var doc types.Knowledge
	if err := db.WithContext(ctx).
		Where("id = ? AND tenant_id = ?", documentID, tenant).
		First(&doc).Error; err != nil || doc.TenantID != tenant || doc.KnowledgeBaseID != library ||
		!types.IsCurrentReferenceDocument(&doc) || doc.FilePath == "" ||
		types.KnowledgeDistributionFingerprint(&doc) != version {
		return shared.ErrSourceEvidenceDenied
	}
	if err := octointegration.NewStore(db).VerifyOpenOriginalDigest(
		ctx, tenant, openOriginals, library, documentID, doc.FilePath, digest,
	); err != nil {
		return shared.ErrSourceEvidenceDenied
	}
	return nil
}
