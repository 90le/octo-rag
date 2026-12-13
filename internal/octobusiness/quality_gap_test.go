package octobusiness

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIncompletenessBlocksGapAfterAnotherSuccessfulSearch(t *testing.T) {
	for _, data := range []map[string]any{
		{"omitted_for_budget": 1},
		{"requested_mode": "hybrid", "mode_fallbacks": []map[string]any{{"mode": "keyword"}}},
		{"complete": false},
		{"truncated": true},
		{"truncated_slugs": []string{"page"}},
		{"omitted_slugs": []string{"page"}},
		{"partial_failures": []string{"denied"}},
	} {
		ctx := WithRetrievalTrace(context.Background())
		replayRetrieval(ctx, t, "search_knowledge", &types.ToolResult{Success: true, Data: data})
		replayRetrieval(ctx, t, "search_knowledge", &types.ToolResult{Success: true, Data: map[string]any{"count": 0}})
		require.False(t, retrievalReady(ctx))
		RecordQualityTurn(ctx, nil, false)
		require.Contains(t, EncodedQualityTurn(ctx), "retrieval_warning")
	}
	clean := WithRetrievalTrace(context.Background())
	replayRetrieval(clean, t, "search_knowledge", &types.ToolResult{Success: true, Data: map[string]any{
		"requested_mode": "keyword", "mode_fallbacks": []map[string]any{{"mode": "semantic"}},
	}})
	require.True(t, retrievalReady(clean), "a configured index type is not a service failure")
	_, err := TrackRetrieval(&sourceCitationTool{result: &types.ToolResult{Success: true, Data: map[string]any{
		types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{Complete: false},
	}}}).Execute(clean, json.RawMessage(`{"action":"search","query":"missing"}`))
	require.NoError(t, err)
	require.False(t, retrievalReady(clean))
}

func TestConvertQualityKeepsIssueWithoutInventingGap(t *testing.T) {
	for _, tc := range []struct{ name, message, cause, status, requested, expected string }{
		{"failed", "msg-fail-1", "", "", "missing", "bug"},
		{"partial", "msg-group-1", "material", "retrieval_warning", "missing", "bug"},
		{"permission", "msg-group-1", "permission", "answered", "missing", "suggestion"},
		{"service", "msg-group-1", "service", "answered", "missing", "bug"},
		{"retrieval", "msg-group-1", "retrieval", "answered", "missing", "bug"},
		{"material", "msg-group-1", "material", "retrieved", "missing", "missing"},
		{"explicit", "msg-fail-1", "", "", "suggestion", "suggestion"},
		{"legacy", "msg-dm-1", "", "", "missing", "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testService(t)
			seedV3ScopesAndInbox(t, s)
			if tc.cause != "" {
				finding, err := json.Marshal(qualityFinding{Category: "missing", RootCause: tc.cause, IssueKind: "missing"})
				require.NoError(t, err)
				require.NoError(t, s.db.Exec("UPDATE octo_quality_reviews SET finding = ? WHERE message_id = ?", string(finding), tc.message).Error)
				evidence, err := json.Marshal(QualityTurn{Status: tc.status})
				require.NoError(t, err)
				require.NoError(t, s.db.Exec("UPDATE octo_message_inbox SET input = json_set(input, '$.Extra.octo_quality_turn_v1', ?) WHERE message_id = ?", string(evidence), tc.message).Error)
			}
			in := convertQualityInput{ChannelID: "ch-1", KnowledgeBaseID: "kb-a", Title: "sample", Kind: tc.requested}
			issue, err := s.convertQualityToIssue(consoleTestContext(), tc.message, in)
			require.NoError(t, err)
			require.Equal(t, tc.expected, issue.Kind)
			again, err := s.convertQualityToIssue(consoleTestContext(), tc.message, in)
			require.NoError(t, err)
			require.Equal(t, issue.ID, again.ID)
		})
	}
}

func TestReviewCorrectionProtectsMissingClassification(t *testing.T) {
	for _, tc := range []struct{ cause, status, want string }{
		{"permission", "answered", "suggestion"},
		{"service", "answered", "bug"},
		{"retrieval", "answered", "bug"},
		{"material", "retrieval_warning", "bug"},
		{"material", "answered", "missing"},
	} {
		s := testService(t)
		ctx := consoleTestContext()
		p, err := currentPrincipal(ctx)
		require.NoError(t, err)
		f := qualityFinding{Category: "missing", IssueKind: "missing", RootCause: tc.cause, Suggestion: "check"}
		normalizeQualityFinding(&f, []qualityExcerpt{{ID: "A1", Text: "sample", Status: tc.status}})
		require.Equal(t, tc.want, f.IssueKind)
		row := qualityRow{Review: &qualityReviewView{Category: "missing", RootCause: tc.cause}, Outcome: tc.status}
		require.Equal(t, tc.want, row.suggestedIssueKind())
		seedV3ScopesAndInbox(t, s)
		scope, err := octointegration.NewStore(s.db).Get(ctx, p.TenantID, "scope-g1")
		require.NoError(t, err)
		sc := &qualityScope{Scope: scope, ChannelID: "ch-1"}
		issue, err := createReviewedIssue(ctx, s, p, sc, Proposal{ID: "p", KnowledgeBaseID: "kb-a"},
			qualityConfirmation{Title: "sample", Note: "check"}, f, qualityRow{ID: "msg-group-1", Question: "sample", Outcome: tc.status})
		require.NoError(t, err)
		require.Equal(t, tc.want, issue.Kind)
	}
}
