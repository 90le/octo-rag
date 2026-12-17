package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Exercise the actual engine tool loop. The model and the remote member are
// scripted so the test proves wiring and isolation, not model accuracy.
type leadProbeModel struct {
	fakeAgentChatModel
	calls     int
	offered   bool
	sawResult bool
}

func (m *leadProbeModel) ChatStream(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.calls++
	if m.calls == 1 && opts != nil {
		for _, tool := range opts.Tools {
			if tool.Function.Name == tools.ToolConsultProduct {
				m.offered = true
				ch := make(chan types.StreamResponse, 1)
				ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, ToolCalls: []types.LLMToolCall{{ID: "test-ask", Type: "function", Function: types.FunctionCall{Name: tools.ToolConsultProduct, Arguments: `{"assignments":[{"ref":"a","question":"维度有哪些？能举例吗？"}]}`}}}, Done: true, FinishReason: "tool_calls"}
				close(ch)
				return ch, nil
			}
		}
	}
	for _, msg := range messages {
		if strings.Contains(msg.Content, "verified-evidence-713") {
			m.sawResult = true
		}
	}
	return m.fakeAgentChatModel.ChatStream(ctx, messages, opts)
}

type leadProbeTool struct {
	tools.BaseTool
	calls int
}

func (x *leadProbeTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	exec, ok := tools.ToolExecFromContext(ctx)
	if !ok || exec == nil || tools.ProductConsultationFromContext(ctx, exec.SessionID) != x || !strings.Contains(string(args), "能举例吗？") {
		return &types.ToolResult{Error: "scope"}, nil
	}
	x.calls++
	return &types.ToolResult{Success: true, Output: "verified-evidence-713"}, nil
}

func TestProductLeadEngineToolLoop(t *testing.T) {
	for _, sid := range []string{"bound", "different"} {
		t.Run(sid, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
			ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "7:channel:native:sender"})
			ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
			ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
			x := &leadProbeTool{BaseTool: tools.NewBaseTool(tools.ToolConsultProduct, "a:维度说明", json.RawMessage(`{"type":"object"}`))}
			ctx = tools.WithProductConsultation(ctx, "bound", x)
			m := &leadProbeModel{}
			engine, err := (&agentService{}).CreateAgentEngine(ctx, &types.AgentConfig{MaxIterations: 4}, m, nil, nil, sid, "message")
			require.NoError(t, err)
			state, err := engine.Execute(ctx, sid, "message", "维度有哪些？能举例吗？", nil)
			require.NoError(t, err)
			require.Equal(t, sid == "bound", m.offered)
			require.Equal(t, sid == "bound", m.sawResult)
			require.Equal(t, sid == "bound", x.calls == 1)
			require.Equal(t, "ok", state.FinalAnswer)
		})
	}
}

func TestProductLeadCoordinatorSelectsBeforeBinding(t *testing.T) {
	ctx := context.Background()
	calls := 0
	c := &teamCoordinator{team: collaboration.AdmittedTeam{Seats: []collaboration.TeamSeat{
		{Kind: "local", Name: "writer"}, {Kind: "octo_product", Name: "first"}, {Kind: "octo_product", Name: "second"},
	}}, roster: map[string]string{"first": "维度说明", "second": "价格说明"}}
	c.assignProducts = func(_ context.Context, _ *collaboration.Binding, q map[string]string) (map[string]collaboration.FixedProductGrant, error) {
		calls++
		require.Equal(t, map[string]string{"second": "如何定价？"}, q)
		return map[string]collaboration.FixedProductGrant{"second": {Ticket: "pin", Check: func(context.Context) error { return nil }, Close: func() {}, Read: func(context.Context, collaboration.ExecutionHandle) (string, error) { return "", nil }}}, nil
	}
	require.NoError(t, c.bindSelectedProducts(ctx, []string{"writer"}, nil))
	for _, names := range [][]string{{"first"}, {"first", "second"}, {"second", "second"}, {"missing"}, {"writer"}} {
		require.ErrorIs(t, c.bindSelectedProducts(ctx, names, map[string]string{"second": "如何定价？"}), collaboration.ErrScope)
	}
	require.Zero(t, calls)
	require.NoError(t, c.bindSelectedProducts(ctx, []string{"second", "writer"}, map[string]string{"second": "如何定价？"}))
	require.NoError(t, c.bindSelectedProducts(ctx, []string{"second"}, map[string]string{"second": "如何定价？"}))
	require.ErrorIs(t, c.bindSelectedProducts(ctx, []string{"second"}, map[string]string{"second": "换个问题"}), collaboration.ErrScope)
	require.NoError(t, c.bindSelectedProducts(ctx, []string{"writer"}, nil))
	require.Equal(t, 1, calls)
	c.assignProducts = func(_ context.Context, _ *collaboration.Binding, q map[string]string) (map[string]collaboration.FixedProductGrant, error) {
		require.Equal(t, map[string]string{"first": "地域有哪些？"}, q)
		g := c.products["second"]
		g.Ticket = "added"
		return map[string]collaboration.FixedProductGrant{"first": g}, nil
	}
	require.NoError(t, c.bindSelectedProducts(ctx, []string{"second", "first"}, map[string]string{"second": "如何定价？", "first": "地域有哪些？"}))
	require.Equal(t, "pin", c.products["second"].Ticket)
	require.Equal(t, "added", c.products["first"].Ticket)
}
