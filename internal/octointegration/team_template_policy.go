package octointegration

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
)

// Roster policies restrict dynamic selection to approved members.
const (
	TeamFixed    = "fixed"
	TeamFlexible = "flexible"
)

// TeamPolicy describes an immutable roster revision. The optional coordinator
// is distinct from the entry agent, which always owns final delivery.
// Supplements are pinned published references, never a tenant-wide wildcard.
type TeamPolicy struct {
	Roster             string          `json:"roster"`
	CoordinatorAgentID string          `json:"coordinator_agent_id,omitempty"`
	Supplements        []TeamExpertRef `json:"supplements,omitempty"`
	AllowMemberSkills  bool            `json:"allow_member_skills,omitempty"`
}

// Older readers ignore unknown fields but reject unknown collaboration
// modes. Mark policies they cannot enforce to prevent unsafe downgrade.
const protectedTeamMode = "policy_v1"

var errCoordinatorUnavailable = errors.New("independent team coordinator execution is unavailable")

func (p TeamPolicy) protected(entry string) bool {
	return p.AllowMemberSkills || len(p.Supplements) > 0 || p.CoordinatorAgentID != "" && p.CoordinatorAgentID != entry
}

func (s *Store) validateTeamPolicy(ctx context.Context, c types.Caller, r TeamTemplateRecord, d *teamDefinition, im *TeamIMGrant) error {
	p := d.Policy
	if p.Roster != TeamFlexible && p.Roster != TeamFixed || p.Roster != TeamFlexible && len(p.Supplements) > 0 ||
		len(p.Supplements) > types.MaxCollaborationMembers || r.Shared && len(d.Config.Members) == 0 {
		return ErrInvalid
	}
	if p.AllowMemberSkills && r.Shared && len(d.IMGrants) == 0 {
		return ErrInvalid
	}
	seen := map[string]bool{r.LeadAgentID: true}
	roles := map[string]map[string]bool{}
	for _, m := range d.Config.Members {
		if m.AgentID == "" {
			continue
		}
		// Legacy employee templates deliberately bind different, named
		// roles to one specialist. Never accept duplicate or ambiguous roles.
		role := strings.TrimSpace(m.Role)
		if seen[m.AgentID] && (p.CoordinatorAgentID == m.AgentID || role == "" || roles[m.AgentID][""] || roles[m.AgentID][role]) {
			return ErrInvalid
		}
		if roles[m.AgentID] == nil {
			roles[m.AgentID] = map[string]bool{}
		}
		roles[m.AgentID][role] = true
		seen[m.AgentID] = true
	}
	if p.CoordinatorAgentID != "" && !seen[p.CoordinatorAgentID] {
		return ErrInvalid
	}
	if p.CoordinatorAgentID != "" && p.CoordinatorAgentID != r.LeadAgentID && r.Shared {
		if len(d.IMGrants) == 0 || len(d.Config.Members) < 2 || d.Config.Mode == types.CollaborationModeOff {
			return errCoordinatorUnavailable
		}
		for _, m := range d.Config.Members {
			if m.ModelID != "" || (m.AgentID == p.CoordinatorAgentID && len(m.SkillNames) != 0) {
				return errCoordinatorUnavailable
			}
		}
	}
	for _, ref := range p.Supplements {
		if !validID(ref.ID) || ref.Revision <= 0 {
			return ErrInvalid
		}
		var e InternalExpert
		var err error
		if im == nil {
			e, err = s.ResolveInternalExpert(ctx, c, ref.ID, ref.Revision)
		} else {
			e, err = s.ResolveIMExpert(ctx, r.TenantID, im.AccountID, im.ScopeID, im.UserID, ref.ID, ref.Revision)
		}
		if err != nil || !e.AllowDelegation || seen[e.AgentID] {
			return access.ErrForbidden
		}
		seen[e.AgentID] = true
		if im == nil {
			for _, g := range d.IMGrants {
				if _, err = s.ResolveIMExpert(ctx, r.TenantID, g.AccountID, g.ScopeID, g.UserID, ref.ID, ref.Revision); err != nil {
					return access.ErrForbidden
				}
			}
		}
	}
	return nil
}
