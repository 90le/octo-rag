package service

import (
	"context"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type skillGrant struct {
	SuiteSources                                      string
	TenantID                                          uint64
	AgentID, CatalogID, BundleSHA256, Execution, Name string
	UpdatedAt                                         time.Time
}

func (skillGrant) TableName() string { return "octo_skill_grants" }

// SkillGrantView reports an agent's approved package, selection and runtime readiness.
type SkillGrantView struct {
	Name         string `json:"name"`
	Selected     bool   `json:"selected"`
	Active       bool   `json:"active"`
	CatalogID    string `json:"catalog_id"`
	AgentID      string `json:"agent_id"`
	BundleSHA256 string `json:"bundle_sha256"`
	Execution    string `json:"execution"`
}

// SkillGrantItem identifies the exact catalog package reviewed for a batch change.
type SkillGrantItem struct {
	ID           string `json:"id"`
	BundleSHA256 string `json:"bundle_sha256"`
}

// SkillGrantBatch contains a concrete snapshot, never a dynamic template
// or a reference whose membership could expand after review.
type SkillGrantBatch struct {
	AgentIDs []string         `json:"agent_ids"`
	Skills   []SkillGrantItem `json:"skills"`
	Action   string           `json:"action"`
	// CopyFromAgentID turns a grant into an insert-only copy of a reviewed subset.
	CopyFromAgentID string `json:"copy_from_agent_id,omitempty"`
	fromCollection  bool
}

// SkillGrants lists non-revoked approvals for a catalog entry or an agent in this workspace.
func (s *TenantSkillService) SkillGrants(ctx context.Context, tenant uint64, id, agent string) ([]SkillGrantView, error) {
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return nil, apperrors.NewInternalServerError("skill grants unavailable")
	}
	out := []SkillGrantView{}
	if id != "" {
		db = db.Where("catalog_id = ?", id)
	} else if agent != "" {
		db = db.Where("agent_id = ?", agent)
	} else {
		return nil, apperrors.NewBadRequestError("agent_id required")
	}
	err := db.Model(&skillGrant{}).Select("name,agent_id,catalog_id,bundle_sha256,execution").Where("tenant_id = ? AND execution <> ?", tenant, "revoked").Order("agent_id,catalog_id").Find(&out).Error
	if err != nil || len(out) == 0 {
		return out, err
	}
	var agents []types.CustomAgent
	db = skillCenterDB(ctx, s.skills)
	q := db.Where("tenant_id = ?", tenant)
	if agent != "" && id == "" {
		q = q.Where("id = ?", agent)
	}
	if err = q.Select("id,config").Find(&agents).Error; err != nil {
		return nil, err
	}
	configs := map[string]types.CustomAgentConfig{}
	for _, a := range agents {
		configs[a.ID] = a.Config
	}
	images := map[string][]*types.TenantSkillEntity{}
	var scriptsChecked, scriptsDisabled bool
	for i, row := range out {
		cfg := configs[row.AgentID]
		out[i].Selected = selectedSkill(cfg, row.Name)
		if !out[i].Selected || cfg.AgentMode != "smart-reasoning" {
			continue
		}
		if row.Execution == "prompt" {
			out[i].Active = true
			continue
		}
		if !scriptsChecked {
			scriptsDisabled = workspaceScriptsDisabled(ctx, s.sandboxPolicy, tenant)
			scriptsChecked = true
		}
		if scriptsDisabled || !hasNamedSandboxConfig(cfg.SandboxConfigID) {
			continue
		}
		if _, ok := images[cfg.SandboxConfigID]; !ok {
			images[cfg.SandboxConfigID] = effectiveTenantSkills(ctx, repository.NewTenantSandboxConfigRepository(db), s.skills, tenant, cfg.SandboxConfigID)
		}
		out[i].Active = slices.ContainsFunc(images[cfg.SandboxConfigID], func(r *types.TenantSkillEntity) bool {
			return r.CatalogID == row.CatalogID && r.BundleSHA256 == row.BundleSHA256 && r.Name == row.Name && skillEnvironmentReady(r)
		})
	}
	return out, nil
}

func selectedSkill(cfg types.CustomAgentConfig, name string) bool {
	return cfg.SkillsSelectionMode == "all" || cfg.SkillsSelectionMode == "selected" && slices.Contains(cfg.SelectedSkills, name)
}

func (b SkillGrantBatch) valid() bool {
	if b.Action != "grant" && b.Action != "revoke" && !b.changesSelection() {
		return false
	}
	if len(b.AgentIDs) == 0 || len(b.AgentIDs) > 50 || len(b.Skills) == 0 || len(b.Skills) > 50 || len(b.AgentIDs)*len(b.Skills) > 250 {
		return false
	}
	valid := func(id string) bool { return id != "" && len(id) <= 36 && strings.TrimSpace(id) == id }
	seen := map[string]bool{}
	for _, id := range b.AgentIDs {
		if !valid(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	if source := b.CopyFromAgentID; source != "" && (b.Action != "grant" || !valid(source) || seen[source]) {
		return false
	}
	clear(seen)
	for _, item := range b.Skills {
		_, err := hex.DecodeString(item.BundleSHA256)
		if !valid(item.ID) || seen[item.ID] || err != nil || len(item.BundleSHA256) != 64 {
			return false
		}
		seen[item.ID] = true
	}
	return true
}

// ChangeSkillGrants applies the reviewed batch atomically. Legacy grant/revoke
// leave selections untouched. No action installs or runs a package.
func (s *TenantSkillService) ChangeSkillGrants(ctx context.Context, tenant uint64, b SkillGrantBatch) error {
	if !b.valid() || tenant == 0 {
		return apperrors.NewBadRequestError("invalid skill approval snapshot")
	}
	if b.changesSelection() && !canActivateSkills(ctx, tenant) {
		return apperrors.NewForbiddenError("skill activation requires workspace administration")
	}
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return apperrors.NewInternalServerError("skill grants unavailable")
	}
	// Validate actual stored bytes before taking locks; recheck the catalog
	// identity under the lock. Never execute a script or install dependencies.
	kinds := map[string]string{}
	if b.Action == "grant" || b.Action == "enable" || b.Action == "select" {
		for _, item := range b.Skills {
			c, err := s.skills.GetCatalog(ctx, tenant, item.ID)
			if err != nil {
				return err
			}
			if c == nil || c.BundleSHA256 != item.BundleSHA256 && b.Action != "select" {
				return apperrors.NewConflictError("review the current skill version")
			}
			v := skillSnapshot(c)
			if c.BundleSHA256 != item.BundleSHA256 {
				// Only an existing grant can select an archived version.
				v = skillVersion{}
				if err = db.Where("tenant_id = ? AND catalog_id = ? AND bundle_sha256 = ?", tenant, item.ID, item.BundleSHA256).Find(&v).Error; err != nil {
					return err
				}
				if v.BundleSHA256 != item.BundleSHA256 {
					return apperrors.NewConflictError("review the approved skill version")
				}
			}
			bundle, err := s.checkedSkillArchive(ctx, c.Name, v)
			if err != nil {
				return err
			}
			kinds[c.ID], _ = skillRequirements(bundle)
			if b.changesSelection() && kinds[c.ID] == "sandbox" && workspaceScriptsDisabled(ctx, s.sandboxPolicy, tenant) {
				return apperrors.NewForbiddenError("workspace scripts disabled").WithDetails(map[string]string{"reason": "skill_scripts_disabled"})
			}
		}
	}
	b.Skills = slices.Clone(b.Skills)
	slices.SortFunc(b.Skills, func(a, b SkillGrantItem) int { return strings.Compare(a.ID, b.ID) })
	return db.Transaction(func(tx *gorm.DB) error {
		if b.Action == "revoke" {
			for _, item := range b.Skills {
				// A tombstone prevents a legacy "all" selection from undoing a
				// revocation and allows repeated identical revokes to be idempotent.
				res := tx.Model(&skillGrant{}).Where("tenant_id = ? AND agent_id IN ? AND catalog_id = ? AND bundle_sha256 = ?", tenant, b.AgentIDs, item.ID, item.BundleSHA256).Updates(map[string]any{"execution": "revoked", "updated_at": s.now(), "suite_sources": ""})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected != int64(len(b.AgentIDs)) {
					return apperrors.NewConflictError("skill grants changed")
				}
			}
			return nil
		}
		var agents []types.CustomAgent
		ids := b.AgentIDs
		if b.CopyFromAgentID != "" {
			ids = append(slices.Clone(ids), b.CopyFromAgentID)
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id = ? AND id IN ?", tenant, ids).Order("id").Find(&agents).Error; err != nil {
			return err
		}
		if len(agents) != len(ids) {
			return apperrors.NewNotFoundError("agent not found")
		}
		if b.changesSelection() {
			return s.applySkillActivation(ctx, tx, tenant, agents, b, kinds)
		}
		var source types.CustomAgent
		if b.CopyFromAgentID != "" {
			index := slices.IndexFunc(agents, func(a types.CustomAgent) bool { return a.ID == b.CopyFromAgentID })
			if index < 0 {
				return apperrors.NewNotFoundError("agent not found")
			}
			source = agents[index]
			agents = slices.Delete(agents, index, index+1)
		}
		for _, item := range b.Skills {
			c, err := lockedSkill(tx, tenant, item.ID, item.BundleSHA256)
			if err != nil {
				return err
			}
			if source.ID != "" {
				if err = s.checkSkillCopySource(ctx, tx, source, c, kinds[c.ID]); err != nil {
					return err
				}
			}
			if err = skillSnapshot(c).save(tx); err != nil {
				return err
			}
			for _, a := range agents {
				if a.Config.AgentMode != "smart-reasoning" || a.ID == types.BuiltinSkillInstallerID {
					return apperrors.NewBadRequestError("select a reasoning agent")
				}
				if kinds[c.ID] == "sandbox" && !s.installedSkillApproved(ctx, tx, a, c) {
					return apperrors.NewConflictError("script requires a sandbox with the verified installation")
				}
				row := skillGrant{TenantID: tenant, AgentID: a.ID, CatalogID: c.ID, BundleSHA256: c.BundleSHA256, Execution: kinds[c.ID], Name: c.Name, UpdatedAt: s.now()}
				if b.fromCollection {
					if err := insertReviewedSkillGrant(tx, row); err != nil {
						return err
					}
					continue
				}
				if source.ID != "" {
					// Only a successful insert can win the race. A previous grant,
					// including a revocation tombstone, aborts the entire batch.
					res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
					if res.Error != nil {
						return res.Error
					}
					if res.RowsAffected != 1 {
						return apperrors.NewConflictError("target already has a grant or revocation for this skill")
					}
					continue
				}
				if err = tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "tenant_id"}, {Name: "agent_id"}, {Name: "catalog_id"}}, DoUpdates: clause.AssignmentColumns([]string{"bundle_sha256", "execution", "updated_at", "name", "suite_sources"})}).Create(&row).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *TenantSkillService) checkSkillCopySource(ctx context.Context, tx *gorm.DB, source types.CustomAgent, c *types.TenantSkillCatalogEntity, kind string) error {
	var grants []skillGrant
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("tenant_id = ? AND agent_id = ? AND catalog_id = ?", c.TenantID, source.ID, c.ID).
		Find(&grants).Error
	if err != nil {
		return err
	}
	// A prompt may be explicitly approved as a template before selection.
	// Scripts additionally require a selected, usable source installation.
	if source.Config.AgentMode != "smart-reasoning" || source.ID == types.BuiltinSkillInstallerID ||
		len(grants) != 1 || grants[0].Execution != kind || grants[0].Name != c.Name || grants[0].BundleSHA256 != c.BundleSHA256 ||
		(kind == "sandbox" && (!selectedSkill(source.Config, c.Name) || !s.installedSkillApproved(ctx, tx, source, c))) {
		return apperrors.NewConflictError("source skill is no longer active at the reviewed version")
	}
	return nil
}

func (s *TenantSkillService) installedSkillApproved(ctx context.Context, tx *gorm.DB, a types.CustomAgent, c *types.TenantSkillCatalogEntity) bool {
	cfg := a.Config
	rows := effectiveTenantSkills(ctx, repository.NewTenantSandboxConfigRepository(tx), repository.NewTenantSkillRepository(tx), a.TenantID, cfg.SandboxConfigID)
	return slices.ContainsFunc(rows, func(row *types.TenantSkillEntity) bool {
		return row.CatalogID == c.ID && row.Name == c.Name && row.BundleSHA256 == c.BundleSHA256 && skillEnvironmentReady(row)
	})
}
