package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/octocontract"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// TeamTemplateRecord holds one immutable version. Only the current flag can change.
type TeamTemplateRecord struct {
	TenantID                   uint64 `gorm:"primaryKey"`
	ID                         string `gorm:"primaryKey"`
	Revision                   int64  `gorm:"primaryKey;autoIncrement:false"`
	OwnerID, LeadAgentID, Name string
	Shared, IsCurrent          bool
	Definition                 string
}

// TableName binds the snapshots to the versioned schema.
func (TeamTemplateRecord) TableName() string { return "octo_team_templates" }

// TeamExpertRef pins a published expert rather than borrowing the editor's authority.
type TeamExpertRef = octocontract.OctoTeamExpertRef

// TeamIMGrant names an exact verified account, native user and group/subarea.
// The empty scope represents a private conversation with that individual.
type TeamIMGrant = expertIMGrant

// TeamTemplate is a checked projection for the requesting actor, not a grant.
type TeamTemplate struct {
	ID          string                    `json:"id"`
	Revision    int64                     `json:"revision"`
	Name        string                    `json:"name"`
	LeadAgentID string                    `json:"lead_agent_id"`
	Shared      bool                      `json:"shared"`
	Owned       bool                      `json:"owned"`
	Config      types.CollaborationConfig `json:"config"`
	Experts     map[string]TeamExpertRef  `json:"experts"`
	IMGrants    []TeamIMGrant             `json:"im_grants,omitempty"`
	FixedTeam   *FixedTeam                `json:"fixed_team,omitempty"`
}

type teamDefinition struct {
	Config    types.CollaborationConfig `json:"config"`
	Experts   map[string]TeamExpertRef  `json:"experts"`
	Versions  map[string]string         `json:"agent_versions,omitempty"`
	IMGrants  []TeamIMGrant             `json:"im_grants,omitempty"`
	FixedTeam *FixedTeam                `json:"fixed_team,omitempty"`
	// An older binary must reject this revision, not silently run the
	// internal subset without the coordinator or mandatory dependencies.
	FixedVersions map[string]string `json:"fixed_agent_versions,omitempty"`
}

func (r TeamTemplateRecord) decode() (teamDefinition, error) {
	var d teamDefinition
	if json.Unmarshal([]byte(r.Definition), &d) != nil || d.Config.Validate() != nil || d.Experts == nil {
		return teamDefinition{}, ErrInvalid
	}
	if d.FixedTeam != nil {
		if d.Versions != nil || d.FixedVersions == nil || d.FixedTeam.validate(r.LeadAgentID, &d.Config) != nil {
			return teamDefinition{}, ErrInvalid
		}
		d.Versions, d.FixedVersions = d.FixedVersions, nil
	} else if d.Versions == nil || d.FixedVersions != nil {
		return teamDefinition{}, ErrInvalid
	}
	return d, nil
}

func teamAccess(db *gorm.DB, c types.Caller) bool {
	return c.Role.HasPermission(types.TenantRoleContributor) && expertMember(db, c.TenantID, c.UserID, c.Role)
}

func teamMemberAgent(db *gorm.DB, tenant uint64, id string) (types.CustomAgent, string, error) {
	var a types.CustomAgent
	if !validID(id) || id == types.BuiltinWikiFixerID || id == types.BuiltinSkillInstallerID || db.Where("tenant_id=? AND id=?", tenant, id).Take(&a).Error != nil || !a.IsAgentMode() || types.GrantsOperationCatalog(&a) {
		return a, "", access.ErrForbidden
	}
	// The Lead is a live reference. Pin only its resource policy, so saving the
	// team into the Lead's own collaboration field cannot invalidate the template.
	a.Config.Collaboration = nil
	snapshot, err := json.Marshal(a.Config)
	if err != nil {
		return a, "", err
	}
	return a, relayDigest(a.ID, a.CreatedBy, string(snapshot)), nil
}

func teamModelAllowed(db *gorm.DB, tenant uint64, id string) bool {
	if id == "" {
		return true
	}
	var n int64
	return db.Model(&types.Model{}).Where("id=? AND type=? AND status=? AND (tenant_id=? OR is_builtin=?)", id, types.ModelTypeKnowledgeQA, types.ModelStatusActive, tenant, true).Count(&n).Error == nil && n == 1
}

// approvedTeamInstructions requires explicit permission for this member and
// version. A selected name, an old image install or another user's team does
// not confer permission to use an instruction-only skill.
func approvedTeamInstructions(db *gorm.DB, a *types.CustomAgent, names []string) bool {
	return approvedMemberSkills(db, a, names, "prompt")
}

func approvedMemberSkills(db *gorm.DB, a *types.CustomAgent, names []string, execution string) bool {
	if len(names) == 0 || a.Config.AllowAsSubagent == nil || !a.Config.SubagentEnabled() || !a.IsAgentMode() ||
		a.Config.SkillsSelectionMode != "selected" || !teamSubset(a.Config.SelectedSkills, names) {
		return false
	}
	var n int64
	return db.Table("octo_skill_grants AS g").
		Joins("JOIN octo_skill_versions AS v ON v.tenant_id=g.tenant_id AND v.catalog_id=g.catalog_id AND v.bundle_sha256=g.bundle_sha256 AND v.execution=g.execution").
		Joins("JOIN tenant_skill_catalog AS c ON c.tenant_id=g.tenant_id AND c.id=g.catalog_id AND c.deleted_at IS NULL").
		Where("g.tenant_id=? AND g.agent_id=? AND g.execution=? AND g.name IN ?", a.TenantID, a.ID, execution, names).
		Distinct("g.name").Count(&n).Error == nil && n == int64(len(names))
}

func teamSkillsAllowed(db *gorm.DB, a *types.CustomAgent, names []string) bool {
	if len(names) == 0 {
		return true
	}
	cfg := a.Config
	if cfg.SandboxConfigID == "" || (cfg.SkillsSelectionMode != "all" && cfg.SkillsSelectionMode != "selected") {
		return false
	}
	for _, name := range names {
		if cfg.SkillsSelectionMode == "selected" && !slices.Contains(cfg.SelectedSkills, name) {
			return false
		}
	}
	var skills []types.TenantSkillEntity
	if db.Where("tenant_id=? AND sandbox_config_id=? AND enabled=? AND name IN ?", a.TenantID, cfg.SandboxConfigID, true, names).Find(&skills).Error != nil || len(skills) != len(names) {
		return false
	}
	for _, skill := range skills {
		if skill.ServedView() == nil {
			return false
		}
	}
	return true
}

func teamSubset(allowed, requested []string) bool {
	for _, id := range requested {
		if !slices.Contains(allowed, id) {
			return false
		}
	}
	return true
}

func (s *Store) validateTeam(ctx context.Context, caller types.Caller, r TeamTemplateRecord, d *teamDefinition, creating bool, im *TeamIMGrant) error {
	db := s.db.WithContext(ctx)
	if d.Config.Validate() != nil || !validID(r.LeadAgentID) || !relayText(r.Name, 60) || len(d.IMGrants) > 100 {
		return ErrInvalid
	}
	role := types.TenantRoleContributor
	if r.Shared || len(d.IMGrants) > 0 {
		role = types.TenantRoleAdmin
	}
	if !expertMember(db, r.TenantID, r.OwnerID, role) {
		return access.ErrForbidden
	}
	lead, version, err := teamMemberAgent(db, r.TenantID, r.LeadAgentID)
	if err != nil || !lead.Config.TeamLeadEnabled() || !lead.Config.EntryEnabled() || !teamModelAllowed(db, r.TenantID, lead.Config.ModelID) {
		return access.ErrForbidden
	}
	if creating {
		if lead.CreatedBy != caller.UserID && !caller.Role.HasPermission(types.TenantRoleAdmin) {
			return access.ErrForbidden
		}
		d.Versions = map[string]string{lead.ID: version}
		d.Experts = map[string]TeamExpertRef{}
	} else if d.Versions[lead.ID] != version {
		return access.ErrForbidden
	}
	if len(d.IMGrants) > 0 && (!r.Shared || len(d.Config.Members) == 0 && d.FixedTeam == nil || d.Config.Mode == types.CollaborationModeOff) {
		return ErrInvalid
	}
	seen := map[TeamIMGrant]bool{}
	for _, grant := range d.IMGrants {
		if seen[grant] || !validID(grant.AccountID) || !validID(grant.UserID) || strings.HasSuffix(grant.UserID, "_bot") || grant.ScopeID != "" && !validID(grant.ScopeID) {
			return ErrInvalid
		}
		seen[grant] = true
	}
	members := d.Config.Members
	if team := d.FixedTeam; team != nil {
		if err := team.validate(lead.ID, &d.Config); err != nil {
			return err
		}
		if err := s.validateTeamProducts(ctx, caller, r, d, im); err != nil {
			return err
		}
		if team.HasCoordinator(lead.ID) {
			members = append(slices.Clone(members), types.CollaborationMember{
				Name: CoordinatorSeat, AgentID: team.CoordinatorAgentID, KnowledgeBaseIDs: []string{}, SkillNames: []string{},
			})
		}
	}
	for _, m := range members {
		if m.AgentID == lead.ID || len(d.IMGrants) > 0 && m.AgentID == "" {
			return ErrInvalid
		}
		member := lead
		if m.AgentID != "" {
			member, version, err = teamMemberAgent(db, r.TenantID, m.AgentID)
			if err != nil || !member.Config.SubagentEnabled() {
				return access.ErrForbidden
			}
			if d.FixedTeam != nil && m.Name == CoordinatorSeat && (member.Config.AllowAsTeamLead == nil ||
				!member.Config.TeamLeadEnabled() || member.Config.ModelID == "") {
				return access.ErrForbidden
			}
			if creating {
				d.Versions[m.AgentID] = version
				var e internalExpertRecord
				err = db.Where("tenant_id=? AND agent_id=?", r.TenantID, m.AgentID).Take(&e).Error
				if err == nil {
					d.Experts[m.Name] = TeamExpertRef{ID: e.ID, Revision: e.Revision}
				} else if d.FixedTeam != nil || r.Shared || !errors.Is(err, gorm.ErrRecordNotFound) {
					return access.ErrForbidden
				}
			} else if d.Versions[m.AgentID] != version {
				return access.ErrForbidden
			}
			ref, pinned := d.Experts[m.Name]
			if pinned {
				var e InternalExpert
				if im == nil {
					e, err = s.ResolveInternalExpert(ctx, caller, ref.ID, ref.Revision)
				} else {
					e, err = s.ResolveIMExpert(ctx, r.TenantID, im.AccountID, im.ScopeID, im.UserID, ref.ID, ref.Revision)
				}
				if err != nil || e.AgentID != m.AgentID || !e.AllowDelegation || !teamSubset(e.KnowledgeBaseIDs, m.KnowledgeBaseIDs) || !teamSubset(e.Skills, m.SkillNames) {
					return access.ErrForbidden
				}
				if creating {
					for _, g := range d.IMGrants {
						if _, err := s.ResolveIMExpert(ctx, r.TenantID, g.AccountID, g.ScopeID, g.UserID, ref.ID, ref.Revision); err != nil {
							return access.ErrForbidden
						}
					}
				}
			} else if d.FixedTeam != nil || r.Shared || im != nil {
				return access.ErrForbidden
			}
		}
		if !teamModelAllowed(db, r.TenantID, member.Config.ModelID) || !teamModelAllowed(db, r.TenantID, m.ModelID) {
			return access.ErrForbidden
		}
		for _, skill := range m.SkillNames {
			names := []string{skill}
			if m.AgentID != "" && approvedTeamInstructions(db, &member, names) {
				continue
			}
			// A script still needs a real, shared image configuration. Do not
			// extend the legacy IM or employee pathways to a child shell.
			independent := m.AgentID != "" && len(d.IMGrants) == 0 && im == nil &&
				lead.Config.SandboxConfigID != "" && lead.Config.SandboxConfigID == member.Config.SandboxConfigID &&
				(lead.Config.SkillsSelectionMode == "none" || lead.Config.SkillsSelectionMode == "selected" && len(lead.Config.SelectedSkills) == 0) &&
				approvedMemberSkills(db, &member, names, "sandbox")
			if !teamSkillsAllowed(db, &member, names) || (!independent && !teamSkillsAllowed(db, &lead, names)) {
				return access.ErrForbidden
			}
		}
		if len(m.KnowledgeBaseIDs) > 0 {
			parentScope, scope := types.NewSharedAgentKBScope(&lead), types.NewSharedAgentKBScope(&member)
			for _, kb := range m.KnowledgeBaseIDs {
				if !parentScope.Allows(kb, r.TenantID) || !scope.Allows(kb, r.TenantID) {
					return access.ErrForbidden
				}
			}
			var n int64
			if db.Model(&types.KnowledgeBase{}).Where("tenant_id=? AND id IN ?", r.TenantID, m.KnowledgeBaseIDs).Count(&n).Error != nil || n != int64(len(m.KnowledgeBaseIDs)) {
				return access.ErrForbidden
			}
			if im == nil && types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, m.KnowledgeBaseIDs...) != nil {
				return access.ErrForbidden
			}
		}
	}
	if d.FixedTeam != nil {
		for i, seat := range d.FixedTeam.Seats {
			if seat.Kind != TeamLocal {
				continue
			}
			version := d.Experts[seat.Name].Revision
			if version < 1 || (seat.Revision != version && (!creating || seat.Revision != 0)) {
				return access.ErrForbidden
			}
			d.FixedTeam.Seats[i].Revision = version
		}
	}
	return nil
}

func (s *Store) projectTeam(ctx context.Context, c types.Caller, r TeamTemplateRecord, im *TeamIMGrant) (TeamTemplate, error) {
	d, err := r.decode()
	if err != nil {
		return TeamTemplate{}, err
	}
	if err = s.validateTeam(ctx, c, r, &d, false, im); err != nil {
		return TeamTemplate{}, err
	}
	owned := im == nil && r.OwnerID == c.UserID
	if im != nil || !owned {
		d.IMGrants = nil
	}
	if im != nil || !c.Role.HasPermission(types.TenantRoleAdmin) {
		for i := range d.Config.Members {
			d.Config.Members[i].Pricing = nil
		}
	}
	return TeamTemplate{ID: r.ID, Revision: r.Revision, Name: r.Name, LeadAgentID: r.LeadAgentID, Shared: r.Shared, Owned: owned, Config: d.Config, Experts: d.Experts, IMGrants: d.IMGrants, FixedTeam: d.FixedTeam}, nil
}

// ResolveTeamTemplate checks only a live version. Historical data cannot restore revoked rights.
func (s *Store) ResolveTeamTemplate(ctx context.Context, c types.Caller, id string, revision int64) (TeamTemplate, error) {
	db := s.db.WithContext(ctx)
	if c != types.CallerFromContext(ctx) || !teamAccess(db, c) || !validID(id) || revision < 1 {
		return TeamTemplate{}, access.ErrForbidden
	}
	var r TeamTemplateRecord
	if err := db.Where("tenant_id=? AND id=? AND is_current=? AND revision=? AND (owner_id=? OR shared=?)", c.TenantID, id, true, revision, c.UserID, true).Take(&r).Error; err != nil {
		return TeamTemplate{}, err
	}
	return s.projectTeam(ctx, c, r, nil)
}

// BoundIMTeam never interprets an IM user as a Web principal. Only exact,
// explicitly published grants may resolve, and ambiguity fails closed.
func (s *Store) BoundIMTeam(ctx context.Context, tenant uint64, accountID, scopeID, userID, leadAgentID string) (*TeamTemplate, error) {
	if tenant == 0 || !validID(accountID) || !validID(userID) || !validID(leadAgentID) || scopeID != "" && !validID(scopeID) {
		return nil, ErrInvalid
	}
	var rows []TeamTemplateRecord
	err := s.db.WithContext(ctx).Where("tenant_id=? AND lead_agent_id=? AND is_current=? AND shared=?", tenant, leadAgentID, true, true).Find(&rows).Error
	if err != nil {
		var pg interface{ SQLState() string }
		if errors.As(err, &pg) && pg.SQLState() == "42P01" || strings.Contains(err.Error(), "no such table: octo_team_templates") {
			return nil, nil
		}
		return nil, err
	}
	grant := TeamIMGrant{AccountID: accountID, ScopeID: scopeID, UserID: userID}
	var out *TeamTemplate
	for _, r := range rows {
		d, err := r.decode()
		if err != nil {
			return nil, err
		}
		if !slices.Contains(d.IMGrants, grant) {
			continue
		}
		if out != nil {
			return nil, access.ErrForbidden
		}
		item, err := s.projectTeam(ctx, types.Caller{TenantID: tenant}, r, &grant)
		if err != nil {
			return nil, err
		}
		out = &item
	}
	return out, nil
}

// CountExpertTeams counts current references, never historical snapshots.
func (s *Store) CountExpertTeams(ctx context.Context, tenant uint64, expertID string) (int64, error) {
	var rows []TeamTemplateRecord
	if err := s.db.WithContext(ctx).Where("tenant_id=? AND is_current=?", tenant, true).Find(&rows).Error; err != nil {
		return 0, err
	}
	var n int64
	for _, r := range rows {
		d, err := r.decode()
		if err != nil {
			return 0, err
		}
		for _, e := range d.Experts {
			if e.ID == expertID {
				n++
				break
			}
		}
	}
	return n, nil
}

// ResolveEmployeeTeamTemplate checks an explicitly shared team for a scoped
// employee invocation. The API layer must also verify its application grant.
func (s *Store) ResolveEmployeeTeamTemplate(ctx context.Context, c types.Caller, id string, revision int64) (TeamTemplate, error) {
	db := s.db.WithContext(ctx)
	if c != types.CallerFromContext(ctx) || !expertMember(db, c.TenantID, c.UserID, c.Role) || !validID(id) || revision < 1 {
		return TeamTemplate{}, access.ErrForbidden
	}
	var r TeamTemplateRecord
	if err := db.Where("tenant_id=? AND id=? AND is_current=? AND revision=? AND shared=?", c.TenantID, id, true, revision, true).Take(&r).Error; err != nil {
		return TeamTemplate{}, err
	}
	out, err := s.projectTeam(ctx, c, r, nil)
	if out.FixedTeam != nil {
		// The employee compatibility API does not execute typed assignments.
		return TeamTemplate{}, access.ErrForbidden
	}
	out.IMGrants = nil
	for i := range out.Config.Members {
		out.Config.Members[i].Pricing = nil
	}
	return out, err
}
