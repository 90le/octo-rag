package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SkillSuiteRef pins the existing collection revision the administrator reviewed.
type SkillSuiteRef struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

// SkillSuiteRequest identifies exact revisions, target agents and the reviewed operation.
type SkillSuiteRequest struct {
	AgentIDs    []string        `json:"agent_ids"`
	Collections []SkillSuiteRef `json:"collections"`
	Action      string          `json:"action"`
	Expected    string          `json:"expected,omitempty"`
}

// SkillSuitePin identifies one immutable skill version from a collection.
type SkillSuitePin struct {
	SkillSuiteRef
	BundleSHA256 string `json:"bundle_sha256"`
}

// SkillSuiteItem reports one target and catalog entry before applying the action.
type SkillSuiteItem struct {
	AgentID      string          `json:"agent_id"`
	CatalogID    string          `json:"catalog_id"`
	Name         string          `json:"name"`
	BundleSHA256 string          `json:"bundle_sha256"`
	Execution    string          `json:"execution"`
	Status       string          `json:"status"`
	Collections  []string        `json:"collections"`
	Manual       bool            `json:"manual"`
	RetainedBy   []string        `json:"retained_by"`
	Selected     bool            `json:"selected"`
	Granted      bool            `json:"granted"`
	Pins         []SkillSuitePin `json:"pins"`
	next         string
}

// SkillSuitePlan binds a preview to the exact selection and grant state.
type SkillSuitePlan struct {
	Expected string           `json:"expected"`
	Items    []SkillSuiteItem `json:"items"`
}

type skillSources struct {
	Manual bool     `json:"manual"`
	IDs    []string `json:"ids"`
}

func parseSkillSources(raw string) (skillSources, error) {
	var v skillSources
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return v, err
		}
	}
	return v, nil
}

func (v skillSources) encode() string {
	if len(v.IDs) == 0 {
		return ""
	}
	slices.Sort(v.IDs)
	raw, _ := json.Marshal(v)
	return string(raw)
}

type suiteEntry struct {
	name string
	kind string
	pins []SkillSuitePin
}

// Resolve and inspect each unique archive once, outside row locks. Both the
// collection and catalog digests are rechecked in the write transaction.
func (s *TenantSkillService) suiteEntries(ctx context.Context, db *gorm.DB, tenant uint64, in SkillSuiteRequest) (map[string]*suiteEntry, error) {
	if len(in.Collections) == 0 || len(in.Collections) > 50 || len(in.AgentIDs) == 0 || len(in.AgentIDs) > 50 ||
		(in.Action != "enable" && in.Action != "disable" && in.Action != "deselect") {
		return nil, apperrors.NewBadRequestError("invalid suite request")
	}
	ids := make([]string, 0, len(in.Collections))
	revisions := make(map[string]int64)
	for _, ref := range in.Collections {
		if ref.ID == "" || len(ref.ID) > 36 || ref.Revision <= 0 || revisions[ref.ID] != 0 {
			return nil, apperrors.NewBadRequestError("invalid suite revision")
		}
		ids = append(ids, ref.ID)
		revisions[ref.ID] = ref.Revision
	}
	var rows []skillCollectionRow
	if err := db.Where("tenant_id = ? AND id IN ?", tenant, ids).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) != len(ids) {
		return nil, apperrors.NewConflictError("suite unavailable")
	}
	entries := map[string]*suiteEntry{}
	for _, row := range rows {
		col, err := decodeCollectionRow(row)
		if err != nil {
			return nil, err
		}
		pins, valid := validCollectionItems(col.Items)
		if !valid || col.Revision != revisions[col.ID] {
			return nil, apperrors.NewConflictError("review current suite")
		}
		for _, pin := range pins {
			e := entries[pin.ID]
			if e == nil {
				e = &suiteEntry{}
				entries[pin.ID] = e
			}
			e.pins = append(e.pins, SkillSuitePin{SkillSuiteRef{col.ID, col.Revision}, pin.BundleSHA256})
		}
	}
	check := SkillGrantBatch{Action: in.Action, AgentIDs: in.AgentIDs}
	for id, e := range entries {
		check.Skills = append(check.Skills, SkillGrantItem{id, e.pins[0].BundleSHA256})
	}
	if !check.valid() {
		return nil, apperrors.NewBadRequestError("invalid suite batch")
	}
	for id, e := range entries {
		c, err := s.skills.GetCatalog(ctx, tenant, id)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		e.name = c.Name
		if in.Action != "enable" || e.pins[0].BundleSHA256 != c.BundleSHA256 {
			continue
		}
		bundle, err := s.checkedSkillArchive(ctx, c.Name, skillSnapshot(c))
		if err == nil {
			e.kind, _ = skillRequirements(bundle)
		}
	}
	return entries, nil
}

func suiteItem(a types.CustomAgent, c types.TenantSkillCatalogEntity, grant skillGrant, e *suiteEntry, action string) (SkillSuiteItem, error) {
	item := SkillSuiteItem{
		AgentID: a.ID, CatalogID: c.ID, Name: c.Name, BundleSHA256: e.pins[0].BundleSHA256, Execution: e.kind,
		Pins: e.pins, Selected: selectedSkill(a.Config, c.Name), Granted: grant.Execution == "prompt" || grant.Execution == "sandbox", RetainedBy: []string{},
	}
	src, err := parseSkillSources(grant.SuiteSources)
	if err != nil {
		return item, err
	}
	item.Manual = item.Selected && (src.Manual || len(src.IDs) == 0)
	mismatch := false
	for _, p := range e.pins {
		item.Collections = append(item.Collections, p.ID)
		mismatch = mismatch || p.BundleSHA256 != item.BundleSHA256
	}
	for _, id := range src.IDs {
		if !slices.Contains(item.Collections, id) {
			item.RetainedBy = append(item.RetainedBy, id)
		}
	}
	if action != "enable" && item.Granted {
		item.Execution = grant.Execution
	}
	switch {
	case mismatch || e.name != c.Name || item.Granted && (grant.Name != c.Name || grant.BundleSHA256 != item.BundleSHA256):
		item.Status = "conflict"
	case grant.Execution == "revoked":
		item.Status = "revoked"
	case action == "enable":
		src.Manual = item.Manual
		for _, id := range item.Collections {
			if !slices.Contains(src.IDs, id) {
				src.IDs = append(src.IDs, id)
			}
		}
		item.next = src.encode()
		switch {
		case c.BundleSHA256 != item.BundleSHA256 || item.Granted && e.kind != "" && grant.Execution != e.kind:
			item.Status = "conflict"
		case e.kind == "" || a.Config.AgentMode != "smart-reasoning" || a.ID == types.BuiltinSkillInstallerID:
			item.Status = "unavailable"
		case !item.Granted:
			item.Status = "enable"
		case !item.Selected:
			item.Status = "select"
		case item.next != grant.SuiteSources:
			item.Status = "attach"
		default:
			item.Status = "unchanged"
		}
	case len(item.RetainedBy) == len(src.IDs):
		item.Status = "retained"
	case len(item.RetainedBy) > 0 || item.Manual:
		item.Status = "detach"
		item.next = skillSources{Manual: item.Manual, IDs: item.RetainedBy}.encode()
	default:
		item.Status = action
	}
	return item, nil
}

// lockSuiteState uses the same agent -> catalog -> grant order as single-skill
// activation. The expected digest is a precondition, never an authority token.
func (s *TenantSkillService) lockSuiteState(ctx context.Context, tx *gorm.DB, tenant uint64, in SkillSuiteRequest, entries map[string]*suiteEntry, noScripts bool) (SkillSuitePlan, error) {
	var plan SkillSuitePlan
	locked := func() *gorm.DB { return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id = ?", tenant) }
	refs := slices.Clone(in.Collections)
	slices.SortFunc(refs, func(a, b SkillSuiteRef) int { return strings.Compare(a.ID, b.ID) })
	for _, ref := range refs {
		var row skillCollectionRow
		if err := locked().Where("id = ?", ref.ID).Find(&row).Error; err != nil {
			return plan, err
		}
		if row.ID == "" || row.Revision != ref.Revision {
			return plan, apperrors.NewConflictError("review current suite")
		}
	}
	var agents []types.CustomAgent
	if err := locked().Where("id IN ?", in.AgentIDs).Order("id").Find(&agents).Error; err != nil {
		return plan, err
	}
	if len(agents) != len(in.AgentIDs) {
		return plan, apperrors.NewNotFoundError("agent unavailable")
	}
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	var catalog []types.TenantSkillCatalogEntity
	if err := locked().Where("id IN ?", ids).Order("id").Find(&catalog).Error; err != nil {
		return plan, err
	}
	if len(catalog) != len(entries) {
		return plan, apperrors.NewConflictError("review suite membership")
	}
	var grants []skillGrant
	if err := locked().Where("agent_id IN ? AND catalog_id IN ?", in.AgentIDs, ids).Order("agent_id,catalog_id").Find(&grants).Error; err != nil {
		return plan, err
	}
	byID := map[[2]string]skillGrant{}
	for _, g := range grants {
		byID[[2]string{g.AgentID, g.CatalogID}] = g
	}
	names := map[string]int{}
	for _, c := range catalog {
		names[c.Name]++
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	if err := enc.Encode([]any{tenant, in.Action, grants}); err != nil {
		return plan, err
	}
	for _, a := range agents {
		if err := enc.Encode([]any{a.ID, a.UpdatedAt, a.Config.SandboxConfigID, a.Config.SkillsSelectionMode, a.Config.SelectedSkills}); err != nil {
			return plan, err
		}
		// "all" matches even a newly registered, never-authorized prompt by
		// name. Project the same approved grants and eligible legacy installs
		// used when narrowing "all". Keep the actual mode unchanged on disk.
		all := a.Config.SkillsSelectionMode == "all"
		if all {
			selected, err := explicitSkillNames(ctx, tx, a)
			if err != nil {
				return plan, err
			}
			a.Config.SkillsSelectionMode = "selected"
			a.Config.SelectedSkills = selected
		}
		for _, c := range catalog {
			item, err := suiteItem(a, c, byID[[2]string{a.ID, c.ID}], entries[c.ID], in.Action)
			if err != nil {
				return plan, err
			}
			if names[c.Name] > 1 {
				item.Status = "conflict"
			}
			// A same-name legacy install cannot prove approval of a prompt.
			// Preserve it rather than masking it with a new grant.
			if all && item.Selected && !item.Granted && item.Execution == "prompt" && item.Status == "enable" {
				item.Status = "conflict"
			}
			if in.Action == "enable" && item.Execution == "sandbox" && item.Status != "conflict" && item.Status != "revoked" &&
				(noScripts || !hasNamedSandboxConfig(a.Config.SandboxConfigID) || !s.installedSkillApproved(ctx, tx, a, &c)) {
				item.Status = "unavailable"
			}
			plan.Items = append(plan.Items, item)
		}
	}
	if err := enc.Encode(plan.Items); err != nil {
		return plan, err
	}
	plan.Expected = hex.EncodeToString(h.Sum(nil))
	return plan, nil
}

func (s *TenantSkillService) applySuiteItem(ctx context.Context, tx *gorm.DB, tenant uint64, item SkillSuiteItem) error {
	if item.Status != "attach" && item.Status != "detach" {
		var agent types.CustomAgent
		if err := tx.Where("tenant_id = ? AND id = ?", tenant, item.AgentID).Take(&agent).Error; err != nil {
			return err
		}
		// Re-read the selection after each successful sibling so this update
		// preserves earlier choices and still enforces the per-agent limit.
		batch := SkillGrantBatch{Action: item.Status, AgentIDs: []string{item.AgentID}, Skills: []SkillGrantItem{{item.CatalogID, item.BundleSHA256}}}
		kinds := map[string]string{}
		if item.Status == "enable" || item.Status == "select" {
			kinds[item.CatalogID] = item.Execution
		}
		if err := s.applySkillActivation(ctx, tx, tenant, []types.CustomAgent{agent}, batch, kinds); err != nil {
			return err
		}
	}
	now := s.clock()
	res := tx.Model(&skillGrant{}).Where("tenant_id = ? AND agent_id = ? AND catalog_id = ? AND bundle_sha256 = ?", tenant, item.AgentID, item.CatalogID, item.BundleSHA256).
		Updates(map[string]any{"suite_sources": item.next, "updated_at": now()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return apperrors.NewConflictError("skill grant changed")
	}
	return nil
}

// SkillSuites previews or applies reviewed pins. A request with an unknown
// response is reconciled by previewing again, never by replaying a write.
func (s *TenantSkillService) SkillSuites(ctx context.Context, tenant uint64, in SkillSuiteRequest, apply bool) (*SkillSuitePlan, error) {
	if tenant == 0 || !canActivateSkills(ctx, tenant) {
		return nil, apperrors.NewForbiddenError("workspace administration required")
	}
	if apply && len(in.Expected) != 64 {
		return nil, apperrors.NewBadRequestError("preview required")
	}
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return nil, apperrors.NewInternalServerError("skill suites unavailable")
	}
	entries, err := s.suiteEntries(ctx, db, tenant, in)
	if err != nil {
		return nil, err
	}
	noScripts := false
	for _, e := range entries {
		if e.kind == "sandbox" {
			noScripts = workspaceScriptsDisabled(ctx, s.sandboxPolicy, tenant)
			break
		}
	}
	var plan SkillSuitePlan
	err = db.Transaction(func(tx *gorm.DB) error {
		var err error
		plan, err = s.lockSuiteState(ctx, tx, tenant, in, entries, noScripts)
		if err != nil || !apply {
			return err
		}
		if in.Expected != plan.Expected {
			return apperrors.NewConflictError("skill suite changed; preview again")
		}
		for i, item := range plan.Items {
			switch item.Status {
			case "enable", "select", "attach", "detach", "disable", "deselect":
				// Each item uses a savepoint. A failed grant cannot leave a selection
				// behind, nor roll back a successful sibling in the reviewed request.
				err := tx.Transaction(func(inner *gorm.DB) error { return s.applySuiteItem(ctx, inner, tenant, item) })
				if err != nil {
					plan.Items[i].Status = "failed"
				} else {
					plan.Items[i].Status = "applied"
				}
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	return &plan, nil
}
