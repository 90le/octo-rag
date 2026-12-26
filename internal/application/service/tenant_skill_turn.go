package service

import (
	"context"
	"errors"
	"slices"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// An approval can only restrict a previously selected executable skill.
func filterSkillGrants(ctx context.Context, repo repository.TenantSkillRepository, tenant uint64, agent string, rows []*types.TenantSkillEntity) ([]*types.TenantSkillEntity, error) {
	db := skillCenterDB(ctx, repo)
	if db == nil || agent == "" || len(rows) == 0 {
		return rows, nil
	}
	var grants []skillGrant
	if err := db.Where("tenant_id = ? AND agent_id = ?", tenant, agent).Find(&grants).Error; err != nil {
		return nil, err
	}
	byName := map[string]skillGrant{}
	var current types.CustomAgent
	var checkSelection bool
	for _, g := range grants {
		byName[g.Name] = g
		checkSelection = checkSelection || g.Execution == "sandbox"
	}
	// An administrator can withdraw selection while retaining the approval.
	// The turn's cached list must not keep such a script executable.
	if checkSelection {
		if err := db.Select("config").Where("tenant_id = ? AND id = ?", tenant, agent).Find(&current).Error; err != nil {
			return nil, err
		}
	}
	// Before this migration, an image install and an agent selection were
	// sufficient. Preserve exactly those images. Newly recorded packages
	// always need an explicit approval, including for legacy "all" agents.
	var versions []skillVersion
	if err := db.Select("catalog_id,bundle_sha256").Where("tenant_id = ? AND execution <> ''", tenant).Find(&versions).Error; err != nil {
		return nil, err
	}
	managed := map[[2]string]bool{}
	for _, v := range versions {
		managed[[2]string{v.CatalogID, v.BundleSHA256}] = true
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row *types.TenantSkillEntity) bool {
		if row == nil || row.TenantID != tenant {
			return true
		}
		g, ok := byName[row.Name]
		if !ok {
			return managed[[2]string{row.CatalogID, row.BundleSHA256}]
		}
		return g.Execution != "sandbox" || g.CatalogID != row.CatalogID || g.BundleSHA256 != row.BundleSHA256 ||
			current.Config.AgentMode != "smart-reasoning" || !selectedSkill(current.Config, row.Name)
	}), nil
}

type skillTurnGuard func() bool

// Attach the read-only source only to this engine. Do not inherit a
// parent's extra grants in a delegated engine or expose shared workspaces.
func (s *sessionService) skillEngineContext(ctx context.Context, a *types.CustomAgent, cfg *types.AgentConfig, allowPrompts bool) context.Context {
	db := skillCenterDB(ctx, s.tenantSkillRepo)
	tenant, _ := types.TenantIDFromContext(ctx)
	if db == nil || a == nil || cfg == nil || tenant == 0 || a.ID == "" || agentSandboxBlocked(ctx) {
		return ctx
	}
	if len(cfg.TenantSkills) > 0 && cfg.TenantSkills[0] != nil {
		originals := slices.Clone(cfg.TenantSkills)
		owner := originals[0].TenantID
		current := func() ([]*types.TenantSkillEntity, error) {
			return filterSkillGrants(ctx, s.tenantSkillRepo, owner, a.ID, originals)
		}
		filtered, err := current()
		if err != nil {
			filtered = nil
		}
		cfg.TenantSkills = filtered
		if len(filtered) == 0 && !types.HasIMKnowledgeScope(ctx) {
			cfg.SkillsEnabled = false
		}
		ctx = withServiceTurnState(ctx, func(s *serviceTurnState) {
			s.skillTurnGuard = skillTurnGuard(func() bool {
				fresh, err := current()
				return err == nil && slices.Equal(filtered, fresh)
			})
		})
	}
	if !allowPrompts || a.TenantID != tenant || cfg.SharedAgentReadOnly || cfg.SkillInstallMode() || (a.Config.SkillsSelectionMode != "all" && a.Config.SkillsSelectionMode != "selected") {
		return ctx
	}
	source := &approvedInstructions{db: db, tenant: tenant, agent: a.ID, native: skills.InstructionSourceFromContext(ctx)}
	var initial []skillGrant
	if source.query().Find(&initial).Error != nil {
		if !types.HasIMKnowledgeScope(ctx) {
			cfg.SkillsEnabled = false
		}
		return ctx
	}
	source.byName = map[string]skillGrant{}
	for _, g := range initial {
		if selectedSkill(a.Config, g.Name) {
			source.byName[g.Name] = g
		}
	}
	// An instruction-only selection must not grant shell access, even if a
	// different executable skill exists in the session's pinned image.
	if !types.HasIMKnowledgeScope(ctx) && (len(source.byName) > 0 || a.Config.SkillsSelectionMode == "selected") && !slices.ContainsFunc(cfg.TenantSkills, func(r *types.TenantSkillEntity) bool {
		return r != nil && selectedSkill(a.Config, r.Name)
	}) {
		cfg.SkillsEnabled = false
	}
	if len(source.byName) == 0 {
		return ctx
	}
	return skills.WithInstructionSource(ctx, source)
}

type approvedInstructions struct {
	db     *gorm.DB
	tenant uint64
	agent  string
	byName map[string]skillGrant
	native skills.SkillSource
}

func (*approvedInstructions) LiveInstructionGrants() {}

func (s *approvedInstructions) query() *gorm.DB {
	return s.db.Model(&skillGrant{}).Where("tenant_id = ? AND agent_id = ? AND execution = ?", s.tenant, s.agent, "prompt")
}

var errUnapprovedInstruction = errors.New("skill instruction unavailable")

func (s *approvedInstructions) liveConfig() (types.CustomAgentConfig, error) {
	var a types.CustomAgent
	err := s.db.Select("config").Where("tenant_id = ? AND id = ?", s.tenant, s.agent).Take(&a).Error
	if err != nil || a.Config.AgentMode != "smart-reasoning" {
		return types.CustomAgentConfig{}, errUnapprovedInstruction
	}
	return a.Config, nil
}

func (s *approvedInstructions) lookup(name string) (*skills.Skill, error) {
	cfg, err := s.liveConfig()
	if err != nil || !selectedSkill(cfg, name) {
		return nil, errUnapprovedInstruction
	}
	g := s.byName[name]
	var row skillVersion
	err = s.db.Table("octo_skill_versions v").Select("v.description,v.instructions").
		Joins("JOIN octo_skill_grants g ON g.tenant_id=v.tenant_id AND g.catalog_id=v.catalog_id AND g.bundle_sha256=v.bundle_sha256").
		Joins("JOIN tenant_skill_catalog c ON c.tenant_id=g.tenant_id AND c.id=g.catalog_id AND c.deleted_at IS NULL").
		Joins("JOIN custom_agents a ON a.tenant_id=g.tenant_id AND a.id=g.agent_id AND a.deleted_at IS NULL").
		Where("g.tenant_id=? AND g.agent_id=? AND g.catalog_id=? AND g.name=? AND g.bundle_sha256=? AND g.execution='prompt'", s.tenant, s.agent, g.CatalogID, name, g.BundleSHA256).Take(&row).Error
	if err != nil {
		return nil, errUnapprovedInstruction
	}
	return &skills.Skill{Name: name, Description: row.Description, Instructions: row.Instructions, Loaded: true}, nil
}

func (s *approvedInstructions) DiscoverSkills() ([]*skills.SkillMetadata, error) {
	var items []*skills.SkillMetadata
	var err error
	if s.native != nil {
		items, err = s.native.DiscoverSkills()
		if err != nil {
			return nil, err
		}
	}
	cfg, err := s.liveConfig()
	if err != nil {
		return items, nil
	}
	var rows []struct{ Name, Description, BundleSHA256 string }
	err = s.db.Table("octo_skill_grants g").Select("g.name,v.description,g.bundle_sha256").
		Joins("JOIN octo_skill_versions v ON g.tenant_id=v.tenant_id AND g.catalog_id=v.catalog_id AND g.bundle_sha256=v.bundle_sha256").
		Joins("JOIN tenant_skill_catalog c ON c.tenant_id=g.tenant_id AND c.id=g.catalog_id AND c.deleted_at IS NULL").
		Joins("JOIN custom_agents a ON a.tenant_id=g.tenant_id AND a.id=g.agent_id AND a.deleted_at IS NULL").
		Where("g.tenant_id=? AND g.agent_id=? AND g.execution='prompt'", s.tenant, s.agent).Order("g.name").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if g, ok := s.byName[row.Name]; ok && g.BundleSHA256 == row.BundleSHA256 && selectedSkill(cfg, row.Name) {
			items = append(items, &skills.SkillMetadata{Name: row.Name, Description: row.Description})
		}
	}
	return items, nil
}

func (s *approvedInstructions) LoadSkillInstructions(name string) (*skills.Skill, error) {
	if _, ok := s.byName[name]; !ok && s.native != nil {
		return s.native.LoadSkillInstructions(name)
	}
	return s.lookup(name)
}

func (s *approvedInstructions) LoadSkillFile(name, path string) (*skills.SkillFile, error) {
	if _, ok := s.byName[name]; !ok && s.native != nil {
		return s.native.LoadSkillFile(name, path)
	}
	if path != "SKILL.md" {
		return nil, errUnapprovedInstruction
	}
	skill, err := s.lookup(name)
	if err != nil {
		return nil, err
	}
	return &skills.SkillFile{Name: path, Content: skill.Instructions}, nil
}

func (s *approvedInstructions) ListSkillFiles(name string) ([]string, error) {
	if _, ok := s.byName[name]; !ok && s.native != nil {
		return s.native.ListSkillFiles(name)
	}
	if _, err := s.lookup(name); err != nil {
		return nil, err
	}
	return []string{"SKILL.md"}, nil
}

func (s *approvedInstructions) GetSkillBasePath(string) (string, error) {
	return "", errUnapprovedInstruction
}
