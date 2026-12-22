package tools

import (
	"context"
	"regexp"

	"github.com/Tencent/WeKnora/internal/types"
)

// Only current, published text is available until derived media can prove its
// source binding. Do not mutate entities shared by other turns or search paths.
func currentIMDocument(ctx context.Context, k *types.Knowledge) bool {
	tenant, _ := types.TenantIDFromContext(ctx)
	return tenant != 0 && k != nil && k.TenantID == tenant && types.IsCurrentReferenceDocument(k)
}

func imTextDocument(k *types.Knowledge, revision string) *types.Knowledge {
	copyDoc := *k
	copyDoc.Metadata = nil
	copyDoc.Description = ""
	copyDoc.Source = ""
	if revision == "" {
		copyDoc.FilePath = ""
		copyDoc.FileName = ""
		copyDoc.FileSize = 0
	}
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
	tenant, _ := types.TenantIDFromContext(ctx)
	if tenant == 0 || t.knowledgeService == nil || t.chunkService == nil || t.chunkService.GetRepository() == nil {
		return nil, false
	}
	var docIDs, chunkIDs []string
	for _, hit := range hits {
		docIDs = append(docIDs, hit.KnowledgeID)
		chunkIDs = append(chunkIDs, hit.ID)
	}
	documents, err := t.knowledgeService.GetKnowledgeBatch(ctx, tenant, dedupNonEmptyStrings(docIDs))
	if err != nil {
		return nil, false
	}
	docs := make(map[string]*types.Knowledge)
	for _, doc := range documents {
		if !currentIMDocument(ctx, doc) {
			continue
		}
		if _, err := authorizeLoadedKnowledge(ctx, targets, doc, t.knowledgeService); err == nil {
			docs[doc.ID] = doc
		}
	}
	chunks, err := t.chunkService.GetRepository().ListChunksByID(ctx, tenant, dedupNonEmptyStrings(chunkIDs))
	if err != nil {
		return nil, false
	}
	current := make(map[string]*types.Chunk)
	for _, c := range chunks {
		if c != nil {
			current[c.ID] = c
		}
	}
	var out []*searchResultWithMeta
	for _, hit := range hits {
		c, k := current[hit.ID], docs[hit.KnowledgeID]
		if !types.MatchesReferenceChunk(k, c, hit.SearchResult) || hit.ChunkType != c.ChunkType {
			continue
		}
		text := imTextChunk(k, c)
		if text == nil || text.Content == "" {
			continue
		}
		copyHit := *hit
		copyHit.SearchResult = &types.SearchResult{
			ID: c.ID, Content: text.Content, ContentRevision: c.ContentRevision, ChunkType: c.ChunkType, ChunkIndex: c.ChunkIndex,
			KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeTitle: k.Title, Score: hit.Score,
			VectorScore: hit.VectorScore, MatchType: hit.MatchType,
		}
		out = append(out, &copyHit)
	}
	return out, true
}
