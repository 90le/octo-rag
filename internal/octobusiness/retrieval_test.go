package octobusiness

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type fakeRetrieval struct {
	types.Tool
	success bool
	err     error
}

type fakeOtherTool struct {
	*fakeRetrieval
	name string
}

type sourceCitationTool struct {
	types.Tool
	result *types.ToolResult
}

type sourceBudgetTool struct{ sourceCitationTool }

func (*sourceBudgetTool) OutputLimitChars(args json.RawMessage) int {
	if string(args) == `{"action":"read"}` {
		return 140000
	}
	return 0
}

type githubReleaseCitationTool struct {
	types.Tool
	result *types.ToolResult
}

func (*githubReleaseCitationTool) Name() string { return "github_release_lookup" }

func (t *githubReleaseCitationTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, nil
}

func (*sourceCitationTool) Name() string { return "source_browse" }

func (t *sourceCitationTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, nil
}

func (t *fakeOtherTool) Name() string { return t.name }

func TestOnlyKnowledgeRetrievalChangesEvidence(t *testing.T) {
	ctx := WithRetrievalTrace(context.Background())
	thinking := &fakeOtherTool{fakeRetrieval: &fakeRetrieval{success: true}, name: "thinking"}
	require.Same(t, thinking, TrackRetrieval(thinking), "other tools retain their original optional interfaces")
	_, err := TrackRetrieval(thinking).Execute(ctx, nil)
	require.NoError(t, err)
	require.False(t, retrievalReady(ctx), "thinking is not knowledge search")
	_, err = TrackRetrieval(&fakeRetrieval{success: true}).Execute(ctx, nil)
	require.NoError(t, err)
	require.True(t, retrievalReady(ctx))
	for _, name := range []string{"octo_knowledge_operations", "contacts", "todo_write"} {
		tool := &fakeOtherTool{fakeRetrieval: &fakeRetrieval{err: errors.New("business operation denied")}, name: name}
		require.Same(t, tool, TrackRetrieval(tool))
		_, err = TrackRetrieval(tool).Execute(ctx, nil)
		require.Error(t, err)
		require.True(t, retrievalReady(ctx), "unrelated business errors must not poison successful knowledge retrieval")
	}
}

func (*fakeRetrieval) Name() string { return "knowledge_search" }

func (t *fakeRetrieval) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return &types.ToolResult{Success: t.success}, t.err
}

type retrievalFixture struct {
	types.Tool
	name   string
	result *types.ToolResult
}

func (f *retrievalFixture) Name() string { return f.name }
func (f *retrievalFixture) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return f.result, nil
}

func replayRetrieval(ctx context.Context, t *testing.T, name string, result *types.ToolResult) {
	t.Helper()
	tool := TrackRetrieval(&retrievalFixture{name: name, result: result})
	require.Equal(t, name, tool.Name())
	got, err := tool.Execute(ctx, nil)
	require.NoError(t, err)
	require.Same(t, result, got)
}

func TestRetrievalReadyRequiresEverySource(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses any
		ready    bool
	}{
		{"ok", map[string]string{"a": "ok"}, true},
		{"empty", map[string]string{"a": "empty"}, true},
		{"complete replay", map[string]any{"a": "ok", "b": "empty"}, true},
		{"error", map[string]string{"a": "error"}, false},
		{"denied", map[string]string{"a": "denied"}, false},
		{"truncated", map[string]string{"a": "truncated"}, false},
		{"mixed denied", map[string]string{"a": "ok", "b": "denied"}, false},
		{"mixed truncated", map[string]any{"a": "ok", "b": "truncated"}, false},
		{"mixed error", map[string]any{"a": "empty", "b": "error"}, false},
		{"unknown", map[string]string{"a": "pending"}, false},
		{"malformed", map[string]any{"a": nil}, false},
		{"no sources", map[string]string{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithRetrievalTrace(context.Background())
			replayRetrieval(ctx, t, "search_knowledge", &types.ToolResult{Success: true, Data: map[string]any{
				"retrieval_status": tc.statuses,
			}})
			require.Equal(t, tc.ready, retrievalReady(ctx))
			replayRetrieval(ctx, t, "wiki_search", &types.ToolResult{Success: true})
			require.Equal(t, tc.ready, retrievalReady(ctx), "a later search cannot erase an incomplete source")
		})
	}
}

func TestOctoSearchCompletionAndStickyFailures(t *testing.T) {
	empty := &types.ToolResult{Success: true, Data: map[string]any{"count": 0, "partial_failures": []string{}}}
	for _, name := range []string{"search_knowledge", "knowledge_search", "grep_chunks"} {
		t.Run(name, func(t *testing.T) {
			ctx := WithRetrievalTrace(context.Background())
			replayRetrieval(ctx, t, name, empty)
			require.True(t, retrievalReady(ctx), "a completed search may have zero hits")

			for _, failure := range []*types.ToolResult{
				nil,
				{Success: false, Error: "offline"},
				{Success: true, Data: map[string]any{"count": 0, "partial_failures": []string{"offline"}}},
				{
					Success: true, Output: "<content>excerpt</content>",
					Data: map[string]any{"count": 1, "partial_failures": []any{"offline"}},
				},
			} {
				turn := WithRetrievalTrace(ctx)
				replayRetrieval(turn, t, name, failure)
				replayRetrieval(turn, t, "knowledge_search", empty)
				require.False(t, retrievalReady(turn), "an unavailable library is not evidence of a knowledge gap")
				RecordQualityTurn(turn, nil, false)
				require.Contains(t, EncodedQualityTurn(turn), "retrieval_warning")
			}
			require.True(t, retrievalReady(ctx), "failures stay in their own turn")
		})
	}
}

func TestOctoDocumentBodiesAndNavigation(t *testing.T) {
	chunk := &types.ToolResult{Success: true, Output: "<chunk id='1'>text</chunk>", Data: map[string]any{"fetched_chunks": 1}}
	title := &types.ToolResult{Success: true, Output: "manual", Data: map[string]any{"fetched_chunks": 1}}
	for _, name := range []string{"read_document", "list_knowledge_chunks", "get_document_info", "wiki_read_page"} {
		ctx := WithRetrievalTrace(context.Background())
		replayRetrieval(ctx, t, name, title)
		require.False(t, retrievalReady(ctx), name)
	}
	for name, body := range map[string]*types.ToolResult{
		"read_document": chunk, "list_knowledge_chunks": chunk, "wiki_read_source_doc": chunk,
		"get_document_info": {
			Success: true, Output: "Answers: yes",
			Data: map[string]any{"documents": []map[string]any{{"faq_answers": []string{"yes"}}}},
		},
		"wiki_read_page": {
			Success: true, Output: "<wiki_page>text</wiki_page>",
			Data: map[string]any{"found_kbs": map[string][]string{"page": {"kb"}}},
		},
	} {
		ctx := WithRetrievalTrace(context.Background())
		replayRetrieval(ctx, t, name, body)
		require.True(t, retrievalReady(ctx), name)
	}
	ctx := WithRetrievalTrace(context.Background())
	list := &retrievalFixture{name: "list_documents", result: chunk}
	require.Same(t, list, TrackRetrieval(list))
	replayRetrieval(ctx, t, list.Name(), chunk)
	require.False(t, retrievalReady(ctx))
	replayRetrieval(ctx, t, "read_document", &types.ToolResult{Success: false})
	replayRetrieval(ctx, t, "knowledge_search", &types.ToolResult{Success: true})
	require.False(t, retrievalReady(ctx), "a document read failed")
}

func TestOctoSearchPreservesCallerScope(t *testing.T) {
	empty := &types.ToolResult{Success: true, Data: map[string]any{"count": 0}}
	plain := context.Background()
	replayRetrieval(plain, t, "search_knowledge", empty)
	RecordQualityTurn(plain, nil, false)
	require.Empty(t, EncodedQualityTurn(plain))
	require.False(t, retrievalReady(plain))

	other := testPrincipal()
	other.KnowledgeBaseIDs = []string{"kb-b"}
	for _, ctx := range []context.Context{plain, principalContext(other)} {
		turn := WithRetrievalTrace(ctx)
		replayRetrieval(turn, t, "search_knowledge", empty)
		require.True(t, retrievalReady(turn))
		_, err := new(Service).CreateIssue(turn, gapInput())
		require.ErrorIs(t, err, ErrDenied, "retrieval grants neither an identity nor knowledge base access")
	}
}

func TestMissingIssueRequiresTrustedSearchAndRejectsLatchedFailure(t *testing.T) {
	service := testService(t)
	for _, status := range []string{"error", "denied", "truncated"} {
		partial := WithRetrievalTrace(principalContext(testPrincipal()))
		replayRetrieval(partial, t, "search_knowledge", &types.ToolResult{Success: true, Data: map[string]any{
			"retrieval_status": map[string]string{"kb-a": "ok", "kb-b": status},
		}})
		proposal, err := service.ProposeIssue(partial, gapInput())
		require.ErrorIs(t, err, ErrInvalid, status)
		require.Nil(t, proposal)
	}
	ctx := WithRetrievalTrace(principalContext(testPrincipal()))
	_, err := service.CreateIssue(ctx, gapInput())
	require.ErrorIs(t, err, ErrInvalid, "no model claim can replace an actual search")
	empty := &types.ToolResult{Success: true, Data: map[string]any{"count": 0}}
	replayRetrieval(ctx, t, "search_knowledge", empty)
	restricted := types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: []string{"kb-b"}})
	_, err = service.CreateIssue(restricted, gapInput())
	require.ErrorIs(t, err, ErrDenied)
	answered := gapInput()
	answered.RetrievalStatus = "answered"
	_, err = service.CreateIssue(ctx, answered)
	require.ErrorIs(t, err, ErrInvalid)
	_, err = service.CreateIssue(ctx, gapInput())
	require.NoError(t, err)
	failCtx := WithRetrievalTrace(principalContext(testPrincipal()))
	_, err = TrackRetrieval(&fakeRetrieval{err: errors.New("retrieval outage")}).Execute(failCtx, nil)
	require.Error(t, err)
	_, err = TrackRetrieval(&fakeRetrieval{success: true}).Execute(failCtx, nil)
	require.NoError(t, err)
	_, err = service.CreateIssue(failCtx, gapInput())
	require.ErrorIs(t, err, ErrInvalid, "a partial retrieval failure prevents unsupported gap registration")
	for _, name := range []string{"search_knowledge", "wiki_read_page", "wiki_search"} {
		partial := WithRetrievalTrace(principalContext(testPrincipal()))
		replayRetrieval(partial, t, "search_knowledge", empty)
		replayRetrieval(partial, t, name, &types.ToolResult{
			Success: true, Data: map[string]any{"partial_failures": []string{"offline"}},
		})
		replayRetrieval(partial, t, "search_knowledge", empty)
		_, err = service.CreateIssue(partial, gapInput())
		require.ErrorIs(t, err, ErrInvalid, name)
	}
	clean := WithRetrievalTrace(principalContext(testPrincipal()))
	require.False(t, retrievalReady(clean), "previous turn evidence must not bleed into another turn")
}

func TestMissingIssueHonorsAnswerEvidenceContract(t *testing.T) {
	service := testService(t)

	// principalContext contains a successful retrieval trace, the same state
	// that formerly let a search-only source answer create a false knowledge
	// gap. A source contract still requires an actual source read.
	sourcePrincipal := testPrincipal()
	sourcePrincipal.MessageID = "source-message"
	sourceCtx := answerevidence.WithContract(principalContext(sourcePrincipal), "cmd/api.go 中这个函数的源码如何实现？")
	_, err := service.CreateIssue(sourceCtx, gapInput())
	require.ErrorIs(t, err, ErrInvalid)
	answerevidence.RecordSourceRead(sourceCtx)
	_, err = service.CreateIssue(sourceCtx, gapInput())
	require.NoError(t, err)

	// A release/integration prompt has the same protection: a generic search
	// success cannot make absence of RAG material into a “missing” issue.
	releasePrincipal := testPrincipal()
	releasePrincipal.MessageID = "release-message"
	releaseCtx := answerevidence.WithContract(principalContext(releasePrincipal), "https://github.com/example/plugin 支持接入 Octo IM 吗？")
	_, err = service.CreateIssue(releaseCtx, gapInput())
	require.ErrorIs(t, err, ErrInvalid)
	answerevidence.RecordDocumentEvidence(releaseCtx)
	_, err = service.CreateIssue(releaseCtx, gapInput())
	require.NoError(t, err)
}

func TestSourceBrowseReadTracksPrivateProvenanceWithSourceRef(t *testing.T) {
	ctx := WithRetrievalTrace(context.Background())
	url := "https://github.com/example/repo/blob/0123456789012345678901234567890123456789/main.go#L3-L7"
	tool := &sourceCitationTool{result: &types.ToolResult{Success: true, Data: map[string]interface{}{
		types.SourceBrowseCitationDataKey: types.SourceBrowseCitation{KnowledgeBaseID: "kb", Repository: "example/repo", URL: url, Path: "main.go", Revision: "0123456789012345678901234567890123456789", Citable: true},
	}}}
	_, err := TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"action":"read","source_ref":"s1"}`))
	require.NoError(t, err)
	require.Equal(t, []SourceCitation{{KnowledgeBaseID: "kb", Repository: "example/repo", URL: url, Path: "main.go", Revision: "0123456789012345678901234567890123456789", Citable: true}}, SourceCitations(ctx))
}

func TestTrackedWideSourceReadRetainsProvenanceWithoutCitableLink(t *testing.T) {
	ctx := WithRetrievalTrace(context.Background())
	url := "https://github.com/example/repo/blob/0123456789012345678901234567890123456789/main.go#L1-L35"
	marker := types.SourceBrowseCitation{KnowledgeBaseID: "kb", Repository: "example/repo", URL: url, Path: "main.go", Revision: "0123456789012345678901234567890123456789", Citable: false}
	_, err := TrackRetrieval(&sourceCitationTool{result: &types.ToolResult{Success: true, Data: map[string]interface{}{types.SourceBrowseCitationDataKey: marker}}}).Execute(ctx, json.RawMessage(`{"action":"read","source_ref":"s1"}`))
	require.NoError(t, err)
	require.Equal(t, []SourceCitation{{KnowledgeBaseID: "kb", Repository: marker.Repository, URL: url, Path: marker.Path, Revision: marker.Revision, Citable: false}}, SourceCitations(ctx))
}

func TestTrackedRetrievalForwardsSourceOutputBudget(t *testing.T) {
	wrapped := TrackRetrieval(&sourceBudgetTool{})
	provider, ok := wrapped.(interface{ OutputLimitChars(json.RawMessage) int })
	require.True(t, ok)
	require.Equal(t, 140000, provider.OutputLimitChars(json.RawMessage(`{"action":"read"}`)))
	require.Zero(t, provider.OutputLimitChars(json.RawMessage(`{"action":"list"}`)))
	ordinary, ok := TrackRetrieval(&sourceCitationTool{}).(interface{ OutputLimitChars(json.RawMessage) int })
	require.True(t, ok)
	require.Zero(t, ordinary.OutputLimitChars(json.RawMessage(`{"action":"read"}`)))
}

func TestSourceNavigationAndPartialSearchCannotRegisterKnowledgeGap(t *testing.T) {
	service := testService(t)
	for _, action := range []string{"list", "tree", "read"} {
		t.Run(action, func(t *testing.T) {
			ctx := WithRetrievalTrace(principalContext(testPrincipal()))
			tool := &sourceCitationTool{result: &types.ToolResult{Success: true, Output: `{"sources":[]}`}}
			_, err := TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"action":"`+action+`"}`))
			require.NoError(t, err)
			require.False(t, retrievalReady(ctx), "navigation or one file read is not a completed knowledge search")
			_, err = service.CreateIssue(ctx, gapInput())
			require.ErrorIs(t, err, ErrInvalid)
		})
	}
	partial := WithRetrievalTrace(principalContext(testPrincipal()))
	incomplete := &sourceCitationTool{result: &types.ToolResult{Success: true, Data: map[string]interface{}{
		types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{Complete: false},
	}}}
	_, err := TrackRetrieval(incomplete).Execute(partial, json.RawMessage(`{"action":"search","query":"missing"}`))
	require.NoError(t, err)
	require.False(t, retrievalReady(partial), "the search did not cover the whole authorized source scope")

	completed := WithRetrievalTrace(principalContext(testPrincipal()))
	complete := &sourceCitationTool{result: &types.ToolResult{Success: true, Data: map[string]interface{}{
		types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{Complete: true, Matched: false},
	}}}
	_, err = TrackRetrieval(complete).Execute(completed, json.RawMessage(`{"action":"search","query":"missing"}`))
	require.NoError(t, err)
	require.True(t, retrievalReady(completed))
}

func TestGitHubReleaseLookupTracksTrustedOfficialCitationWithoutChangingRetrievalReady(t *testing.T) {
	ctx := WithRetrievalTrace(context.Background())
	url := "https://github.com/example/octo-web/releases/tag/v1.2.3"
	tool := &githubReleaseCitationTool{result: &types.ToolResult{Success: true, Data: map[string]interface{}{
		types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
			KnowledgeBaseID: "kb", DataSourceID: "source", Repository: "example/octo-web", TagName: "v1.2.3", URL: url,
			PublishedAt: time.Date(2026, time.September, 22, 0, 0, 0, 0, time.UTC), CheckedAt: time.Date(2026, time.September, 22, 1, 0, 0, 0, time.UTC),
		},
	}}}
	_, err := TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"action":"latest","release_ref":"r1"}`))
	require.NoError(t, err)
	require.False(t, retrievalReady(ctx), "release metadata is a citation source, not a generic KB retrieval for missing-issue gating")
	require.Equal(t, []SourceCitation{{KnowledgeBaseID: "kb", URL: url, Title: "example/octo-web · v1.2.3", OfficialRelease: true}}, SourceCitations(ctx))

	SetCitationRenderingEnabled(ctx, false)
	require.False(t, CitationRenderingEnabled(ctx))
}
