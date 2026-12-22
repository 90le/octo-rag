package service

import (
	"context"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func reviewedSuite(ctx context.Context, t *testing.T, s *TenantSkillService, name string, c *types.TenantSkillCatalogEntity) SkillSuiteRef {
	t.Helper()
	col, err := s.SaveSkillCollection(ctx, 7, SkillCollectionInput{Name: name, Items: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}}})
	require.NoError(t, err)
	return SkillSuiteRef{col.ID, col.Revision}
}

func TestSkillSuiteReviewOverlapAndRevocation(t *testing.T) {
	fx, db, base := skillCenterFixture(t)
	s, ctx := fx.svc, skillActivationAdmin(base)
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	office := reviewedSuite(ctx, t, s, "office", c)
	slides := reviewedSuite(ctx, t, s, "slides", c)
	req := SkillSuiteRequest{Action: "enable", AgentIDs: []string{"alpha"}, Collections: []SkillSuiteRef{office, slides}}
	_, err = s.SkillSuites(base, 7, req, false)
	require.Error(t, err)
	_, err = s.SkillSuites(ctx, 8, req, false)
	require.Error(t, err)
	_, err = s.SkillSuites(ctx, 7, req, true)
	require.Error(t, err)
	preview := func(status string) {
		plan, err := s.SkillSuites(ctx, 7, req, false)
		require.NoError(t, err)
		require.Len(t, plan.Items, 1)
		require.Equal(t, status, plan.Items[0].Status)
		req.Expected = plan.Expected
	}
	apply := func(status string) {
		preview(status)
		result, err := s.SkillSuites(ctx, 7, req, true)
		require.NoError(t, err)
		require.Equal(t, "applied", result.Items[0].Status)
	}
	preview("enable")
	require.Empty(t, activationAgent(t, db, "alpha").Config.SelectedSkills)
	apply("enable")
	// Simulate a lost response. Reconciliation must not reapply successful items.
	_, err = s.SkillSuites(ctx, 7, req, true)
	require.Error(t, err)
	preview("unchanged")
	req.Collections = []SkillSuiteRef{office}
	req.Action = "disable"
	apply("detach")
	require.Equal(t, []string{c.Name}, activationAgent(t, db, "alpha").Config.SelectedSkills)
	req.Collections = []SkillSuiteRef{slides}
	apply("disable")
	require.Empty(t, activationAgent(t, db, "alpha").Config.SelectedSkills)
	req.Action = "enable"
	preview("revoked")

	// Explicit selection after the suite was applied must also be retained.
	req.AgentIDs = []string{"gamma"}
	apply("enable")
	manual := SkillGrantBatch{Action: "select", AgentIDs: req.AgentIDs, Skills: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, manual))
	req.Action = "disable"
	apply("detach")
	require.Equal(t, []string{c.Name}, activationAgent(t, db, "gamma").Config.SelectedSkills)
	req.Action = "enable"

	req.AgentIDs = []string{"beta"}
	req.Collections = []SkillSuiteRef{office}
	direct := SkillGrantBatch{Action: "enable", AgentIDs: req.AgentIDs, Skills: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, direct))
	apply("attach")
	req.Action = "disable"
	apply("detach")
	rows, err := s.SkillGrants(ctx, 7, "", "beta")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].Selected)
	req.Action = "enable"
	preview("attach")
	direct.Action = "disable"
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, direct))
	_, err = s.SkillSuites(ctx, 7, req, true)
	require.Error(t, err)
	preview("revoked")
}

func TestSkillSuiteVersionsAndPartialRetry(t *testing.T) {
	fx, db, base := skillCenterFixture(t)
	s, ctx := fx.svc, skillActivationAdmin(base)
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	v1 := reviewedSuite(ctx, t, s, "first", c)
	c, err = s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("2.0"))
	require.NoError(t, err)
	v2 := reviewedSuite(ctx, t, s, "second", c)
	req := SkillSuiteRequest{Action: "enable", AgentIDs: []string{"alpha", "beta"}, Collections: []SkillSuiteRef{v1, v2}}
	plan, err := s.SkillSuites(ctx, 7, req, false)
	require.NoError(t, err)
	require.Len(t, plan.Items, 2)
	require.Equal(t, "conflict", plan.Items[0].Status)
	require.Len(t, plan.Items[0].Pins, 2)
	req.Collections = []SkillSuiteRef{v2}
	plan, err = s.SkillSuites(ctx, 7, req, false)
	require.NoError(t, err)
	req.Expected = plan.Expected
	// Inject a write failure after the grant has been inserted.
	require.NoError(t, db.Exec("CREATE TRIGGER fail_beta BEFORE UPDATE ON custom_agents WHEN OLD.id='beta' BEGIN SELECT RAISE(ABORT, 'failed'); END").Error)
	result, err := s.SkillSuites(ctx, 7, req, true)
	require.NoError(t, err)
	require.Equal(t, "applied", result.Items[0].Status)
	require.Equal(t, "failed", result.Items[1].Status)
	require.NoError(t, db.Exec("DROP TRIGGER fail_beta").Error)
	plan, err = s.SkillSuites(ctx, 7, req, false)
	require.NoError(t, err)
	require.Equal(t, "unchanged", plan.Items[0].Status)
	require.Equal(t, "enable", plan.Items[1].Status)
	req.Expected = plan.Expected
	result, err = s.SkillSuites(ctx, 7, req, true)
	require.NoError(t, err)
	require.Equal(t, "unchanged", result.Items[0].Status)
	require.Equal(t, "applied", result.Items[1].Status)
	req.Collections[0].Revision++
	_, err = s.SkillSuites(ctx, 7, req, false)
	require.Error(t, err)
}

func TestSkillSuiteAllTracksActualSources(t *testing.T) {
	for _, scenario := range []string{"single", "overlap", "legacy-install", "manual-grant"} {
		t.Run(scenario, func(t *testing.T) {
			fx, db, base := skillCenterFixture(t)
			s, ctx := fx.svc, skillActivationAdmin(base)
			c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
			require.NoError(t, err)
			first := reviewedSuite(ctx, t, s, "office", c)
			second := reviewedSuite(ctx, t, s, "slides", c)
			cfg := types.CustomAgentConfig{AgentMode: "smart-reasoning", SkillsSelectionMode: "all", SandboxConfigID: "cfg"}
			require.NoError(t, db.Model(&types.CustomAgent{}).Where("id=? AND tenant_id=7", "alpha").Update("config", cfg).Error)
			legacy := &types.TenantSkillEntity{ID: "legacy", TenantID: 7, Name: "legacy", SandboxConfigID: "cfg", Status: "ready", Enabled: true}
			if scenario == "legacy-install" {
				require.NoError(t, db.Create(legacy).Error)
			}
			manual := scenario == "manual-grant"
			if manual {
				require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{Action: "grant", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}}}))
			}
			svc := sessionService{tenantSkillRepo: s.skills}
			current := func() skills.SkillSource {
				agent := activationAgent(t, db, "alpha")
				return skills.InstructionSourceFromContext(svc.skillEngineContext(ctx, agent, &types.AgentConfig{}, true))
			}
			run := func(action string, ref SkillSuiteRef, status string) {
				req := SkillSuiteRequest{Action: action, AgentIDs: []string{"alpha"}, Collections: []SkillSuiteRef{ref}}
				plan, err := s.SkillSuites(ctx, 7, req, false)
				require.NoError(t, err)
				require.Len(t, plan.Items, 1)
				require.Equal(t, status, plan.Items[0].Status)
				require.Equal(t, manual, plan.Items[0].Manual)
				require.Equal(t, status != "enable", plan.Items[0].Selected)
				req.Expected = plan.Expected
				result, err := s.SkillSuites(ctx, 7, req, true)
				require.NoError(t, err)
				require.Equal(t, "applied", result.Items[0].Status)
			}
			if manual {
				run("enable", first, "attach")
			} else {
				require.Nil(t, current())
				run("enable", first, "enable")
			}
			live := current()
			require.NotNil(t, live)
			_, err = live.LoadSkillInstructions(c.Name)
			require.NoError(t, err)
			if scenario == "overlap" {
				run("enable", second, "attach")
				run("disable", first, "detach")
				_, err = live.LoadSkillInstructions(c.Name)
				require.NoError(t, err)
				first = second
			}
			if manual {
				run("disable", first, "detach")
				_, err = live.LoadSkillInstructions(c.Name)
				require.NoError(t, err)
			} else {
				run("disable", first, "disable")
				require.Nil(t, current())
				_, err = live.LoadSkillInstructions(c.Name)
				require.Error(t, err)
			}
			rows, err := s.SkillGrants(ctx, 7, "", "alpha")
			require.NoError(t, err)
			if manual {
				require.Len(t, rows, 1)
				require.True(t, rows[0].Selected && rows[0].Active)
			} else {
				require.Empty(t, rows)
				var grant skillGrant
				require.NoError(t, db.Where("tenant_id = ? AND agent_id = ? AND catalog_id = ?", 7, "alpha", c.ID).Take(&grant).Error)
				require.Equal(t, "revoked", grant.Execution)
				require.Empty(t, grant.SuiteSources)
			}
			if scenario == "legacy-install" {
				agent := activationAgent(t, db, "alpha")
				require.Equal(t, []string{"legacy"}, agent.Config.SelectedSkills)
				engine := &types.AgentConfig{TenantSkills: []*types.TenantSkillEntity{legacy}, SkillsEnabled: true}
				svc.skillEngineContext(ctx, agent, engine, true)
				require.True(t, engine.SkillsEnabled)
				require.Equal(t, []*types.TenantSkillEntity{legacy}, engine.TenantSkills)
			}
		})
	}
}

func TestSkillSuiteLegacySelectionUpgrade(t *testing.T) {
	fx, db, base := skillCenterFixture(t)
	s, ctx := fx.svc, skillActivationAdmin(base)
	c, err := s.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	ref := reviewedSuite(ctx, t, s, "legacy", c)
	require.NoError(t, s.ChangeSkillGrants(ctx, 7, SkillGrantBatch{Action: "enable", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: c.ID, BundleSHA256: c.BundleSHA256}}}))
	for _, direction := range []string{"down", "up"} {
		sql, err := os.ReadFile("../../../migrations/sqlite/000100_octo_skill_suite_sources." + direction + ".sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(sql)).Error)
	}
	plan, err := s.SkillSuites(ctx, 7, SkillSuiteRequest{Action: "disable", AgentIDs: []string{"alpha"}, Collections: []SkillSuiteRef{ref}}, false)
	require.NoError(t, err)
	require.Equal(t, "retained", plan.Items[0].Status)
	require.True(t, plan.Items[0].Manual)
	require.True(t, plan.Items[0].Granted)
}
