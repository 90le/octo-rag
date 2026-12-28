package service

import (
	"context"
	"strings"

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
	if ctx == nil || db == nil || policy == nil || in.TenantID == 0 ||
		!in.FileDelivery || !workspaceID(in.ChannelID) || !workspaceID(in.AgentID) {
		return false
	}
	if in.StorageResolver != nil || in.Files != nil {
		manager := IMProjectTurnManager{files: in.Files, storageResolver: in.StorageResolver}
		files, err := manager.resolveFiles(ctx, in.TenantID)
		driver, ok := files.(workspaceDriver)
		if err != nil || !ok || !driver.SupportsWorkspaceObjects() {
			return false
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
		return false
	}
	var agent types.CustomAgent
	if err := db.WithContext(ctx).Where("tenant_id = ? AND id = ?", in.TenantID, in.AgentID).
		Take(&agent).Error; err != nil || agent.ID != in.AgentID || agent.TenantID != in.TenantID ||
		!agent.Config.EntryEnabled() || agent.Config.AgentMode != types.AgentModeSmartReasoning {
		return false
	}
	configID := strings.TrimSpace(agent.Config.SandboxConfigID)
	if configID == "" || configID == types.SandboxConfigIDGlobalDefault || sandbox.IsHostSkillTarget(configID) {
		return false
	}
	backend, err := policy.workspaceBackend(ctx, in.TenantID, configID)
	if err != nil || backend == nil || backend.Config == nil ||
		sandbox.SandboxType(backend.SandboxType) != sandbox.SandboxTypeDocker ||
		sandbox.SandboxType(backend.Config.SandboxType) != sandbox.SandboxTypeDocker {
		return false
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
		// Admission only checks the stored policy, not actual free space.
		// Capacity remains enforced from the real filesystem at project open.
		StorageRemaining: 1,
	})
	return err == nil && decision.DeniedBy == "" && decision.CanRead && decision.CanWrite
}
