package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

type agentSetupSandboxKey struct{}

// agentSetupSandbox belongs only to synchronous attachment staging and tool
// registration. Do not put it on the execution context: child turns, tool
// operations, recovery and cleanup must perform their own live checks.
type agentSetupSandbox struct {
	service         *agentService
	tenant          uint64
	session, config string
	install, im     bool
	manager         sandbox.Manager
	pin             SandboxPin
	layout          sandbox.WorkspaceLayout
	err             error
}

func (s *agentService) prepareAgentSandbox(ctx context.Context, session string, cfg *types.AgentConfig) *agentSetupSandbox {
	tenant, _ := types.TenantIDFromContext(ctx)
	result := &agentSetupSandbox{
		service: s, tenant: tenant, session: session, config: cfg.SandboxConfigID,
		install: cfg.SkillInstallMode(), im: types.HasIMKnowledgeScope(ctx),
	}
	result.manager, result.pin, result.err = resolveSandboxForExecution(ctx, s.sandboxResolver, s.sandboxMgr, s.sandboxPinner,
		tenant, session, result.config, s.sandboxPolicy, s.resolveOpts(cfg)...)
	// As in resolveWorkspaceSandbox, a disabled manager has no layout.
	// In particular a disabled Lite host cannot advertise a remote root.
	layoutManager := result.manager
	if layoutManager != nil && layoutManager.GetType() == sandbox.SandboxTypeDisabled {
		layoutManager = nil
	}
	result.layout = sessionWorkspaceLayout(ctx, session, layoutManager, result.err, s.hostSandbox, result.config)
	return result
}

func (s *agentService) setupSandbox(ctx context.Context, session, config string, install bool) *agentSetupSandbox {
	r, _ := ctx.Value(agentSetupSandboxKey{}).(*agentSetupSandbox)
	tenant, _ := types.TenantIDFromContext(ctx)
	if r == nil || r.service != s || r.session != session || r.config != config || r.tenant != tenant ||
		r.install != install || r.im != types.HasIMKnowledgeScope(ctx) || agentSandboxBlocked(ctx) || ctx.Err() != nil {
		return nil
	}
	return r
}

// Re-resolve after attachment I/O, on changes of owner or installation mode,
// and for IM admission. An IM manager continues to guard every operation.
func (s *agentService) engineSandboxContext(ctx context.Context, session string, cfg *types.AgentConfig) context.Context {
	r := s.setupSandbox(ctx, session, cfg.SandboxConfigID, cfg.SkillInstallMode())
	if r == nil || r.im || r.err != nil {
		r = s.prepareAgentSandbox(ctx, session, cfg)
	} else if workspaceScriptsDisabled(ctx, s.sandboxPolicy, r.pin.TenantOr(r.tenant)) {
		// A transient policy read error is a denial too. Never retry it as
		// part of this setup or mutate the staging snapshot.
		denied := *r
		denied.manager = sandbox.NewDisabledManager()
		denied.layout = fallbackSessionWorkspaceLayout(s.hostSandbox, r.config)
		r = &denied
	}
	return context.WithValue(ctx, agentSetupSandboxKey{}, r)
}

func (s *agentService) registrationSandbox(ctx context.Context, session string, cfg *types.AgentConfig) (sandbox.Manager, SandboxPin, error) {
	if err := ctx.Err(); err != nil {
		return nil, SandboxPin{}, err
	}
	if agentSandboxBlocked(ctx) {
		return sandbox.NewDisabledManager(), SandboxPin{}, nil
	}
	if cfg == nil {
		cfg = &types.AgentConfig{}
	}
	if r := s.setupSandbox(ctx, session, cfg.SandboxConfigID, cfg.SkillInstallMode()); r != nil {
		return r.manager, r.pin, r.err
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	return resolveSandboxForExecution(ctx, s.sandboxResolver, s.sandboxMgr, s.sandboxPinner, tenant, session, cfg.SandboxConfigID, s.sandboxPolicy, s.resolveOpts(cfg)...)
}
