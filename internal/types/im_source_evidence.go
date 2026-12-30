package types

import "regexp"

var imEmbeddedAsset = regexp.MustCompile(`(?is)!\[[^\n]*?\]\([^\n]*?\)|<image(?:_ocr|_caption)?\b.*?(?:</image(?:_ocr|_caption)?>|$)|<img\b[^>]*>|(?m:^> \*\*image (?:text \(ocr\)|caption):\*\*[^\n]*(?:\n>[^\n]*)*)|resource://[a-z0-9_-]+`)

// DocumentResultSourceID returns the document-addressed live reference key.
func DocumentResultSourceID(knowledgeID string) string {
	return "document:" + knowledgeID
}

// IMTextChunk returns the deterministic text-only projection used by IM
// citations, or nil when the chunk is stale, disabled or non-textual.
func IMTextChunk(k *Knowledge, c *Chunk) *Chunk {
	if c == nil || c.KnowledgeID != k.ID || c.KnowledgeBaseID != k.KnowledgeBaseID || c.TenantID != k.TenantID ||
		c.DeletedAt.Valid || !c.IsEnabled || (c.IndexStatus != "" && c.IndexStatus != "ready") ||
		(c.ChunkType != ChunkTypeText && c.ChunkType != ChunkTypeFAQ) {
		return nil
	}
	text := *c
	text.Content = imEmbeddedAsset.ReplaceAllString(c.Content, "")
	text.ImageInfo = ""
	text.Metadata = nil
	text.SourceLocators = nil
	return &text
}

// IMTextProjectionContent returns the exact text-only body that an IM turn may
// cite for a current text or FAQ chunk.
func IMTextProjectionContent(k *Knowledge, c *Chunk) (string, bool) {
	projected := IMTextChunk(k, c)
	if projected == nil || projected.Content == "" {
		return "", false
	}
	return projected.Content, true
}

// IsCurrentIMTextChunk checks that a citation still identifies a published
// IM text or FAQ chunk, even if background sync has refreshed its content.
func IsCurrentIMTextChunk(k *Knowledge, c *Chunk, r *SearchResult) bool {
	if !IsCurrentReferenceChunk(k, c, r) || (r.ChunkType != "" && r.ChunkType != string(c.ChunkType)) {
		return false
	}
	_, ok := IMTextProjectionContent(k, c)
	return ok
}

// MatchesIMTextReference verifies an IM citation against either the exact raw
// chunk or the deterministic text-only projection the IM model actually saw.
// Identity, tenant, publication state and ContentRevision are always checked
// against the live rows; an arbitrary truncated or edited body is rejected.
func MatchesIMTextReference(k *Knowledge, c *Chunk, r *SearchResult) bool {
	if k == nil || c == nil || r == nil || r.ContentRevision != c.ContentRevision {
		return false
	}
	raw := *r
	raw.Content = c.Content
	if !MatchesReferenceChunk(k, c, &raw) {
		return false
	}
	if r.Content == c.Content {
		return true
	}
	projected, ok := IMTextProjectionContent(k, c)
	return ok && projected == r.Content &&
		(r.ChunkType == "" || r.ChunkType == string(c.ChunkType))
}
