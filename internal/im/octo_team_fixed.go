package im

import (
	"context"
	"slices"
	"sync"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

// FixedProductPlan is an in-process handshake between the admitted turn and
// the native adapter. No callback can deliver an answer or accept an address.
type FixedProductPlan struct {
	Parent *collaboration.Binding
	Team   oi.TeamTemplate
	Grants map[string]collaboration.FixedProductGrant
}

// Filter intersects approved products with the fixed team.
func (p *FixedProductPlan) Filter(available map[string]oi.RelayTarget) {
	for id, target := range available {
		if p == nil || p.Team.FixedTeam == nil || target.ID != id || !target.Enabled || !slices.ContainsFunc(p.Team.FixedTeam.Seats, func(seat oi.TeamSeat) bool {
			return seat.Kind == oi.TeamProduct && seat.Ref == id && seat.Revision == target.Revision
		}) {
			delete(available, id)
		}
	}
}

func (s *Service) fixedTeamAdmission(parent context.Context, req *qaRequest, live *IMChannel, turn *octoTeamTurn, team *oi.TeamTemplate) *collaboration.FixedTeamAdmission {
	policy := octoAgentPolicy(live, req.agent.Config.Collaboration, &team.Config)
	versions := map[string]int64{}
	for name, expert := range team.Experts {
		versions[name] = expert.Revision
	}
	admitted := collaboration.AdmittedTeam{
		ID: team.ID, Revision: team.Revision, LeadAgentID: team.LeadAgentID, Versions: versions,
		CoordinatorAgentID: team.FixedTeam.CoordinatorAgentID, Instructions: team.FixedTeam.Instructions, Seats: team.FixedTeam.Seats,
	}
	admission := &collaboration.FixedTeamAdmission{Team: admitted, RequireInternal: policy.Mode == types.CollaborationModeRequired}
	relay, ok := req.adapter.(ProductRelay)
	b := req.octoBinding
	if !ok || b.msg.ChatType != ChatTypeGroup || req.scope == nil || b.msg.MessageType != MessageTypeText ||
		!slices.ContainsFunc(team.FixedTeam.Seats, func(seat oi.TeamSeat) bool { return seat.Kind == oi.TeamProduct }) {
		return admission
	}
	prepare := func(ctx context.Context, binding *collaboration.Binding) (ProductRelayInput, error) {
		if parent.Err() != nil || turn.authorize(ctx) != nil || binding == nil || binding.Child != nil || binding.Scope.TenantID != b.tenantID ||
			binding.Scope.SessionID != b.sessionID {
			return ProductRelayInput{}, ErrScopeDenied
		}
		msg := cloneOctoIncoming(&b.msg)
		scope := *req.scope
		msg.executionScope = &scope
		fixed := &FixedProductPlan{Parent: binding, Team: *team, Grants: map[string]collaboration.FixedProductGrant{}}
		local := &productRelayTurn{ctx: parent, binding: b, req: req, policy: OctoTeamPolicyFor(live)}
		local.verifyExperts = turn.authorize
		// Local-first searches must stay inside the published specialists'
		// read scope, including an explicitly empty set of knowledge bases.
		local.localKBs = []string{}
		if plan := types.CollaborationConfigFromContext(ctx); plan != nil {
			for _, m := range plan.Members {
				for _, kb := range m.KnowledgeBaseIDs {
					if !slices.Contains(local.localKBs, kb) {
						local.localKBs = append(local.localKBs, kb)
					}
				}
			}
		}
		in := ProductRelayInput{
			TenantID: b.tenantID, ChannelID: b.channelID, AgentID: b.agentID, SessionID: b.sessionID,
			AccountID: b.accountID, ScopeID: b.scopeID, Channel: live, Message: &msg, Scope: &scope,
			AgentPolicy: req.agent.Config.Collaboration.Clone(), Fixed: fixed, Recheck: local.recheck, Cite: req.sources.register, Track: req.sources.track,
			Local: local.local, LocalGap: local.localGap, Reply: func(context.Context, string) error { return ErrScopeDenied },
			expertPolicy: func() *types.CollaborationConfig { return team.Config.Clone() },
		}
		return in, nil
	}
	// Discovery installs no grants. The coordinator can address only a seat
	// present in this parent snapshot. Recheck every target on assignment.
	var mu sync.Mutex
	var owner *collaboration.Binding
	var targets map[string]oi.RelayTarget
	admission.ProductRoster = func(ctx context.Context, binding *collaboration.Binding) (map[string]string, error) {
		in, err := prepare(ctx, binding)
		if err != nil {
			return nil, err
		}
		roster := map[string]string{}
		available := map[string]oi.RelayTarget{}
		in.Discover = func(cards []ProductCapability) {
			for _, seat := range admitted.Seats {
				if seat.Kind != oi.TeamProduct {
					continue
				}
				for _, card := range cards {
					if card.Target.ID == seat.Ref && card.Target.Enabled && card.Target.Revision == seat.Revision {
						roster[seat.Name] = card.Summary
						available[seat.Name] = card.Target
						break
					}
				}
			}
		}
		if handled, err := relay.RunProductRelay(ctx, in); err != nil || handled {
			return nil, ErrScopeDenied
		}
		mu.Lock()
		defer mu.Unlock()
		if owner != nil {
			return nil, ErrScopeDenied
		}
		owner, targets = binding, available
		return roster, nil
	}
	admission.AssignProducts = func(ctx context.Context, binding *collaboration.Binding, tasks map[string]string) (map[string]collaboration.FixedProductGrant, error) {
		in, err := prepare(ctx, binding)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if binding != owner || len(tasks) == 0 || len(tasks) > 3 {
			return nil, ErrScopeDenied
		}
		for _, seat := range admitted.Seats {
			question, chosen := tasks[seat.Name]
			if !chosen {
				continue
			}
			target, ok := targets[seat.Name]
			native, valid := oi.LeadRelayQuestion(imQuestionText(&b.msg), question)
			if !ok || !valid {
				return nil, ErrScopeDenied
			}
			in.Assignments = append(in.Assignments, ProductAssignment{Target: target, Question: native})
		}
		if len(in.Assignments) != len(tasks) {
			return nil, ErrScopeDenied
		}
		if !req.sources.reserve(in.Assignments) {
			return nil, ErrScopeDenied
		}
		for _, task := range in.Assignments {
			if oi.RelayQuestionIntent(task.Question) == oi.RelayRequest {
				req.sources.expectReceipt()
			}
		}
		fixed := in.Fixed
		handled, err := relay.RunProductRelay(ctx, in)
		if err != nil || !handled || len(fixed.Grants) != len(tasks) {
			for _, grant := range fixed.Grants {
				grant.Close()
			}
			return nil, ErrScopeDenied
		}
		return fixed.Grants, nil
	}
	return admission
}

func (s *Service) useFixedTeam(check context.Context, b *octoExecutionBinding, live *IMChannel, limits *types.CollaborationConfig) bool {
	team, err := oi.NewStore(s.db).BoundIMTeam(check, b.tenantID, b.accountID, b.expertScope(), b.msg.UserID, b.agentID)
	return err != nil || team != nil && team.FixedTeam != nil && octoAgentPolicy(live, limits, &team.Config).Mode == types.CollaborationModeRequired
}
