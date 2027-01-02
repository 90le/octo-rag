package im

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/stretchr/testify/require"
)

type stageRecorder []string

func TestTurnProgressStopDuringPreparation(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		f := newBridgeFixture(t)
		f.send(t, f.input(t, "owner", "group", "对比两份报告"))
		req := f.service.qaQueue.dequeue()
		require.NotNil(t, req)
		turn := &octoTeamTurn{id: "012345abcdef", stopping: stopped}
		req.cancel()
		result := turn.finish(req.ctx, req.octoBinding, ProcessingFailed, false)
		if stopped {
			require.Equal(t, ProcessingStopped, result)
		} else {
			require.Equal(t, ProcessingFailed, result)
		}
	}
}

func (p *stageRecorder) Report(s string)       { *p = append(*p, s) }
func (*stageRecorder) Finish(ProcessingResult) {}

func TestTurnProgressCorrelation(t *testing.T) {
	for _, visible := range []bool{false, true} {
		b := event.NewEventBus()
		var card stageRecorder
		watchToolProgress(b, &card, visible)
		start := func(id, name string) {
			require.NoError(t, b.EmitAndWait(context.Background(), event.Event{Type: event.EventAgentToolCall, Data: event.AgentToolCallData{ToolCallID: id, ToolName: name, Hint: "private"}}))
		}
		finish := func(id, name string) {
			require.NoError(t, b.EmitAndWait(context.Background(), event.Event{Type: event.EventAgentToolResult, Data: event.AgentToolResultData{ToolCallID: id, ToolName: name, Output: "private", Success: true}}))
		}
		emit := func(id string, data event.AgentFinalAnswerData) {
			require.NoError(t, b.EmitAndWait(t.Context(), event.Event{ID: id, Type: event.EventAgentFinalAnswer, Data: data}))
		}
		emit("draft", event.AgentFinalAnswerData{Content: "private"})
		emit("draft", event.AgentFinalAnswerData{Replace: true})
		require.Equal(t, stageRecorder{"answer", "answer:retract"}, card)
		card = nil
		start("1", "shell_exec")
		start("1", "shell_exec")
		start("2", "read_document")
		finish("1", "read_document")
		finish("2", "read_document")
		finish("2", "read_document")
		finish("3", "shell_exec")
		start("3", "shell_exec")
		finish("1", "shell_exec")
		start("4", "shell_exec_async")
		finish("4", "shell_exec_async")
		emit("final", event.AgentFinalAnswerData{Content: "private"})
		emit("draft", event.AgentFinalAnswerData{Replace: true})
		require.NoError(t, b.EmitAndWait(t.Context(), event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{}}))
		start("5", "write_sandbox_file")
		if visible {
			require.Equal(t, stageRecorder{"shell", "documents", "documents:done", "shell", "shell:done", "shell_async", "shell_async:done", "answer"}, card)
		} else {
			require.Equal(t, stageRecorder{"answer"}, card)
		}
	}
}

func TestTurnProgressAdmission(t *testing.T) {
	m := &IncomingMessage{Platform: platformOcto, MessageType: MessageTypeText}
	req := &qaRequest{msg: m, scope: &ExecutionScope{}, octoBinding: &octoExecutionBinding{}}
	check := func(want ...bool) {
		t.Helper()
		a, b, c := octoPreparationRoute(req)
		require.Equal(t, want, []bool{a, b, c})
	}
	check(true, false, false)
	m.MessageType = MessageTypeFile
	check(false, true, true)
	m.Quote = &QuotedMessage{FileKey: "quote"}
	check(false, false, true)
	m.Platform = PlatformFeishu
	check(false, false, false)
}

type detailTelemetryRecorder struct {
	mu            sync.Mutex
	stages        []string
	steps         []int
	thoughtChars  int
	thoughtDur    time.Duration
	toolStarts    []string
	toolFinishes  []string
	toolDurations map[string]time.Duration
	outputChars   int
	ttft          time.Duration
	retracts      int
}

func (r *detailTelemetryRecorder) Report(stage string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stages = append(r.stages, stage)
}

func (r *detailTelemetryRecorder) Finish(ProcessingResult) {}

func (r *detailTelemetryRecorder) ReportStep(step int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, step)
}

func (r *detailTelemetryRecorder) ReportThoughtStats(chars int, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.thoughtChars = chars
	r.thoughtDur = d
}

func (r *detailTelemetryRecorder) ReportToolStart(callID, toolName string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.toolStarts = append(r.toolStarts, callID+":"+toolName)
}

func (r *detailTelemetryRecorder) ReportToolFinish(callID, toolName string, success bool, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tag := "ok"
	if !success {
		tag = "fail"
	}
	r.toolFinishes = append(r.toolFinishes, callID+":"+toolName+":"+tag)
	if r.toolDurations == nil {
		r.toolDurations = map[string]time.Duration{}
	}
	r.toolDurations[callID] = d
}

func (r *detailTelemetryRecorder) ReportOutputStats(chars int, ttft time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outputChars = chars
	r.ttft = ttft
}

func (r *detailTelemetryRecorder) ReportOutputRetract() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retracts++
	r.outputChars = 0
}

func TestTurnProgressDetailObserverSamplesSafeTelemetry(t *testing.T) {
	t.Parallel()
	b := event.NewEventBus()
	rec := &detailTelemetryRecorder{}
	watchToolProgress(b, rec, true)

	// Thought events emit only rune counts and step progression.
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentThought,
		Data: event.AgentThoughtData{Content: "机密推理内容ABC", Iteration: 1},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentThought,
		Data: event.AgentThoughtData{Content: "继续思考", Iteration: 2},
	}))

	// Known tools (including newer non-legacy-stage tools like wiki_read_page & octo_message_search) are recorded;
	// unknown/untrusted tools are rejected.
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "c1", ToolName: "wiki_read_page", Iteration: 2, Arguments: map[string]any{"secret": "x"}},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "c2", ToolName: "untrusted_tool_name", Iteration: 2},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolResult,
		Data: event.AgentToolResultData{ToolCallID: "c1", ToolName: "wiki_read_page", Success: true, Duration: 350, Output: "secret output"},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "c3", ToolName: "octo_message_search", Iteration: 3},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolResult,
		Data: event.AgentToolResultData{ToolCallID: "c3", ToolName: "octo_message_search", Success: false, Duration: 120},
	}))

	// Preamble draft followed by Replace retraction resets output count.
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		ID:   "draft-1",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Content: "临时开场白"},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		ID:   "draft-1",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Replace: true},
	}))

	// Final answer chunks accumulate rune count and record TTFT.
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		ID:   "final-1",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Content: "你好世界"},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		ID:   "final-1",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Content: "！123"},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentComplete,
		Data: event.AgentCompleteData{},
	}))
	// Events after completion are ignored.
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "c4", ToolName: "shell_exec", Iteration: 4},
	}))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.Equal(t, []int{1, 2, 3}, rec.steps)
	require.Equal(t, 13, rec.thoughtChars) // 9 + 4 runes
	require.Equal(t, []string{"c1:wiki_read_page", "c3:octo_message_search"}, rec.toolStarts)
	require.Equal(t, []string{"c1:wiki_read_page:ok", "c3:octo_message_search:fail"}, rec.toolFinishes)
	require.Equal(t, 350*time.Millisecond, rec.toolDurations["c1"])
	require.Equal(t, 120*time.Millisecond, rec.toolDurations["c3"])
	require.Equal(t, 1, rec.retracts)
	require.Equal(t, 8, rec.outputChars) // 4 + 4 runes
	require.GreaterOrEqual(t, rec.ttft, time.Millisecond)
}

func TestTurnProgressDetailObserverRespectsShowToolsFalse(t *testing.T) {
	t.Parallel()
	b := event.NewEventBus()
	rec := &detailTelemetryRecorder{}
	watchToolProgress(b, rec, false)

	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "c1", ToolName: "shell_exec", Iteration: 1},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolResult,
		Data: event.AgentToolResultData{ToolCallID: "c1", ToolName: "shell_exec", Success: true, Duration: 50},
	}))
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		ID:   "a1",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Content: "完成"},
	}))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.Empty(t, rec.toolStarts)
	require.Empty(t, rec.toolFinishes)
	require.Equal(t, 2, rec.outputChars)
}

func TestTurnProgressThinkingDurationExcludesToolWait(t *testing.T) {
	t.Parallel()
	b := event.NewEventBus()
	rec := &detailTelemetryRecorder{}
	watchToolProgress(b, rec, true)

	// Burst 1: ~20ms of thinking followed immediately by a tool call.
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentThought,
		Data: event.AgentThoughtData{Content: "第一轮思考", Iteration: 1},
	}))
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "c1", ToolName: "shell_exec", Iteration: 1},
	}))

	// Simulate a slow tool execution (120ms) that must NOT be billed to thinking.
	time.Sleep(120 * time.Millisecond)
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentToolResult,
		Data: event.AgentToolResultData{ToolCallID: "c1", ToolName: "shell_exec", Success: true, Duration: 120},
	}))

	// Burst 2: ~20ms of thinking, then final answer.
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		Type: event.EventAgentThought,
		Data: event.AgentThoughtData{Content: "第二轮思考", Iteration: 2},
	}))
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, b.EmitAndWait(t.Context(), event.Event{
		ID:   "ans-1",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Content: "已完成"},
	}))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.Equal(t, 10, rec.thoughtChars)
	require.GreaterOrEqual(t, rec.thoughtDur, 25*time.Millisecond)
	require.Less(t, rec.thoughtDur, 110*time.Millisecond, "tool wait duration must not inflate thinking duration")
}
