package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestDelegateAgentLightweightForwardingAndValidation(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s", AssistantMessageID: "m", ToolCallID: "call-lw"})

	spawn, err := r.GetTool("spawn_agent")
	require.NoError(t, err)
	ct, ok := spawn.(*CollaborationTool)
	require.True(t, ok)

	seenLightweight := map[string]bool{}
	ct.resolve = func(rctx context.Context, name, _ string) (string, error) {
		seenLightweight[name] = IsLightweightWorkerRequest(rctx)
		return `{}`, nil
	}

	r.RegisterMemberDelegation(nil)

	// Single lightweight internal assignment forwards lightweight flag to resolver.
	res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{
		"action": "assign",
		"assignments": [{"ref":"internal:map_one","question":"summarize doc 1","lightweight":true}]
	}`))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	require.True(t, seenLightweight["map_one"])

	// Multi-item batch mixes lightweight and regular ad-hoc workers cleanly.
	res, err = r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{
		"action": "assign",
		"assignments": [
			{"ref":"internal:map_a","question":"extract A","lightweight":true},
			{"ref":"internal:full_b","question":"edit B"}
		]
	}`))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	require.True(t, seenLightweight["map_a"])
	require.False(t, seenLightweight["full_b"])

	// Reject lightweight combined with agent_id.
	res, err = r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{
		"action": "assign",
		"assignments": [{"ref":"internal:bad_tpl","agent_id":"tpl-1","question":"q","lightweight":true}]
	}`))
	require.NoError(t, err)
	require.False(t, res.Success)
	require.Equal(t, "invalid", res.Data["code"])

	// Reject lightweight on followup.
	res, err = r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{
		"action": "followup",
		"assignments": [{"ref":"internal:map_one","question":"more","lightweight":true}]
	}`))
	require.NoError(t, err)
	require.False(t, res.Success)
	require.Equal(t, "invalid", res.Data["code"])

	// Reject lightweight directly on spawn_agent with agent_id.
	res, err = r.ExecuteTool(ctx, "spawn_agent", json.RawMessage(`{
		"task_name":"direct_bad","agent_id":"tpl-1","message":"q","lightweight":true
	}`))
	require.NoError(t, err)
	require.False(t, res.Success)
	require.Equal(t, "invalid", res.Data["code"])

	// Fixed-roster delegation rejects ad-hoc lightweight override.
	rRoster, _, rCtx := collaborationTools(t)
	spawnRoster, err := rRoster.GetTool("spawn_agent")
	require.NoError(t, err)
	ctRoster := spawnRoster.(*CollaborationTool)
	ctRoster.roster = map[string]types.CollaborationMember{
		"analyst": {Name: "analyst", Role: "analyze"},
	}
	rRoster.RegisterMemberDelegation(nil)
	res, err = rRoster.ExecuteTool(rCtx, ToolDelegateAgent, json.RawMessage(`{
		"action": "assign",
		"assignments": [{"ref":"internal:analyst","question":"q","lightweight":true}]
	}`))
	require.NoError(t, err)
	require.False(t, res.Success)
	require.Equal(t, "invalid", res.Data["code"])
}
