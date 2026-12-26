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
	prepare := func(ctx context.Context, binding *collaboration.Binding) (ProductRelayTurnBase, *productRelayTurn, error) {
		if parent.Err() != nil || turn.authorize(ctx) != nil || binding == nil || binding.Child != nil || binding.Scope.TenantID != b.tenantID ||
			binding.Scope.SessionID != b.sessionID {
			return ProductRelayTurnBase{}, nil, ErrScopeDenied
		}
		msg := cloneOctoIncoming(&b.msg)
		scope := *req.scope
		msg.executionScope = &scope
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
		base := ProductRelayTurnBase{
			TenantID: b.tenantID, ChannelID: b.channelID, AgentID: b.agentID, SessionID: b.sessionID,
			AccountID: b.accountID, ScopeID: b.scopeID, Channel: live, Message: &msg, Scope: &scope,
			AgentPolicy: req.agent.Config.Collaboration.Clone(), Recheck: local.recheck,
			ExpertPolicy: func() *types.CollaborationConfig { return team.Config.Clone() },
		}
		return base, local, nil
	}
	// Discovery installs no grants. The coordinator can address only a seat
	// present in this parent snapshot. Recheck every target on assignment.
	var mu sync.Mutex
	var owner *collaboration.Binding
	var targets map[string]oi.RelayTarget
	admission.ProductRoster = func(ctx context.Context, binding *collaboration.Binding) (map[string]string, error) {
		base, _, err := prepare(ctx, binding)
		if err != nil {
			return nil, err
		}
		res, err := relay.DiscoverCapabilities(ctx, ProductDiscoverRequest{ProductRelayTurnBase: base})
		if err != nil {
			return nil, ErrScopeDenied
		}
		roster := map[string]string{}
		available := map[string]oi.RelayTarget{}
		for _, seat := range admitted.Seats {
			if seat.Kind != oi.TeamProduct {
				continue
			}
			for _, card := range res.Capabilities {
				if card.Target.ID == seat.Ref && card.Target.Enabled && card.Target.Revision == seat.Revision {
					roster[seat.Name] = card.Summary
					available[seat.Name] = card.Target
					break
				}
			}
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
		base, local, err := prepare(ctx, binding)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if binding != owner || len(tasks) == 0 || len(tasks) > 3 {
			return nil, ErrScopeDenied
		}
		var assignments []ProductAssignment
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
			assignments = append(assignments, ProductAssignment{Target: target, Question: native})
		}
		if len(assignments) != len(tasks) {
			return nil, ErrScopeDenied
		}
		if !req.sources.reserve(assignments) {
			return nil, ErrScopeDenied
		}
		fixed := &FixedProductPlan{Parent: binding, Team: *team, Grants: map[string]collaboration.FixedProductGrant{}}
		handled, err := relay.DispatchFixedSeat(ctx, ProductFixedSeatRequest{
			ProductRelayTurnBase: base,
			Fixed:                fixed,
			Assignments:          assignments,
			Cite:                 req.sources.register,
			RegisterFile:         req.sources.registerFile,
			Track:                req.sources.track,
			Local:                local.local,
			LocalGap:             local.localGap,
		})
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
