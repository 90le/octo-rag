package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/mcp"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// recordingMCPService pins how many times each list path is reached. It
// embeds the service and overrides only the methods registerMCPTools
// consults, so an unset mode that must not load services fails loudly if it
// reaches any of them.
type recordingMCPService struct {
	*mcpServiceService
	available    []*types.MCPService
	listAllCalls int
	listByIDs    []string
}

func (s *recordingMCPService) ListMCPServices(_ context.Context, _ uint64) ([]*types.MCPService, error) {
	s.listAllCalls++
	return s.available, nil
}

func (s *recordingMCPService) ListMCPServicesByIDs(
	_ context.Context, _ uint64, ids []string,
) ([]*types.MCPService, error) {
	s.listByIDs = append([]string(nil), ids...)
	return nil, nil
}

func TestRegisterMCPToolsUnsetModeLoadsNoServices(t *testing.T) {
	ctx := types.WithExecutionTenant(context.Background(), 7)
	rec := &recordingMCPService{}
	svc := &agentService{
		mcpServiceService: rec,
		mcpManager:        &mcp.MCPManager{},
	}

	cfg := &types.AgentConfig{MCPServices: []string{"old"}, PinnedMCPServiceIDs: []string{"old"}}
	svc.registerMCPTools(ctx, tools.NewToolRegistry(), cfg)

	require.Equal(t, 0, rec.listAllCalls,
		"an unset MCP mode must not enumerate every service in the tenant")
	require.Empty(t, rec.listByIDs,
		"an unset MCP mode must not resolve a selected list")
	require.Empty(t, cfg.MCPServices,
		"an unset MCP mode must freeze to no services, not to every service")
	require.Equal(t, "none", cfg.MCPSelectionMode)
	require.Empty(t, cfg.PinnedMCPServiceIDs)
	require.Empty(t, svc.resolvePinnedMCPServiceInfos(ctx, cfg))
	require.Empty(t, rec.listByIDs)
}

func TestRegisterMCPToolsMissingServiceDropsPinnedMention(t *testing.T) {
	ctx := types.WithExecutionTenant(t.Context(), 7)
	rec := &recordingMCPService{}
	svc := &agentService{mcpServiceService: rec, mcpManager: &mcp.MCPManager{}}
	cfg := &types.AgentConfig{MCPSelectionMode: "selected", MCPServices: []string{"missing"}, PinnedMCPServiceIDs: []string{"missing"}}
	svc.registerMCPTools(ctx, tools.NewToolRegistry(), cfg)
	require.Equal(t, []string{"missing"}, rec.listByIDs)
	require.Equal(t, "none", cfg.MCPSelectionMode)
	require.Empty(t, cfg.MCPServices)
	require.Empty(t, cfg.PinnedMCPServiceIDs)
}

func TestRegisterMCPToolsPinsOnlyAvailableServices(t *testing.T) {
	ctx := types.WithExecutionTenant(t.Context(), 7)
	rec := &recordingMCPService{available: []*types.MCPService{
		{ID: "first", TenantID: 7, Enabled: true},
		{ID: "removed", TenantID: 7, Enabled: false},
		{ID: "second", TenantID: 7, Enabled: true},
	}}
	svc := &agentService{mcpServiceService: rec, mcpManager: &mcp.MCPManager{}}
	cfg := &types.AgentConfig{MCPSelectionMode: "all", PinnedMCPServiceIDs: []string{"second", "missing", "removed", "first"}}
	registry := tools.NewToolRegistry()
	svc.registerMCPTools(ctx, registry, cfg)
	require.Equal(t, 1, rec.listAllCalls)
	require.Equal(t, "selected", cfg.MCPSelectionMode)
	require.Equal(t, []string{"first", "second"}, cfg.MCPServices)
	require.Equal(t, []string{"second", "first"}, cfg.PinnedMCPServiceIDs)
	require.True(t, registry.HasMCPServer("first"))
	require.False(t, registry.HasMCPServer("removed"))
}
