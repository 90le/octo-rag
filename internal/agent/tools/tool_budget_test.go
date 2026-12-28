package tools

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/token"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/stretchr/testify/require"
)

// Include all four toolGroupCore builders, even the optional ask_user and
// todo_write capabilities, so disabling a capability can't mask schema growth.
func TestGoldenCoreToolBudget(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterTool(NewSequentialThinkingTool())
	r.RegisterTool(NewTodoWriteTool())
	r.RegisterTool(NewAskUserTool(nil))
	r.RegisterTool(NewSearchConversationsTool(nil, "owner", "session"))
	checkToolBudget(t, r, 4, 1300)

	defaults := NewToolRegistry()
	defaults.RegisterTool(NewSearchKnowledgeTool(nil, nil, nil, nil, nil, nil))
	defaults.RegisterTool(NewReadDocumentTool(nil, nil, nil))
	defaults.RegisterTool(NewListDocumentsTool(nil, nil))
	defaults.RegisterTool(NewAskUserTool(nil))
	defaults.RegisterTool(NewSearchConversationsTool(nil, "owner", "session"))
	require.ElementsMatch(t, DefaultAllowedTools(), defaults.ListTools())
	checkToolBudget(t, defaults, len(DefaultAllowedTools()), 2050)
}

func checkToolBudget(t *testing.T, r *ToolRegistry, count, budget int) {
	t.Helper()
	est, err := token.NewEstimator()
	require.NoError(t, err)
	var wire []chat.Tool
	for _, def := range r.GetModelFunctionDefinitions() {
		tool := chat.Tool{Type: "function", Function: chat.FunctionDef{
			Name: def.Name, Description: def.Description, Parameters: def.Parameters,
		}}
		wire = append(wire, tool)
		t.Logf("%s: %d estimated tokens", def.Name, est.EstimateTools([]chat.Tool{tool}))
	}
	require.Len(t, wire, count)
	total := est.EstimateTools(wire)
	t.Logf("core: %d estimated tokens", total)
	require.LessOrEqual(t, total, budget)
}

func TestGoldenDelegationDefersExecutableFallbacks(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	remote := &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "external", json.RawMessage(`{"type":"object"}`))}
	r.RegisterMemberDelegation(remote)
	defs := r.GetModelFunctionDefinitions()
	require.Len(t, defs, 1)
	require.Equal(t, ToolDelegateAgent, defs[0].Name)
	for _, name := range []string{ToolConsultProduct, ToolDelegateEvidence, "wait_agent"} {
		_, err := r.GetTool(name)
		require.NoError(t, err)
		require.True(t, r.deferred[name], name)
	}
	result, err := r.ExecuteTool(ctx, ToolConsultProduct, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Len(t, remote.calls, 1)
}
