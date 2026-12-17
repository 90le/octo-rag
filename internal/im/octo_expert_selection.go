package im

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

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
	team    *oi.TeamTemplate
	experts []oi.InternalExpert
	plan    *types.CollaborationConfig
	prompts map[string]types.CollaborationMember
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
			if !expert.AllowDelegation || expert.AgentID == b.agentID {
				continue
			}
			if len(expert.KnowledgeBaseIDs) > 0 && !slices.ContainsFunc(expert.KnowledgeBaseIDs, func(id string) bool {
				return slices.Contains(kbIDs, id)
			}) {
				continue
			}
			out.experts = append(out.experts, expert)
			members = append(members, types.CollaborationMember{Name: fmt.Sprintf("expert_%d", len(out.experts))})
		}
		if len(members) == 0 {
			return nil, nil
		}
	}
	fixed := team != nil && team.FixedTeam != nil
	if len(members) == 0 && !fixed {
		return out, nil
	}
	if !fixed && temporary != nil && len(temporary.Members) > 0 && len(temporary.Members) < len(members) {
		return out, nil
	}
	mode := types.CollaborationModeAuto
	if policy.Mode == types.CollaborationModeRequired || (temporary != nil && temporary.Mode == types.CollaborationModeRequired) {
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
	if plan.Validate() != nil {
		return nil, ErrScopeDenied
	}
	out.plan = plan
	return out, nil
}

func (s *octoExpertSelection) current(next *octoExpertSelection, err error) error {
	if err != nil || !reflect.DeepEqual(s, next) {
		return ErrScopeDenied
	}
	return nil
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
		for _, m := range s.plan.Members {
			for _, kb := range m.KnowledgeBaseIDs {
				if !slices.Contains(ids, kb) {
					ids = append(ids, kb)
				}
			}
		}
	}
	return ids
}
