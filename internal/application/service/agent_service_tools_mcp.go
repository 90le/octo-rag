package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// registerMCPTools registers MCP tools from enabled services for this tenant.
func (s *agentService) registerMCPTools(
	ctx context.Context,
	toolRegistry *tools.ToolRegistry,
	config *types.AgentConfig,
) {
	// Freeze a turn to the enabled services actually registered. A disabled
	// mode, missing dependency or failed registration must not leave a stale
	// @mention in the prompt or give a child a larger service set.
	mcpMode := types.NormalizeMCPSelectionMode(config.MCPSelectionMode)
	selectedIDs, pinned := config.MCPServices, config.PinnedMCPServiceIDs
	config.MCPSelectionMode, config.MCPServices, config.PinnedMCPServiceIDs = "none", nil, nil
	tenantID, _ := types.TenantIDFromContext(ctx)
	if mcpMode == "none" || tenantID == 0 || s.mcpServiceService == nil || s.mcpManager == nil {
		return
	}

	var mcpServices []*types.MCPService
	var err error

	if mcpMode == "selected" {
		if len(selectedIDs) == 0 {
			logger.Infof(ctx, "MCP services disabled by agent config (mode: selected, no services)")
			return
		}
		mcpServices, err = s.mcpServiceService.ListMCPServicesByIDs(ctx, tenantID, selectedIDs)
		if err != nil {
			logger.Warnf(ctx, "Failed to list selected MCP services: %v", err)
			return
		}
		logger.Infof(ctx, "Using %d selected MCP services from agent config", len(mcpServices))
	} else {
		mcpServices, err = s.mcpServiceService.ListMCPServices(ctx, tenantID)
		if err != nil {
			logger.Warnf(ctx, "Failed to list MCP services: %v", err)
			return
		}
	}

	enabledServices := make([]*types.MCPService, 0)
	for _, svc := range mcpServices {
		if svc != nil && svc.Enabled {
			enabledServices = append(enabledServices, svc)
		}
	}
	if len(enabledServices) > 0 {
		metadataService, ok := s.mcpServiceService.(interfaces.MCPMetadataService)
		if !ok {
			logger.Warnf(ctx, "MCP metadata storage is unavailable")
			return
		}
		registered, err := tools.RegisterMCPTools(
			ctx, toolRegistry, enabledServices, s.mcpManager, s.toolApprovalGate,
			config.MCPAuthWaitTimeout, s.mcpServiceService.GetMCPServiceByID,
			&tools.MCPMetadataIO{
				LookupServices: s.mcpServiceService.ListMCPServicesByIDs,
				Get:            metadataService.GetMCPMetadata,
				Put:            metadataService.PersistMCPMetadata,
				Revalidator:    s.mcpRevalidator,
			},
		)
		if err != nil {
			logger.Warnf(ctx, "Failed to register MCP directory: %v", err)
		} else if registered > 0 {
			config.MCPSelectionMode = "selected"
			for _, svc := range enabledServices {
				if toolRegistry.HasMCPServer(svc.ID) {
					config.MCPServices = append(config.MCPServices, svc.ID)
				}
			}
			config.PinnedMCPServiceIDs = intersectPreservingRequestOrder(pinned, config.MCPServices)
			logger.Infof(ctx, "Registered %d MCP service(s) for on-demand discovery", registered)
		}
	}
}

func newMCPDirectoryRevalidator(cfg *config.Config) *tools.MCPDirectoryRevalidator {
	var agent *config.AgentConfig
	if cfg != nil {
		agent = cfg.Agent
	}
	return tools.NewMCPDirectoryRevalidator(agent.MCPDirectoryMaxAge())
}

func (s *agentService) resolvePinnedMCPServiceInfos(
	ctx context.Context,
	config *types.AgentConfig,
) []*agent.PinnedMCPServiceInfo {
	if len(config.PinnedMCPServiceIDs) == 0 || s.mcpServiceService == nil {
		return nil
	}
	tenantID := uint64(0)
	if tid, ok := types.TenantIDFromContext(ctx); ok {
		tenantID = tid
	}
	if tenantID == 0 {
		return fallbackPinnedMCPInfos(config.PinnedMCPServiceIDs)
	}

	services, err := s.mcpServiceService.ListMCPServicesByIDs(ctx, tenantID, config.PinnedMCPServiceIDs)
	if err != nil {
		logger.Warnf(ctx, "Failed to resolve pinned MCP services: %v", err)
		return fallbackPinnedMCPInfos(config.PinnedMCPServiceIDs)
	}
	byID := make(map[string]*types.MCPService, len(services))
	for _, svc := range services {
		if svc != nil {
			byID[svc.ID] = svc
		}
	}
	result := make([]*agent.PinnedMCPServiceInfo, 0, len(config.PinnedMCPServiceIDs))
	for _, id := range config.PinnedMCPServiceIDs {
		if id == "" {
			continue
		}
		if svc, ok := byID[id]; ok {
			result = append(result, &agent.PinnedMCPServiceInfo{
				ID:          svc.ID,
				Name:        svc.Name,
				Description: svc.Description,
			})
			continue
		}
		result = append(result, &agent.PinnedMCPServiceInfo{ID: id, Name: id})
	}
	return result
}

func (s *agentService) attachPinnedMCPToolNames(
	registry *tools.ToolRegistry,
	pinned []*agent.PinnedMCPServiceInfo,
) {
	if registry == nil || len(pinned) == 0 {
		return
	}
	byService := tools.MCPToolNamesByServiceID(registry)
	for _, info := range pinned {
		if info == nil || info.ID == "" {
			continue
		}
		info.ToolNames = append([]string(nil), byService[info.ID]...)
		info.Discoverable = registry.HasMCPServer(info.ID)
	}
}

func fallbackPinnedMCPInfos(ids []string) []*agent.PinnedMCPServiceInfo {
	result := make([]*agent.PinnedMCPServiceInfo, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		result = append(result, &agent.PinnedMCPServiceInfo{ID: id, Name: id})
	}
	return result
}
