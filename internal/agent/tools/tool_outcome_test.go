package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func executeOutcome(t *testing.T, tool types.Tool, args string) *types.ToolResult {
	t.Helper()
	result, err := tool.Execute(t.Context(), json.RawMessage(args))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Outcome)
	return result
}

func TestSearchKnowledgeOutcome(t *testing.T) {
	for _, tc := range []struct {
		kb   string
		ok   bool
		want types.ToolOutcome
	}{
		{"online", true, types.ToolOutcome{Exhausted: true}},
		{"offline", false, types.ToolOutcome{Retryable: true}},
		{"hit", true, types.ToolOutcome{NewEvidenceIDs: []string{"chunk:hit:doc-1:chunk-1:0"}, HasDocumentEvidence: true, Exhausted: true}},
	} {
		t.Run(tc.kb, func(t *testing.T) {
			targets := types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: tc.kb, TenantID: 1, TagIDs: []string{"tag"}}}
			tool := NewSearchKnowledgeTool(&octoRetrievalKB{}, nil, nil, targets, nil, &config.Config{Conversation: &config.ConversationConfig{}})
			result := executeOutcome(t, tool, `{"query":"refund policy"}`)
			require.Equal(t, tc.ok, result.Success)
			require.Equal(t, &tc.want, result.Outcome)
			denied, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"refund","knowledge_base_ids":["other"]}`))
			require.Error(t, err)
			require.Equal(t, &types.ToolOutcome{Exhausted: true}, denied.Outcome)
		})
	}
	row := map[string]any{"knowledge_base_id": "kb", "knowledge_id": "doc", "faq_id": "q", "content_revision": 2, "faq_answers": []string{"yes"}}
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"faq:kb:doc:q:2"}, HasDocumentEvidence: true, Retryable: true},
		searchOutcome([]map[string]any{row, row}, map[string]string{"kb": "truncated"}, 0, true, false))
}

func TestReadDocumentOutcome(t *testing.T) {
	tool, _ := newReadDocumentFixture(6)
	page := executeOutcome(t, tool, `{"id":"doc-1","limit":1}`)
	require.Equal(t, 1, page.Data["next_offset"])
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"chunk:kb-1:doc-1:chunk-0:0"}, HasDocumentEvidence: true, CursorAdvanced: true}, page.Outcome)
	last := executeOutcome(t, tool, `{"id":"doc-1","offset":5}`)
	require.True(t, last.Outcome.CursorAdvanced)
	require.True(t, last.Outcome.Exhausted)
	require.Empty(t, last.Outcome.Revision)
	require.Equal(t, &types.ToolOutcome{Exhausted: true, Retryable: true}, executeOutcome(t, tool, `{"id":"doc-1","offset":7}`).Outcome)
	for _, tc := range []struct {
		args  string
		start int
	}{
		{`{"id":"doc-1","query":"psionic"}`, 3},
		{`{"id":"chunk-3","context":1}`, 2},
	} {
		result := executeOutcome(t, tool, tc.args)
		want := &types.ToolOutcome{HasDocumentEvidence: true, Exhausted: true}
		for i := range 3 {
			want.NewEvidenceIDs = append(want.NewEvidenceIDs, fmt.Sprintf("chunk:kb-1:doc-1:chunk-%d:0", tc.start+i))
		}
		require.Equal(t, want, result.Outcome)
	}
	require.Equal(t, &types.ToolOutcome{Exhausted: true}, executeOutcome(t, tool, `{"id":"doc-1","query":"absent"}`).Outcome)
}

func TestListDocumentsOutcome(t *testing.T) {
	tool := newListDocumentsFixture()
	first := executeOutcome(t, tool, `{"knowledge_base_id":"kb-1","page_size":2}`)
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"doc:kb-1:doc-a", "doc:kb-1:doc-b"}, CursorAdvanced: true}, first.Outcome)
	last := executeOutcome(t, tool, `{"knowledge_base_id":"kb-1","page_size":2,"page":2}`)
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"doc:kb-1:doc-c"}, CursorAdvanced: true, Exhausted: true}, last.Outcome)
}

func TestOriginalListingResultOutcome(t *testing.T) {
	const handle = "opaque-private-reference"
	candidates := []originalCandidate{{DocID: "one"}, {DocID: "one"}, {DocID: "two"}}
	ids := []string{"original:kb:one", "original:kb:two"}
	for _, tc := range []struct {
		name, status string
		page         int
		candidates   []originalCandidate
		want         types.ToolOutcome
	}{
		{"unverified located", "located", 1, candidates[:2], types.ToolOutcome{Exhausted: true}},
		{"handle alone", "batch_located", 1, nil, types.ToolOutcome{Exhausted: true}},
		{"first", "ambiguous", 1, candidates, types.ToolOutcome{
			NewEvidenceIDs: ids, CursorAdvanced: true,
		}},
		{"last", "ambiguous", 2, candidates[2:], types.ToolOutcome{
			NewEvidenceIDs: ids[1:], CursorAdvanced: true, Exhausted: true,
		}},
		{"empty", "ambiguous", 3, nil, types.ToolOutcome{Exhausted: true}},
		{"narrow", "narrow_query", 1, nil, types.ToolOutcome{Retryable: true}},
		{"incomplete", "batch_verification_incomplete", 1, nil, types.ToolOutcome{Retryable: true}},
		{"unavailable", "unavailable", 1, nil, types.ToolOutcome{Exhausted: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := originalMatch{Status: tc.status, Candidates: tc.candidates, Handle: handle, Total: 4}
			result := &types.ToolResult{Success: true, Data: map[string]any{"original": m}}
			got, err := originalListingResult("kb", tc.page, 3, result, nil)
			require.NoError(t, err)
			require.Equal(t, &tc.want, got.Outcome)
			wire, err := json.Marshal(got.Outcome)
			require.NoError(t, err)
			require.NotContains(t, string(wire), handle)
		})
	}
}

func TestWikiOutcome(t *testing.T) {
	page := newTestWikiPage("kb", "concept/a")
	page.Version = 7
	page.Content = "See [[concept/b|Other]]"
	service := &fakeWikiPageService{pages: map[string]*types.WikiPage{wikiPageKey("kb", page.Slug): page}, searchResults: map[string][]*types.WikiPage{"kb": {page}}}
	scopes := NewWikiScopesFromKBIDs([]string{"kb"})
	routes := NewWikiRouteResolver()
	hits := executeOutcome(t, NewWikiSearchTool(service, nil, scopes, routes), `{"query":"concept"}`)
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"wiki_hit:kb:concept/a"}}, hits.Outcome)
	body := executeOutcome(t, NewWikiReadPageTool(service, nil, scopes, routes), `{"slugs":["concept/a"]}`)
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"wiki:kb:concept/a:v7"}, Revision: "v7", HasDocumentEvidence: true, Exhausted: true}, body.Outcome)
}

func TestWikiOutcomeFailures(t *testing.T) {
	unavailable := errors.New("unavailable")
	service := &fakeWikiPageService{
		searchErrors: map[string]error{"kb": unavailable},
		getErrors: map[string]error{
			wikiPageKey("kb", "concept/a"): unavailable,
			wikiPageKey("kb", "missing"):   repository.ErrWikiPageNotFound,
		},
		pages: map[string]*types.WikiPage{
			wikiPageKey("kb", "filtered"): newTestWikiPage("kb", "filtered"),
			wikiPageKey("kb", "mismatch"): newTestWikiPage("other", "mismatch"),
		},
	}
	scopes := NewWikiScopesFromKBIDs([]string{"kb"})
	routes := NewWikiRouteResolver()
	read := NewWikiReadPageTool(service, nil, scopes, routes)
	for _, r := range []*types.ToolResult{
		executeOutcome(t, NewWikiSearchTool(service, nil, scopes, routes), `{"query":"concept"}`),
		executeOutcome(t, read, `{"slugs":["concept/a"]}`),
		executeOutcome(t, read, `{"slugs":["mismatch"]}`),
	} {
		require.False(t, r.Success)
		require.Equal(t, &types.ToolOutcome{Exhausted: true, Retryable: true}, r.Outcome)
	}
	restricted := []WikiScope{{KnowledgeBaseID: "kb", KnowledgeIDs: []string{"other-doc"}}}
	for _, r := range []*types.ToolResult{
		executeOutcome(t, read, `{"slugs":["missing"]}`),
		executeOutcome(t, NewWikiReadPageTool(service, nil, restricted, routes), `{"slugs":["filtered"]}`),
	} {
		require.False(t, r.Success)
		require.Equal(t, &types.ToolOutcome{Exhausted: true}, r.Outcome)
	}
}

func TestProductDocOutcome(t *testing.T) {
	lib := testDocsLibrary(t)
	search := NewSearchWeKnoraDocsTool(lib)
	pages := executeOutcome(t, search, "{}").Outcome
	require.Len(t, pages.NewEvidenceIDs, 2)
	require.Contains(t, pages.NewEvidenceIDs[0], "product_doc_page:product/configuration|")
	hits := executeOutcome(t, search, `{"query":"Wiki 抽取粒度","limit":1}`).Outcome
	require.Len(t, hits.NewEvidenceIDs, 1)
	require.Contains(t, hits.NewEvidenceIDs[0], "product_doc:product/wiki#抽取粒度|Wiki 能力 › 开启 Wiki › 抽取粒度|")
	require.NotContains(t, hits.NewEvidenceIDs[0], "focused")
	require.False(t, hits.HasDocumentEvidence)
	read := NewReadWeKnoraDocTool(lib)
	outline := executeOutcome(t, read, `{"path":"product/configuration"}`)
	n := len(decodeDocsOutput(t, outline.Output)["outline"].([]any))
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{fmt.Sprintf("product_doc_outline:product/configuration:%d", n)}}, outline.Outcome)
	body := executeOutcome(t, read, `{"path":"product/wiki","anchor":"抽取粒度"}`)
	n = len([]rune(decodeDocsOutput(t, body.Output)["content"].(string)))
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{fmt.Sprintf("product_doc_read:product/wiki#抽取粒度@0..%d", n)}, Exhausted: true}, body.Outcome)
	require.True(t, executeOutcome(t, read, `{"path":"product/wiki","anchor":"missing"}`).Outcome.Retryable)
	require.False(t, executeOutcome(t, read, `{"path":"missing"}`).Outcome.Retryable)
}

func TestSourceBrowseOutcome(t *testing.T) {
	reader := &sourceToolReader{
		summaries: map[string][]types.SourceSummary{"kb-uuid": {sourceSummary("src-uuid", "snap-uuid", "github.com/example/repo")}},
		results:   map[string]*types.SourceSearch{"src-uuid": {Complete: true, Matches: []types.SourceMatch{{Path: "main.go", Line: 1, Text: "private"}, {Path: "main.go", Line: 1}}}},
	}
	tool := NewSourceBrowseTool(reader, &sourceToolKB{}, types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, TenantID: 7, KnowledgeBaseID: "kb-uuid"}})
	for _, tc := range []struct{ args, id, revision string }{
		{`{"action":"list"}`, "source_list:s1:github.com/example/repo:commit-1", ""},
		{`{"action":"tree","source_ref":"s1"}`, "source_tree:s1:@0+1:commit-1", ""},
		{`{"action":"search","query":"private","source_ref":"s1"}`, "source_match:s1:main.go:1", "commit-1"},
		{`{"action":"search","query":"private"}`, "source_match:s1:main.go:1", ""},
		{`{"action":"read","source_ref":"s1","path":"main.go","start_line":1,"end_line":12}`, "source_read:s1:main.go:1-12:commit-1", "commit-1"},
	} {
		r, err := tool.Execute(sourceToolContext(), json.RawMessage(tc.args))
		require.NoError(t, err)
		require.True(t, r.Success, r.Error)
		require.NotNil(t, r.Outcome)
		require.Equal(t, []string{tc.id}, r.Outcome.NewEvidenceIDs)
		require.Equal(t, tc.revision, r.Outcome.Revision)
		require.False(t, r.Outcome.HasDocumentEvidence)
		wire, err := json.Marshal(r.Outcome)
		require.NoError(t, err)
		for _, secret := range []string{"kb-uuid", "src-uuid", "snap-uuid", "private", "source body"} {
			require.NotContains(t, string(wire), secret)
		}
	}
}

func TestWebFetchOutcome(t *testing.T) {
	const raw = "https://example.com/page"
	tool := NewWebFetchTool(newStubWebContentFetcher(map[string]string{raw: "你好世界"}, nil))
	first := executeOutcome(t, tool, string(webFetchArgs(WebFetchItem{URL: raw, Limit: 2})))
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"web:" + raw + "@0+2"}, HasDocumentEvidence: true, CursorAdvanced: true}, first.Outcome)
	last := executeOutcome(t, tool, string(webFetchArgs(WebFetchItem{URL: raw, Offset: 2})))
	require.Equal(t, &types.ToolOutcome{NewEvidenceIDs: []string{"web:" + raw + "@2+2"}, HasDocumentEvidence: true, CursorAdvanced: true, Exhausted: true}, last.Outcome)
	failure := buildWebFetchToolResult(context.Background(), []*webFetchItemResult{failedWebFetchResult(raw, true, "timeout", "timeout")})
	require.Equal(t, &types.ToolOutcome{Retryable: true, Exhausted: true}, failure.Outcome)
	for _, url := range []string{raw + "#a", "https://EXAMPLE.COM/page#b"} {
		alias := executeOutcome(t, tool, string(webFetchArgs(WebFetchItem{URL: url, Limit: 2})))
		require.Equal(t, first.Outcome.NewEvidenceIDs, alias.Outcome.NewEvidenceIDs)
	}
	require.Equal(t, webOutcomeURL("https://github.com/a/b/blob/main/file"), webOutcomeURL("https://raw.githubusercontent.com/a/b/main/file"))
	private := webOutcomeURL(raw + "?token=secret")
	require.NotContains(t, private, "secret")
	require.Equal(t, private, webOutcomeURL("https://EXAMPLE.COM/page?token=secret#x"))
	require.NotEqual(t, private, webOutcomeURL(raw+"?token=other"))
}

func TestOutcomeIncompleteSearch(t *testing.T) {
	for _, tc := range []struct {
		status               string
		retryable, exhausted bool
	}{
		{"truncated", false, false},
		{"error", true, false},
		{"empty", false, true},
	} {
		statuses := map[string]string{"kb1": "empty", "kb2": tc.status}
		want := &types.ToolOutcome{Retryable: tc.retryable, Exhausted: tc.exhausted}
		require.Equal(t, want, searchOutcome(nil, statuses, 0, tc.retryable, false))
		tool := &SearchKnowledgeTool{statuses: statuses}
		images := tool.formatImageAssetOutput(t.Context(), nil, []string{"kb1", "kb2"}, "query", SearchModeHybrid, 0)
		require.Equal(t, tc.exhausted, images.Outcome.Exhausted)
	}
	require.False(t, searchOutcome(nil, nil, 1, false, false).Exhausted)
}

func TestOutcomePartialZeroHits(t *testing.T) {
	targets := types.SearchTargets{
		{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "online", TenantID: 1, TagIDs: []string{"tag"}},
		{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "offline", TenantID: 1, TagIDs: []string{"tag"}},
	}
	tool := NewSearchKnowledgeTool(&octoRetrievalKB{}, nil, nil, targets, nil, &config.Config{Conversation: &config.ConversationConfig{}})
	for _, args := range []string{`{"query":"refund"}`, `{"query":"refund","asset_type":"image"}`} {
		result := executeOutcome(t, tool, args)
		require.True(t, result.Success, result.Error)
		require.NotEmpty(t, result.Data["partial_failures"])
		require.Equal(t, &types.ToolOutcome{Retryable: true}, result.Outcome)
	}
}

func TestOutcomeEmptySourceOffsets(t *testing.T) {
	reader := &sourceToolReader{summaries: map[string][]types.SourceSummary{"kb": {sourceSummary("src", "snapshot", "github.com/example/repo")}}}
	tool := NewSourceBrowseTool(reader, &sourceToolKB{}, types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, TenantID: 7, KnowledgeBaseID: "kb"}})
	catalog := sourceCatalog(t, tool)
	require.Equal(t, "s1", catalog.Sources[0].SourceRef)
	for _, args := range []string{
		`{"action":"list","offset":10}`,
		`{"action":"tree","source_ref":"s1","offset":20}`,
		`{"action":"search","source_ref":"s1","query":"q","offset":30}`,
		`{"action":"search","query":"q","offset":30}`,
	} {
		r, err := tool.Execute(sourceToolContext(), json.RawMessage(args))
		require.NoError(t, err)
		require.True(t, r.Success, r.Error)
		require.NotNil(t, r.Outcome)
		require.False(t, r.Outcome.CursorAdvanced, args)
		require.True(t, r.Outcome.Exhausted, args)
		require.Nil(t, r.Outcome.NewEvidenceIDs, args)
	}
	input := sourceBrowseInput{Offset: 10}
	require.False(t, sourceBrowseOutcome(input, sourceBrowseRead{Content: " ", StartLine: 3, Truncated: true}).CursorAdvanced)
	require.True(t, sourceBrowseOutcome(input, sourceBrowseGlobalSearch{ScannedSources: 1}).CursorAdvanced)
	next := 11
	require.True(t, sourceBrowseOutcome(input, sourceBrowseSearch{NextOffset: &next}).CursorAdvanced)
}

func TestOriginalOutcomeStableSelections(t *testing.T) {
	reader := &originalReaderStub{group: true}
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "r1"), reader)
	tool := newListDocumentsFixture().ForOriginals(ctx)
	svc := tool.knowledgeService.(*readDocKnowledgeService)
	docs := []*types.Knowledge{}
	for _, id := range []string{"private-a", "private-b"} {
		k := &types.Knowledge{TenantID: 7, KnowledgeBaseID: "kb-1", ID: id, Title: "Slides", FileType: "pptx", FileName: id + ".pptx", FolderPath: "private-folder", EnableStatus: "enabled", ParseStatus: "completed", OctoContentRevision: 1}
		svc.docs[id] = k
		docs = append(docs, k)
	}
	svc.pages["kb-1"] = &types.PageResult{Total: 2, Data: docs}
	lookup := func(t *testing.T, filter OriginalFilter, status string) (string, string) {
		t.Helper()
		args, err := json.Marshal(ListDocumentsInput{KnowledgeBaseID: "kb-1", Original: &filter})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		require.True(t, result.Success)
		m := result.Data["original"].(originalMatch)
		require.Equal(t, status, m.Status)
		require.NotNil(t, result.Outcome)
		require.False(t, result.Outcome.HasDocumentEvidence)
		if reader.group {
			require.Empty(t, m.Candidates)
		}
		if status == "continue_in_verified_dm" {
			require.Empty(t, result.Outcome.NewEvidenceIDs)
			require.Empty(t, m.outcomeIDs)
			return "", ""
		}
		require.NotEmpty(t, m.Handle)
		require.Len(t, result.Outcome.NewEvidenceIDs, 1)
		id := result.Outcome.NewEvidenceIDs[0]
		require.NotContains(t, result.Output, id)
		wire, err := json.Marshal(result.Outcome)
		require.NoError(t, err)
		for _, secret := range []string{m.Handle, "private-a", "private-b", "private-folder"} {
			require.NotContains(t, string(wire), secret)
		}
		return id, m.Handle
	}
	t.Run("batch order and handles", func(t *testing.T) {
		filter := OriginalFilter{Batch: true, Folder: "private-folder"}
		id, handle := lookup(t, filter, "batch_located")
		docs[0], docs[1] = docs[1], docs[0]
		again, newHandle := lookup(t, filter, "batch_located")
		require.NotEqual(t, handle, newHandle)
		require.Equal(t, id, again)
		require.Regexp(t, "^original:kb-1:batch:[a-f0-9]{24}$", id)
	})
	t.Run("hidden candidates", func(t *testing.T) {
		lookup(t, OriginalFilter{}, "continue_in_verified_dm")
		filter := OriginalFilter{Document: "private-a"}
		id, handle := lookup(t, filter, "located")
		again, newHandle := lookup(t, filter, "located")
		require.NotEqual(t, handle, newHandle)
		require.Equal(t, id, again)
		require.Regexp(t, "^original:kb-1:located:[a-f0-9]{24}$", id)
		svc.docs["private-a"].OctoContentRevision++
		revised, _ := lookup(t, filter, "located")
		require.NotEqual(t, id, revised)
	})
	t.Run("image index", func(t *testing.T) {
		reader.group = false
		first, _ := lookup(t, OriginalFilter{Document: "private-a", ImageIndex: 1}, "located")
		second, _ := lookup(t, OriginalFilter{Document: "private-a", ImageIndex: 2}, "located")
		require.NotEqual(t, first, second)
	})
}

func TestOriginalBatchOutcomeContentAndOmissions(t *testing.T) {
	b := types.OriginalBatch{
		KnowledgeBaseID: "kb", Folder: "folder",
		Entries: []types.OriginalBatchEntry{{Folder: "folder", Ref: types.KnowledgeOriginalRef{Kind: "original", SHA256: "first", Size: 4}}},
		Omitted: []string{"b", "a"},
	}
	id := originalBatchOutcomeID(b)
	require.Equal(t, []string{"b", "a"}, b.Omitted)
	b.Omitted = []string{"a", "b"}
	require.Equal(t, id, originalBatchOutcomeID(b))
	b.Omitted = []string{"a"}
	require.NotEqual(t, id, originalBatchOutcomeID(b))
	b.Omitted = []string{"a", "b"}
	b.Entries[0].Ref.SHA256 = "second"
	require.NotEqual(t, id, originalBatchOutcomeID(b))
}

type unavailableIndexWiki struct{ *fakeWikiPageService }

func (*unavailableIndexWiki) GetIndexView(context.Context, string, []string, int, string) (*types.WikiIndexResponse, error) {
	return nil, errors.New("unavailable")
}

func TestWikiOutcomeRenderedBody(t *testing.T) {
	index := newTestWikiPage("kb", "index")
	index.PageType = types.WikiPageTypeIndex
	normal := newTestWikiPage("kb", "concept/page")
	stub := newTestWikiPage("kb", "concept/stub")
	stub.Content = "  " + wikiOmittedBodyMarker + "\n"
	service := &unavailableIndexWiki{&fakeWikiPageService{pages: map[string]*types.WikiPage{
		wikiPageKey("kb", index.Slug):  index,
		wikiPageKey("kb", normal.Slug): normal,
		wikiPageKey("kb", stub.Slug):   stub,
	}}}
	tool := NewWikiReadPageTool(service, nil, NewWikiScopesFromKBIDs([]string{"kb"}), NewWikiRouteResolver())
	for _, tc := range []struct {
		slug string
		want bool
	}{
		{index.Slug, false}, {stub.Slug, false}, {normal.Slug, true},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			result := readPageOutput(t, t.Context(), tool, []string{tc.slug})
			require.NotNil(t, result.Outcome)
			require.Equal(t, tc.want, result.Outcome.HasDocumentEvidence)
		})
	}
	slugs := []string{normal.Slug, index.Slug}
	tiny := readPageOutput(t, WithOutputBudget(t.Context(), 32), tool, slugs)
	require.Equal(t, wikiReadPageTinyBudgetNote(len(slugs), 32), tiny.Output)
	require.Equal(t, slugs, tiny.Data["omitted_slugs"])
	require.Empty(t, tiny.Data["read_evidence"])
	require.Empty(t, tiny.Outcome.NewEvidenceIDs)
	require.False(t, tiny.Outcome.HasDocumentEvidence)
	require.True(t, tiny.Outcome.Retryable)
}

func TestWikiOutcomeDiscardedHits(t *testing.T) {
	var pages []*types.WikiPage
	for _, slug := range []string{"head", "middle", "tail"} {
		page := newTestWikiPage("kb", slug)
		page.Summary = strings.Repeat("测", 1000) + slug + "-end"
		pages = append(pages, page)
	}
	service := &fakeWikiPageService{searchResults: map[string][]*types.WikiPage{"kb": pages}}
	tool := NewWikiSearchTool(service, nil, NewWikiScopesFromKBIDs([]string{"kb"}), NewWikiRouteResolver())
	result, err := tool.Execute(WithOutputBudget(t.Context(), 1000), json.RawMessage(`{"query":"example"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Contains(t, result.Output, "[[head|")
	require.NotContains(t, result.Output, "[[middle|")
	require.NotContains(t, result.Output, "middle-end")
	require.Contains(t, result.Output, "tail-end")
	require.Equal(t, []string{"wiki_hit:kb:head", "wiki_hit:kb:tail"}, result.Outcome.NewEvidenceIDs)
}

func TestSearchKnowledgeImageOutcomeIdentity(t *testing.T) {
	row := func(url string) map[string]any {
		return map[string]any{"knowledge_base_id": "kb", "knowledge_id": "doc", "chunk_id": "same", "images": []map[string]string{{"url": url}}}
	}
	a, b := row("resource://ChartImageHandle123456"), row("resource://ProductUIHandle1234567")
	ids := func(rows ...map[string]any) []string { return searchOutcome(rows, nil, 0, false, true).NewEvidenceIDs }
	want := []string{"image:kb:doc:resource://ChartImageHandle123456", "image:kb:doc:resource://ProductUIHandle1234567"}
	require.ElementsMatch(t, want, ids(a, b, a))
	a["chunk_id"], b["chunk_id"] = "img_2", "img_1"
	require.ElementsMatch(t, want, ids(b, a))
	wire, err := json.Marshal([]map[string]any{a, b})
	require.NoError(t, err)
	var decoded []map[string]any
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.ElementsMatch(t, want, ids(decoded...))
	require.Empty(t, ids(row("")))
	legacy := row("")
	delete(legacy, "images")
	require.Equal(t, []string{"image:kb:doc:same"}, ids(legacy))
	secret := row("https://example.com/private?token=secret")
	require.NotContains(t, strings.Join(ids(secret), ""), "secret")
	require.NotEqual(t, ids(secret), ids(row("https://example.com/other")))
}

func TestSearchKnowledgeOutcomeRetryByStatus(t *testing.T) {
	for _, tc := range []struct {
		kb, status string
		retry      bool
	}{
		{"revoked", "denied", false}, {"timeout", "error", true},
	} {
		for _, asset := range []string{"all", "image"} {
			t.Run(tc.kb+"/"+asset, func(t *testing.T) {
				svc := &statusSearchService{hits: map[string][]*types.SearchResult{
					"good": {{ID: "good-row", KnowledgeID: "doc", KnowledgeBaseID: "good", Content: "policy", Score: 1}},
				}}
				tool := NewSearchKnowledgeTool(svc, nil, nil, statusTargets("good", tc.kb), nil, nil)
				result := executeOutcome(t, tool, fmt.Sprintf(`{"query":"policy","mode":"keyword","asset_type":%q}`, asset))
				require.True(t, result.Success, result.Error)
				statuses := result.Data["retrieval_status"].(map[string]string)
				require.Equal(t, tc.status, statuses[tc.kb])
				if asset == "all" {
					require.Equal(t, "ok", statuses["good"])
				}
				require.Equal(t, tc.retry, result.Outcome.Retryable)
				require.Equal(t, !tc.retry, result.Outcome.Exhausted)
			})
		}
	}
	for _, asset := range []string{"all", "image"} {
		tool := NewSearchKnowledgeTool(&sharedModelKB{}, nil, nil, statusTargets("degraded"), nil, nil)
		result := executeOutcome(t, tool, fmt.Sprintf(`{"query":"policy","mode":"hybrid","asset_type":%q}`, asset))
		require.Empty(t, result.Data["partial_failures"])
		require.Equal(t, map[string]string{"degraded": "error"}, result.Data["retrieval_status"])
		require.True(t, result.Outcome.Retryable)
		require.False(t, result.Outcome.Exhausted)
	}
}

func TestSourceBrowseOutcomeImplicitTreeLimit(t *testing.T) {
	tree := sourceBrowseTree{Entries: []types.SourceTreeEntry{{Path: "one"}}, Total: 250}
	outcome := sourceBrowseOutcome(sourceBrowseInput{}, tree)
	require.True(t, outcome.CursorAdvanced)
	require.False(t, outcome.Exhausted)
}
