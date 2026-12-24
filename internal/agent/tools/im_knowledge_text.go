package tools

import (
	"context"
	"crypto/sha256"
	"regexp"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// ResultPageProof binds a temporary excerpt to its projected chunk without
// keeping raw text alive after its read handle expires.
type ResultPageProof struct {
	ID, KnowledgeID, KnowledgeBaseID string
	ContentRevision                  int
	Digest                           [sha256.Size]byte
	DocumentVersion                  string
	DocumentDigest                   string
	DocumentPages                    string
}

// DocumentResultSourceID is a document-addressed live reference key. It is
// deliberately distinct from any chunk ID and is never serialized as a chunk.
func DocumentResultSourceID(knowledgeID string) string {
	return "document:" + knowledgeID
}

// DocumentResultSource binds a physical document read to its live version and
// approved original digest without inventing an indexed chunk.
func DocumentResultSource(k *types.Knowledge, version, digest string, pages []int) *types.SearchResult {
	if k == nil || k.ID == "" || k.KnowledgeBaseID == "" || version == "" || len(digest) != 64 {
		return nil
	}
	pageProof, ok := types.CanonicalDocumentPages(pages)
	if !ok {
		return nil
	}
	return &types.SearchResult{
		ID:                    DocumentResultSourceID(k.ID),
		KnowledgeID:           k.ID,
		KnowledgeBaseID:       k.KnowledgeBaseID,
		ResultDocumentVersion: version,
		ResultDocumentDigest:  digest,
		ResultDocumentPages:   pageProof,
	}
}

// DocumentOnly reports whether the proof is bound to a live document version
// and approved original digest rather than an indexed chunk.
func (p ResultPageProof) DocumentOnly() bool {
	return p.DocumentVersion != "" || p.DocumentDigest != "" || p.DocumentPages != ""
}

// Current checks raw identity, revision and state before reapplying the IM
// text-only projection. Never feed projected bytes to the history verifier.
func (p ResultPageProof) Current(ctx context.Context, k *types.Knowledge, c *types.Chunk) bool {
	if p.DocumentOnly() {
		if c != nil || p.ID != DocumentResultSourceID(p.KnowledgeID) || p.DocumentVersion == "" || len(p.DocumentDigest) != 64 ||
			!types.ValidateDocumentPages(p.DocumentPages) ||
			k == nil || k.ID != p.KnowledgeID || k.KnowledgeBaseID != p.KnowledgeBaseID || !currentIMDocument(ctx, k) ||
			!types.IMKnowledgeScopeAllows(ctx, k.KnowledgeBaseID) ||
			types.KnowledgeDistributionFingerprint(k) != p.DocumentVersion {
			return false
		}
		digest, err := types.RecheckIMOriginal(ctx, k.KnowledgeBaseID, k.ID, k.FilePath)
		return err == nil && digest == p.DocumentDigest
	}
	if c == nil || !types.IsCurrentReferenceDocument(k) {
		return false
	}
	ref := &types.SearchResult{
		ID: p.ID, KnowledgeID: p.KnowledgeID, KnowledgeBaseID: p.KnowledgeBaseID,
		ContentRevision: p.ContentRevision, Content: c.Content,
	}
	if !types.MatchesReferenceChunk(k, c, ref) {
		return false
	}
	if _, scoped := types.IMOriginalsFromContext(ctx); scoped {
		if !currentIMDocument(ctx, k) {
			return false
		}
		c = imTextChunk(k, c)
	}
	return c != nil && c.Content != "" && sha256.Sum256([]byte(c.Content)) == p.Digest
}

// Only current, published text is available until derived media can prove its
// source binding. Do not mutate entities shared by other turns or search paths.
func currentIMDocument(ctx context.Context, k *types.Knowledge) bool {
	tenant, _ := types.TenantIDFromContext(ctx)
	return tenant != 0 && k != nil && k.TenantID == tenant && types.IsCurrentReferenceDocument(k)
}

func imTextDocument(ctx context.Context, k *types.Knowledge, revision string) *types.Knowledge {
	copyDoc := *k
	copyDoc.Metadata = nil
	copyDoc.Description = ""
	copyDoc.Source = ""
	if _, valid := types.ParseResourcePath(k.FilePath); valid && revision != "" {
		if digest, err := types.RecheckIMOriginal(ctx, k.KnowledgeBaseID, k.ID, k.FilePath); err == nil && digest != "" {
			return &copyDoc
		}
	}
	copyDoc.FilePath = ""
	copyDoc.FileName = ""
	copyDoc.FileSize = 0
	copyDoc.FileType = ""
	return &copyDoc
}

var imEmbeddedAsset = regexp.MustCompile(`(?is)!\[[^\n]*?\]\([^\n]*?\)|<image(?:_ocr|_caption)?\b.*?(?:</image(?:_ocr|_caption)?>|$)|<img\b[^>]*>|(?m:^> \*\*image (?:text \(ocr\)|caption):\*\*[^\n]*(?:\n>[^\n]*)*)|resource://[a-z0-9_-]+`)

func imTextChunk(k *types.Knowledge, c *types.Chunk) *types.Chunk {
	if c == nil || c.KnowledgeID != k.ID || c.KnowledgeBaseID != k.KnowledgeBaseID || c.TenantID != k.TenantID ||
		c.DeletedAt.Valid || !c.IsEnabled || (c.IndexStatus != "" && c.IndexStatus != "ready") ||
		(c.ChunkType != types.ChunkTypeText && c.ChunkType != types.ChunkTypeFAQ) {
		return nil
	}
	text := *c
	text.Content = imEmbeddedAsset.ReplaceAllString(c.Content, "")
	text.ImageInfo = ""
	text.Metadata = nil
	text.SourceLocators = nil
	return &text
}

// IMTextProjectionContent returns the exact server-produced text-only body that
// an IM turn may cite for a chunk. It returns false for non-text media or
// revoked/stale rows so callers cannot treat an empty projection as evidence.
func IMTextProjectionContent(k *types.Knowledge, c *types.Chunk) (string, bool) {
	projected := imTextChunk(k, c)
	if projected == nil || projected.Content == "" {
		return "", false
	}
	return projected.Content, true
}

// MatchesIMTextReference verifies an IM citation against either the exact raw
// chunk or the deterministic text-only projection the IM model actually saw.
// Identity, tenant, publication state and ContentRevision are always checked
// against the live row; an arbitrary truncated/edited body is never accepted.
func MatchesIMTextReference(k *types.Knowledge, c *types.Chunk, r *types.SearchResult) bool {
	if k == nil || c == nil || r == nil || r.ContentRevision != c.ContentRevision {
		return false
	}
	raw := *r
	raw.Content = c.Content
	if !types.MatchesReferenceChunk(k, c, &raw) {
		return false
	}
	if r.Content == c.Content {
		return true
	}
	projected, ok := IMTextProjectionContent(k, c)
	return ok && projected == r.Content &&
		(r.ChunkType == "" || r.ChunkType == string(c.ChunkType))
}

func imTextPage(k *types.Knowledge, chunks []*types.Chunk) []*types.Chunk {
	out := make([]*types.Chunk, 0, len(chunks))
	for _, c := range chunks {
		if text := imTextChunk(k, c); text != nil {
			out = append(out, text)
		}
	}
	return out
}

// Check the untrusted index hit against durable state before reranking, and
// construct a fresh row so stale metadata, OCR and image evidence never travel.
func (t *SearchKnowledgeTool) imTextResults(ctx context.Context, targets types.SearchTargets, hits []*searchResultWithMeta) ([]*searchResultWithMeta, bool) {
	rows := make([]*types.SearchResult, 0, len(hits))
	for _, hit := range hits {
		rows = append(rows, hit.SearchResult)
	}
	checked, ok := verifiedIMRows(ctx, targets, t.knowledgeService, t.chunkService, rows)
	if !ok {
		return nil, false
	}
	var out []*searchResultWithMeta
	for _, hit := range hits {
		if row := checked[hit.SearchResult]; row != nil {
			copyHit := *hit
			copyHit.SearchResult = row
			out = append(out, &copyHit)
		}
	}
	return out, true
}

// IMVerifiedTextResults preserves retrieval order without retaining unverified
// metadata from the search index. A verification outage is not a search miss.
func IMVerifiedTextResults(ctx context.Context, targets types.SearchTargets, knowledgeService interfaces.KnowledgeService,
	chunkService interfaces.ChunkService, hits []*types.SearchResult,
) ([]*types.SearchResult, bool) {
	checked, ok := verifiedIMRows(ctx, targets, knowledgeService, chunkService, hits)
	if !ok {
		return nil, false
	}
	var out []*types.SearchResult
	for _, hit := range hits {
		if row := checked[hit]; row != nil {
			out = append(out, row)
		}
	}
	return out, true
}

func verifiedIMRows(ctx context.Context, targets types.SearchTargets, knowledgeService interfaces.KnowledgeService,
	chunkService interfaces.ChunkService, hits []*types.SearchResult,
) (map[*types.SearchResult]*types.SearchResult, bool) {
	tenant, _ := types.TenantIDFromContext(ctx)
	if tenant == 0 || knowledgeService == nil || chunkService == nil || chunkService.GetRepository() == nil {
		return nil, false
	}
	var docIDs, chunkIDs []string
	for _, hit := range hits {
		if hit == nil || hit.ID == "" || hit.KnowledgeID == "" {
			continue
		}
		docIDs = append(docIDs, hit.KnowledgeID)
		chunkIDs = append(chunkIDs, hit.ID)
	}
	if len(docIDs) == 0 {
		return nil, true
	}
	documents, err := knowledgeService.GetKnowledgeBatch(ctx, tenant, dedupNonEmptyStrings(docIDs))
	if err != nil {
		return nil, false
	}
	docs := make(map[string]*types.Knowledge)
	for _, doc := range documents {
		if !currentIMDocument(ctx, doc) {
			continue
		}
		if _, err := authorizeLoadedKnowledge(ctx, targets, doc, knowledgeService); err == nil {
			docs[doc.ID] = doc
		}
	}
	chunks, err := chunkService.GetRepository().ListChunksByID(ctx, tenant, dedupNonEmptyStrings(chunkIDs))
	if err != nil {
		return nil, false
	}
	current := make(map[string]*types.Chunk)
	for _, c := range chunks {
		if c != nil {
			current[c.ID] = c
		}
	}
	out := make(map[*types.SearchResult]*types.SearchResult)
	for _, hit := range hits {
		if hit != nil {
			out[hit] = IMVerifiedTextResult(docs[hit.KnowledgeID], current[hit.ID], hit)
		}
	}
	return out, true
}

// IMVerifiedTextResult verifies one hit after the caller has authorized its document.
func IMVerifiedTextResult(k *types.Knowledge, c *types.Chunk, hit *types.SearchResult) *types.SearchResult {
	if !types.IsCurrentReferenceDocument(k) || !types.MatchesReferenceChunk(k, c, hit) || hit.ChunkType != c.ChunkType {
		return nil
	}
	text := imTextChunk(k, c)
	if text == nil || text.Content == "" {
		return nil
	}
	return &types.SearchResult{
		ID: c.ID, Content: text.Content, ContentRevision: c.ContentRevision, ChunkType: c.ChunkType, ChunkIndex: c.ChunkIndex,
		KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeTitle: k.Title, Score: hit.Score,
		VectorScore: hit.VectorScore, MatchType: hit.MatchType,
	}
}
