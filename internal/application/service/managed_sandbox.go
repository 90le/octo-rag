package service

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

var (
	errManagedSandboxUnavailable = errors.New("managed sandbox selection is invalid or unavailable")
	managedImageDigest           = regexp.MustCompile(`^[^@[:space:]]+@sha256:[a-f0-9]{64}$`)
)

// Only the authenticated creator's own ordinary Web chat may opt in. Shared,
// delegated and IM flows keep their established routing and approval policies.
func (s *sessionService) managedSandboxForAgent(ctx context.Context, req *types.QARequest, agentTenantID uint64) (string, error) {
	agent, session := req.CustomAgent, req.Session
	explicit := agent.Config.SandboxConfigID
	if agent.Config.ManagedSandbox == nil || !hasNamedSandboxConfig(explicit) ||
		s.hostDesktop || req.SharedAgentReadOnly || agentSandboxBlocked(ctx) ||
		types.IsIMSandboxTurn(ctx) || types.HasIMKnowledgeScope(ctx) ||
		!types.SessionAllowsWebSandbox(session) || session.IMPlatform != "" || session.IMOrigin != nil ||
		session.Kind != "" || session.ParentSessionID != "" || agent.IsBuiltin {
		return explicit, nil
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	ownerTenant, _ := types.SandboxTenantIDFromContext(ctx)
	user, ok := types.UserIDFromContext(ctx)
	principal, _ := types.PrincipalFromContext(ctx)
	if !types.HasDirectWebPrincipal(ctx) || principal.ID != user || !ok || tenant == 0 || tenant != ownerTenant || tenant != agentTenantID || tenant != agent.TenantID ||
		session.TenantID != tenant || user != session.UserID || agent.CreatedBy != user || agent.ID == "" ||
		session.OwnerAuthSource != types.AuthSourceWeb || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceWeb {
		return explicit, nil
	}
	if s.sandboxPolicy == nil || s.sandboxPinner == nil || s.sandboxConfigRepo == nil ||
		session.ID == "" || !canUseWebSandbox(ctx, s.sandboxPinner, session.ID) {
		return "", errManagedSandboxUnavailable
	}
	disabled, err := s.sandboxPolicy.WorkspaceScriptsDisabled(ctx, tenant)
	if err != nil || disabled {
		return "", errManagedSandboxUnavailable
	}
	pin, err := s.sandboxPinner.Read(ctx, session.ID)
	if err != nil || pin.TenantOr(tenant) != tenant {
		return "", errManagedSandboxUnavailable
	}

	return MatchManagedSandbox(ctx, tenant, agent.Config, pin.ConfigID, s.sandboxConfigRepo.GetByID)
}

// MatchManagedSandbox validates the complete agent list both at save time and
// before execution. Never enumerate other workspace configs or mutate a pin.
// The regular resolver and first-use pin remain authoritative.
func MatchManagedSandbox(ctx context.Context, tenant uint64, cfg types.CustomAgentConfig, pinned string,
	get func(context.Context, uint64, string) (*types.TenantSandboxConfigEntity, error),
) (string, error) {
	selection := cfg.ManagedSandbox
	if !selection.Valid() || tenant == 0 || get == nil || ctx.Err() != nil {
		return "", errManagedSandboxUnavailable
	}
	now := time.Now()
	load := func(id string) *types.TenantSandboxConfigEntity {
		if !hasNamedSandboxConfig(id) || strings.TrimSpace(id) != id {
			return nil
		}
		row, err := get(ctx, tenant, id)
		if err != nil || row == nil || row.ID != id || row.TenantID != tenant || row.DeletedAt.Valid ||
			types.IsSandboxWorkspacePolicyRow(row) || !safeManagedConfig(row.Config) || row.SandboxType != row.Config.SandboxType ||
			!sandbox.IsNamedSandboxBackendType(row.SandboxType) || !types.ValidManagedSandboxProfile(row.Config.ManagedProfile) ||
			sandbox.EnsureDockerBackendAllowed(sandbox.SandboxType(row.SandboxType)) != nil {
			return nil
		}
		return row
	}
	base := load(cfg.SandboxConfigID)
	if base == nil || base.IsCordoned(now, types.SandboxCordonLease) {
		return "", errManagedSandboxUnavailable
	}
	var selected string
	if pinned == base.ID {
		selected = base.ID
	}
	for _, id := range selection.CandidateIDs {
		row := load(id)
		if row == nil || (id != base.ID && !equivalentManagedSandbox(*base.Config, *row.Config)) {
			return "", errManagedSandboxUnavailable
		}
		if selected == "" && (pinned == "" || id == pinned) && row.Config.ManagedProfile == selection.Profile &&
			!row.IsCordoned(now, types.SandboxCordonLease) {
			selected = id
		}
	}
	if selected == "" || ctx.Err() != nil {
		return "", errManagedSandboxUnavailable
	}
	return selected, nil
}

func safeManagedConfig(cfg *types.TenantSandboxConfig) bool {
	return cfg != nil && cfg.SkillImage == nil && cfg.VolumeMount == nil && len(cfg.EnvVars) == 0 &&
		(cfg.AllocationMode == "" || cfg.AllocationMode == "session")
}

// Compare the complete payload, including future fields. No change of
// provider, credentials, endpoints, mounts, network or resource policy.
// Only immutable Docker image variants can differ between profiles.
func equivalentManagedSandbox(base, candidate types.TenantSandboxConfig) bool {
	base.ManagedProfile = candidate.ManagedProfile
	base.AllocationMode, candidate.AllocationMode = "", ""
	base.UserSandboxEmptyRetentionDays, candidate.UserSandboxEmptyRetentionDays = nil, nil
	if base.SandboxType == string(sandbox.SandboxTypeDocker) {
		if base.Docker == nil || candidate.Docker == nil || !managedImageDigest.MatchString(base.Docker.Image) ||
			!managedImageDigest.MatchString(candidate.Docker.Image) {
			return false
		}
		d := *base.Docker
		d.Image = candidate.Docker.Image
		base.Docker = &d
	}
	return reflect.DeepEqual(base, candidate)
}

// A selection belongs to one session and one turn. HTTP send acquires the
// lease before storing messages. AgentQA independently restores the guard on
// its detached context before any staging, tools or direct caller's lease.
type managedTurn struct {
	session string
	tenant  uint64
	id      string
	check   func(context.Context) (string, error)
}

func managedTurnFor(ctx context.Context, session string) *managedTurn {
	s := serviceTurnStateFromContext(ctx)
	if s != nil && s.managedTurn != nil && s.managedTurn.session == session {
		return s.managedTurn
	}
	return nil
}

func (s *sessionService) prepareManagedTurn(ctx context.Context, req *types.QARequest) (context.Context, string, error) {
	if req == nil || req.Session == nil || req.CustomAgent == nil {
		return ctx, "", errManagedSandboxUnavailable
	}
	cfg := req.CustomAgent.Config
	if cfg.ManagedSandbox == nil || s.hostDesktop || types.IsIMSandboxTurn(ctx) || agentSandboxBlocked(ctx) ||
		!types.SessionAllowsWebSandbox(req.Session) || req.Session.Kind == types.SessionKindAgentDelegated {
		return ctx, cfg.SandboxConfigID, nil
	}
	if req.Session.ID == "" {
		return ctx, "", errManagedSandboxUnavailable
	}
	tenant := s.resolveRetrievalTenantID(ctx, req)
	check := func(c context.Context) (string, error) { return s.managedSandboxForAgent(c, req, tenant) }
	id, err := check(ctx)
	if err != nil {
		return ctx, "", err
	}
	if !hasNamedSandboxConfig(id) {
		// A stale managed selection with no primary must not enumerate skills
		// or browser capabilities from a previous session pin.
		ctx = withAgentSandboxBlocked(ctx, true)
	}
	t := &managedTurn{session: req.Session.ID, tenant: tenant, id: id, check: check}
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.managedTurn = t
	}), id, nil
}

// HoldManagedSandboxTurn is the optional HTTP send hook for configured agents.
// The caller supplies the server-resolved session and agent, never a client ID.
func (s *sessionService) HoldManagedSandboxTurn(ctx context.Context, req *types.QARequest) (context.Context, func(), error) {
	ctx, id, err := s.prepareManagedTurn(ctx, req)
	if err != nil {
		return ctx, func() {}, err
	}
	return s.holdSandboxTurn(ctx, req.Session.ID, id)
}

// Every path, including a placement or CAS winner, must pass this resolver
// before accessing a backend. Never adopt another turn's winning environment.
type managedTurnResolver struct {
	turn *managedTurn
	next sandbox.TenantSandboxResolver
}

func (m managedTurnResolver) Resolve(ctx context.Context, tenant uint64, id string) (sandbox.Manager, error) {
	if m.next == nil || tenant != m.turn.tenant || id != m.turn.id {
		return nil, errManagedSandboxUnavailable
	}
	current, err := m.turn.check(ctx)
	if err != nil || current != id {
		return nil, errManagedSandboxUnavailable
	}
	return m.next.Resolve(ctx, tenant, id)
}
