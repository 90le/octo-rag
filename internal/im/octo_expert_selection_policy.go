package im

import (
	"context"
	"fmt"
	"slices"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

// Fill only gaps in an explicitly split report. Re-resolve every pinned
// candidate under the same native grant on each authorization boundary.
func (b *octoExecutionBinding) supplementTeam(ctx context.Context, catalog octoExpertDirectory, out *octoExpertSelection, members *[]types.CollaborationMember, subjects []string, matched []bool) error {
	team := out.team
	if team.Policy.Roster != oi.TeamFlexible {
		return ErrScopeDenied
	}
	pool := make([]oi.InternalExpert, 0, len(team.Policy.Supplements))
	used := map[string]bool{b.agentID: true}
	for _, m := range team.Config.Members {
		used[m.AgentID] = true
	}
	for _, ref := range team.Policy.Supplements {
		e, err := catalog.ResolveIMExpert(ctx, b.tenantID, b.accountID, b.expertScope(), b.msg.UserID, ref.ID, ref.Revision)
		if err != nil || e.ID != ref.ID || e.Revision != ref.Revision || !e.AllowDelegation || used[e.AgentID] {
			return ErrScopeDenied
		}
		pool = append(pool, e)
	}
	for i, subject := range subjects {
		if matched[i] {
			continue
		}
		idx := -1
		for j, e := range pool {
			if e.Excludes(subject) || !e.Matches(subject) {
				continue
			}
			if idx >= 0 || used[e.AgentID] {
				return nil
			}
			idx = j
		}
		if idx < 0 {
			return nil
		}
		e := pool[idx]
		used[e.AgentID] = true
		name := fmt.Sprintf("supplement_%d", i+1)
		if slices.ContainsFunc(team.Config.Members, func(m types.CollaborationMember) bool { return m.Name == name }) {
			return ErrScopeDenied
		}
		*members = append(*members, types.CollaborationMember{Name: name, Role: fmt.Sprintf("核实本次报告第 %d 项尚未覆盖的主题", i+1)})
		out.experts = append(out.experts, e)
		matched[i] = true
	}
	return nil
}

func (s *octoExpertSelection) withMemberSkills(ctx context.Context, scope *ExecutionScope, b *octoExecutionBinding) (context.Context, error) {
	if s == nil || s.plan == nil {
		return ctx, nil
	}
	if s.team != nil && s.team.Policy.CoordinatorAgentID != "" && s.team.Policy.CoordinatorAgentID != s.team.LeadAgentID {
		if b == nil || scope == nil || scopeFingerprint(scope) != b.scopeDigest || b.agentID != s.team.LeadAgentID || !s.team.Shared || len(s.experts) != len(s.plan.Members) || len(s.experts) < 2 {
			return ctx, ErrScopeDenied
		}
		coord := types.IMMemberCoordinator{TenantID: b.tenantID, SessionID: b.sessionID, LeadID: b.agentID, TeamID: s.team.ID, TeamRevision: s.team.Revision, Prices: s.team.CoordinatorPrices, Plan: s.plan}
		for i, e := range s.experts {
			m := s.plan.Members[i]
			if e.AgentID == b.agentID {
				return ctx, ErrScopeDenied
			}
			if e.AgentID != s.team.Policy.CoordinatorAgentID {
				continue
			}
			if coord.Name != "" || !e.AllowLeadership || !e.AllowDelegation || e.AgentID != m.AgentID || e.ModelID != m.ModelID || s.team.Experts[m.Name] != (oi.TeamExpertRef{ID: e.ID, Revision: e.Revision}) {
				return ctx, ErrScopeDenied
			}
			coord.Name, coord.AgentID, coord.ModelID, coord.AgentVersion = m.Name, e.AgentID, e.ModelID, e.AgentVersion
		}
		if coord.Name == "" {
			return ctx, ErrScopeDenied
		}
		ctx = types.WithIMMemberCoordinator(ctx, coord)
	}
	var grants []types.IMMemberSkillGrant
	for i, m := range s.plan.Members {
		if len(m.SkillNames) == 0 {
			continue
		}
		if scope == nil || !scope.AllowSandboxSkills || b == nil || scopeFingerprint(scope) != b.scopeDigest || s.team == nil || !s.team.Policy.AllowMemberSkills || i >= len(s.experts) {
			return ctx, ErrScopeDenied
		}
		e := s.experts[i]
		if s.team.SkillDigests[m.Name] == "" || m.AgentID != e.AgentID || !e.AllowDelegation || s.team.Experts[m.Name] != (oi.TeamExpertRef{ID: e.ID, Revision: e.Revision}) {
			return ctx, ErrScopeDenied
		}
		grants = append(grants, types.IMMemberSkillGrant{
			SkillDigest: s.team.SkillDigests[m.Name], TenantID: b.tenantID, SessionID: b.sessionID, LeadAgentID: b.agentID,
			Name: m.Name, AgentID: e.AgentID, SandboxConfigID: e.SandboxConfigID, ExpertID: e.ID,
			SkillNames: slices.Clone(m.SkillNames), Revision: e.Revision,
		})
	}
	if len(grants) == 0 {
		return ctx, nil
	}
	return types.WithIMMemberSkillGrants(ctx, grants), nil
}
