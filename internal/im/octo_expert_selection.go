package im

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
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
}

// A single requested output is different from one source document. Only
// explicit, independent subjects in a bound team can override the one-report
// heuristic. A shared noun, an attachment or an ambiguous match is not enough.
var octoJointReport = regexp.MustCompile(`^请?分别(?:汇总|分析|调研|核实|对比|整理)\s*([^,，。！？;；\n]+)[,，]\s*(?:并)?(?:生成|撰写|输出|整理成|合并成)一份报告[。！!]?$`)

func octoReportSubjects(text string) []string {
	m := octoJointReport.FindStringSubmatch(text)
	if m == nil || teamSingleDocument.MatchString(m[1]) {
		return nil
	}
	subjects, _, _ := strings.Cut(m[1], "的")
	parts := strings.FieldsFunc(subjects, func(r rune) bool { return strings.ContainsRune("和与及、", r) })
	if len(parts) < 2 || len(parts) > 4 {
		return nil
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
		if parts[i] == "" {
			return nil
		}
	}
	return parts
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
		agent == nil || agent.ID != b.agentID || agent.TenantID != b.tenantID || !agent.IsAgentMode() {
		return nil, ErrScopeDenied
	}
	preset := agent.Config.Collaboration
	policy := octoAgentPolicy(channel, preset)
	text := strings.TrimSpace(teamQuotedText.ReplaceAllString(question, " "))
	revision := revisionMember(&b.msg)
	if policy.Mode == types.CollaborationModeOff || text == "" || turnRestrictions(text).noInternal ||
		(revision == "" && (teamFileReference.MatchString(text) || b.msg.FileKey != "")) || b.msg.Quote != nil {
		return nil, nil
	}
	scope := b.expertScope()
	team, err := catalog.BoundIMTeam(ctx, b.tenantID, b.accountID, scope, b.msg.UserID, b.agentID)
	if err != nil {
		return nil, ErrScopeDenied
	}
	// A saved named roster is itself a restriction. Do not silently replace it.
	if preset != nil && len(preset.Members) > 0 {
		if team != nil {
			return nil, ErrScopeDenied
		}
		return nil, nil
	}
	if revision != "" && team == nil {
		return nil, ErrScopeDenied
	}
	out := &octoExpertSelection{team: team}
	var members []types.CollaborationMember
	if team != nil {
		if team.LeadAgentID != b.agentID || team.ID == "" || team.Revision <= 0 || team.Config.Validate() != nil {
			return nil, ErrScopeDenied
		}
		independent := team.Policy.CoordinatorAgentID != "" && team.Policy.CoordinatorAgentID != b.agentID
		if independent && (revision != "" || !team.Shared) {
			return nil, ErrScopeDenied
		}
		policy = octoAgentPolicy(channel, preset, &team.Config)
		if policy.Mode == types.CollaborationModeOff {
			return out, nil
		}
		subjects := octoReportSubjects(text)
		if revision == "" && len(subjects) == 0 && temporary == nil && policy.Mode != types.CollaborationModeRequired && teamSingleDocument.MatchString(text) {
			return out, nil
		}
		matched := make([]bool, len(subjects))
		for _, m := range team.Config.Members {
			ref, ok := team.Experts[m.Name]
			if !ok {
				return nil, ErrScopeDenied
			}
			expert, err := catalog.ResolveIMExpert(ctx, b.tenantID, b.accountID, scope, b.msg.UserID, ref.ID, ref.Revision)
			if err != nil || expert.ID != ref.ID || expert.Revision != ref.Revision ||
				(m.AgentID != "" && m.AgentID != expert.AgentID) || (len(m.SkillNames) > 0 && !team.Policy.AllowMemberSkills) || m.ModelID != "" {
				return nil, ErrScopeDenied
			}
			if independent && m.AgentID == team.Policy.CoordinatorAgentID {
				if !expert.AllowLeadership || !expert.AllowDelegation || expert.ModelID == "" || expert.AgentVersion == "" || len(m.SkillNames) > 0 || expert.Excludes(text) {
					return nil, ErrScopeDenied
				}
				out.experts = append(out.experts, expert)
				members = append(members, m)
				continue
			}
			if revision != "" && (m.Name != revision || len(m.SkillNames) == 0) {
				continue
			}
			if expert.Excludes(text) {
				continue
			}
			if len(subjects) > 0 {
				selected := false
				for i, subject := range subjects {
					if !expert.Matches(subject) {
						continue
					}
					if selected || matched[i] {
						return out, nil
					}
					selected, matched[i] = true, true
				}
				if !selected {
					continue
				}
			} else if revision == "" && !expert.Matches(text) && temporary == nil && policy.Mode != types.CollaborationModeRequired {
				continue
			}
			out.experts = append(out.experts, expert)
			members = append(members, m)
		}
		if slices.Contains(matched, false) && team.Policy.Roster == oi.TeamFlexible {
			if err := b.supplementTeam(ctx, catalog, out, &members, subjects, matched); err != nil {
				return nil, err
			}
		}
		if independent && len(members) < 2 {
			return out, nil
		}
		if slices.Contains(matched, false) {
			return out, nil
		}
	} else {
		available, err := catalog.CallableIMExperts(ctx, b.tenantID, b.accountID, scope, b.msg.UserID)
		if err != nil {
			return nil, ErrScopeDenied
		}
		var candidates []oi.InternalExpert
		for _, expert := range available {
			if expert.AllowDelegation && !expert.Excludes(text) {
				candidates = append(candidates, expert)
			}
		}
		if len(candidates) == 0 {
			return nil, nil
		}
		subjects := octoReportSubjects(text)
		switch {
		case len(subjects) > 0:
			used := make([]bool, len(candidates))
			for _, subject := range subjects {
				matchIdx := -1
				for i, candidate := range candidates {
					if !candidate.Matches(subject) {
						continue
					}
					if matchIdx >= 0 || used[i] {
						return out, nil
					}
					matchIdx = i
				}
				if matchIdx < 0 {
					return out, nil
				}
				used[matchIdx] = true
				out.experts = append(out.experts, candidates[matchIdx])
			}
			for i := range out.experts {
				members = append(members, types.CollaborationMember{Name: fmt.Sprintf("expert_%d", i+1)})
			}
		case temporary != nil && len(temporary.Members) >= 2:
			for _, candidate := range candidates {
				if candidate.Matches(text) {
					out.experts = append(out.experts, candidate)
				}
			}
			if len(out.experts) == 0 {
				return nil, nil
			}
			if len(out.experts) > len(temporary.Members) {
				return out, nil
			}
			for i := range out.experts {
				members = append(members, types.CollaborationMember{Name: fmt.Sprintf("expert_%d", i+1)})
			}
		default:
			for _, candidate := range candidates {
				if candidate.Matches(text) {
					out.experts = append(out.experts, candidate)
				}
			}
			if len(out.experts) == 0 {
				return nil, nil
			}
			// Never pick a winner by database order or fan a simple query out.
			if len(out.experts) != 1 {
				return out, nil
			}
			members = []types.CollaborationMember{{Name: "expert_1"}}
		}
	}
	if len(members) == 0 {
		return out, nil
	}
	if temporary != nil && len(temporary.Members) < len(members) {
		return out, nil
	}
	plan := &types.CollaborationConfig{Mode: types.CollaborationModeRequired, MaxConcurrency: policy.MaxConcurrency, TimeoutSeconds: policy.TimeoutSeconds}
	for i, e := range out.experts {
		if e.ID == "" || e.Revision <= 0 || !e.AllowDelegation || e.AgentID == "" || e.AgentID == b.agentID {
			return nil, ErrScopeDenied
		}
		m := members[i]
		// Only the specialist's role and intersected read scope enter the
		// existing IM worker. No independent identity, tools or sandbox.
		allowed := make([]string, 0)
		for _, kb := range e.KnowledgeBaseIDs {
			if slices.Contains(kbIDs, kb) && (m.KnowledgeBaseIDs == nil || slices.Contains(m.KnowledgeBaseIDs, kb)) {
				allowed = append(allowed, kb)
			}
		}
		if len(allowed) == 0 {
			return nil, ErrScopeDenied
		}
		member := types.CollaborationMember{
			Name: m.Name, Role: strings.TrimSpace(e.Responsibility + " " + m.Role),
			KnowledgeBaseIDs: allowed, SkillNames: []string{},
		}
		if team != nil && e.AgentID == team.Policy.CoordinatorAgentID {
			// A planner sees the current request and approved task labels only.
			member.AgentID = e.AgentID
			member.ModelID = e.ModelID
			member.KnowledgeBaseIDs = []string{}
		}
		if len(m.SkillNames) > 0 {
			if team == nil || !team.Policy.AllowMemberSkills || e.SandboxConfigID == "" || e.AgentVersion == "" || m.AgentID != e.AgentID {
				return nil, ErrScopeDenied
			}
			for _, skill := range m.SkillNames {
				if !slices.Contains(e.Skills, skill) {
					return nil, ErrScopeDenied
				}
			}
			member.SkillNames = slices.Clone(m.SkillNames)
			member.AgentID = e.AgentID
		}
		plan.Members = append(plan.Members, member)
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
