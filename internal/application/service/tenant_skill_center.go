package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func skillCenterDB(ctx context.Context, repo repository.TenantSkillRepository) *gorm.DB {
	if db := repository.GormDB(repo); db != nil {
		return db.WithContext(ctx)
	}
	return nil
}

type skillVersion struct {
	Execution                                                              string
	TenantID                                                               uint64
	CatalogID, BundleSHA256, BundleRef, Version, Description, Instructions string
	CreatedAt                                                              time.Time
}

func (skillVersion) TableName() string { return "octo_skill_versions" }

func skillSnapshot(c *types.TenantSkillCatalogEntity) skillVersion {
	return skillVersion{TenantID: c.TenantID, CatalogID: c.ID, BundleSHA256: c.BundleSHA256, BundleRef: c.BundleRef, Version: c.Version, Description: c.Description, Instructions: c.Instructions, CreatedAt: c.UpdatedAt}
}

func (v skillVersion) save(tx *gorm.DB) error {
	if v.BundleRef == "" || v.BundleSHA256 == "" {
		return nil
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&v).Error
}

func lockedSkill(tx *gorm.DB, tenant uint64, id, expected string) (*types.TenantSkillCatalogEntity, error) {
	var c types.TenantSkillCatalogEntity
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id = ? AND id = ?", tenant, id).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, apperrors.NewNotFoundError("skill not found")
	}
	if err != nil {
		return nil, err
	}
	if c.BundleSHA256 != expected {
		return nil, apperrors.NewConflictError("skill version changed; review the current package")
	}
	return &c, nil
}

func (s *TenantSkillService) createSkillDefinition(ctx context.Context, c *types.TenantSkillCatalogEntity, b *SkillBundle) error {
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return s.skills.CreateCatalog(ctx, c)
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := repository.NewTenantSkillRepository(tx).CreateCatalog(ctx, c); err != nil {
			return err
		}
		v := skillSnapshot(c)
		v.Execution, _ = skillRequirements(b)
		return v.save(tx)
	})
}

func (s *TenantSkillService) replaceSkillDefinition(ctx context.Context, before types.TenantSkillCatalogEntity, next *types.TenantSkillCatalogEntity, b *SkillBundle) error {
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return s.skills.UpdateCatalog(ctx, next)
	}
	return db.Transaction(func(tx *gorm.DB) error {
		current, err := lockedSkill(tx, before.TenantID, before.ID, before.BundleSHA256)
		if err != nil {
			return err
		}
		if current.BundleRef != before.BundleRef {
			return apperrors.NewConflictError("skill storage changed")
		}
		if err = skillSnapshot(current).save(tx); err != nil {
			return err
		}
		v := skillSnapshot(next)
		v.Execution, _ = skillRequirements(b)
		if err = v.save(tx); err != nil {
			return err
		}
		return repository.NewTenantSkillRepository(tx).UpdateCatalog(ctx, next)
	})
}

func (s *TenantSkillService) retainedSkillRef(ctx context.Context, c *types.TenantSkillCatalogEntity, digest string) (string, error) {
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return "", nil
	}
	var v skillVersion
	err := db.Where("tenant_id = ? AND catalog_id = ? AND bundle_sha256 = ?", c.TenantID, c.ID, digest).Take(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, err = s.checkedSkillArchive(ctx, c.Name, v); err != nil {
		return "", err
	}
	return v.BundleRef, nil
}

func (s *TenantSkillService) retainedSkillArchive(ctx context.Context, tenant uint64, ref string) bool {
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return false
	}
	var n int64
	return db.Model(&skillVersion{}).Where("tenant_id = ? AND bundle_ref = ?", tenant, ref).Count(&n).Error != nil || n != 0
}

func (s *TenantSkillService) removeSkillDefinition(ctx context.Context, c *types.TenantSkillCatalogEntity) ([]string, error) {
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return nil, s.skills.DeleteCatalog(ctx, c.TenantID, c.ID)
	}
	var refs []string
	err := db.Transaction(func(tx *gorm.DB) error {
		if _, err := lockedSkill(tx, c.TenantID, c.ID, c.BundleSHA256); err != nil {
			return err
		}
		scope := func() *gorm.DB { return tx.Where("tenant_id = ? AND catalog_id = ?", c.TenantID, c.ID) }
		var n int64
		if err := scope().Model(&skillGrant{}).Where("execution <> ?", "revoked").Count(&n).Error; err != nil {
			return err
		}
		if n != 0 {
			return apperrors.NewConflictError("revoke the agent grants first")
		}
		if err := scope().Model(&skillVersion{}).Distinct().Pluck("bundle_ref", &refs).Error; err != nil {
			return err
		}
		if err := scope().Delete(&skillGrant{}).Error; err != nil {
			return err
		}
		if err := scope().Delete(&skillVersion{}).Error; err != nil {
			return err
		}
		return repository.NewTenantSkillRepository(tx).DeleteCatalog(ctx, c.TenantID, c.ID)
	})
	return refs, err
}

// SkillVersionView never exposes archive locators, instructions or credentials.
type SkillVersionView struct {
	Environments  []SkillRuntimeTarget      `json:"environments,omitempty"`
	Runtime       *skillruntime.Declaration `json:"runtime,omitempty"`
	Compatibility skillruntime.Decision     `json:"compatibility"`
	Version       string                    `json:"version"`
	BundleSHA256  string                    `json:"bundle_sha256"`
	Current       bool                      `json:"current"`
	Execution     string                    `json:"execution"`
	Dependencies  []string                  `json:"dependencies"`
}

func (s *TenantSkillService) checkedSkillArchive(ctx context.Context, name string, v skillVersion) (*SkillBundle, error) {
	raw, err := s.downloadSkillBundle(ctx, v.TenantID, &types.TenantSkillEntity{Name: name, BundleRef: v.BundleRef})
	if err != nil || !archiveMatchesSHA(raw, v.BundleSHA256) {
		return nil, apperrors.NewConflictError("skill archive is unavailable or changed")
	}
	bundle, err := ParseSkillBundle(raw)
	if err != nil || bundle.Name != name || bundle.Version != v.Version || bundle.Instructions != v.Instructions || bundle.Description != v.Description {
		return nil, apperrors.NewConflictError("skill manifest mismatch")
	}
	return bundle, nil
}

// Only an independent SKILL.md can use the instruction-only path. Other
// files, declared tool/runtime needs and repaired metadata require the
// existing installer and its dependency verification report.
func skillRequirements(b *SkillBundle) (string, []string) {
	deps := []string{}
	if len(b.Files) != 1 {
		deps = append(deps, "bundle_files")
	}
	body := strings.ToLower(b.Instructions)
	if strings.Contains(body, "scripts/") || strings.Contains(body, "shell_exec") || strings.Contains(body, "execute_skill_script") {
		deps = append(deps, "script_runtime")
	}
	for _, p := range []string{"requirements.txt", "pyproject.toml", "package.json", "go.mod", "Cargo.toml"} {
		if _, ok := b.Files[p]; ok {
			deps = append(deps, p)
		}
	}
	raw := strings.TrimSpace(strings.TrimPrefix(string(b.Files["SKILL.md"]), "\ufeff"))
	lines := strings.Split(raw, "\n")
	var header map[string]any
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			_, _ = skills.UnmarshalSkillFrontmatter(strings.Join(lines[1:i], "\n"), &header)
			break
		}
	}
	if header == nil || b.FrontmatterRepaired {
		deps = append(deps, "manifest_review")
	}
	for _, key := range []string{"dependencies", "requires", "compatibility", "allowed-tools", "allowed_tools", "scripts", "env", "tools", "mcp", "metadata"} {
		if _, ok := header[key]; ok {
			deps = append(deps, key)
		}
	}
	if len(deps) > 0 {
		return "sandbox", deps
	}
	return "prompt", deps
}

// SkillVersions lists the current package first and marks missing or altered archives as unavailable.
func (s *TenantSkillService) SkillVersions(ctx context.Context, tenant uint64, id string) ([]SkillVersionView, error) {
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return nil, apperrors.NewInternalServerError("skill history unavailable")
	}
	c, err := s.skills.GetCatalog(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, apperrors.NewNotFoundError("skill not found")
	}
	var versions []skillVersion
	if err = db.Where("tenant_id = ? AND catalog_id = ? AND bundle_sha256 <> ?", tenant, id, c.BundleSHA256).Order("created_at DESC").Find(&versions).Error; err != nil {
		return nil, err
	}
	versions = slices.Insert(versions, 0, skillSnapshot(c))
	targets, err := s.skillRuntimeTargets(ctx, tenant, c)
	if err != nil {
		return nil, err
	}
	out := make([]SkillVersionView, 0, len(versions))
	for i, v := range versions {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		view := SkillVersionView{Version: v.Version, BundleSHA256: v.BundleSHA256, Current: i == 0, Execution: "unavailable", Dependencies: []string{}}
		view.Compatibility = skillruntime.Decision{Status: "untested", Reason: "unavailable"}
		if b, e := s.checkedSkillArchive(ctx, c.Name, v); e == nil {
			view.Runtime = b.Runtime
			for _, env := range targets[b.SHA256] {
				var evidence *skillruntime.Evidence
				if b.Runtime != nil {
					observe := s.runtimeObservation
					if observe == nil {
						observe = s.officeObservation
					}
					env.Platform, env.Capabilities, evidence = observe(ctx, env, b.SHA256, b.Runtime.CheckID)
				}
				decision := skillruntime.Evaluate(b.Runtime, b.SHA256, env, evidence, skillruntime.Access{Read: true})
				view.Environments = append(view.Environments, SkillRuntimeTarget{ConfigID: env.ConfigID, Channel: env.Channel, Compatibility: decision})
			}
			view.Compatibility = skillruntime.Evaluate(b.Runtime, b.SHA256, skillruntime.Environment{}, nil, skillruntime.Access{Read: true})
			view.Execution, view.Dependencies = skillRequirements(b)
		}
		out = append(out, view)
	}
	return out, nil
}

// RollbackSkill restores a verified catalog package if the current digest still
// matches the one reviewed by the administrator. Existing installations stay pinned.
func (s *TenantSkillService) RollbackSkill(ctx context.Context, tenant uint64, id, digest, expected string) error {
	if len(digest) != 64 || len(expected) != 64 || digest == expected {
		return apperrors.NewBadRequestError("two distinct skill digests required")
	}
	before, err := s.skills.GetCatalog(ctx, tenant, id)
	if err != nil {
		return err
	}
	if before == nil || before.BundleSHA256 != expected {
		return apperrors.NewConflictError("skill version changed")
	}
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return apperrors.NewInternalServerError("skill history unavailable")
	}
	var v skillVersion
	if err = db.Where("tenant_id = ? AND catalog_id = ? AND bundle_sha256 = ?", tenant, id, digest).Take(&v).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return apperrors.NewNotFoundError("skill version not found")
		}
		return err
	}
	b, err := s.checkedSkillArchive(ctx, before.Name, v)
	if err != nil {
		return err
	}
	next := *before
	next.Version, next.Description, next.Instructions = v.Version, v.Description, v.Instructions
	next.BundleRef, next.BundleSHA256 = v.BundleRef, digest
	if _, err = s.pinReplacedCatalogBundle(ctx, tenant, &next, catalogBundleReplacement{oldRef: before.BundleRef, oldSHA: expected}); err != nil {
		return err
	}
	return s.replaceSkillDefinition(ctx, *before, &next, b)
}
