package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func skillActivationAdmin(ctx context.Context) context.Context {
	return types.WithCaller(ctx, types.Caller{TenantID: 7, UserID: "admin", Role: types.TenantRoleAdmin})
}

func activationAgent(t *testing.T, db *gorm.DB, id string) *types.CustomAgent {
	t.Helper()
	var a types.CustomAgent
	require.NoError(t, db.Where("tenant_id = ? AND id = ?", 7, id).Take(&a).Error)
	return &a
}

func TestSkillActivationPromptBatchAndLiveWithdrawal(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s, ctx := fx.svc, skillActivationAdmin(ctx)
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{disabled: true}
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	// An old explicit off may carry dormant names. Enabling one prompt must
	// neither activate those nor wipe unrelated fields unknown to this binary.
	require.NoError(t, db.Exec(`UPDATE custom_agents SET config = ?
		WHERE tenant_id = 7 AND id = 'alpha'`, `{"agent_mode":"smart-reasoning","skills_selection_mode":"none","selected_skills":["stale"],"future_option":true}`).Error)
	b := SkillGrantBatch{Action: "enable", AgentIDs: []string{"alpha", "beta"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	rows, err := s.SkillGrants(ctx, 7, c.ID, "")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	var future bool
	require.NoError(t, db.Raw(`SELECT json_extract(config, '$.future_option') FROM custom_agents WHERE id = 'alpha'`).Scan(&future).Error)
	require.True(t, future)
	svc := sessionService{tenantSkillRepo: s.skills}
	for _, row := range rows {
		require.True(t, row.Active && row.Selected)
		a := activationAgent(t, db, row.AgentID)
		require.Equal(t, []string{c.Name}, a.Config.SelectedSkills)
		cfg := &types.AgentConfig{SkillsEnabled: true, AllowedSkills: a.Config.SelectedSkills}
		turn := svc.skillEngineContext(ctx, a, cfg, true)
		require.False(t, cfg.SkillsEnabled)
		mgr, err := (&agentService{}).initializeSkillsManager(turn, "session", cfg, tools.NewToolRegistry())
		require.NoError(t, err)
		doc, err := mgr.LoadSkill(turn, c.Name)
		require.NoError(t, err)
		require.Contains(t, doc.Instructions, "1.0")
		if row.AgentID == "alpha" {
			b.Action, b.AgentIDs = "disable", []string{"alpha"}
			require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
			require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
			_, err = mgr.LoadSkill(turn, c.Name)
			require.Error(t, err)
			require.Equal(t, "none", activationAgent(t, db, "alpha").Config.SkillsSelectionMode)
		}
	}
	require.Nil(t, skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, activationAgent(t, db, "gamma"), &types.AgentConfig{}, true)))
	require.Empty(t, fx.sessionCalls)
}

func TestSkillActivationSelectReviewedVersionDoesNotRegrant(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s, ctx := fx.svc, skillActivationAdmin(ctx)
	first, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	b := SkillGrantBatch{Action: "grant", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{first.ID, first.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	require.Equal(t, "none", activationAgent(t, db, "alpha").Config.SkillsSelectionMode)
	second, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("2.0"))
	require.NoError(t, err)
	var before, after skillGrant
	require.NoError(t, db.Take(&before).Error)
	b.Action = "select"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	require.NoError(t, db.Take(&after).Error)
	require.Equal(t, before, after)
	newer := SkillGrantBatch{Action: "enable", AgentIDs: []string{"beta"}, Skills: []SkillGrantItem{{second.ID, second.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, newer))
	newer.AgentIDs = []string{"alpha"}
	require.Error(t, s.ChangeSkillGrants(ctx, 7, newer), "cannot silently replace an older grant")
	b.Action, b.AgentIDs = "disable", []string{"alpha", "beta"}
	require.Error(t, s.ChangeSkillGrants(ctx, 7, b), "an incorrect second pin rolls back the first")
	rows, err := s.SkillGrants(ctx, 7, first.ID, "")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.True(t, rows[0].Active && rows[1].Active)
	b.AgentIDs, b.Action = []string{"alpha"}, "deselect"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	rows, err = s.SkillGrants(ctx, 7, "", "alpha")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Selected || rows[0].Active)
	b.Action = "disable"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	b.Action = "select"
	require.Error(t, s.ChangeSkillGrants(ctx, 7, b))
	b.Action = "enable"
	require.Error(t, s.ChangeSkillGrants(ctx, 7, b), "an old version cannot be reauthorized")
	rows, err = s.SkillGrants(ctx, 7, first.ID, "")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "beta", rows[0].AgentID)
	require.True(t, rows[0].Active)
}

func TestSkillActivationAllAndCollectionKeepTombstone(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s, ctx := fx.svc, skillActivationAdmin(ctx)
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	b := SkillGrantBatch{Action: "enable", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	col, err := s.SaveSkillCollection(ctx, 7, SkillCollectionInput{Name: "Review", Items: b.Skills})
	require.NoError(t, err)
	cfg := types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "all", SandboxConfigID: "cfg"}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", cfg).Error)
	require.NoError(t, db.Create(&types.TenantSkillEntity{ID: "legacy", TenantID: 7, Name: "legacy", SandboxConfigID: "cfg", Status: "ready"}).Error)
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	b.Action = "disable"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	a := activationAgent(t, db, "alpha")
	require.Equal(t, "selected", a.Config.SkillsSelectionMode)
	require.Equal(t, []string{"legacy"}, a.Config.SelectedSkills)
	require.Error(t, s.ApplySkillCollection(ctx, 7, col.ID, SkillCollectionApplyInput{AgentIDs: b.AgentIDs, ExpectedRevision: col.Revision}))
	var revoked skillGrant
	require.NoError(t, db.Take(&revoked).Error)
	require.Equal(t, "revoked", revoked.Execution)
	b.Action = "enable"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b), "an explicit fresh approval can restore the skill")
}

func TestSkillActivationPermissionAndSelectionRollback(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	b := SkillGrantBatch{Action: "enable", AgentIDs: []string{"alpha", "beta"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	admin := skillActivationAdmin(ctx)
	for _, denied := range []context.Context{
		ctx, types.WithExecutionTenant(admin, 8), types.WithTenantAPIKeyScope(admin, types.TenantAPIKeyScope{}),
		types.WithCaller(ctx, types.Caller{TenantID: 8, Role: types.TenantRoleOwner}),
	} {
		var app *apperrors.AppError
		require.ErrorAs(t, s.ChangeSkillGrants(denied, 7, b), &app)
		require.Equal(t, http.StatusForbidden, app.HTTPCode)
	}
	b.CopyFromAgentID = "gamma"
	require.Error(t, s.ChangeSkillGrants(admin, 7, b))
	b.CopyFromAgentID = ""
	require.NoError(t, db.Exec(`CREATE TRIGGER fail_selection BEFORE UPDATE OF config ON custom_agents
		WHEN OLD.id = 'beta' BEGIN SELECT RAISE(ABORT, 'selection conflict'); END`).Error)
	require.ErrorContains(t, s.ChangeSkillGrants(admin, 7, b), "selection conflict")
	rows, err := s.SkillGrants(ctx, 7, c.ID, "")
	require.NoError(t, err)
	require.Empty(t, rows)
	require.Equal(t, "none", activationAgent(t, db, "alpha").Config.SkillsSelectionMode)
}

func TestSkillActivationScriptRequiresVerifiedInstallationAndLiveSelection(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s, ctx := fx.svc, skillActivationAdmin(ctx)
	c, err := s.RegisterCatalogFromArchive(ctx, 7, zipBundle(t, map[string]string{"SKILL.md": validSkillMD, "scripts/run.py": "pass"}))
	require.NoError(t, err)
	b := SkillGrantBatch{Action: "enable", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	var app *apperrors.AppError
	require.ErrorAs(t, s.ChangeSkillGrants(ctx, 7, b), &app)
	require.Equal(t, apperrors.ErrValidation, app.Code)
	require.NoError(t, db.Create(usableSkillImageConfig("cfg", 7)).Error)
	cfg := types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg", SkillsSelectionMode: "none"}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", cfg).Error)
	row := &types.TenantSkillEntity{
		ID: "script", TenantID: 7, SandboxConfigID: "cfg", CatalogID: c.ID,
		Name: c.Name, BundleSHA256: c.BundleSHA256, Status: "ready", Enabled: true,
		Envs: types.SkillEnvVars{{Name: "REQUIRED_INPUT", Required: true}},
	}
	require.NoError(t, db.Create(row).Error)
	require.ErrorAs(t, s.ChangeSkillGrants(ctx, 7, b), &app)
	require.Equal(t, apperrors.ErrValidation, app.Code)
	require.NoError(t, db.Model(row).Update("envs", nil).Error)
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{disabled: true}
	require.ErrorAs(t, s.ChangeSkillGrants(ctx, 7, b), &app)
	require.Equal(t, http.StatusForbidden, app.HTTPCode)
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	svc := sessionService{tenantSkillRepo: s.skills}
	turn := svc.skillEngineContext(ctx, activationAgent(t, db, "alpha"), &types.AgentConfig{
		SkillsEnabled: true, TenantSkills: []*types.TenantSkillEntity{row},
	}, true)
	guard, ok := turn.Value(skillTurnGuardKey{}).(skillTurnGuard)
	require.True(t, ok && guard())
	b.Action = "deselect"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, b))
	require.False(t, guard())
	require.Empty(t, fx.sessionCalls)
}
