package im

import (
	"context"
	"testing"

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
