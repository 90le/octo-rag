package service

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (b SkillGrantBatch) changesSelection() bool {
	switch b.Action {
	case "enable", "select", "disable", "deselect":
		return true
	}
	return false
}

// Both catalog approval and agent editing are required. Check the authenticated
// caller even if a resource lookup has switched the execution tenant.
func canActivateSkills(ctx context.Context, tenant uint64) bool {
	caller := types.CallerFromContext(ctx)
	current, _ := types.TenantIDFromContext(ctx)
	if current != tenant || caller.TenantID != tenant {
		return false
	}
	if scope, ok := types.TenantAPIKeyScopeFromContext(ctx); ok {
		return scope.FullAccess
	}
	return caller.Role.HasPermission(types.TenantRoleAdmin)
}

func skillEnvironmentReady(row *types.TenantSkillEntity) bool {
	for _, env := range row.Envs {
		if env.Required && env.Value == "" {
			return false
		}
	}
	return true
}

// A collection can repeat a reviewed approval but must never replace a newer
// version or revive a tombstone. Explicit individual enable owns that decision.
func insertReviewedSkillGrant(tx *gorm.DB, row skillGrant) error {
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil || res.RowsAffected == 1 {
		return res.Error
	}
	var count int64
	if err := tx.Model(&skillGrant{}).
		Where("tenant_id = ? AND agent_id = ? AND catalog_id = ?", row.TenantID, row.AgentID, row.CatalogID).
		Where("bundle_sha256 = ? AND execution = ? AND name = ?", row.BundleSHA256, row.Execution, row.Name).
		Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return apperrors.NewConflictError("skill grant changed; review the agent's existing approval")
	}
	return nil
}

// The caller has locked the target agents in ID order. Lock catalog entries in
// the same order as legacy grant batches. Revocation never requires an archive
// download, a usable environment or the latest catalog digest.
func (s *TenantSkillService) applySkillActivation(
	ctx context.Context, tx *gorm.DB, tenant uint64, agents []types.CustomAgent, batch SkillGrantBatch, kinds map[string]string,
) error {
	adding := batch.Action == "enable" || batch.Action == "select"
	if adding {
		for _, a := range agents {
			if a.Config.AgentMode != "smart-reasoning" || a.ID == types.BuiltinSkillInstallerID {
				return apperrors.NewBadRequestError("select a reasoning agent")
			}
		}
	}
	now := s.clock()
	names := make([]string, 0, len(batch.Skills))
	for _, item := range batch.Skills {
		var c types.TenantSkillCatalogEntity
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND id = ?", tenant, item.ID).Find(&c).Error; err != nil {
			return err
		}
		if c.ID == "" || batch.Action == "enable" && item.BundleSHA256 != c.BundleSHA256 {
			return apperrors.NewConflictError("review the current skill version")
		}
		if batch.Action == "enable" {
			if err := skillSnapshot(&c).save(tx); err != nil {
				return err
			}
		}
		names = append(names, c.Name)
		for _, a := range agents {
			row := skillGrant{
				TenantID: tenant, AgentID: a.ID, CatalogID: c.ID, Name: c.Name,
				BundleSHA256: item.BundleSHA256, Execution: kinds[c.ID], UpdatedAt: now(),
			}
			if err := changeReviewedGrant(tx, row, batch.Action); err != nil {
				return err
			}
			if row.Execution == "sandbox" {
				c.BundleSHA256 = item.BundleSHA256
				if !hasNamedSandboxConfig(a.Config.SandboxConfigID) || !s.installedSkillApproved(ctx, tx, a, &c) {
					return apperrors.NewValidationError("script requires the verified sandbox installation and dependencies").
						WithDetails(map[string]string{"reason": "skill_environment_unavailable"})
				}
			}
		}
	}
	for _, a := range agents {
		if err := updateSkillSelection(ctx, tx, a, names, adding); err != nil {
			return err
		}
	}
	return nil
}

func changeReviewedGrant(tx *gorm.DB, row skillGrant, action string) error {
	query := tx.Model(&skillGrant{}).
		Where("tenant_id = ? AND agent_id = ? AND catalog_id = ?", row.TenantID, row.AgentID, row.CatalogID)
	var old skillGrant
	if err := query.Session(&gorm.Session{}).Clauses(clause.Locking{Strength: "UPDATE"}).Find(&old).Error; err != nil {
		return err
	}
	if action == "enable" && old.CatalogID == "" {
		return tx.Create(&row).Error
	}
	if action == "enable" && old.Execution == "revoked" {
		return query.Updates(map[string]any{
			"execution": row.Execution, "name": row.Name,
			"bundle_sha256": row.BundleSHA256, "updated_at": row.UpdatedAt, "suite_sources": "",
		}).Error
	}
	if old.Name != row.Name || old.BundleSHA256 != row.BundleSHA256 ||
		(row.Execution != "" && old.Execution != row.Execution) || (action == "deselect" && old.Execution == "revoked") {
		return apperrors.NewConflictError("skill grant changed; review the approved version")
	}
	// Selecting an existing grant must not create or refresh it. A concurrent
	// revoke therefore wins over a stale editor's select request.
	if action == "disable" && old.Execution != "revoked" {
		return query.Updates(map[string]any{"execution": "revoked", "updated_at": row.UpdatedAt, "suite_sources": ""}).Error
	}
	if old.SuiteSources != "" {
		// A direct selection also belongs to the user. Suite operations replace
		// this value with their reviewed provenance in the same transaction.
		sources, err := parseSkillSources(old.SuiteSources)
		if err != nil {
			return err
		}
		raw := ""
		if action != "deselect" {
			sources.Manual = true
			raw = sources.encode()
		}
		return query.Updates(map[string]any{"suite_sources": raw, "updated_at": row.UpdatedAt}).Error
	}
	return nil
}

// Narrow legacy "all" to the remaining explicit approvals and eligible legacy
// installs. Never expand a disabled agent's stale selected_skills list.
func explicitSkillNames(ctx context.Context, tx *gorm.DB, a types.CustomAgent) ([]string, error) {
	var names []string
	if err := tx.Model(&skillGrant{}).Where("tenant_id = ? AND agent_id = ? AND execution <> ?", a.TenantID, a.ID, "revoked").
		Pluck("name", &names).Error; err != nil {
		return nil, err
	}
	if id := a.Config.SandboxConfigID; hasNamedSandboxConfig(id) {
		repo := repository.NewTenantSkillRepository(tx)
		rows, err := repo.ListSkillsByConfig(ctx, a.TenantID, id)
		if err != nil {
			return nil, err
		}
		visible, err := filterSkillGrants(ctx, repo, a.TenantID, a.ID, rows)
		if err != nil {
			return nil, err
		}
		for _, row := range visible {
			names = append(names, row.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func updateSkillSelection(ctx context.Context, tx *gorm.DB, a types.CustomAgent, names []string, adding bool) error {
	mode := a.Config.SkillsSelectionMode
	selected := slices.Clone(a.Config.SelectedSkills)
	if adding {
		if mode == "all" {
			return nil
		}
		if mode != "selected" {
			selected = nil
		}
		for _, name := range names {
			if !slices.Contains(selected, name) {
				if len(selected) >= 50 {
					return apperrors.NewBadRequestError("select at most 50 skills")
				}
				selected = append(selected, name)
			}
		}
		mode = "selected"
	} else {
		if mode == "all" {
			var err error
			selected, err = explicitSkillNames(ctx, tx, a)
			if err != nil {
				return err
			}
			mode = "selected"
		}
		selected = slices.DeleteFunc(selected, func(name string) bool { return slices.Contains(names, name) })
		if mode == "selected" && len(selected) == 0 {
			mode = "none"
		}
	}
	if mode == a.Config.SkillsSelectionMode && slices.Equal(selected, a.Config.SelectedSkills) {
		return nil
	}
	// Keep unknown configuration fields intact during rolling upgrades.
	patch, err := json.Marshal(map[string]any{"skills_selection_mode": mode, "selected_skills": selected})
	if err != nil {
		return err
	}
	expr := gorm.Expr("config::jsonb || ?::jsonb", string(patch))
	if tx.Name() == "sqlite" {
		expr = gorm.Expr("json_patch(CAST(config AS TEXT), ?)", string(patch))
	}
	res := tx.Model(&types.CustomAgent{}).Where("tenant_id = ? AND id = ?", a.TenantID, a.ID).Update("config", expr)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return apperrors.NewConflictError("agent selection changed")
	}
	return nil
}
