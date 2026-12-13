package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestCollaborationRepeatedDraftWhileDistinctChildrenFinish(t *testing.T) {
	r, b := engineCollaboration(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// A single claim on each thought gives each model round exactly one
	// completed child, without relying on scheduler timing or sleeps.
	r.Concurrency = 1
	r.Run = func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		return collaboration.Result{Answer: "result-" + w.Member.Name}, nil
	}
	model := &mockChat{}
	names := []string{"alpha", "beta", "gamma", "delta"}
	for _, name := range names {
		_, err := r.Spawn(ctx, b.Scope, "spawn-"+name, name, "a", "{}", "work")
		require.NoError(t, err)
		model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{
			{ResponseType: types.ResponseTypeThinking, Content: "tick"},
			{ResponseType: types.ResponseTypeAnswer, Content: "waiting", Done: true, FinishReason: "stop"},
		}})
	}
	model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeAnswer, Content: "reviewed all results", Done: true, FinishReason: "stop"},
	}})
	engine := newTestEngine(t, model)
	engine.config.MaxIterations = 10
	engine.SetCollaboration(b)
	recorder := &truncationRecorder{}
	recorder.attach(engine.eventBus)
	engine.eventBus.On(event.EventAgentThought, func(_ context.Context, evt event.Event) error {
		if data, ok := evt.Data.(event.AgentThoughtData); ok && data.Content == "tick" {
			r.Tick(ctx)
		}
		return nil
	})
	state := &types.AgentState{}
	_, err := engine.executeLoop(ctx, state, "query", []chat.Message{{Role: "user", Content: "query"}}, nil, "s", "m")
	require.NoError(t, err)
	require.Equal(t, "reviewed all results", state.FinalAnswer)
	require.Len(t, model.calls, len(names)+1)
	for i, name := range names {
		var answers []string
		for _, msg := range model.calls[i+1] {
			if strings.HasPrefix(msg.Content, "<agent_message>\nMessage Type: FINAL_ANSWER\n") {
				answers = append(answers, msg.Content)
			}
		}
		require.Len(t, answers, i+1)
		require.Contains(t, answers[i], "result-"+name)
	}
	for _, chunk := range recorder.snapshot() {
		require.NotContains(t, chunk.Content, "waiting")
	}
	group, err := r.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Equal(t, "completed", group.Status)
}

func TestCollaborationOnlyNewDeliveredRunsBreakRepeatedDrafts(t *testing.T) {
	b := &collaboration.Binding{Seen: 5}
	g := loopGuards{
		sawPlainRound: true, lastResponseContent: "waiting", consecutiveSameContent: 1,
		emptyRetries: 1, consecutiveLength: 2, consecutiveFailedToolCalls: 3,
	}
	first := collaboration.Event{Sequence: 1, Kind: "succeeded", RunID: "first"}
	g.observeChildResults(b, []collaboration.Event{first})
	require.False(t, g.sawPlainRound)
	require.Zero(t, g.consecutiveSameContent)
	require.Equal(t, 1, g.emptyRetries)
	require.Equal(t, 2, g.consecutiveLength)
	require.Equal(t, 3, g.consecutiveFailedToolCalls)

	g.sawPlainRound, g.lastResponseContent, g.consecutiveSameContent = true, "waiting", 1
	g.observeChildResults(b, []collaboration.Event{
		first,
		{Sequence: 2, Kind: "succeeded", RunID: "first"},
		{Sequence: 3, Kind: "message", RunID: "other", Content: "still working"},
		{Sequence: 4, Kind: "supplement", From: "user"},
		{Sequence: 5, Kind: "succeeded"},
		{Sequence: 6, Kind: "succeeded", RunID: "unread"},
	})
	b.Child = &collaboration.Work{}
	g.observeChildResults(b, []collaboration.Event{{Sequence: 5, Kind: "succeeded", RunID: "other"}})
	require.True(t, g.sawPlainRound)
	require.Equal(t, 1, g.consecutiveSameContent)
	require.Equal(t, "waiting", g.lastResponseContent)
	require.Len(t, g.deliveredChildRuns, 1)

	b.Child, g.lastResponseContent = nil, ""
	g.observeChildResults(b, []collaboration.Event{{Sequence: 5, Kind: "succeeded", RunID: "other"}})
	require.True(t, g.sawPlainRound)
	require.Equal(t, 1, g.consecutiveSameContent)
}

func TestCollaborationChildRunLabelKeepsRuntimeRouting(t *testing.T) {
	r, parent := engineCollaboration(t)
	ctx := agenttools.WithToolExecContext(t.Context(), &agenttools.ToolExecContext{
		AssistantMessageID: "answer", ToolCallID: "notify",
	})
	_, err := r.Spawn(ctx, parent.Scope, "seed", "research", "a", "{}", "work")
	require.NoError(t, err)
	var work collaboration.Work
	require.NoError(t, r.Store.Change(ctx, parent.Scope, func(g *collaboration.Group) error {
		m := g.Members[0]
		run := m.Runs[0]
		run.State, run.Owner, run.Lease = "running", "worker", time.Now().Add(time.Minute)
		work = collaboration.Work{Scope: parent.Scope, Member: *m, Run: *run}
		return nil
	}))
	b := &collaboration.Binding{Runtime: r, Scope: parent.Scope, Child: &work}
	engine := newTestEngine(t, nil)
	engine.SetCollaboration(b)
	prompt := engine.buildSystemPrompt(ctx)
	require.NotContains(t, prompt, work.Run.ID)
	require.Contains(t, prompt, `run_id "run-1"`)
	decoded, ok := engine.childRunHandles.Resolve("run-1")
	require.True(t, ok)
	require.Equal(t, work.Run.ID, decoded)
	encoded := engine.modelContext.EncodeMessages([]chat.Message{{Role: "system", Content: prompt}})
	require.Empty(t, engine.modelContext.LeakedIdentifiers(encoded))

	tools := agenttools.NewCollaborationTools(b, nil)
	require.Len(t, tools, 1)
	result, err := tools[0].Execute(ctx, json.RawMessage(`{"target":"/root","message":"source checked"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	events, err := parent.Poll(ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, work.Run.ID, events[0].RunID)
	require.Equal(t, "source checked", events[0].Content)
}
