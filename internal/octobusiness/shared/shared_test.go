package shared

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestWithPrincipalSetsDialogueHookAndTurnCarrier(t *testing.T) {
	imCtx := WithPrincipal(t.Context(), Principal{
		TenantID: 7, ChannelID: "group-1", UserID: "u-1", Console: false, MessageText: "请导出报告",
	})
	p, ok := PrincipalFromContext(imCtx)
	require.True(t, ok)
	require.Equal(t, uint64(7), p.TenantID)
	require.True(t, types.HasOctoDialogueTurn(imCtx))

	consoleCtx := WithPrincipal(t.Context(), Principal{
		TenantID: 7, ChannelID: "console", UserID: "admin", Console: true,
	})
	require.False(t, types.HasOctoDialogueTurn(consoleCtx))

	traceCtx := WithRetrievalTrace(t.Context())
	trace, ok := RetrievalTraceFromContext(traceCtx)
	require.True(t, ok)
	trace.SetSucceeded(true)
	require.True(t, trace.Succeeded())
	require.True(t, RetrievalReady(traceCtx))
}

func TestCanonicalQualityReviewScopeID(t *testing.T) {
	require.Equal(t, "sc-1", CanonicalQualityReviewScopeID("group", "sc-1"))
	require.Equal(t, "", CanonicalQualityReviewScopeID("dm", "sc-1"))
	require.Equal(t, "", CanonicalQualityReviewScopeID("group", "dm:sc-1"))
	require.True(t, IsDirectQualityScope("dm:sc-1"))
	require.False(t, IsDirectQualityScope("sc-1"))
}

func TestPrincipalIsolationAndRevalidation(t *testing.T) {
	p := Principal{
		TenantID: 1, AccountID: "a", ChannelID: "c", ScopeID: "s", UserID: "u", MessageID: "msg",
		KnowledgeBaseIDs: []string{"query"}, ManageKnowledgeBaseIDs: []string{"manage"}, ReadIssueScopeIDs: []string{"scope"}, ReadIssueKnowledgeBaseIDs: []string{"issue"}, Attachments: []Attachment{{Name: "file"}},
	}
	_, err := CurrentPrincipal(WithPrincipal(t.Context(), p))
	require.ErrorIs(t, err, ErrDenied)
	fresh := clonePrincipal(p)
	fresh.MessageID = "changed"
	p.Validate = func(context.Context) (Principal, error) { return fresh, nil }
	parent := WithPrincipal(t.Context(), p)
	corrupt := func(q Principal) {
		q.KnowledgeBaseIDs[0], q.ManageKnowledgeBaseIDs[0], q.ReadIssueScopeIDs[0], q.ReadIssueKnowledgeBaseIDs[0], q.Attachments[0].Name = "x", "x", "x", "x", "x"
	}
	corrupt(p)
	got, ok := PrincipalFromContext(parent)
	require.True(t, ok)
	corrupt(got)
	view, _ := TurnCarrierFromContext(parent)
	corrupt(*view.Principal)
	child := WithTurnCarrier(parent, func(c *TurnCarrier) { corrupt(*c.Principal); c.Principal.UserID = "child" })
	_, err = CurrentPrincipal(child)
	require.ErrorIs(t, err, ErrDenied)
	current, err := CurrentPrincipal(parent)
	require.NoError(t, err)
	require.Equal(t, "msg", current.MessageID)
	corrupt(current)
	for _, read := range []func() Principal{
		func() Principal { q, _ := PrincipalFromContext(parent); return q },
		func() Principal { q, e := CurrentPrincipal(parent); require.NoError(t, e); return q },
	} {
		q := read()
		require.Equal(t, []string{"query", "manage", "scope", "issue", "file"}, []string{q.KnowledgeBaseIDs[0], q.ManageKnowledgeBaseIDs[0], q.ReadIssueScopeIDs[0], q.ReadIssueKnowledgeBaseIDs[0], q.Attachments[0].Name})
	}
	for _, drift := range []func(*Principal){
		func(q *Principal) { q.TenantID++ }, func(q *Principal) { q.AccountID += "x" }, func(q *Principal) { q.ChannelID += "x" },
		func(q *Principal) { q.UserID += "x" }, func(q *Principal) { q.ScopeID += "x" }, func(q *Principal) { q.IsDirect = true }, func(q *Principal) { q.Console = true },
	} {
		saved := fresh
		drift(&fresh)
		_, err := CurrentPrincipal(parent)
		require.ErrorIs(t, err, ErrDenied)
		fresh = saved
	}
}
