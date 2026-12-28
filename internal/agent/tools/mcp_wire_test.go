package tools_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Capture the provider's raw JSON, including routing handles and envelopes.
// The guard terminates the call before any external service is contacted.
func TestMCPDeferredProviderPrefix(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	registry := tools.NewToolRegistry()
	svc := &types.MCPService{ID: "service-id", Name: "Orders", Enabled: true, TenantID: 7}
	_, err := tools.RegisterMCPTools(ctx, registry, []*types.MCPService{svc}, nil, nil, 0, nil, &tools.MCPMetadataIO{
		Get: func(context.Context, uint64, string) (*types.MCPMetadata, error) {
			return &types.MCPMetadata{Tools: []*types.MCPTool{{
				Name: "get_order", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
			}}}, nil
		},
	})
	require.NoError(t, err)
	registry.PrepareMCPTools(ctx)
	var guarded atomic.Int32
	registry.SetMCPCallGuard(func(_ context.Context, service, name string, args json.RawMessage) (*types.ToolResult, error) {
		guarded.Add(1)
		assert.Equal(t, svc.ID, service)
		assert.Equal(t, "get_order", name)
		assert.JSONEq(t, `{"id":"42"}`, string(args))
		return &types.ToolResult{Success: false, Error: "blocked by test guard"}, nil
	})

	var requests atomic.Int32
	var first atomic.Value
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Tools    json.RawMessage
			Messages json.RawMessage
		}
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload)) {
			w.WriteHeader(500)
			return
		}
		step := requests.Add(1)
		if step == 1 {
			first.Store(payload.Tools)
			assert.Contains(t, string(payload.Tools), tools.ToolDiscoverMCPTools)
			assert.Contains(t, string(payload.Tools), tools.ToolCallMCPTool)
			assert.NotContains(t, string(payload.Tools), "get_order")
		} else {
			assert.Equal(t, first.Load(), payload.Tools)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var name, args string
		switch step {
		case 1:
			name, args = tools.ToolDiscoverMCPTools, `{"mode":"list_tools","server_id":"ms1"}`
		case 2:
			assert.Contains(t, string(payload.Messages), "get_order")
			name, args = tools.ToolDiscoverMCPTools, `{"mode":"describe","server_id":"ms1","tool_name":"get_order"}`
		case 3:
			assert.Contains(t, string(payload.Messages), "input_schema")
			assert.Contains(t, string(payload.Messages), "mt1")
			name, args = tools.ToolCallMCPTool, `{"tool_ref":"mt1","arguments":{"id":"42"}}`
		default:
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Unavailable.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", step, name, args)
	}))
	defer provider.Close()
	model, err := chat.NewRemoteChat(&chat.ChatConfig{BaseURL: provider.URL, APIKey: "test", ModelName: "test-model", Provider: "openai"})
	require.NoError(t, err)
	engine := agent.NewAgentEngine(&types.AgentConfig{MaxIterations: 6}, model, registry, nil, nil, nil, "session", "")
	require.NotNil(t, engine)
	_, err = engine.Execute(ctx, "session", "message", "Check order 42", nil)
	require.NoError(t, err)
	require.EqualValues(t, 4, requests.Load())
	require.EqualValues(t, 1, guarded.Load())
}
