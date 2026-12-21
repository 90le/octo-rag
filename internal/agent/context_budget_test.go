package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

func TestDebugContextPredictionSkipsDisabledDiagnostics(t *testing.T) {
	log := logrus.New()
	log.SetLevel(logrus.InfoLevel)
	ctx := context.WithValue(t.Context(), types.LoggerContextKey, logrus.NewEntry(log))
	// A disabled diagnostic must not touch a tokenizer or a compactor.
	(&AgentEngine{}).logContextPrediction(ctx, 1, emptyMessages(), nil, 0)
}

func TestRoundInjectionTriggersCompactionWithoutRewritingInputs(t *testing.T) {
	llm := &summarizerChat{}
	engine := newTestEngine(t, llm, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
	messages := storedHistoryOverflow()
	history := len(messages)
	tail := []chat.Message{
		{Role: "user", Content: "recent steer"},
		{Role: "user", Content: "delegated evidence"},
		{Role: "user", Content: "wrap up"},
		{Role: "user", Content: "background notice"},
	}
	notice := "runtime retry"
	engine.lastSentMsgCount = history
	engine.lastUsage.TotalTokens = engine.compactor.Settings().Threshold() - 10
	require.False(t, engine.compactor.Settings().ShouldCompact(engine.estimateCurrentTokens(messages)))
	messages = append(messages, tail...)
	tokens := engine.prepareRoundContext(t.Context(), &messages, history, 2, notice)
	require.Positive(t, llm.calls)
	require.Equal(t, tail, messages[len(messages)-len(tail):])
	require.Equal(t, engine.tokenEstimator.EstimateMessages(messages)+engine.tokenEstimator.EstimateRuntimeNotice(notice), tokens)
}

func TestRoundBudgetIncludesActualRetryNotice(t *testing.T) {
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{Content: "done", Done: true}}}}}
	engine := newTestEngine(t, model, withMaxContextTokens(10000), withMaxCompletionTokens(6000))
	notice := strings.Repeat("extra ", 5000)
	messages := emptyMessages()
	_, err := engine.streamThinkingToEventBus(t.Context(), messages, nil, 0, "session", notice)
	require.NoError(t, err)
	cost := engine.tokenEstimator.EstimateRuntimeNotice(notice)
	require.Equal(t, cost, engine.calibration.sentNotice)
	require.Equal(t, engine.clampCompletionBudgetToContext(engine.tokenEstimator.EstimateMessages(messages)+cost), model.opts[0].MaxCompletionTokens)
}

func TestStreamThinkingRespectsParallelToolCalls(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{Content: "ok", Done: true}}}}}
		e := newTestEngine(t, model, func(cfg *types.AgentConfig) { cfg.ParallelToolCalls = parallel })
		_, err := e.streamThinkingToEventBus(t.Context(), emptyMessages(), []chat.Tool{{Type: "function", Function: chat.FunctionDef{Name: "read"}}}, 0, "s")
		require.NoError(t, err)
		require.Len(t, model.opts, 1)
		require.NotNil(t, model.opts[0].ParallelToolCalls)
		require.Equal(t, parallel, *model.opts[0].ParallelToolCalls)
	}
}
