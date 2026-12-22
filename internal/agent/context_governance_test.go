package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

type windowChat struct {
	mockChat
	window int
}

// TeamWindow reports the synthetic provider's capabilities.
func (m *windowChat) TeamWindow() (int, int) { return m.window, 4096 }

func TestSmallerWindowRejectsStaleFallbackRequest(t *testing.T) {
	e := newTestEngine(t, &mockChat{}, withMaxContextTokens(1000000), withMaxCompletionTokens(2048))
	e.lastUsage.TotalTokens = 900000
	e.lastSentMsgCount = 4
	e.compactionExhaustedAt = 10
	model := &windowChat{window: 128000}
	messages := []chat.Message{{Role: "user", Content: strings.Repeat("sample ", 140000)}}
	require.ErrorIs(t, e.rebindWindow(model, messages, nil), errContextTooLarge)
	require.Equal(t, 128000, e.compactor.Settings().MaxContextTokens)
	require.Zero(t, e.lastUsage.TotalTokens)
	require.Zero(t, e.lastSentMsgCount)
	require.Zero(t, e.compactionExhaustedAt)
	require.Zero(t, model.callCount)
}

func TestTurnCompactionUsesIndependentModelAndToolBudgets(t *testing.T) {
	for _, pair := range [][2]int{{1000000, 128000}, {128000, 1000000}} {
		for _, w := range pair {
			model := &summarizerChat{}
			e := newTestEngine(t, model, withMaxContextTokens(w), withMaxCompletionTokens(4000))
			history := storedHistoryOverflow()
			tools := []chat.Tool{{Type: "function", Function: chat.FunctionDef{Name: "lookup", Description: strings.Repeat("one ", 76000)}}}
			require.Less(t, e.tokenEstimator.EstimateMessages(history), 80000)
			e.prepareRoundContext(t.Context(), &history, len(history), 1, "", tools...)
			if w == 1000000 {
				require.Zero(t, model.calls)
			} else {
				require.Positive(t, model.calls)
			}
			require.Equal(t, w, e.compactor.Settings().MaxContextTokens)
		}
	}
}

func TestLeasedParentAndChildUseTheirOwnWindow(t *testing.T) {
	for _, windows := range [][2]int{{1000000, 128000}, {128000, 1000000}} {
		t.Run(fmt.Sprintf("%d-%d", windows[0], windows[1]), func(t *testing.T) {
			ctx := t.Context()
			r, base := engineCollaboration(t)
			p, err := r.AcquireParent(ctx, base.Scope)
			require.NoError(t, err)
			require.NoError(t, r.Configure(ctx, p.Scope, p.ParentOwner, nil))
			p.ModelBudget = p.WebModelBudget()
			claimed := make(chan collaboration.Work, 1)
			release := make(chan struct{})
			r.Run = func(call context.Context, w collaboration.Work) (collaboration.Result, error) {
				claimed <- w
				select {
				case <-release:
				case <-call.Done():
				}
				return collaboration.Result{Answer: "done"}, nil
			}
			_, err = r.Spawn(p.Context(ctx), p.Scope, "spawn", "research", "a", "{}", "review")
			require.NoError(t, err)
			r.Tick(ctx)
			defer close(release)
			var work collaboration.Work
			select {
			case work = <-claimed:
			case <-time.After(5 * time.Second):
				t.Fatal("member was not claimed")
			}
			child := &collaboration.Binding{Runtime: r, Scope: p.Scope, Child: &work}
			child.ModelBudget = child.WebModelBudget()
			var calls int
			for i, binding := range []*collaboration.Binding{p, child} {
				model := &summarizerChat{}
				e := newTestEngine(t, model, withMaxContextTokens(windows[i]), withMaxCompletionTokens(4000))
				e.SetCollaboration(binding)
				history := storedHistoryOverflow()
				tools := []chat.Tool{{Type: "function", Function: chat.FunctionDef{Name: "lookup", Description: strings.Repeat("one ", 76000)}}}
				e.prepareRoundContext(ctx, &history, len(history), 1, "", tools...)
				require.Equal(t, windows[i] == 128000, model.calls > 0)
				require.Equal(t, windows[i], e.compactor.Settings().MaxContextTokens)
				calls += model.calls
			}
			g, err := r.Store.Read(ctx, p.Scope)
			require.NoError(t, err)
			usage := g.OwnerUsage()
			require.NotNil(t, usage)
			require.EqualValues(t, calls, usage.Summary.Calls)
			require.EqualValues(t, calls, usage.Total.Calls)
		})
	}
}

func TestTurnDoesNotSendOversizedTools(t *testing.T) {
	model := &mockChat{}
	e := newTestEngine(t, model, withMaxContextTokens(12000), withMaxCompletionTokens(2048))
	tools := []chat.Tool{{Type: "function", Function: chat.FunctionDef{Name: "lookup", Description: strings.Repeat("schema ", 15000)}}}
	_, err := e.streamThinkingToEventBus(t.Context(), emptyMessages(), tools, 0, "session")
	require.ErrorIs(t, err, errContextTooLarge)
	require.Zero(t, model.callCount)
}

func TestTurnCompactionRechecksLiveAuthorityBeforeCheckpoint(t *testing.T) {
	model := &summarizerChat{}
	e := newTestEngine(t, model, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
	sink := &recordingCheckpointSink{}
	e.SetContextCheckpointSink(sink)
	denied := errors.New("access withdrawn")
	e.SetContextGuard(func(context.Context) error {
		if model.calls > 0 {
			return denied
		}
		return nil
	})
	messages := storedHistoryOverflow()
	out, changed := e.runCompaction(t.Context(), messages, 1, compaction.ReasonThreshold)
	require.False(t, changed)
	require.Equal(t, messages, out)
	require.Empty(t, sink.turnIDs)
	_, _, err := e.startModelStream(t.Context(), messages, nil)
	require.ErrorIs(t, err, denied)
	require.Equal(t, 1, model.calls)
}

func TestTenAutomaticCompactionsKeepTaskAndSource(t *testing.T) {
	model := &summarizerChat{}
	e := newTestEngine(t, model, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
	messages := []chat.Message{{Role: "system", Content: "trusted rules"}, {Role: "user", Content: "禁止外发，待办：审批后保存文件 V3"}}
	peak := 0
	started := time.Now()
	for i := 1; i <= 10; i++ {
		messages = append(messages, chat.Message{Role: "user", Content: fmt.Sprintf("修订 %d：只改指定页面", i)})
		for j := range 12 {
			id := fmt.Sprintf("call-%d-%d", i, j)
			content := strings.Repeat("sample evidence ", 1100)
			if j == 0 {
				content = fmt.Sprintf("来源 resource://item-%d 转化率 %d%%\n", i, i+30) + content
			}
			messages = append(messages, chat.Message{Role: "assistant", ToolCalls: []chat.ToolCall{{ID: id, Type: "function", Function: chat.FunctionCall{Name: "search_knowledge", Arguments: "{}"}}}}, chat.Message{Role: "tool", Name: "search_knowledge", ToolCallID: id, Content: content})
		}
		peak = max(peak, e.tokenEstimator.EstimateMessages(messages))
		before := model.calls
		e.prepareRoundContext(t.Context(), &messages, len(messages), i, "")
		require.Greater(t, model.calls, before)
		require.NoError(t, e.contextFailure)
		require.Equal(t, chat.MessageKindCompactionSummary, messages[1].Kind)
		require.Contains(t, messages[1].Content, "禁止外发，待办：审批后保存文件 V3")
		for k := 1; k <= i; k++ {
			require.Contains(t, messages[1].Content, fmt.Sprintf("修订 %d：只改指定页面", k))
			require.Contains(t, messages[1].Content, fmt.Sprintf("来源 resource://item-%d 转化率 %d%%", k, k+30))
		}
	}
	u := e.StandaloneUsage()
	require.NotNil(t, u)
	require.EqualValues(t, model.calls, u.Summary.Calls)
	require.EqualValues(t, model.calls, u.Total.Calls)
	require.Zero(t, u.Business.Calls)
	t.Logf("folds=10 calls=%d unknown=%d peak_estimate=%d elapsed=%v", u.Total.Calls, u.Total.Unknown, peak, time.Since(started))
}
