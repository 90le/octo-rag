package octointegration

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
)

// Fixed team member kinds and the reserved coordinator seat.
const (
	TeamLocal       = "local"
	TeamProduct     = "octo_product"
	CoordinatorSeat = "team_coordinator"
)

// FixedTeam is an immutable extension of a revision. LeadAgentID continues to
// identify the entry, including for old lookups and the unique-name index.
type FixedTeam struct {
	CoordinatorAgentID string     `json:"coordinator_agent_id,omitempty"`
	Scenario           string     `json:"scenario,omitempty"`
	Instructions       string     `json:"instructions,omitempty"`
	Seats              []TeamSeat `json:"seats"`
}

// TeamSeat shares the versioned seat contract with the execution layer.
type TeamSeat = collaboration.TeamSeat

// HasCoordinator reports whether the planner is distinct from the entry.
func (t *FixedTeam) HasCoordinator(entry string) bool {
	return t != nil && t.CoordinatorAgentID != "" && t.CoordinatorAgentID != entry
}

func (t *FixedTeam) validate(entry string, cfg *types.CollaborationConfig) error {
	if len(t.Seats) == 0 || len(t.Seats) > types.MaxCollaborationMembers ||
		(t.HasCoordinator(entry) && !validID(t.CoordinatorAgentID)) ||
		t.Scenario != "" && !relayText(t.Scenario, 500) || !utf8.ValidString(t.Instructions) ||
		utf8.RuneCountInString(t.Instructions) > 3000 || strings.ContainsRune(t.Instructions, 0) {
		return ErrInvalid
	}
	profiles := map[string]types.CollaborationMember{}
	for _, m := range cfg.Members {
		profiles[m.Name] = m
	}
	used := map[[2]string]bool{{TeamLocal, entry}: true, {TeamLocal, t.CoordinatorAgentID}: true}
	seats := map[string]TeamSeat{}
	names := &types.CollaborationConfig{}
	for _, seat := range t.Seats {
		ref := [2]string{seat.Kind, seat.Ref}
		if used[ref] || !validID(seat.Ref) || seat.Name == CoordinatorSeat ||
			seat.DisplayName != "" && !relayText(seat.DisplayName, 80) ||
			strings.TrimSpace(seat.Role) == "" || len(seat.DependsOn) > len(t.Seats) {
			return ErrInvalid
		}
		used[ref] = true
		names.Members = append(names.Members, types.CollaborationMember{Name: seat.Name, Role: seat.Role})
		switch seat.Kind {
		case TeamLocal:
			m, ok := profiles[seat.Name]
			if !ok || m.AgentID != seat.Ref || seat.Revision < 0 || m.Role != "" && m.Role != seat.Role {
				return ErrInvalid
			}
			delete(profiles, seat.Name)
		case TeamProduct:
			// No model-selected downstream disclosure of another member's
			// answer. Only local seats may read an authorized predecessor.
			if seat.Revision < 1 || len(seat.Dependencies()) != 0 {
				return ErrInvalid
			}
		default:
			return ErrInvalid
		}
		seats[seat.Name] = seat
	}
	if len(profiles) != 0 || names.Validate() != nil {
		return ErrInvalid
	}
	state := map[string]int{}
	var visit func(string) bool
	visit = func(name string) bool {
		seat, ok := seats[name]
		if !ok || state[name] == 1 {
			return false
		}
		if state[name] == 2 {
			return true
		}
		state[name] = 1
		seen := map[string]bool{}
		for _, dep := range seat.Dependencies() {
			if seen[dep] || !visit(dep) {
				return false
			}
			seen[dep] = true
		}
		state[name] = 2
		return true
	}
	for name := range seats {
		if !visit(name) {
			return ErrInvalid
		}
	}
	return nil
}

// Publishing a reference does not authorize a question. The channel must
// separately intersect the real sender, role, exact source and current intent.
func (s *Store) validateTeamProducts(ctx context.Context, c types.Caller, r TeamTemplateRecord, d *teamDefinition, im *TeamIMGrant) error {
	bots := map[string]bool{}
	for _, seat := range d.FixedTeam.Seats {
		if seat.Kind != TeamProduct {
			continue
		}
		if im == nil && !c.Role.HasPermission(types.TenantRoleAdmin) || im != nil && im.ScopeID == "" {
			return access.ErrForbidden
		}
		target, err := s.Relay(nil).Target(ctx, r.TenantID, seat.Ref)
		if err != nil || !target.Enabled || target.Revision != seat.Revision || !validID(target.BotUID) || bots[target.BotUID] {
			return access.ErrForbidden
		}
		bots[target.BotUID] = true
		for _, grant := range d.IMGrants {
			if grant.ScopeID == "" {
				return ErrInvalid
			}
			if im != nil && grant != *im {
				continue
			}
			permit, _, err := s.ExpertRestrictions(ctx, r.TenantID, r.LeadAgentID, grant.ScopeID)
			if err != nil || !permit(seat.Ref) {
				return access.ErrForbidden
			}
		}
	}
	return nil
}

// CountMemberTeams counts each current revision once, including a designated
// coordinator. Revoked registrations must still be discoverable for repairs.
func (s *Store) CountMemberTeams(ctx context.Context, tenant uint64, kind, ref string) (int, error) {
	if tenant == 0 || !validID(ref) || kind != TeamLocal && kind != TeamProduct {
		return 0, ErrInvalid
	}
	var rows []TeamTemplateRecord
	if err := s.db.WithContext(ctx).Where("tenant_id=? AND is_current=?", tenant, true).Find(&rows).Error; err != nil {
		return 0, err
	}
	n := 0
	for _, row := range rows {
		d, err := row.decode()
		if err != nil {
			return 0, err
		}
		if kind == TeamLocal && (row.LeadAgentID == ref || d.FixedTeam != nil && d.FixedTeam.CoordinatorAgentID == ref ||
			slices.ContainsFunc(d.Config.Members, func(m types.CollaborationMember) bool { return m.AgentID == ref })) ||
			d.FixedTeam != nil && slices.ContainsFunc(d.FixedTeam.Seats, func(m TeamSeat) bool { return m.Kind == kind && m.Ref == ref }) {
			n++
		}
	}
	return n, nil
}
