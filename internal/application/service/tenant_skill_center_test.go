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
