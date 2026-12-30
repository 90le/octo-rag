package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

type managedConfigRepo struct {
	repository.TenantSandboxConfigRepository
	rows  map[string]*types.TenantSandboxConfigEntity
	reads []string
}

func (r *managedConfigRepo) GetByID(_ context.Context, tenant uint64, id string) (*types.TenantSandboxConfigEntity, error) {
	if tenant != 7 {
		return nil, errors.New("wrong workspace")
	}
	r.reads = append(r.reads, id)
	return r.rows[id], nil
}

type managedPolicy struct{ err error }

func (p managedPolicy) WorkspaceScriptsDisabled(context.Context, uint64) (bool, error) {
	return false, p.err
}

func managedFixture(t *testing.T) (*pinFixture, *sessionService, *managedConfigRepo, *types.QARequest) {
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	t.Helper()
	fx := newPinFixture(t)
	fx.ctx = types.WithPrincipalAuthSource(context.WithValue(context.WithValue(fx.ctx, types.TenantIDContextKey, uint64(7)), types.UserIDContextKey, "owner"), types.AuthSourceWeb)
	fx.ctx = types.WithPrincipal(fx.ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
	r := &managedConfigRepo{rows: map[string]*types.TenantSandboxConfigEntity{}}
	for id, profile := range map[string]string{"cfg-a": "office", "cfg-b": "data", "cfg-c": "data"} {
		r.rows[id] = &types.TenantSandboxConfigEntity{ID: id, TenantID: 7, SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker", ManagedProfile: profile, Docker: &types.DockerSandboxConfig{Image: "approved@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}
	}
	s := &sessionService{cfg: &config.Config{}, sandboxPolicy: managedPolicy{}, sandboxPinner: fx.pinner, sandboxConfigRepo: r}
	req := &types.QARequest{
		Session: &types.Session{ID: fx.sessionID, TenantID: 7, UserID: "owner", OwnerAuthSource: types.AuthSourceWeb},
		CustomAgent: &types.CustomAgent{ID: "agent", CreatedBy: "owner", TenantID: 7, Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, WebSearchProviderID: "unused", KBSelectionMode: "none", SandboxConfigID: "cfg-a", ManagedSandbox: &types.ManagedSandboxSelection{Profile: "data", CandidateIDs: []string{"cfg-a", "cfg-b", "cfg-c"}},
		}},
	}
	return fx, s, r, req
}

func TestEquivalentManagedSandboxIgnoresRetiredAllocation(t *testing.T) {
	_, _, repo, _ := managedFixture(t)
	saved := *repo.rows["cfg-a"].Config
	legacy := saved
	days := 7
	legacy.AllocationMode, legacy.UserSandboxEmptyRetentionDays = "session", &days
	require.True(t, equivalentManagedSandbox(legacy, saved))
}

func TestManagedSandboxSelectionAndStickyExecution(t *testing.T) {
	fx, s, r, req := managedFixture(t)
	selected, err := s.managedSandboxForAgent(fx.ctx, req, 7)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", selected)
	require.Equal(t, []string{"cfg-a", "cfg-a", "cfg-b", "cfg-c"}, r.reads)
	require.Equal(t, "cfg-a", req.CustomAgent.Config.SandboxConfigID)
	pin, err := fx.pinner.Read(fx.ctx, fx.sessionID)
	require.NoError(t, err)
	require.Empty(t, pin.ConfigID)
	mgr, pin, err := resolveSandboxForExecution(fx.ctx, fx.resolver, nil, fx.pinner, 7, fx.sessionID, selected, s.sandboxPolicy)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", pin.ConfigID)
	require.Same(t, fx.managerFor("cfg-b"), mgr)
	req.CustomAgent.Config.ManagedSandbox.CandidateIDs = []string{"cfg-c", "cfg-b"}
	selected, err = s.managedSandboxForAgent(fx.ctx, req, 7)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", selected)
	req.CustomAgent.Config.ManagedSandbox.CandidateIDs = []string{"cfg-c"}
	_, err = s.managedSandboxForAgent(fx.ctx, req, 7)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
	pin, err = fx.pinner.Read(fx.ctx, fx.sessionID)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", pin.ConfigID)
}

func TestManagedSandboxSkipUnmanaged(t *testing.T) {
	for _, name := range []string{"default", "empty", "disabled", "shared", "im", "im-origin", "lite", "delegate", "other-agent-owner", "other-user", "other-tenant", "old-session"} {
		t.Run(name, func(t *testing.T) {
			fx, s, r, req := managedFixture(t)
			switch name {
			case "default":
				req.CustomAgent.Config.ManagedSandbox = nil
			case "empty":
				req.CustomAgent.Config.SandboxConfigID = ""
			case "disabled":
				req.CustomAgent.Config.SandboxConfigID = "-"
			case "shared":
				req.SharedAgentReadOnly = true
			case "im":
				fx.ctx = types.WithIMKnowledgeScope(fx.ctx, []string{"kb"})
			case "im-origin":
				req.Session.OwnerAuthSource = types.AuthSourceIM
			case "lite":
				s.hostDesktop = true
			case "delegate":
				req.Session.Kind = types.SessionKindAgentDelegated
			case "other-agent-owner":
				req.CustomAgent.CreatedBy = "someone"
			case "other-user":
				req.Session.UserID = "someone"
			case "other-tenant":
				req.CustomAgent.TenantID = 8
			case "old-session":
				req.Session.OwnerAuthSource = ""
			}
			id, err := s.managedSandboxForAgent(fx.ctx, req, 7)
			require.NoError(t, err)
			require.Equal(t, req.CustomAgent.Config.SandboxConfigID, id)
			require.Empty(t, r.reads)
		})
	}
}

func TestManagedSandboxDeny(t *testing.T) {
	for _, name := range []string{"missing", "tenant", "wrong-id", "env", "network", "mount", "skill", "shared", "backend", "template", "policy-row", "no-admin-opt-in", "unknown-profile", "disabled", "policy-error", "no-policy", "foreign-pin", "duplicate", "revoked", "canceled"} {
		t.Run(name, func(t *testing.T) {
			fx, s, r, req := managedFixture(t)
			// Even a later invalid ID invalidates the whole grant.
			row := r.rows["cfg-c"]
			switch name {
			case "missing":
				delete(r.rows, "cfg-c")
			case "tenant":
				row.TenantID = 8
			case "wrong-id":
				row.ID = "cfg-b"
			case "env":
				row.Config.EnvVars = map[string]string{"VAR": "value"}
			case "network":
				row.Config.Network = &types.SandboxNetworkPolicy{}
			case "mount":
				row.Config.VolumeMount = &types.VolumeMountConfig{}
			case "skill":
				row.Config.SkillImage = &types.SkillImageConfig{}
			case "shared":
				row.Config.AllocationMode = "user"
			case "backend":
				row.SandboxType = "host"
			case "template":
				row.Config.Docker.Image = "different"
			case "policy-row":
				row.Name = types.SandboxWorkspacePolicyConfigName
			case "no-admin-opt-in":
				row.Config.ManagedProfile = ""
			case "unknown-profile":
				req.CustomAgent.Config.ManagedSandbox.Profile = "unknown"
			case "disabled":
				s.sandboxPolicy = disabledPolicy{}
			case "policy-error":
				s.sandboxPolicy = managedPolicy{errors.New("unavailable")}
			case "no-policy":
				s.sandboxPolicy = nil
			case "foreign-pin":
				fx.setPin(t, SandboxPin{ConfigID: "cfg-b", TenantID: 8})
			case "duplicate":
				req.CustomAgent.Config.ManagedSandbox.CandidateIDs = []string{"cfg-b", "cfg-b"}
			case "revoked":
				req.CustomAgent.Config.ManagedSandbox.CandidateIDs = []string{"cfg-a"}
			case "canceled":
				ctx, cancel := context.WithCancel(fx.ctx)
				cancel()
				fx.ctx = ctx
			}
			id, err := s.managedSandboxForAgent(fx.ctx, req, 7)
			require.ErrorIs(t, err, errManagedSandboxUnavailable)
			require.Empty(t, id)
		})
	}
}

func TestManagedSandboxCordon(t *testing.T) {
	fx, s, r, req := managedFixture(t)
	now := time.Now()
	r.rows["cfg-b"].CordonedAt = &now
	id, err := s.managedSandboxForAgent(fx.ctx, req, 7)
	require.NoError(t, err)
	require.Equal(t, "cfg-c", id)
	r.rows["cfg-c"].CordonedAt = &now
	_, err = s.managedSandboxForAgent(fx.ctx, req, 7)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
}

func TestManagedSandboxDockerProfile(t *testing.T) {
	fx, s, r, req := managedFixture(t)
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	for id, row := range r.rows {
		row.SandboxType = "docker"
		row.Config.SandboxType = "docker"

		row.Config.Docker = &types.DockerSandboxConfig{NetworkMode: "none", Image: "image@sha256:" + strings.Repeat(id[4:], 64)}
	}
	id, err := s.managedSandboxForAgent(fx.ctx, req, 7)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", id)
	require.Equal(t, "image@sha256:"+strings.Repeat("a", 64), r.rows["cfg-a"].Config.Docker.Image)
	d := r.rows["cfg-b"].Config.Docker
	d.NetworkMode = "bridge"
	_, err = s.managedSandboxForAgent(fx.ctx, req, 7)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
	d.NetworkMode = "none"
	d.Image = "image:latest"
	_, err = s.managedSandboxForAgent(fx.ctx, req, 7)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
	d.Image = "image@sha256:" + strings.Repeat("b", 64)
	t.Setenv(sandbox.DockerBackendEnabledEnv, "false")
	_, err = s.managedSandboxForAgent(fx.ctx, req, 7)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
}

func TestManagedSandboxAgentConfig(t *testing.T) {
	fx, s, _, req := managedFixture(t)
	tenant := &types.Tenant{ID: 7}
	cfg, err := s.buildAgentConfig(fx.ctx, req, tenant, 7)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", cfg.SandboxConfigID)
	req.Session.IMPlatform = "octo"
	cfg, err = s.buildAgentConfig(fx.ctx, req, tenant, 7)
	require.NoError(t, err)
	require.Empty(t, cfg.SandboxConfigID)
	cfg, err = s.buildAgentConfig(types.WithIMKnowledgeScope(fx.ctx, nil), req, tenant, 7)
	require.NoError(t, err)
	require.Equal(t, "cfg-a", cfg.SandboxConfigID)
}

type managedRaceResolver struct {
	onResolve func(string)
	mgr       sandbox.Manager
}

func (r managedRaceResolver) Resolve(_ context.Context, _ uint64, id string) (sandbox.Manager, error) {
	r.onResolve(id)
	return r.mgr, nil
}

type managedExecLease struct {
	turnLeaseManager
	executions int
}

func (m *managedExecLease) Execute(context.Context, *sandbox.ExecuteConfig) (*sandbox.ExecuteResult, error) {
	m.executions++
	return &sandbox.ExecuteResult{}, nil
}

func TestManagedSandboxTurnLeaseToExecution(t *testing.T) {
	fx, s, r, req := managedFixture(t)
	lease := &managedExecLease{}
	lease.sandboxType = sandbox.SandboxTypeDocker
	global := &turnLeaseManager{}
	s.sandboxMgr = global
	s.sandboxResolver = managedRaceResolver{mgr: lease, onResolve: func(id string) { require.Equal(t, "cfg-b", id) }}
	ctx, release, err := s.HoldManagedSandboxTurn(fx.ctx, req)
	require.NoError(t, err)
	defer release()
	require.Equal(t, 1, lease.begins)
	require.Zero(t, global.begins)
	pin, err := fx.pinner.Read(ctx, fx.sessionID)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", pin.ConfigID)
	// The HTTP handler detaches for SSE before calling AgentQA.
	ctx, selected, err := s.prepareManagedTurn(logger.CloneContext(ctx), req)
	require.NoError(t, err)
	require.Equal(t, "cfg-b", selected)
	cfg, err := s.buildAgentConfig(ctx, req, &types.Tenant{ID: 7}, 7)
	require.NoError(t, err)
	mgr, win, err := resolveSandboxForExecution(ctx, s.sandboxResolver, nil, fx.pinner, 7, fx.sessionID, cfg.SandboxConfigID, s.sandboxPolicy)
	require.NoError(t, err)
	require.Equal(t, pin, win)
	require.Same(t, lease, mgr)
	_, err = mgr.Execute(ctx, &sandbox.ExecuteConfig{})
	require.NoError(t, err)
	require.Equal(t, 1, lease.executions)
	r.rows["cfg-b"].Config.ManagedProfile = ""
	mgr, _, err = resolveSandboxForExecution(ctx, s.sandboxResolver, nil, fx.pinner, 7, fx.sessionID, cfg.SandboxConfigID, s.sandboxPolicy)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
	require.Nil(t, mgr)
}

func TestManagedSandboxTurnRace(t *testing.T) {
	fx, s, _, req := managedFixture(t)
	lease := &turnLeaseManager{}
	lease.sandboxType = sandbox.SandboxTypeDocker
	s.busyGate = NewSessionBusyGate()
	s.sandboxResolver = managedRaceResolver{mgr: lease, onResolve: func(id string) {
		require.Equal(t, "cfg-b", id)
		fx.setPin(t, SandboxPin{ConfigID: "foreign", TenantID: 9})
	}}
	_, _, err := s.HoldManagedSandboxTurn(fx.ctx, req)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
	require.Zero(t, lease.begins)
	pin, err := fx.pinner.Read(fx.ctx, fx.sessionID)
	require.NoError(t, err)
	require.Equal(t, "foreign", pin.ConfigID)
	release, err := s.busyGate.TryLockRewind(fx.sessionID)
	require.NoError(t, err)
	release()
}

func TestManagedSandboxTurnPreservesExistingAndDisabled(t *testing.T) {
	for _, id := range []string{"cfg-a", "", "-"} {
		t.Run("config-"+id, func(t *testing.T) {
			fx, s, _, req := managedFixture(t)
			existing := "cfg-b"
			if id == "cfg-a" {
				existing = id
			}
			fx.setPin(t, SandboxPin{ConfigID: existing, TenantID: 7})
			req.CustomAgent.Config.SandboxConfigID = id
			s.sandboxResolver = fx.resolver
			ctx, release, err := s.HoldManagedSandboxTurn(fx.ctx, req)
			require.NoError(t, err)
			defer release()
			mgr, _, err := resolveSandboxForExecution(ctx, s.sandboxResolver, nil, fx.pinner, 7, fx.sessionID, id, s.sandboxPolicy)
			require.NoError(t, err)
			if id == "cfg-a" {
				require.Same(t, fx.managerFor(id), mgr)
			} else {
				require.Equal(t, sandbox.SandboxTypeDisabled, mgr.GetType())
				req.CustomAgent.Config.SkillsSelectionMode = "all"
				cfg, buildErr := s.buildAgentConfig(ctx, req, &types.Tenant{ID: 7}, 7)
				require.NoError(t, buildErr)
				require.False(t, cfg.SkillsEnabled)
				require.Empty(t, cfg.TenantSkills)
			}
			pin, err := fx.pinner.Read(ctx, fx.sessionID)
			require.NoError(t, err)
			require.Equal(t, existing, pin.ConfigID)
		})
	}
}

func TestManagedSandboxUnsafePrimary(t *testing.T) {
	fx, s, r, req := managedFixture(t)
	req.CustomAgent.Config.ManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"cfg-a"}}
	r.rows["cfg-a"].Config.AllocationMode = "user"
	_, err := s.managedSandboxForAgent(fx.ctx, req, 7)
	require.ErrorIs(t, err, errManagedSandboxUnavailable)
}

func TestManagedSandboxLeaseFailureStopsTurn(t *testing.T) {
	fx, s, _, req := managedFixture(t)
	lease := &turnLeaseManager{beginErr: errors.New("unavailable")}
	lease.sandboxType = sandbox.SandboxTypeDocker
	s.sandboxResolver = managedRaceResolver{mgr: lease, onResolve: func(string) {}}
	s.busyGate = NewSessionBusyGate()
	_, _, err := s.HoldManagedSandboxTurn(fx.ctx, req)
	require.ErrorIs(t, err, lease.beginErr)
	release, err := s.busyGate.TryLockRewind(fx.sessionID)
	require.NoError(t, err)
	release()
}
