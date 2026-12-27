package shared

import (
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
