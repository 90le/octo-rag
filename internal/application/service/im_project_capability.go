package service

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// IMProjectCapabilityInput contains only server-observed admission facts.
// Shell and Skill switches are intentionally absent: neither can grant the
// controlled project working copy.
type IMProjectCapabilityInput struct {
	TenantID        uint64
	ChannelID       string
	AgentID         string
	FileDelivery    bool
	Files           interfaces.FileService
	StorageResolver interfaces.StorageBackendResolver
}

// ResolveIMProjectCapability is the production gate for AllowProject. It is
// called from the Octo execution policy after the native channel, connection,
// sender membership and explicit IM switches have been verified. The first
// release continues to require explicit file delivery; the lower project-only
// transfer capability remains independent of Delivery in workspaceAccess.
func ResolveIMProjectCapability(
	ctx context.Context,
	db *gorm.DB,
	policy *TenantSandboxConfigService,
	in IMProjectCapabilityInput,
) bool {
	deny := func(reason string) bool {
		if ctx != nil {
			logger.Infof(ctx, "[IM][Project] capability denied: reason=%s", reason)
		}
		return false
	}
	if ctx == nil || db == nil || policy == nil || in.TenantID == 0 ||
		!workspaceID(in.ChannelID) || !workspaceID(in.AgentID) {
		return deny("invalid_input")
	}
	if !in.FileDelivery {
		return deny("file_delivery_disabled")
	}
	if in.StorageResolver != nil || in.Files != nil {
		manager := IMProjectTurnManager{files: in.Files, storageResolver: in.StorageResolver}
		files, err := manager.resolveFiles(ctx, in.TenantID)
		if err != nil {
			return deny("storage_resolve_failed")
		}
		driver, ok := files.(workspaceDriver)
		if !ok || !driver.SupportsWorkspaceObjects() {
			return deny("storage_unsupported")
		}
		if err := files.CheckConnectivity(ctx); err != nil {
			return deny("storage_unavailable")
		}
		if probe, ok := files.(interface {
			WorkspaceWritable(context.Context) error
		}); ok {
			if err := probe.WorkspaceWritable(ctx); err != nil {
				return deny("storage_unavailable")
			}
		}
		reporter, ok := files.(imWorkspaceFreeBytes)
		if !ok {
			return deny("storage_unsupported")
		}
		if free, err := reporter.WorkspaceFreeBytes(ctx); err != nil || free < 0 {
			return deny("storage_unavailable")
		}
	}
	var channel struct {
		ID       string
		TenantID uint64
		AgentID  string
		Enabled  bool
	}
	if err := db.WithContext(ctx).Table("im_channels").
		Select("id, tenant_id, agent_id, enabled").
		Where("id = ? AND tenant_id = ? AND platform = ? AND enabled = ? AND deleted_at IS NULL",
			in.ChannelID, in.TenantID, "octo", true).
		Take(&channel).Error; err != nil ||
		channel.ID != in.ChannelID || channel.TenantID != in.TenantID ||
		channel.AgentID != in.AgentID || !channel.Enabled {
		return deny("channel_unavailable")
	}
	var agent types.CustomAgent
	if err := db.WithContext(ctx).Where("tenant_id = ? AND id = ?", in.TenantID, in.AgentID).
		Take(&agent).Error; err != nil || agent.ID != in.AgentID || agent.TenantID != in.TenantID ||
		!agent.Config.EntryEnabled() || agent.Config.AgentMode != types.AgentModeSmartReasoning {
		return deny("agent_ineligible")
	}
	configID := strings.TrimSpace(agent.Config.SandboxConfigID)
	if configID == "" || configID == types.SandboxConfigIDGlobalDefault || sandbox.IsHostSkillTarget(configID) {
		return deny("sandbox_config_unpinned")
	}
	backend, err := policy.workspaceBackend(ctx, in.TenantID, configID)
	if err != nil || backend == nil || backend.Config == nil ||
		sandbox.SandboxType(backend.SandboxType) != sandbox.SandboxTypeDocker ||
		sandbox.SandboxType(backend.Config.SandboxType) != sandbox.SandboxTypeDocker {
		return deny("sandbox_backend_ineligible")
	}
	checkCtx := types.WithTenantScope(context.WithoutCancel(ctx), in.TenantID, nil, "")
	checkCtx = context.WithValue(checkCtx, types.SessionTenantIDContextKey, in.TenantID)
	decision, err := policy.ResolveWorkspacePolicy(checkCtx, WorkspacePolicyInput{
		nativeWriter:  true,
		SessionTenant: in.TenantID,
		Pin:           SandboxPin{ConfigID: configID, TenantID: in.TenantID},
		Channel:       "im",
		Supported:     true,
		Isolated:      true,
		Authorized:    true,
		Writable:      true,
		FileDelivery:  true,
		Project:       true,
		// Probe storage reachability above, but do not fail live revalidation
		// when an active turn's staged bytes temporarily exhaust free space.
		// Actual capacity remains enforced at project open and write reservation.
		StorageRemaining: 1,
	})
	if err != nil || decision.DeniedBy != "" || !decision.CanRead || !decision.CanWrite {
		// Never emit policy errors or unrecognized values from future resolvers.
		deniedBy := decision.DeniedBy
		switch deniedBy {
		case "tenant", "scope", "im", "membership", "scripts_disabled", "workspace",
			"provider", "sandbox", "deployment", "read_only", "capacity", "backend":
		default:
			deniedBy = "policy_denied"
		}
		logger.Infof(ctx, "[IM][Project] capability denied: reason=policy_denied denied_by=%s", deniedBy)
		return false
	}
	return true
}
