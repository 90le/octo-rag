package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMicroPruneFoldsStaleOutputsAtWatermarkAndProtectsRecentAndEvidence(t *testing.T) {
	model := &summarizerChat{}
	// Window 40000, reserve ~16384 -> threshold ~23616, 65% watermark ~15350.
	e := newTestEngine(t, model, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
	require.NotNil(t, e.compactor)
	threshold := e.compactor.Settings().Threshold()
	watermark := (threshold * microPruneWatermarkPercent) / 100

	bigBody := "Header line with resource://doc-42 metric=98%\n" + strings.Repeat("verbose table payload row ", 300)
	shortBody := "short ok"

	messages := []chat.Message{
		{Role: "system", Content: "system rules"},
		{Role: "user", Content: "analyze all data"},
		// Round 1 (old, eligible normal tool output)
		{Role: "assistant", Content: "checking 1"},
		{Role: "tool", Name: agenttools.ToolSearchKnowledge, ToolCallID: "c1", Content: bigBody, ResultHandle: "result://r1"},
		// Round 2 (old, protected MemberResultKind)
		{Role: "assistant", Content: "checking 2"},
		{Role: "tool", Name: "delegate_agent", ToolCallID: "c2", Kind: compaction.MemberResultKind, Content: bigBody},
		// Round 3 (old, protected discover_mcp_tools schema)
		{Role: "assistant", Content: "checking 3"},
		{Role: "tool", Name: agenttools.ToolDiscoverMCPTools, ToolCallID: "c3", Content: bigBody},
		// Round 4 (old, short output -> untouched)
		{Role: "assistant", Content: "checking 4"},
		{Role: "tool", Name: agenttools.ToolDataAnalysis, ToolCallID: "c4", Content: shortBody},
		// Round 5 (recent - 2nd to last assistant -> protected)
		{Role: "assistant", Content: "recent 1"},
		{Role: "tool", Name: agenttools.ToolDataAnalysis, ToolCallID: "c5", Content: bigBody},
		// Round 6 (recent - last assistant -> protected)
		{Role: "assistant", Content: "recent 2"},
		{Role: "tool", Name: agenttools.ToolDataAnalysis, ToolCallID: "c6", Content: bigBody},
	}

	// 1. Below watermark -> untouched.
	out, changed := e.manageContextWindow(context.Background(), messages, 1, watermark-500, 0)
	require.False(t, changed)
	require.Equal(t, messages, out)
	require.Zero(t, model.calls)

	// 2. Inside [65%, 100%) watermark -> folds ONLY round 1 stale tool output at 0ms/0 LLM calls.
	out, changed = e.manageContextWindow(context.Background(), messages, 2, watermark+500, 0)
	require.True(t, changed)
	require.Zero(t, model.calls, "L1 micro-prune must not call LLM compactor")
	assert.Contains(t, out[3].Content, microPruneMarkerPrefix)
	assert.Contains(t, out[3].Content, "Header line with resource://doc-42 metric=98%")
	assert.Contains(t, out[3].Content, "result://r1")
	// Protected messages remain verbatim:
	assert.Equal(t, bigBody, out[5].Content, "MemberResultKind must never be micro-pruned")
	assert.Equal(t, bigBody, out[7].Content, "discover_mcp_tools schema must never be micro-pruned")
	assert.Equal(t, shortBody, out[9].Content, "short tool results must remain untouched")
	assert.Equal(t, bigBody, out[11].Content, "last 2 assistant rounds must remain untouched")
	assert.Equal(t, bigBody, out[13].Content, "last assistant round must remain untouched")
	// Original slice was not mutated in place.
	assert.Equal(t, bigBody, messages[3].Content)

	// 3. Cooldown guard: appending only 2 new messages (< 6) must not trigger
	// another proactive rewrite, preserving append-only KV prefix cache.
	outNext := append(out,
		chat.Message{Role: "assistant", Content: "recent 3"},
		chat.Message{Role: "tool", Name: agenttools.ToolDataAnalysis, ToolCallID: "c7", Content: bigBody},
	)
	out2, changed2 := e.manageContextWindow(context.Background(), outNext, 3, watermark+500, 0)
	assert.False(t, changed2, "cooldown guard must prevent every-round history mutation")
	assert.Equal(t, outNext, out2)
}

func TestMicroPruneWithResultHandleAvoidsL2CompactionAtThreshold(t *testing.T) {
	model := &summarizerChat{}
	e := newTestEngine(t, model, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
	threshold := e.compactor.Settings().Threshold()

	hugeBacked := "Title: Financial Summary\n" + strings.Repeat("row data column value ", 1500)
	messages := []chat.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "summarize"},
		{Role: "assistant", Content: "step 1"},
		{Role: "tool", Name: agenttools.ToolReadDocument, ToolCallID: "c1", Content: hugeBacked, ResultHandle: "result://page-1"},
		{Role: "assistant", Content: "step 2"},
		{Role: "tool", Name: agenttools.ToolReadDocument, ToolCallID: "c2", Content: hugeBacked, ResultHandle: "result://page-2"},
		{Role: "assistant", Content: "step 3"},
		{Role: "tool", Name: agenttools.ToolDataAnalysis, ToolCallID: "c3", Content: "small"},
		{Role: "assistant", Content: "step 4"},
		{Role: "tool", Name: agenttools.ToolDataAnalysis, ToolCallID: "c4", Content: "small"},
	}

	out, changed := e.manageContextWindow(context.Background(), messages, 4, threshold+1000, 0)
	require.True(t, changed)
	assert.Zero(t, model.calls, "folding lossless ResultHandle outputs below threshold should avoid blocking L2 compaction")
	assert.Contains(t, out[3].Content, "result://page-1")
	assert.Contains(t, out[5].Content, "result://page-2")
}

func TestFastChatModelRoutesCompactionWithBudgetAndContextWindowFallback(t *testing.T) {
	primary := &summarizerChat{}
	fast := &summarizerChat{}
	e := newTestEngine(t, primary, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
	e.SetFastChatModel(fast, 128000)

	messages := storedHistoryOverflow()
	out, changed := e.runCompaction(context.Background(), messages, 1, compaction.ReasonThreshold)
	require.True(t, changed)
	require.NotEqual(t, messages, out)
	assert.Positive(t, fast.calls, "compaction should route to configured fastChatModel")
	assert.Zero(t, primary.calls, "primary heavy chatModel should not be called when fastChatModel fits")

	usage := e.StandaloneUsage()
	require.NotNil(t, usage)
	assert.EqualValues(t, fast.calls, usage.Summary.Calls, "fastChatModel calls must still be metered")

	// Live authority revocation still blocks fastChatModel before calling provider.
	denied := errors.New("revoked")
	e.SetContextGuard(func(context.Context) error { return denied })
	beforeFast := fast.calls
	_, changedDenied := e.runCompaction(context.Background(), messages, 2, compaction.ReasonThreshold)
	assert.False(t, changedDenied)
	assert.Equal(t, beforeFast, fast.calls, "revoked authority must still block fastChatModel")

	// When fastChatModel's context window is too small for the compaction prompt,
	// automatically fall back to primary chatModel instead of failing.
	primary2 := &summarizerChat{}
	tinyFast := &summarizerChat{}
	e2 := newTestEngine(t, primary2, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
	e2.SetFastChatModel(tinyFast, 100)
	_, changed2 := e2.runCompaction(context.Background(), storedHistoryOverflow(), 1, compaction.ReasonThreshold)
	require.True(t, changed2)
	assert.Zero(t, tinyFast.calls, "tiny fastChatModel must be skipped when prompt exceeds its context window")
	assert.Positive(t, primary2.calls, "primary chatModel must handle oversized compaction fallback")
}
