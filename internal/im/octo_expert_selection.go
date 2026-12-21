package im

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

// The directory receives the native account, room and human, never a Web
// system user or a caller-supplied scope. A direct chat has no group scope.
type octoExpertDirectory interface {
	BoundIMTeam(context.Context, uint64, string, string, string, string) (*oi.TeamTemplate, error)
	CallableIMExperts(context.Context, uint64, string, string, string) ([]oi.InternalExpert, error)
	ResolveIMExpert(context.Context, uint64, string, string, string, string, int64) (oi.InternalExpert, error)
}

type octoExpertSelection struct {
	team       *oi.TeamTemplate
	experts    []oi.InternalExpert
	plan       *types.CollaborationConfig
	prompts    map[string]types.CollaborationMember
	candidates []types.CollaborationMember
}

func (b *octoExecutionBinding) expertScope() string {
	if b.msg.ChatType == ChatTypeDirect {
		return ""
	}
	return b.scopeID
}

// This function runs after normal IM admission and again for each worker
// boundary. A selection cannot survive a version change or a revoked grant.
func (b *octoExecutionBinding) selectExperts(ctx context.Context, catalog octoExpertDirectory, channel *IMChannel,
	agent *types.CustomAgent, question string, kbIDs []string, temporary *types.CollaborationConfig,
) (*octoExpertSelection, error) {
	if !b.teamOrigin() || ctx.Err() != nil || strings.HasSuffix(b.msg.UserID, "_bot") ||
		agent == nil || agent.ID != b.agentID || agent.TenantID != b.tenantID || !agent.IsAgentMode() || !agent.Config.EntryEnabled() || !agent.Config.TeamLeadEnabled() {
		return nil, ErrScopeDenied
	}
	preset := agent.Config.Collaboration
	policy := octoAgentPolicy(channel, preset)
	text := strings.TrimSpace(question)
	if policy.Mode == types.CollaborationModeOff || text == "" || turnRestrictions(text).noInternal {
		return nil, nil
	}
	scope := b.expertScope()
	team, err := catalog.BoundIMTeam(ctx, b.tenantID, b.accountID, scope, b.msg.UserID, b.agentID)
	if err != nil {
		return nil, ErrScopeDenied
	}
	// A saved named roster is itself a restriction. Do not silently replace it.
	if preset != nil && len(preset.Members) > 0 {
		// A conflicting template cannot add a seat to an explicit roster.
		// A required or disabled binding must not fall back to that roster.
		if team != nil && team.Config.Mode != types.CollaborationModeAuto {
			return nil, ErrScopeDenied
		}
		return nil, nil
	}
	out := &octoExpertSelection{team: team}
	var members []types.CollaborationMember
	if team != nil {
		if team.LeadAgentID != b.agentID || team.ID == "" || team.Revision <= 0 || team.Config.Validate() != nil {
			return nil, ErrScopeDenied
		}
		policy = octoAgentPolicy(channel, preset, &team.Config)
		if policy.Mode == types.CollaborationModeOff {
			return out, nil
		}
		for _, m := range team.Config.Members {
			ref, ok := team.Experts[m.Name]
			if !ok {
				return nil, ErrScopeDenied
			}
			expert, err := catalog.ResolveIMExpert(ctx, b.tenantID, b.accountID, scope, b.msg.UserID, ref.ID, ref.Revision)
			if err != nil || expert.ID != ref.ID || expert.Revision != ref.Revision ||
				(m.AgentID != "" && m.AgentID != expert.AgentID) || m.ModelID != "" {
				return nil, ErrScopeDenied
			}
			for _, name := range m.SkillNames {
				if !slices.Contains(expert.Skills, name) {
					return nil, ErrScopeDenied
				}
			}
			out.experts = append(out.experts, expert)
			members = append(members, m)
		}
	} else {
		available, err := catalog.CallableIMExperts(ctx, b.tenantID, b.accountID, scope, b.msg.UserID)
		if err != nil {
			return nil, ErrScopeDenied
		}
		// This is a capability inventory, not a dispatch list. A positive
		// example or a particular report phrasing is never required.
		for _, expert := range available {
			if !expert.AllowDelegation || expert.AgentID == b.agentID || expert.KnowledgeBaseIDs == nil {
				continue
			}
			if len(expert.KnowledgeBaseIDs) > 0 && !slices.ContainsFunc(expert.KnowledgeBaseIDs, func(id string) bool {
				return slices.Contains(kbIDs, id)
			}) {
				continue
			}
			out.experts = append(out.experts, expert)
			members = append(members, types.CollaborationMember{Name: expertHandle(expert)})
		}
		if len(members) == 0 {
			return nil, nil
		}
	}
	fixed := team != nil && team.FixedTeam != nil
	if len(members) == 0 && !fixed {
		return out, nil
	}
	// A temporary request may narrow the number of assignments, never
	// the candidate inventory or the immutable membership of a template.
	if team == nil && temporary != nil && len(temporary.Members) > 0 && len(temporary.Members) < len(members) && policy.Mode == types.CollaborationModeRequired {
		return out, nil
	}
	mode := types.CollaborationModeAuto
	if policy.Mode == types.CollaborationModeRequired || (temporary != nil && temporary.Mode == types.CollaborationModeRequired && len(temporary.Members) >= len(members)) {
		mode = types.CollaborationModeRequired
	}
	plan := &types.CollaborationConfig{Mode: mode, MaxConcurrency: policy.MaxConcurrency, TimeoutSeconds: policy.TimeoutSeconds}
	for i, e := range out.experts {
		if e.ID == "" || e.Revision <= 0 || !e.AllowDelegation || e.AgentID == "" || e.AgentID == b.agentID {
			return nil, ErrScopeDenied
		}
		m := members[i]
		if len(m.SkillNames) > 0 {
			if out.prompts == nil {
				out.prompts = make(map[string]types.CollaborationMember)
			}
			out.prompts[m.Name] = types.CollaborationMember{AgentID: e.AgentID, SkillNames: slices.Clone(m.SkillNames)}
		}
		// Only the specialist's role and intersected read scope enter the
		// existing IM worker. No independent identity, tools or sandbox.
		allowed := make([]string, 0)
		for _, kb := range e.KnowledgeBaseIDs {
			if slices.Contains(kbIDs, kb) && (m.KnowledgeBaseIDs == nil || slices.Contains(m.KnowledgeBaseIDs, kb)) {
				allowed = append(allowed, kb)
			}
		}
		// Only an explicitly published, input-only member may have no KB.
		// Disjoint or revoked normal grants are still denied.
		if len(allowed) == 0 && (e.KnowledgeBaseIDs == nil || len(e.KnowledgeBaseIDs) > 0 || len(m.KnowledgeBaseIDs) > 0) {
			return nil, ErrScopeDenied
		}
		role := strings.TrimSpace(e.Responsibility + " " + m.Role)
		if team == nil {
			role = strings.TrimSpace(e.Name + " " + role)
			// The directory allows longer descriptions than a worker role.
			if runes := []rune(role); len(runes) > 500 {
				role = string(runes[:500])
			}
		}
		plan.Members = append(plan.Members, types.CollaborationMember{
			Name: m.Name, Role: role,
			KnowledgeBaseIDs: allowed, SkillNames: []string{},
		})
	}
	if fixed {
		if len(members) != len(team.Config.Members) {
			return nil, ErrScopeDenied
		}
		for _, seat := range team.FixedTeam.Seats {
			if seat.Kind == oi.TeamProduct {
				// Expose only a slot. Native authorization and the disclosed
				// question are bound later, inside the admitted parent.
				plan.Members = append(plan.Members, types.CollaborationMember{
					Name: seat.Name, KnowledgeBaseIDs: []string{}, SkillNames: []string{},
				})
			}
		}
	}
	if team == nil && plan.Mode == types.CollaborationModeAuto {
		// Validate each offer independently: MaxCollaborationMembers limits
		// actual work, not how many eligible experts the lead may consider.
		seen := make(map[string]bool, len(plan.Members))
		for i, m := range plan.Members {
			one := types.CollaborationConfig{Members: plan.Members[i : i+1]}
			if seen[m.Name] || one.Validate() != nil {
				return nil, ErrScopeDenied
			}
			seen[m.Name] = true
		}
		out.candidates = plan.Members
		plan.Members = nil
	}
	if plan.Validate() != nil {
		return nil, ErrScopeDenied
	}
	out.plan = plan
	return out, nil
}

// The opaque handle is independent of directory order. Pin the publication
// and authority so a restarted process cannot substitute a different revision.
func expertHandle(e oi.InternalExpert) string {
	raw, _ := json.Marshal([]any{e.ID, e.Revision, e.AgentID, e.AgentVersion, e.AllowDelegation, e.Name, e.Responsibility, e.ModelID, e.KnowledgeBaseIDs, e.Skills})
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("expert_%x", sum[:16])
}

// A joint retrieval or a configured team uses every admitted member. New
// unrelated directory entries cannot change the frozen retrieval scope.
func (s *octoExpertSelection) current(next *octoExpertSelection, err error) error {
	if err != nil || s == nil || next == nil || (s.team == nil) != (next.team == nil) || s.plan == nil || next.plan == nil {
		return ErrScopeDenied
	}
	if s.team != nil && (s.team.ID != next.team.ID || s.team.Revision != next.team.Revision || s.team.LeadAgentID != next.team.LeadAgentID) {
		return ErrScopeDenied
	}
	if s.plan.Mode != next.plan.Mode || s.plan.MaxConcurrency != next.plan.MaxConcurrency || s.plan.TimeoutSeconds != next.plan.TimeoutSeconds {
		return ErrScopeDenied
	}
	if s.team != nil {
		before, _ := json.Marshal([]any{s.plan.Members, s.prompts})
		after, _ := json.Marshal([]any{next.plan.Members, next.prompts})
		if !slices.Equal(before, after) {
			return ErrScopeDenied
		}
	}
	live := make(map[string]bool, len(next.experts))
	for _, expert := range next.experts {
		live[expertHandle(expert)] = true
	}
	for _, expert := range s.experts {
		if !live[expertHandle(expert)] {
			return ErrScopeDenied
		}
	}
	return nil
}

// Dynamic turns keep only selected handles under continuous review. A new
// binding of a team to the lead also invalidates the unbound turn.
func (b *octoExecutionBinding) expertChecks(catalog octoExpertDirectory, s *octoExpertSelection) (func(context.Context, string) error, func(context.Context) error) {
	refs := make(map[string]oi.TeamExpertRef, len(s.experts))
	for _, e := range s.experts {
		refs[expertHandle(e)] = oi.TeamExpertRef{ID: e.ID, Revision: e.Revision}
	}
	var selected sync.Map
	check := func(ctx context.Context, name string) error {
		ref, ok := refs[name]
		if !ok || ctx.Err() != nil {
			return ErrScopeDenied
		}
		current, err := catalog.ResolveIMExpert(ctx, b.tenantID, b.accountID, b.expertScope(), b.msg.UserID, ref.ID, ref.Revision)
		if err != nil || ctx.Err() != nil || expertHandle(current) != name {
			return ErrScopeDenied
		}
		return nil
	}
	choose := func(ctx context.Context, name string) error {
		if err := check(ctx, name); err != nil {
			return err
		}
		selected.Store(name, true)
		return nil
	}
	verify := func(ctx context.Context) error {
		team, err := catalog.BoundIMTeam(ctx, b.tenantID, b.accountID, b.expertScope(), b.msg.UserID, b.agentID)
		if err != nil || team != nil || ctx.Err() != nil {
			return ErrScopeDenied
		}
		selected.Range(func(key, _ any) bool { err = check(ctx, key.(string)); return err == nil })
		return err
	}
	return choose, verify
}

// Capture a private snapshot. Neither workers nor external adapters may
// replace the question, scopes or lead configuration used for rechecks.
func (b *octoExecutionBinding) expertResolver(req *qaRequest, channel *IMChannel, question string, kbIDs []string, temporary *types.CollaborationConfig) func(context.Context) (*octoExpertSelection, error) {
	agent := *req.agent
	agent.Config.Collaboration = req.agent.Config.Collaboration.Clone()
	kbs := slices.Clone(kbIDs)
	catalog := oi.NewStore(b.service.db)
	return func(check context.Context) (*octoExpertSelection, error) {
		return b.selectExperts(check, catalog, channel, &agent, question, kbs, temporary)
	}
}

// The joint relay's local job is retrieval only. A match restricts it to
// the published experts' read grants. Never hand role text or hits to a Bot.
func (s *octoExpertSelection) localScope() []string {
	var ids []string
	if s != nil && s.plan != nil {
		ids = []string{}
		members := s.plan.Members
		if len(s.candidates) > 0 {
			members = s.candidates
		}
		for _, m := range members {
			for _, kb := range m.KnowledgeBaseIDs {
				if !slices.Contains(ids, kb) {
					ids = append(ids, kb)
				}
			}
		}
	}
	return ids
}
