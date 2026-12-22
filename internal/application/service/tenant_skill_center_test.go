package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func skillCenterFixture(t *testing.T) (*installFixture, *gorm.DB, context.Context) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "skills.db")), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, db.AutoMigrate(&types.TenantSkillCatalogEntity{}, &types.CustomAgent{}, &types.TenantSkillEntity{}, &types.TenantSandboxConfigEntity{}))
	sql, err := os.ReadFile("../../../migrations/sqlite/000089_octo_skill_center.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(sql)).Error)
	colSQL, err := os.ReadFile("../../../migrations/sqlite/000094_octo_skill_collections.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(colSQL)).Error)
	suiteSQL, err := os.ReadFile("../../../migrations/sqlite/000100_octo_skill_suite_sources.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(suiteSQL)).Error)
	fx := newInstallFixture(t)
	fx.svc.skills = repository.NewTenantSkillRepository(db)
	for _, id := range []string{"alpha", "beta", "gamma"} {
		require.NoError(t, db.Create(&types.CustomAgent{ID: id, TenantID: 7, Name: id, Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "none"}}).Error)
	}
	return fx, db, context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
}

func skillCenterManifest(v string) []byte {
	return []byte("---\nname: summarize\nversion: " + v + "\ndescription: Summarize a document\n---\nUse plain language " + v + ".")
}

func TestSkillCenterRollbackPreservesApprovals(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	batch := SkillGrantBatch{Action: "grant", AgentIDs: []string{"alpha", "beta"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, batch))
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, batch))
	approvals, err := s.SkillGrants(ctx, 7, c.ID, "")
	require.NoError(t, err)
	require.Len(t, approvals, 2)
	require.Error(t, s.ChangeSkillGrants(ctx, 8, batch))
	second, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("2.0"))
	require.NoError(t, err)
	third, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("3.0"))
	require.NoError(t, err)
	require.Error(t, s.ChangeSkillGrants(ctx, 7, batch))
	versions, err := s.SkillVersions(ctx, 7, c.ID)
	require.NoError(t, err)
	require.Len(t, versions, 3)
	require.Equal(t, "prompt", versions[0].Execution)
	require.True(t, versions[0].Current)
	require.Error(t, s.RollbackSkill(ctx, 8, c.ID, c.BundleSHA256, third.BundleSHA256))
	require.Error(t, s.RollbackSkill(ctx, 7, c.ID, c.BundleSHA256, second.BundleSHA256))
	require.NoError(t, s.RollbackSkill(ctx, 7, c.ID, c.BundleSHA256, third.BundleSHA256))
	require.NoError(t, s.RollbackSkill(ctx, 7, c.ID, second.BundleSHA256, c.BundleSHA256))
	again, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	require.Equal(t, c.BundleRef, again.BundleRef)
	require.Equal(t, 3, fx.savedBundles)
	require.Empty(t, fx.deletedBundles)
	fx.storedBundles[third.BundleRef] = []byte("changed")
	require.Error(t, s.RollbackSkill(ctx, 7, c.ID, third.BundleSHA256, c.BundleSHA256))
	var count int64
	require.NoError(t, db.Model(&skillVersion{}).Count(&count).Error)
	require.EqualValues(t, 3, count)
	require.Error(t, s.DeleteCatalog(ctx, 7, c.ID))
	batch.Action = "revoke"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, batch))
	require.NoError(t, s.DeleteCatalog(ctx, 7, c.ID))
	require.ElementsMatch(t, []string{c.BundleRef, second.BundleRef, third.BundleRef}, fx.deletedBundles)
}

func TestSkillCenterPromptReadOnlyLiveRevocation(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	batch := SkillGrantBatch{Action: "grant", AgentIDs: []string{"alpha", "beta"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, batch))
	svc := sessionService{tenantSkillRepo: s.skills}
	agent := &types.CustomAgent{TenantID: 7, ID: "alpha"}
	cfg := &types.AgentConfig{}
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, agent, cfg, true)))
	agent.Config = types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "selected", SelectedSkills: []string{c.Name}}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("tenant_id = ?", 7).Update("config", agent.Config).Error)
	grants, err := s.SkillGrants(ctx, 7, "", "alpha")
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.True(t, grants[0].Selected && grants[0].Active)
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, agent, cfg, false)))
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, &types.CustomAgent{TenantID: 7, ID: "gamma", Config: agent.Config}, cfg, true)))
	for _, id := range []string{"alpha", "beta"} {
		selected := &types.CustomAgent{TenantID: 7, ID: id, Config: agent.Config}
		cfg.SkillsEnabled = true
		cfg.AllowedSkills = []string{c.Name}
		turn := svc.skillEngineContext(ctx, selected, cfg, true)
		require.False(t, cfg.SkillsEnabled)
		registry := tools.NewToolRegistry()
		m, err := (&agentService{}).initializeSkillsManager(turn, "session", cfg, registry)
		require.NoError(t, err)
		require.Len(t, m.GetAllMetadata(), 1)
		_, err = registry.GetTool(tools.ToolShellExec)
		require.Error(t, err)
		_, _, err = m.PrepareShellEnvironment(ctx, "session", c.Name, "unused", nil)
		require.Error(t, err)
		skill, err := m.LoadSkill(ctx, c.Name)
		require.NoError(t, err)
		require.Contains(t, skill.Instructions, "1.0")
		require.Empty(t, skill.BasePath)
		if id == "alpha" {
			_, err = s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("2.0"))
			require.NoError(t, err)
			batch.Action = "revoke"
			batch.AgentIDs = []string{"alpha"}
			require.NoError(t, s.ChangeSkillGrants(ctx, 7, batch))
			require.Empty(t, m.GetAllMetadata())
			_, err = m.LoadSkill(ctx, c.Name)
			require.Error(t, err)
		} else {
			require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", id).Update("config", types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "none"}).Error)
			require.Empty(t, m.GetAllMetadata())
			_, err = m.LoadSkill(ctx, c.Name)
			require.Error(t, err)
		}
	}
	require.Empty(t, fx.sessionCalls)
}

func TestSkillCenterScriptGateAndAtomicSnapshot(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	c, err := s.RegisterCatalogFromArchive(ctx, 7, zipBundle(t, map[string]string{"SKILL.md": validSkillMD, "scripts/extract.py": "pass", "requirements.txt": "example"}))
	require.NoError(t, err)
	versions, err := s.SkillVersions(ctx, 7, c.ID)
	require.NoError(t, err)
	require.Equal(t, "sandbox", versions[0].Execution)
	require.Contains(t, versions[0].Dependencies, "requirements.txt")
	batch := SkillGrantBatch{Action: "grant", AgentIDs: []string{"alpha", "beta"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	require.Error(t, s.ChangeSkillGrants(ctx, 7, batch))
	require.NoError(t, db.Create(usableSkillImageConfig("cfg", 7)).Error)
	row := &types.TenantSkillEntity{ID: "installed", TenantID: 7, SandboxConfigID: "cfg", CatalogID: c.ID, Name: c.Name, BundleSHA256: c.BundleSHA256, Status: "ready", Enabled: true}
	require.NoError(t, db.Create(row).Error)
	config := types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg", SkillsSelectionMode: "selected", SelectedSkills: []string{c.Name}}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", config).Error)
	require.Error(t, s.ChangeSkillGrants(ctx, 7, batch))
	rows, err := s.SkillGrants(ctx, 7, "", "alpha")
	require.NoError(t, err)
	require.Empty(t, rows)
	batch.AgentIDs = []string{"alpha"}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, batch))
	copyBatch := SkillGrantBatch{Action: "grant", CopyFromAgentID: "alpha", AgentIDs: []string{"beta"}, Skills: batch.Skills}
	require.Error(t, s.ChangeSkillGrants(ctx, 7, copyBatch), "target lacks the verified image")
	unselected := types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg", SkillsSelectionMode: "none"}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("tenant_id = ?", 7).Update("config", unselected).Error)
	require.Error(t, s.ChangeSkillGrants(ctx, 7, copyBatch), "source script must still be selected")
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", config).Error)
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, copyBatch))
	rows, err = s.SkillGrants(ctx, 7, "", "beta")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Selected || rows[0].Active, "copy must not enable the target")
	svc := sessionService{tenantSkillRepo: s.skills}
	grant := types.IMSandboxGrant{AgentID: "alpha", TenantID: 7, ConfigID: "cfg"}
	svc.sandboxConfigRepo = repository.NewTenantSandboxConfigRepository(db)
	rowsInImage := []*types.TenantSkillEntity{row}
	visible, err := svc.approvedIMSkills(ctx, grant, "selected", []string{c.Name})
	require.NoError(t, err)
	require.Len(t, visible, 1)
	row.BundleSHA256 = strings.Repeat("a", 64)
	masked, err := filterSkillGrants(ctx, s.skills, 7, "alpha", rowsInImage)
	require.NoError(t, err)
	require.Empty(t, masked)
	row.BundleSHA256 = c.BundleSHA256
	batch.Action = "revoke"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, batch))
	visible, err = svc.approvedIMSkills(ctx, grant, "selected", []string{c.Name})
	require.NoError(t, err)
	require.Empty(t, visible)
	untouched, err := s.skills.GetSkill(ctx, 7, "cfg", "installed")
	require.NoError(t, err)
	require.True(t, untouched.Enabled)
	require.Empty(t, fx.sessionCalls)
}

func TestSkillCenterCopyAtomicAndTenantBound(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	svc := fx.svc
	first, err := svc.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	other, err := svc.RegisterCatalogFromArchive(ctx, 7, []byte(strings.Replace(string(skillCenterManifest("1.0")), "summarize", "another", 1)))
	require.NoError(t, err)
	items := []SkillGrantItem{{first.ID, first.BundleSHA256}, {other.ID, other.BundleSHA256}}
	if items[0].ID > items[1].ID {
		items[0], items[1] = items[1], items[0]
	}
	grant := SkillGrantBatch{Action: "grant", AgentIDs: []string{"alpha"}, Skills: items[:1]}
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, grant))
	batch := SkillGrantBatch{Action: "grant", CopyFromAgentID: "alpha", AgentIDs: []string{"beta"}, Skills: items}
	// The second unapproved item fails after the first would have been inserted.
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, batch))
	rows, err := svc.SkillGrants(ctx, 7, "", "beta")
	require.NoError(t, err)
	require.Empty(t, rows)
	grant.Skills = items
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, grant))
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 8, ID: "foreign", Name: "foreign", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning"}}).Error)
	foreign := batch
	foreign.CopyFromAgentID = "foreign"
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, foreign))
	foreign = batch
	foreign.AgentIDs = []string{"foreign"}
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, foreign))
	require.Error(t, svc.ChangeSkillGrants(ctx, 8, batch))
	invalid := batch
	invalid.Action = "revoke"
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, invalid))
	invalid = batch
	invalid.AgentIDs = []string{"alpha"}
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, invalid))
	// A reviewed subset may copy a prompt without selecting it on either side.
	batch.Skills = items[:1]
	batch.AgentIDs = []string{"gamma"}
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, batch))
	rows, err = svc.SkillGrants(ctx, 7, "", "gamma")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Selected)
	require.False(t, rows[0].Active)
	batch.AgentIDs = []string{"beta", "gamma"}
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, batch))
	rows, err = svc.SkillGrants(ctx, 7, "", "beta")
	require.NoError(t, err)
	require.Empty(t, rows)
	// Revoking does not make the destination empty for an insert-only copy.
	revoke := SkillGrantBatch{Action: "revoke", AgentIDs: []string{"gamma"}, Skills: items[:1]}
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, revoke))
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, batch))
	var tombstone skillGrant
	require.NoError(t, db.Where("tenant_id=? AND agent_id=?", 7, "gamma").Take(&tombstone).Error)
	require.Equal(t, "revoked", tombstone.Execution)
	revoke.AgentIDs = []string{"alpha"}
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, revoke))
	batch.AgentIDs = []string{"beta"}
	require.Error(t, svc.ChangeSkillGrants(ctx, 7, batch))
	rows, err = svc.SkillGrants(ctx, 7, "", "beta")
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestSkillCenterCollectionsSnapshotNeverExpands(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	a, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	bManifest := []byte(strings.Replace(string(skillCenterManifest("1.0")), "summarize", "second", 1))
	b, err := s.RegisterCatalogFromArchive(ctx, 7, bManifest)
	require.NoError(t, err)

	col, err := s.SaveSkillCollection(ctx, 7, SkillCollectionInput{
		Name:        "Core Prompts",
		Description: "Reviewed baseline",
		Items:       []SkillGrantItem{{ID: a.ID, BundleSHA256: a.BundleSHA256}},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), col.Revision)

	// Stale revision cannot apply.
	require.Error(t, s.ApplySkillCollection(ctx, 7, col.ID, SkillCollectionApplyInput{
		AgentIDs: []string{"alpha", "beta"}, ExpectedRevision: 99,
	}))
	// Apply revision 1 onto alpha and beta.
	require.NoError(t, s.ApplySkillCollection(ctx, 7, col.ID, SkillCollectionApplyInput{
		AgentIDs: []string{"alpha", "beta"}, ExpectedRevision: col.Revision,
	}))

	// Updating the collection to include B never silently expands alpha or beta.
	updated, err := s.SaveSkillCollection(ctx, 7, SkillCollectionInput{
		ID:               col.ID,
		Name:             "Core Prompts",
		Items:            []SkillGrantItem{{ID: a.ID, BundleSHA256: a.BundleSHA256}, {ID: b.ID, BundleSHA256: b.BundleSHA256}},
		ExpectedRevision: col.Revision,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), updated.Revision)
	for _, agentID := range []string{"alpha", "beta"} {
		grants, gErr := s.SkillGrants(ctx, 7, "", agentID)
		require.NoError(t, gErr)
		require.Len(t, grants, 1)
		require.Equal(t, a.ID, grants[0].CatalogID)
	}
	// Stale revision 1 apply now fails after collection updated to revision 2.
	require.Error(t, s.ApplySkillCollection(ctx, 7, col.ID, SkillCollectionApplyInput{
		AgentIDs: []string{"gamma"}, ExpectedRevision: 1,
	}))

	// Deleting the collection keeps existing agent grants intact; revoking alpha leaves beta active.
	require.NoError(t, s.DeleteSkillCollection(ctx, 7, col.ID))
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id IN ?", []string{"alpha", "beta"}).
		Update("config", types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "selected", SelectedSkills: []string{a.Name}}).Error)
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{
		Action: "revoke", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: a.ID, BundleSHA256: a.BundleSHA256}},
	}))
	alphaGrants, err := s.SkillGrants(ctx, 7, "", "alpha")
	require.NoError(t, err)
	require.Empty(t, alphaGrants)
	betaGrants, err := s.SkillGrants(ctx, 7, "", "beta")
	require.NoError(t, err)
	require.Len(t, betaGrants, 1)
	require.True(t, betaGrants[0].Active)
}

func TestSkillCenterLegacyPreMigrationProtected(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	legacyRow := &types.TenantSkillEntity{
		ID: "legacy-1", TenantID: 7, SandboxConfigID: "cfg", CatalogID: "legacy-cat",
		Name: "legacy-tool", BundleSHA256: strings.Repeat("b", 64), Status: "ready", Enabled: true,
	}
	managedPkg, err := s.RegisterCatalogFromArchive(ctx, 7, zipBundle(t, map[string]string{
		"SKILL.md": validSkillMD, "scripts/run.py": "pass",
	}))
	require.NoError(t, err)
	managedRow := &types.TenantSkillEntity{
		ID: "managed-1", TenantID: 7, SandboxConfigID: "cfg", CatalogID: managedPkg.ID,
		Name: managedPkg.Name, BundleSHA256: managedPkg.BundleSHA256, Status: "ready", Enabled: true,
	}
	rows := []*types.TenantSkillEntity{legacyRow, managedRow}

	// Both legacy "all" and "selected" agents retain pre-migration rows absent from
	// octo_skill_versions, while newly managed packages require an explicit grant.
	for _, agentID := range []string{"alpha", "beta"} {
		mode := "all"
		if agentID == "beta" {
			mode = "selected"
		}
		require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", agentID).Update("config",
			types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg", SkillsSelectionMode: mode, SelectedSkills: []string{"legacy-tool", managedPkg.Name}}).Error)
		kept, fErr := filterSkillGrants(ctx, s.skills, 7, agentID, rows)
		require.NoError(t, fErr)
		require.Len(t, kept, 1)
		require.Equal(t, "legacy-tool", kept[0].Name)
	}
}

func TestSkillCenterHistoryAndScopeIsolation(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{
		Action: "grant", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}},
	}))
	agent := &types.CustomAgent{
		TenantID: 7, ID: "alpha",
		Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "selected", SelectedSkills: []string{c.Name}},
	}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", agent.Config).Error)
	svc := sessionService{tenantSkillRepo: s.skills}

	// Historical IM workspace blocked context refuses prompt & sandbox grants.
	blockedCtx := context.WithValue(ctx, agentSandboxBlockedKey{}, true)
	cfg := &types.AgentConfig{SkillsEnabled: true, TenantSkills: []*types.TenantSkillEntity{{TenantID: 7, CatalogID: c.ID, Name: c.Name, BundleSHA256: c.BundleSHA256}}}
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(blockedCtx, agent, cfg, true)))
	require.Len(t, cfg.TenantSkills, 1, "blocked context must exit before mutating pinned history")

	// SharedAgentReadOnly and cross-tenant agent refuse prompt grants.
	cfgRO := &types.AgentConfig{SharedAgentReadOnly: true}
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, agent, cfgRO, true)))
	foreignAgent := &types.CustomAgent{TenantID: 99, ID: "alpha", Config: agent.Config}
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, foreignAgent, &types.AgentConfig{}, true)))
	// Delegated worker (allowPrompts=false) cannot inherit parent prompt grants.
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, agent, &types.AgentConfig{}, false)))
}

func TestSkillCenterWebMidTurnScriptRevocation(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	c, err := s.RegisterCatalogFromArchive(ctx, 7, zipBundle(t, map[string]string{
		"SKILL.md": validSkillMD, "scripts/extract.py": "pass",
	}))
	require.NoError(t, err)
	require.NoError(t, db.Create(usableSkillImageConfig("cfg", 7)).Error)
	installed := &types.TenantSkillEntity{
		ID: "installed-web", TenantID: 7, SandboxConfigID: "cfg", CatalogID: c.ID,
		Name: c.Name, BundleSHA256: c.BundleSHA256, Status: "ready", Enabled: true,
	}
	require.NoError(t, db.Create(installed).Error)
	agentCfg := types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg", SkillsSelectionMode: "selected", SelectedSkills: []string{c.Name}}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", agentCfg).Error)
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{
		Action: "grant", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}},
	}))

	svc := sessionService{tenantSkillRepo: s.skills}
	cfg := &types.AgentConfig{
		SkillsEnabled: true,
		AllowedSkills: []string{c.Name},
		TenantSkills:  []*types.TenantSkillEntity{installed},
	}
	turnCtx := svc.skillEngineContext(ctx, &types.CustomAgent{TenantID: 7, ID: "alpha", Config: agentCfg}, cfg, true)
	guard, ok := turnCtx.Value(skillTurnGuardKey{}).(skillTurnGuard)
	require.True(t, ok)
	require.True(t, guard())

	skillDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(skillDir, c.Name), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, c.Name, "SKILL.md"), []byte(validSkillMD), 0o600))
	mgr := skills.NewManager(&skills.ManagerConfig{SkillDirs: []string{skillDir}, Enabled: true, AllowedSkills: []string{c.Name}}, sandbox.NewDisabledManager())
	mgr.WithApprovalCheck(guard)
	require.NoError(t, mgr.Initialize(turnCtx))
	require.Len(t, mgr.GetAllMetadata(), 1)
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{
		Action: "revoke", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}},
	}))
	require.False(t, guard())
	require.Empty(t, mgr.GetAllMetadata())
	_, err = mgr.LoadSkill(turnCtx, c.Name)
	require.Error(t, err)
}

func TestSkillCenterInstallToExecuteJourney(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	promptPkg, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	scriptPkg, err := s.RegisterCatalogFromArchive(ctx, 7, zipBundle(t, map[string]string{
		"SKILL.md": validSkillMD, "scripts/extract.py": "pass",
	}))
	require.NoError(t, err)
	require.NoError(t, db.Create(usableSkillImageConfig("cfg", 7)).Error)
	scriptRow := &types.TenantSkillEntity{
		ID: "installed-journey", TenantID: 7, SandboxConfigID: "cfg", CatalogID: scriptPkg.ID,
		Name: scriptPkg.Name, BundleSHA256: scriptPkg.BundleSHA256, Status: "ready", Enabled: true,
	}
	require.NoError(t, db.Create(scriptRow).Error)

	for _, id := range []string{"alpha", "beta", "gamma"} {
		require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", id).Update("config", types.CustomAgentConfig{
			AgentMode: "smart-reasoning", SandboxConfigID: "cfg", SkillsSelectionMode: "selected",
			SelectedSkills: []string{promptPkg.Name, scriptPkg.Name},
		}).Error)
	}
	// Grant both skills to alpha and beta; gamma stays ungranted.
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{
		Action: "grant", AgentIDs: []string{"alpha", "beta"},
		Skills: []SkillGrantItem{{ID: promptPkg.ID, BundleSHA256: promptPkg.BundleSHA256}, {ID: scriptPkg.ID, BundleSHA256: scriptPkg.BundleSHA256}},
	}))

	svc := sessionService{tenantSkillRepo: s.skills, sandboxConfigRepo: repository.NewTenantSandboxConfigRepository(db)}
	// Pure prompt selection on alpha executes with zero sandbox session calls.
	promptOnlyCfg := types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "selected", SelectedSkills: []string{promptPkg.Name}}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", promptOnlyCfg).Error)
	promptAgentCfg := &types.AgentConfig{SkillsEnabled: true, AllowedSkills: []string{promptPkg.Name}}
	promptTurn := svc.skillEngineContext(ctx, &types.CustomAgent{TenantID: 7, ID: "alpha", Config: promptOnlyCfg}, promptAgentCfg, true)
	require.False(t, promptAgentCfg.SkillsEnabled)
	m, err := (&agentService{}).initializeSkillsManager(promptTurn, "s-prompt", promptAgentCfg, tools.NewToolRegistry())
	require.NoError(t, err)
	require.Len(t, m.GetAllMetadata(), 1)
	require.Empty(t, fx.sessionCalls)

	// Gamma has no grant and receives zero usable skills.
	gammaVisible, err := svc.approvedIMSkills(ctx, types.IMSandboxGrant{AgentID: "gamma", TenantID: 7, ConfigID: "cfg"}, "selected", []string{scriptPkg.Name})
	require.NoError(t, err)
	require.Empty(t, gammaVisible)

	// Revoking alpha stops alpha while leaving beta active.
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{
		Action: "revoke", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: scriptPkg.ID, BundleSHA256: scriptPkg.BundleSHA256}},
	}))
	alphaVisible, err := svc.approvedIMSkills(ctx, types.IMSandboxGrant{AgentID: "alpha", TenantID: 7, ConfigID: "cfg"}, "selected", []string{scriptPkg.Name})
	require.NoError(t, err)
	require.Empty(t, alphaVisible)
	betaVisible, err := svc.approvedIMSkills(ctx, types.IMSandboxGrant{AgentID: "beta", TenantID: 7, ConfigID: "cfg"}, "selected", []string{scriptPkg.Name})
	require.NoError(t, err)
	require.Len(t, betaVisible, 1)
}

func TestSkillCenterCopyConcurrentOneWinner(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	svc := fx.svc
	c, err := svc.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	b := SkillGrantBatch{Action: "grant", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, b))
	b.CopyFromAgentID = "alpha"
	b.AgentIDs = []string{"beta"}
	// SQLite serializes the two writers. The losing transaction must observe
	// the collision rather than report an upsert as another successful copy.
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { <-start; results <- svc.ChangeSkillGrants(ctx, 7, b) }()
	}
	close(start)
	x, y := <-results, <-results
	if x != nil {
		x, y = y, x
	}
	require.NoError(t, x)
	require.ErrorContains(t, y, "target already has a grant")
	rows, err := svc.SkillGrants(ctx, 7, "", "beta")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, c.BundleSHA256, rows[0].BundleSHA256)
}
