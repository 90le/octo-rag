package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// InternalExpert is a published reference to an existing workspace agent.
// It never carries prompts, credentials, sandbox authority or a tool grant.
type InternalExpert struct {
	ID               string
	AgentID          string
	Name             string
	Responsibility   string
	PositiveExamples []string
	NegativeExamples []string
	KnowledgeBaseIDs []string
	AllowDelegation  bool
	Revision         int64
	AgentVersion     string
	ModelID          string
	Skills           []string
}

// Matches checks positive routing examples for an already authorized expert.
func (e InternalExpert) Matches(question string) bool {
	match, _ := e.preview(question)
	return match
}

// Excludes is a legacy example diagnostic for previews and benchmarks.
// It must not remove a member from the Lead’s authorized roster.
func (e InternalExpert) Excludes(question string) bool {
	// A multi-part question by itself is not a negative example. Check
	// the whole request and its clauses independently of positive matching.
	if len(e.NegativeExamples) == 0 {
		return false
	}
	rule := e.capability()
	excluded := func(q string) bool {
		topic := rule.relayUnprefixedTopic(relayTopicPhrase(q))
		for _, example := range e.NegativeExamples {
			if strings.EqualFold(strings.TrimSpace(q), example) || (topic != "" &&
				relayEquivalentTopic(topic, rule.relayUnprefixedTopic(relayTopicPhrase(example)))) {
				return true
			}
		}
		return false
	}
	if excluded(question) {
		return true
	}
	return slices.ContainsFunc(strings.FieldsFunc(question, func(r rune) bool {
		return strings.ContainsRune("，,?？!！;；。\n", r)
	}), excluded)
}

func (e InternalExpert) preview(question string) (bool, string) {
	if relayLocalOnly(question) {
		return false, "local_only"
	}
	return e.capability().match(question)
}

type internalExpertRecord struct {
	TenantID                         uint64
	ID, AgentID, OwnerID             string
	Revision                         int64
	Status, Definition, AgentVersion string
}

func (internalExpertRecord) TableName() string { return "octo_internal_experts" }

type expertGrant struct {
	OrganizationID string   `json:"organization_id"`
	UserID         string   `json:"user_id"`
	Permissions    []string `json:"permissions"`
}

type expertIMGrant struct {
	AccountID string `json:"account_id"`
	ScopeID   string `json:"scope_id"`
	UserID    string `json:"user_id"`
}

type internalExpertDraft struct {
	AgentID          string          `json:"agent_id"`
	Name             string          `json:"name"`
	Responsibility   string          `json:"responsibility"`
	PositiveExamples []string        `json:"positive_examples"`
	NegativeExamples []string        `json:"negative_examples"`
	KnowledgeBaseIDs []string        `json:"knowledge_base_ids"`
	AllowDelegation  bool            `json:"allow_delegation"`
	Grants           []expertGrant   `json:"grants"`
	IMGrants         []expertIMGrant `json:"im_grants,omitempty"`
}

func (d internalExpertDraft) expert() InternalExpert {
	return InternalExpert{
		AgentID: d.AgentID, Name: d.Name, Responsibility: d.Responsibility, PositiveExamples: d.PositiveExamples,
		NegativeExamples: d.NegativeExamples, KnowledgeBaseIDs: d.KnowledgeBaseIDs, AllowDelegation: d.AllowDelegation,
	}
}

func (d internalExpertDraft) valid(ready bool) bool {
	if !validID(d.AgentID) || !relayText(d.Name, 80) || !relayText(d.Responsibility, 1000) ||
		d.KnowledgeBaseIDs == nil || !validRelayList(d.KnowledgeBaseIDs, 20, 36) ||
		len(d.Grants) > 100 || len(d.IMGrants) > 100 || len(d.PositiveExamples) > 20 ||
		!validRelayList(slices.Concat(d.PositiveExamples, d.NegativeExamples), 40, 300) || len(d.NegativeExamples) > 20 {
		return false
	}
	if ready && (len(d.PositiveExamples) == 0 || len(d.NegativeExamples) == 0) {
		return false
	}
	e := d.expert()
	for _, q := range d.PositiveExamples {
		if !e.Matches(q) {
			return false
		}
	}
	for _, q := range d.NegativeExamples {
		if e.Matches(q) {
			return false
		}
	}
	return true
}

// An organization grants a workspace participation, not an individual a
// department identity. A separate, explicit member grant is always required.
func expertOrgMember(db *gorm.DB, tenant uint64, org string) bool {
	var n int64
	return validID(org) && db.Model(&types.Organization{}).
		Joins("JOIN organization_tenant_members AS m ON m.organization_id=organizations.id").
		Where("organizations.id=? AND m.tenant_id=? AND m.role IN ?", org, tenant, []string{"admin", "editor", "viewer"}).
		Count(&n).Error == nil && n == 1
}

func expertMember(db *gorm.DB, tenant uint64, user string, role types.TenantRole) bool {
	var n int64
	return tenant != 0 && role.IsValid() && lifecycleMember(db, tenant, user, role) == nil &&
		db.Model(&types.User{}).Where("id=? AND is_active=?", user, true).Count(&n).Error == nil && n == 1
}

var expertPermissions = []string{"discover", "invoke", "edit", "publish"}

func (d internalExpertDraft) checkGrants(db *gorm.DB, tenant uint64) bool {
	seen := map[string]bool{}
	for _, g := range d.Grants {
		key := relayDigest(g.OrganizationID, g.UserID)
		if seen[key] || len(g.Permissions) == 0 || !validRelayList(g.Permissions, 4, 8) || !expertOrgMember(db, tenant, g.OrganizationID) {
			return false
		}
		seen[key] = true
		minRole := types.TenantRoleViewer
		for _, p := range g.Permissions {
			if !slices.Contains(expertPermissions, p) {
				return false
			}
			if p == "edit" || p == "publish" {
				if g.UserID == "" {
					return false
				}
				minRole = types.TenantRoleContributor
			}
		}
		if g.UserID != "" && !expertMember(db, tenant, g.UserID, minRole) {
			return false
		}
	}
	for _, g := range d.IMGrants {
		key := relayDigest(g.AccountID, g.ScopeID, g.UserID)
		if seen[key] || !validID(g.AccountID) || !validID(g.UserID) || strings.HasSuffix(g.UserID, "_bot") || (g.ScopeID != "" && !validID(g.ScopeID)) {
			return false
		}
		seen[key] = true
	}
	return true
}

func (r internalExpertRecord) permissions(db *gorm.DB, d internalExpertDraft, caller types.Caller) []string {
	if caller.TenantID != r.TenantID {
		return nil
	}
	if caller.Role.HasPermission(types.TenantRoleAdmin) {
		return slices.Clone(expertPermissions)
	}
	var allowed []string
	writer := caller.Role.HasPermission(types.TenantRoleContributor)
	if caller.UserID == r.OwnerID && writer {
		allowed = []string{"discover", "edit"}
	}
	for _, g := range d.Grants {
		if (g.UserID != "" && caller.UserID != g.UserID) || !expertOrgMember(db, r.TenantID, g.OrganizationID) {
			continue
		}
		for _, p := range g.Permissions {
			allowedByGrant := p == "discover" || p == "invoke" || (g.UserID != "" && writer)
			if !slices.Contains(allowed, p) && allowedByGrant {
				allowed = append(allowed, p)
			}
		}
	}
	return allowed
}

// Bind the immutable published revision to the live agent configuration
// and the actual Bot behind every selected IM account. Rebinding an account
// or changing any agent configuration requires a new simulation and publish.
func (r internalExpertRecord) resolve(db *gorm.DB, d internalExpertDraft) (InternalExpert, error) {
	var a types.CustomAgent
	if d.AgentID != r.AgentID || !expertMember(db, r.TenantID, r.OwnerID, types.TenantRoleContributor) ||
		db.Where("tenant_id=? AND id=? AND is_builtin=?", r.TenantID, r.AgentID, false).Take(&a).Error != nil {
		return InternalExpert{}, access.ErrForbidden
	}
	scope := types.NewSharedAgentKBScope(&a)
	for _, kb := range d.KnowledgeBaseIDs {
		if !scope.Allows(kb, r.TenantID) {
			return InternalExpert{}, access.ErrForbidden
		}
	}
	var n int64
	if len(d.KnowledgeBaseIDs) == 0 {
		// Explicit input-only authorization, never a fallback after losing a KB.
		if d.KnowledgeBaseIDs == nil || !d.AllowDelegation || a.Config.AllowAsSubagent == nil ||
			!a.Config.SubagentEnabled() || !a.IsAgentMode() || a.Config.KBSelectionMode != "none" {
			return InternalExpert{}, access.ErrForbidden
		}
	} else if db.Model(&types.KnowledgeBase{}).Where("tenant_id=? AND id IN ?", r.TenantID, d.KnowledgeBaseIDs).Count(&n).Error != nil || n != int64(len(d.KnowledgeBaseIDs)) {
		return InternalExpert{}, access.ErrForbidden
	}
	config, err := json.Marshal(a.Config)
	if err != nil {
		return InternalExpert{}, err
	}
	parts := []string{r.AgentID, a.CreatedBy, a.UpdatedAt.UTC().Format(time.RFC3339Nano), string(config)}
	for _, g := range d.IMGrants {
		var c Connection
		if db.Select("verified_identity", "updated_at").Where("tenant_id=? AND account_id=?", r.TenantID, g.AccountID).Take(&c).Error != nil || c.trustedIdentity() == nil {
			return InternalExpert{}, access.ErrForbidden
		}
		parts = append(parts, g.AccountID, c.trustedIdentity().BotUID, c.UpdatedAt.UTC().Format(time.RFC3339Nano))
		if g.ScopeID != "" {
			var s Scope
			if verifiedRelayScopes(db, r.TenantID).Where("id=? AND account_id=?", g.ScopeID, g.AccountID).Take(&s).Error != nil {
				return InternalExpert{}, access.ErrForbidden
			}
			parts = append(parts, s.ID, s.GroupID, s.SubareaID)
		}
	}
	e := d.expert()
	if !a.Config.SubagentEnabled() {
		e.AllowDelegation = false
	}
	e.ID, e.Revision, e.AgentVersion, e.ModelID = r.ID, r.Revision, relayDigest(parts...), a.Config.ModelID
	if a.Config.SkillsSelectionMode == "selected" {
		e.Skills = slices.Clone(a.Config.SelectedSkills)
	}
	if !teamModelAllowed(db, r.TenantID, e.ModelID) {
		return InternalExpert{}, access.ErrForbidden
	}
	for _, name := range e.Skills {
		if !teamSkillsAllowed(db, &a, []string{name}) && !approvedTeamInstructions(db, &a, []string{name}) {
			return InternalExpert{}, access.ErrForbidden
		}
	}
	return e, nil
}

func (s *Store) callableExperts(ctx context.Context, caller types.Caller, im *expertIMGrant, id string, revision int64) ([]InternalExpert, error) {
	db := s.db.WithContext(ctx)
	if caller.TenantID == 0 || im == nil && !expertMember(db, caller.TenantID, caller.UserID, caller.Role) {
		return nil, access.ErrForbidden
	}
	q := db.Where("tenant_id=? AND status=?", caller.TenantID, "published")
	if id != "" {
		q = q.Where("id=? AND revision=?", id, revision)
	}
	var rows []internalExpertRecord
	if err := q.Order("id").Find(&rows).Error; err != nil {
		var pg interface{ SQLState() string }
		if im != nil && id == "" && (errors.As(err, &pg) && pg.SQLState() == "42P01" || strings.Contains(err.Error(), "no such table: octo_internal_experts")) {
			return nil, nil
		}
		return nil, err
	}
	out := []InternalExpert{}
	for _, r := range rows {
		var d internalExpertDraft
		if json.Unmarshal([]byte(r.Definition), &d) != nil || !d.valid(true) {
			continue
		}
		if im == nil {
			if !slices.Contains(r.permissions(db, d, caller), "invoke") || types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, d.KnowledgeBaseIDs...) != nil {
				continue
			}
		} else if !slices.Contains(d.IMGrants, *im) {
			continue
		}
		e, err := r.resolve(db, d)
		if err != nil || e.AgentVersion != r.AgentVersion {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// CallableInternalExperts lists only published experts the caller may invoke.
func (s *Store) CallableInternalExperts(ctx context.Context, caller types.Caller) ([]InternalExpert, error) {
	return s.callableExperts(ctx, caller, nil, "", 0)
}

// CallableIMExperts accepts only an already authenticated native UID and
// exact source. The caller must intersect live KBs and tools at execution.
func (s *Store) CallableIMExperts(ctx context.Context, tenant uint64, accountID, scopeID, userID string) ([]InternalExpert, error) {
	return s.callableExperts(ctx, types.Caller{TenantID: tenant}, &expertIMGrant{accountID, scopeID, userID}, "", 0)
}

// ResolveInternalExpert rechecks caller access to the specified published revision.
func (s *Store) ResolveInternalExpert(ctx context.Context, caller types.Caller, id string, revision int64) (InternalExpert, error) {
	return s.resolveExpert(ctx, caller, nil, id, revision)
}

// ResolveIMExpert resolves the requested revision for an exact native account, scope and user.
func (s *Store) ResolveIMExpert(ctx context.Context, tenant uint64, accountID, scopeID, userID, id string, revision int64) (InternalExpert, error) {
	return s.resolveExpert(ctx, types.Caller{TenantID: tenant}, &expertIMGrant{accountID, scopeID, userID}, id, revision)
}

func (s *Store) resolveExpert(ctx context.Context, caller types.Caller, im *expertIMGrant, id string, revision int64) (InternalExpert, error) {
	if !validID(id) || revision <= 0 {
		return InternalExpert{}, ErrInvalid
	}
	rows, err := s.callableExperts(ctx, caller, im, id, revision)
	if err != nil {
		return InternalExpert{}, err
	}
	if len(rows) != 1 {
		return InternalExpert{}, access.ErrForbidden
	}
	return rows[0], nil
}
