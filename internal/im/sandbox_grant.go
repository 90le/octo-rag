package im

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// withIMSandboxGrant binds a possible sandbox identity, never permission to
// deliver files or execute scripts. Each consumer must revalidate and check
// the pin immediately before every operation.
func (s *Service) withIMSandboxGrant(
	ctx context.Context,
	adapter Adapter,
	channel *IMChannel,
	msg *IncomingMessage,
	mapping *ChannelSession,
	session *types.Session,
	agent *types.CustomAgent,
	scope *ExecutionScope,
) context.Context {
	return withBoundIMSandboxGrant(ctx, s.bindOctoExecution(ctx, adapter, channel, msg, mapping, session, agent, scope), agent, scope)
}

func withBoundIMSandboxGrant(ctx context.Context, binding *octoExecutionBinding, agent *types.CustomAgent, scope *ExecutionScope) context.Context {
	if binding == nil || agent == nil || scope == nil ||
		(!scope.AllowFileDelivery && !scope.AllowSandboxShell && !scope.AllowSandboxSkills) {
		return ctx
	}
	configID := strings.TrimSpace(agent.Config.SandboxConfigID)
	if configID == "" || configID == types.SandboxConfigIDGlobalDefault || sandbox.IsHostSkillTarget(configID) {
		return ctx
	}
	sandboxDigest, err := types.IMSandboxAgentDigest(agent.Config)
	if err != nil {
		return ctx
	}
	skillsSelected := agent.Config.SkillsSelectionMode == "all" ||
		(agent.Config.SkillsSelectionMode == "selected" && len(agent.Config.SelectedSkills) > 0)
	grant := types.IMSandboxGrant{
		AgentID:             agent.ID,
		SessionID:           binding.sessionID,
		TenantID:            binding.tenantID,
		ConfigID:            configID,
		AgentSandboxDigest:  sandboxDigest,
		AllowShell:          scope.AllowSandboxShell,
		AllowSkills:         scope.AllowSandboxSkills && skillsSelected,
		SkillsRequested:     scope.AllowSandboxSkills,
		SkillsSelectionMode: agent.Config.SkillsSelectionMode,
		SelectedSkillNames:  append([]string(nil), agent.Config.SelectedSkills...),
	}
	grant.Revalidate = func(checkCtx context.Context) error {
		// The exact Agent and scope digests include the named sandbox and
		// all three independent permission switches checked above.
		_, err := binding.recheck(checkCtx)
		return err
	}
	return types.WithIMSandboxGrant(ctx, grant)
}
