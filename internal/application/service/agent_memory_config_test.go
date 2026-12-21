package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// buildAgentConfig copies CustomAgentConfig into the runtime AgentConfig field
// by field, and MemoryEnabled was missing from that list. Nothing failed
// loudly: the agent path read a nil preference and treated every agent as
// inheriting the workspace, so an agent explicitly barred from memory still
// got the user's memories injected into its prompt.
func TestAgentConfigCarriesTheMemoryPreference(t *testing.T) {
	for _, tc := range []struct {
		name string
		want *bool
	}{
		{name: "opted out", want: boolPtr(false)},
		{name: "opted in", want: boolPtr(true)},
		{name: "inherits the workspace", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &sessionService{
				cfg:                   &config.Config{},
				webSearchProviderRepo: &sharedAgentWebSearchRepo{},
			}
			req := &types.QARequest{
				Session: &types.Session{ID: "session-1", TenantID: 1},
				CustomAgent: &types.CustomAgent{
					TenantID: 1,
					Config: types.CustomAgentConfig{
						MaxIterations: 5,
						MemoryEnabled: tc.want,
					},
				},
			}

			agentConfig, err := svc.buildAgentConfig(t.Context(), req, &types.Tenant{ID: 1}, 1)
			require.NoError(t, err)
			require.Equal(t, tc.want, agentConfig.MemoryEnabled)
		})
	}
}

func TestAgentConfigCarriesMaxCompletionTokens(t *testing.T) {
	svc := &sessionService{
		cfg:                   &config.Config{},
		webSearchProviderRepo: &sharedAgentWebSearchRepo{},
	}
	req := &types.QARequest{
		Session: &types.Session{ID: "session-1", TenantID: 1},
		CustomAgent: &types.CustomAgent{
			TenantID: 1,
			Config: types.CustomAgentConfig{
				MaxIterations:       5,
				MaxCompletionTokens: 64000,
			},
		},
	}

	agentConfig, err := svc.buildAgentConfig(t.Context(), req, &types.Tenant{ID: 1}, 1)
	require.NoError(t, err)
	require.Equal(t, 64000, agentConfig.MaxCompletionTokens)
}

func boolPtr(v bool) *bool { return &v }

// The same legacy configuration must have the same disabled MCP scope on
// owner and shared runs, even if a request explicitly mentions a service.
func TestAgentConfigUnsetMCPModeIsNoneForSharedRuns(t *testing.T) {
	svc := &sessionService{
		cfg:                   &config.Config{},
		webSearchProviderRepo: &sharedAgentWebSearchRepo{},
	}
	for _, shared := range []bool{false, true} {
		req := &types.QARequest{
			Session:             &types.Session{ID: "session-1", TenantID: 1},
			CustomAgent:         &types.CustomAgent{TenantID: 1, Config: types.CustomAgentConfig{MaxIterations: 5, MCPServices: []string{"stale"}}},
			MCPServiceIDs:       []string{"stale"},
			SharedAgentReadOnly: shared,
		}
		agentConfig, err := svc.buildAgentConfig(t.Context(), req, &types.Tenant{ID: 1}, 1)
		require.NoError(t, err)
		require.Equal(t, "none", agentConfig.MCPSelectionMode)
		require.Empty(t, agentConfig.MCPServices)
		require.Empty(t, agentConfig.PinnedMCPServiceIDs)
		require.True(t, agentConfig.ParallelToolCalls, "ordinary entry turns retain parallel read-only calls")
		require.Empty(t, req.CustomAgent.Config.MCPSelectionMode, "do not rewrite stored input on read")
	}
}
