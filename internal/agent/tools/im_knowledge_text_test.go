package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestIMOpenReadOnlyPublishedBody(t *testing.T) {
	tool, repo := newReadDocumentFixture(2)
	doc := tool.knowledgeService.(*readDocKnowledgeService).docs["doc-1"]
	doc.EnableStatus = "enabled"
	doc.FilePath = "resource://" + strings.Repeat("a", types.ResourceHandleLength)
	doc.Description = "secret description"
	doc.Metadata = types.JSON(`{"caption":"secret"}`)
	repo.ordered[0].Content = "allowed ![secret](" + doc.FilePath + ")\n> **Image text (OCR):** secret\n<image_caption>secret</image_caption>"
	repo.ordered[0].ImageInfo = `[{"url":"resource://secret","caption":"secret","ocr_text":"secret"}]`
	repo.ordered[1].ChunkType = types.ChunkTypeImageOCR
	repo.ordered[1].Content = "secret"
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	open := types.WithIMOriginals(ctx, "")
	for _, args := range []string{`{"id":"doc-1"}`, `{"id":"doc-1","query":"allowed"}`, `{"id":"chunk-0","context":1}`} {
		result, err := tool.Execute(open, json.RawMessage(args))
		if err != nil || !result.Success {
			t.Fatalf("%s: %v %v", args, result, err)
		}
		data, err := json.Marshal(result.Data)
		if err != nil {
			t.Fatal(err)
		}
		for _, output := range []string{result.Output, string(data)} {
			if !strings.Contains(output, "allowed") || strings.Contains(output, "secret") || strings.Contains(output, "resource://") {
				t.Fatalf("unexpected %s: %s", args, output)
			}
		}
	}
	result, err := tool.Execute(open, json.RawMessage(`{"id":"chunk-1"}`))
	if err != nil || result.Success {
		t.Fatalf("OCR handle: %v %v", result, err)
	}
	legacy, err := tool.Execute(ctx, json.RawMessage(`{"id":"doc-1"}`))
	if err != nil || !strings.Contains(legacy.Output, "secret description") || !strings.Contains(legacy.Output, doc.FilePath) {
		t.Fatal("legacy output changed")
	}
}

func TestIMOpenOriginalMetadataRequiresCurrentSource(t *testing.T) {
	read, _ := newReadDocumentFixture(1)
	doc := read.knowledgeService.(*readDocKnowledgeService).docs["doc-1"]
	doc.EnableStatus = "enabled"
	doc.FileName = "private-master.pptx"
	doc.FileType = "pptx"
	doc.FileSize = 120 << 20
	approved := types.ResourceScheme + strings.Repeat("a", types.ResourceHandleLength)
	doc.FilePath = approved
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	live := types.WithIMOriginalCheck(ctx, func(_ context.Context, kb, id, res string) (string, error) {
		if kb == "kb-1" && id == "doc-1" && res == approved {
			return strings.Repeat("c", 64), nil
		}
		return "", errors.New("unapproved source")
	})
	allowed := types.WithIMOriginals(live, "release")
	result, err := read.Execute(allowed, json.RawMessage(`{"id":"doc-1"}`))
	if err != nil || !result.Success || !strings.Contains(result.Output, approved) {
		t.Fatal("approved source must be discoverable")
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		path string
	}{
		{"oversized-no-proof", types.WithIMOriginals(ctx, "release"), approved},
		{"changed-source", allowed, types.ResourceScheme + strings.Repeat("b", types.ResourceHandleLength)},
		{"text-only", types.WithIMOriginals(live, ""), approved},
		{"not-a-resource", allowed, "storage://private-master.pptx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc.FilePath = tc.path
			got, err := read.Execute(tc.ctx, json.RawMessage(`{"id":"doc-1"}`))
			if err != nil || !got.Success {
				t.Fatalf("expected published body, got %v %v", got, err)
			}
			data, err := json.Marshal(got.Data)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"file_resource", "file_size", "file_name", "file_type", doc.FileName, tc.path} {
				if strings.Contains(got.Output, field) || strings.Contains(string(data), field) {
					t.Errorf("source metadata leaked: %s", field)
				}
			}
		})
	}
}

type imOpenRepo struct {
	*readDocChunkRepo
}

func (r imOpenRepo) ListChunksByID(context.Context, uint64, []string) ([]*types.Chunk, error) {
	return r.ordered, nil
}

type imOpenService struct {
	interfaces.ChunkService
	repo imOpenRepo
}

func (s imOpenService) GetRepository() interfaces.ChunkRepository { return s.repo }

func TestIMOpenRejectStaleAndMediaBeforeRerank(t *testing.T) {
	read, repo := newReadDocumentFixture(2)
	doc := read.knowledgeService.(*readDocKnowledgeService).docs["doc-1"]
	doc.EnableStatus = "enabled"
	ctx := types.WithIMOriginals(context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7)), "approved")
	search := &SearchKnowledgeTool{knowledgeService: read.knowledgeService, chunkService: imOpenService{repo: imOpenRepo{repo}}}
	c := repo.ordered[0]
	row := types.SearchResult{ID: c.ID, KnowledgeID: c.KnowledgeID, KnowledgeBaseID: c.KnowledgeBaseID, ChunkType: c.ChunkType, Content: c.Content, ImageInfo: "secret", KnowledgeCustomMetadata: "secret", MatchedContent: "secret"}
	stale := row
	stale.ContentRevision++
	changed := row
	changed.Content = "secret"
	child := row
	child.ChunkType = types.ChunkTypeImageCaption
	var hits []*searchResultWithMeta
	for _, item := range []*types.SearchResult{&row, &stale, &changed, &child} {
		hits = append(hits, &searchResultWithMeta{SearchResult: item, KnowledgeBaseID: c.KnowledgeBaseID})
	}
	verified, ok := search.imTextResults(ctx, read.searchTargets, hits)
	batch, valid := IMVerifiedTextResults(ctx, read.searchTargets, read.knowledgeService, search.chunkService, []*types.SearchResult{nil, &stale, &row, &changed, &child})
	if !valid || len(batch) != 1 || batch[0].Content != row.Content || batch[0].ImageInfo != "" {
		t.Fatal("unexpected batch verification result")
	}
	if !ok || len(verified) != 1 || verified[0].Content != c.Content || verified[0].ImageInfo != "" || verified[0].MatchedContent != "" || verified[0].KnowledgeCustomMetadata != "" || row.ImageInfo == "" {
		t.Fatalf("unexpected verified rows %v", verified)
	}
	doc.EnableStatus = "disabled"
	if rows, _ := search.imTextResults(ctx, read.searchTargets, hits); len(rows) != 0 {
		t.Fatal("disabled source returned")
	}
	result, err := search.executeImageAssetSearch(ctx, "query", "", 1, read.searchTargets, nil, nil, nil)
	if err != nil || result.Success {
		t.Fatal("unverified gallery must be blocked")
	}
}

func TestMatchesIMTextReferenceAcceptsOnlyRawOrDeterministicProjection(t *testing.T) {
	doc := &types.Knowledge{
		ID: "doc", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled",
	}
	chunk := &types.Chunk{
		ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: 7,
		Content: "allowed ![private](resource://secret)\n> **Image text (OCR):** secret", ContentRevision: 4,
		ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready",
	}
	base := &types.SearchResult{
		ID: chunk.ID, KnowledgeID: doc.ID, KnowledgeBaseID: doc.KnowledgeBaseID,
		ContentRevision: chunk.ContentRevision, ChunkType: string(chunk.ChunkType),
	}
	raw := *base
	raw.Content = chunk.Content
	require.True(t, MatchesIMTextReference(doc, chunk, &raw))

	projected := *base
	projectedContent, ok := IMTextProjectionContent(doc, chunk)
	require.True(t, ok)
	require.NotEqual(t, chunk.Content, projectedContent)
	projected.Content = projectedContent
	require.True(t, MatchesIMTextReference(doc, chunk, &projected))

	edited := projected
	edited.Content = "allow"
	require.False(t, MatchesIMTextReference(doc, chunk, &edited), "a hand-edited subset is not a projection")

	stale := projected
	stale.ContentRevision--
	require.False(t, MatchesIMTextReference(doc, chunk, &stale), "raw revision must remain bound")

	mediaType := projected
	mediaType.ChunkType = string(types.ChunkTypeImageOCR)
	require.False(t, MatchesIMTextReference(doc, chunk, &mediaType))
}
