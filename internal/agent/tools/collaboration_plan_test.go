package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func planToolContext(parent context.Context, message, call string) context.Context {
	return WithToolExecContext(parent, &ToolExecContext{AssistantMessageID: message, ToolCallID: call})
}

func TestSpawnAgentDeduplicatesAcrossCallsAndRejectsSameStepChangedInput(t *testing.T) {
	registry, binding, base := collaborationTools(t)
	call1 := planToolContext(base, "round-1", "call-1")
	call2 := planToolContext(base, "round-2", "call-2")

	first, err := registry.ExecuteTool(call1, "spawn_agent", json.RawMessage(
		`{"task_name":"product_expert","message":"research product","step_id":"product"}`,
	))
	require.NoError(t, err)
	require.True(t, first.Success, first.Error)
	second, err := registry.ExecuteTool(call2, "spawn_agent", json.RawMessage(
		`{"task_name":"product_expert","message":"research product","step_id":"product"}`,
	))
	require.NoError(t, err)
	require.True(t, second.Success, second.Error)
	var receipt map[string]any
	require.NoError(t, json.Unmarshal([]byte(second.Output), &receipt))
	require.Equal(t, true, receipt["reused"])
	require.Equal(t, "product", receipt["step_id"])

	group, err := binding.Runtime.Store.Read(base, binding.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 1)
	require.Equal(t, "product_expert", group.Members[0].Name)
	require.Equal(t, group.Members[0].Runs[0].ID, receipt["run_id"])

	changed, err := registry.ExecuteTool(planToolContext(base, "round-3", "call-3"), "spawn_agent", json.RawMessage(
		`{"task_name":"product_expert","message":"replace the product task","step_id":"product"}`,
	))
	require.NoError(t, err)
	require.False(t, changed.Success, "same logical step with new input must conflict")
	group, err = binding.Runtime.Store.Read(base, binding.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 1)
}

func TestMemberDelegateCarriesLogicalDependenciesAndDeduplicates(t *testing.T) {
	registry, binding, base := collaborationTools(t)
	registry.RegisterMemberDelegation(nil)
	call := func(message, id, args string) *types.ToolResult {
		result, err := registry.ExecuteTool(planToolContext(base, message, id), ToolDelegateAgent, json.RawMessage(args))
		require.NoError(t, err)
		require.NotNil(t, result)
		return result
	}
	assignReview := `{"action":"assign","assignments":[{"ref":"internal:review","question":"verify evidence"}]}`
	first := call("round-1", "call-1", assignReview)
	require.True(t, first.Success, first.Error)
	second := call("round-2", "call-2", assignReview)
	require.True(t, second.Success, second.Error)
	group, err := binding.Runtime.Store.Read(base, binding.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 1)

	industry := call("round-3", "call-3", `{"action":"assign","assignments":[{"ref":"internal:industry","question":"research industry"}]}`)
	require.True(t, industry.Success, industry.Error)
	review := call("round-4", "call-4", `{"action":"assign","assignments":[{"ref":"internal:reviewer","question":"review both","review_of":["review","industry"]}]}`)
	require.True(t, review.Success, review.Error)
	group, err = binding.Runtime.Store.Read(base, binding.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 3)
	var reviewerStep *collaboration.PlanStep
	for _, step := range group.PlanSteps {
		if step.Name == "reviewer" {
			reviewerStep = step
		}
	}
	require.NotNil(t, reviewerStep)
	require.True(t, reviewerStep.Review)
	require.Len(t, reviewerStep.Dependencies, 2)
}

func TestChildMessageIdempotencyIsPerToolCall(t *testing.T) {
	_, parent, base := collaborationTools(t)
	_, err := parent.Runtime.Spawn(base, parent.Scope, "seed", "research", "a", "{}", "work")
	require.NoError(t, err)
	var work collaboration.Work
	require.NoError(t, parent.Runtime.Store.Change(base, parent.Scope, func(g *collaboration.Group) error {
		m := g.Members[0]
		v := m.Runs[0]
		v.State, v.Owner, v.Lease = "running", "child-owner", time.Now().Add(time.Minute)
		work = collaboration.Work{Scope: parent.Scope, Member: *m, Run: *v}
		return nil
	}))
	child := &collaboration.Binding{Runtime: parent.Runtime, Scope: parent.Scope, Child: &work}
	tools := NewCollaborationTools(child, nil)
	require.Len(t, tools, 1)
	message := json.RawMessage(`{"target":"/root","message":"same progress text"}`)
	sameCall := planToolContext(base, "assistant-1", "call-1")
	first, err := tools[0].Execute(sameCall, message)
	require.NoError(t, err)
	require.True(t, first.Success)
	replay, err := tools[0].Execute(sameCall, message)
	require.NoError(t, err)
	require.True(t, replay.Success, "replaying the same tool call stays idempotent")

	require.NoError(t, parent.Runtime.Cancel(base, parent.Scope))
	late, err := tools[0].Execute(planToolContext(base, "assistant-1", "call-2"), message)
	require.NoError(t, err)
	require.False(t, late.Success, "a new tool call with the same text must recheck the closed parent")
}
