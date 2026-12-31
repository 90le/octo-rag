package service

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestEquivalentIMOfficeIgnoresRetiredAllocation(t *testing.T) {
	days := 7
	saved := types.TenantSandboxConfig{SandboxType: "docker", ManagedProfile: "office"}
	legacy := saved
	legacy.AllocationMode, legacy.UserSandboxEmptyRetentionDays = "session", &days
	require.True(t, equivalentIMOffice(&saved, &legacy))
	require.Equal(t, "session", legacy.AllocationMode)
	require.Same(t, &days, legacy.UserSandboxEmptyRetentionDays)
}

func TestIMManagedSelectionAndPinRace(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	s.configs = repository.NewTenantSandboxConfigRepository(db)
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{}
	require.NoError(t, db.AutoMigrate(&types.Session{}))
	require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{"id": "session", "tenant_id": 7}).Error)
	pinner := NewSessionSandboxPinner(db)
	image := "sha256:" + strings.Repeat("d", 64)
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	t.Setenv(sandbox.IMTrustedImageEnv, image)
	stub := &officeProbeStub{result: sandbox.OfficeProbeResult{Image: image, Platform: "linux-amd64", Capabilities: map[string]string{"font/noto-cjk": ""}, Checks: map[string]bool{"office-v1": true, "render-v1": true}}}
	s.sandboxes = stub
	admin := skillActivationAdmin(ctx)
	raw := zipBundle(t, map[string]string{
		"SKILL.md":           strings.Replace(validSkillMD, "pdf-tools", "deck", 1),
		"scripts/extract.py": "pass",
		"octo-runtime.json":  `{"platforms":["linux-amd64"],"offline":true,"requires":[{"kind":"font","name":"noto-cjk"}],"inputs":["csv"],"outputs":["html"],"check_id":"render-v1"}`,
	})
	cat, err := s.RegisterCatalogFromArchive(ctx, 7, raw)
	require.NoError(t, err)
	for _, id := range []string{"first", "second", "untested"} {
		cfg := usableSkillImageConfig(id, 7)
		cfg.Name = id
		cfg.SandboxType, cfg.Config.SandboxType = "docker", "docker"
		cfg.Config.Docker = &types.DockerSandboxConfig{Host: "unix:///var/run/docker.sock", Image: "office:latest", NetworkMode: "none"}
		cfg.Config.ManagedProfile = "office"
		cfg.Config.SkillImage.OwnerFingerprint = sandbox.SkillOwnerFingerprint(cfg.Config)
		require.NoError(t, db.Create(cfg).Error)
		require.NoError(t, db.Create(&types.TenantSkillEntity{ID: "deck-" + id, TenantID: 7, SandboxConfigID: id, CatalogID: cat.ID, Name: "deck", BundleSHA256: cat.BundleSHA256, Status: types.SkillStatusReady, Enabled: true}).Error)
		if id != "untested" {
			_, err := s.CheckOfficeEnvironment(admin, 7, id)
			require.NoError(t, err)
		}
	}
	all := []string{"untested", "first", "second"}
	cfg := types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "first", IMManagedSandbox: &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: all}}
	require.NoError(t, ValidateIMManagedConfigs(ctx, 7, cfg, s.configs.GetByID))
	require.Error(t, ValidateIMManagedConfigs(ctx, 8, cfg, s.configs.GetByID))
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("tenant_id=7 AND id=?", "alpha").Update("config", cfg).Error)
	batch := SkillGrantBatch{Action: "enable", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{ID: cat.ID, BundleSHA256: cat.BundleSHA256}}}
	require.NoError(t, s.ChangeSkillGrants(admin, 7, batch))
	agent := activationAgent(t, db, "alpha")
	agent.EnsureDefaults()
	digest, err := types.IMSandboxAgentDigest(agent.Config)
	require.NoError(t, err)
	live := true
	grant := types.IMSandboxGrant{TenantID: 7, SessionID: "session", AgentID: "alpha", ConfigID: "first", ManagedRequired: true, AllowSkills: true, SkillsRequested: true, SkillsSelectionMode: "selected", SelectedSkillNames: []string{"deck"}, AgentSandboxDigest: digest, Revalidate: func(context.Context) error {
		if !live {
			return types.ErrIMSandboxDenied
		}
		return nil
	}}
	ctx = types.WithIMKnowledgeScope(types.WithSessionID(ctx, "session"), []string{"kb"})
	ctx = types.WithIMSandboxGrant(ctx, grant)
	_, err = ValidateIMSandboxPin(ctx, pinner, "session", true)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	for _, allowed := range [][]string{nil, {"untested"}, {"outside"}} {
		_, err = s.SelectIMEnvironment(ctx, pinner, allowed)
		require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	}
	require.True(t, s.PreviewIMEnvironment(ctx, agent, all, true))
	require.False(t, s.PreviewIMEnvironment(context.WithValue(ctx, types.TenantIDContextKey, uint64(8)), agent, all, true))
	setRequirement := func(id string, required bool) {
		t.Helper()
		result := db.Model(&types.TenantSkillEntity{}).Where("tenant_id = ? AND sandbox_config_id = ? AND name = ?", 7, id, "deck").
			Update("envs", types.SkillEnvVars{{Name: "FIXTURE_OPTION", Required: required}})
		require.NoError(t, result.Error)
		require.EqualValues(t, 1, result.RowsAffected)
	}
	setRequirement("first", true)
	require.False(t, s.PreviewIMEnvironment(ctx, agent, []string{"first"}, true))
	fallback, err := s.SelectIMEnvironment(ctx, pinner, all)
	require.NoError(t, err)
	chosen, _ := types.IMSandboxGrantFromContext(fallback)
	require.Equal(t, "second", chosen.ConfigID)
	setRequirement("first", false)
	first, err := s.SelectIMEnvironment(ctx, pinner, []string{"second", "first", "untested"})
	require.NoError(t, err)
	second, err := s.SelectIMEnvironment(ctx, pinner, []string{"second"})
	require.NoError(t, err)
	pin, err := pinner.Read(ctx, "session")
	require.NoError(t, err)
	require.True(t, pin.IsZero())
	one, _ := types.IMSandboxGrantFromContext(first)
	two, _ := types.IMSandboxGrantFromContext(second)
	require.Equal(t, "first", one.ConfigID)
	require.Equal(t, "second", two.ConfigID)
	// Two independently authorized contenders reached the first-use CAS.
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	type claim struct {
		pin SandboxPin
		err error
	}
	results := make(chan claim, 2)
	for _, id := range []string{one.ConfigID, two.ConfigID} {
		go func() {
			p, e := pinner.Pin(ctx, "session", SandboxPin{TenantID: 7, ConfigID: id})
			results <- claim{p, e}
		}()
	}
	a, b := <-results, <-results
	require.NoError(t, a.err)
	require.NoError(t, b.err)
	require.Equal(t, a.pin, b.pin)
	winner, loser := first, second
	if a.pin.ConfigID == "second" {
		winner, loser = second, first
	}
	_, err = ValidateIMSandboxPin(winner, pinner, "session", false)
	require.NoError(t, err)
	_, err = ValidateIMSandboxPin(loser, pinner, "session", false)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	again, err := s.SelectIMEnvironment(ctx, pinner, all)
	require.NoError(t, err)
	same, _ := types.IMSandboxGrantFromContext(again)
	require.Equal(t, a.pin.ConfigID, same.ConfigID)
	setRequirement(a.pin.ConfigID, false)
	session := sessionService{tenantSkillRepo: s.skills, sandboxConfigRepo: s.configs}
	runtimeCfg := &types.AgentConfig{SkillsEnabled: true}
	checked, err := session.withIMSkillsCheck(again, runtimeCfg)
	require.NoError(t, err)
	require.Len(t, runtimeCfg.TenantSkills, 1)
	require.Nil(t, runtimeCfg.TenantSkills[0].Envs)
	current, err := validateIMSandboxPin(checked, pinner, "session", false)
	require.NoError(t, err)
	fp, err := current.fingerprint()
	require.NoError(t, err)
	guard := imGuardedSandbox{pinner: pinner, configFingerprint: fp}
	require.NoError(t, guard.revalidate(checked, "session"))
	setRequirement(a.pin.ConfigID, true)
	require.Error(t, guard.revalidate(checked, "session"))
	_, err = s.SelectIMEnvironment(ctx, pinner, all)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	unchanged, err := pinner.Read(ctx, "session")
	require.NoError(t, err)
	require.Equal(t, a.pin, unchanged)
	setRequirement(a.pin.ConfigID, false)
	require.NoError(t, guard.revalidate(checked, "session"))
	live = false
	_, err = ValidateIMSandboxPin(winner, pinner, "session", false)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	live = true
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{disabled: true}
	require.False(t, s.PreviewIMEnvironment(ctx, agent, all, true))
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{}
	key := officeScope{7, a.pin.ConfigID}
	receipt := s.officeChecks.receipts[key]
	receipt.checkedAt = receipt.checkedAt.Add(-time.Hour)
	s.officeChecks.receipts[key] = receipt
	_, err = s.SelectIMEnvironment(ctx, pinner, all)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	pin, err = pinner.Read(ctx, "session")
	require.NoError(t, err)
	require.Equal(t, a.pin, pin)
	receipt.checkedAt = receipt.checkedAt.Add(time.Hour)
	s.officeChecks.receipts[key] = receipt
	require.NoError(t, guard.revalidate(checked, "session"))
	// A newer healthy probe refresh for the same revision/image/platform must
	// not interrupt an active turn, while rewinding the probe timestamp or
	// dropping previously verified checks, capabilities or installed digests fails closed.
	baseNow := s.clock()()
	s.now = func() time.Time { return baseNow.Add(2 * time.Minute) }
	refreshed := receipt
	refreshed.checkedAt = baseNow.Add(2 * time.Minute)
	refreshed.Checks = maps.Clone(receipt.Checks)
	refreshed.Capabilities = maps.Clone(receipt.Capabilities)
	refreshed.installed = maps.Clone(receipt.installed)
	s.officeChecks.receipts[key] = refreshed
	require.NoError(t, guard.revalidate(checked, "session"))

	rewound := refreshed
	rewound.checkedAt = baseNow.Add(-time.Minute)
	s.officeChecks.receipts[key] = rewound
	require.ErrorIs(t, guard.revalidate(checked, "session"), types.ErrIMSandboxDenied)

	droppedCheck := refreshed
	droppedCheck.Checks = maps.Clone(receipt.Checks)
	droppedCheck.Checks["render-v1"] = false
	s.officeChecks.receipts[key] = droppedCheck
	require.ErrorIs(t, guard.revalidate(checked, "session"), types.ErrIMSandboxDenied)

	droppedCap := refreshed
	droppedCap.Capabilities = map[string]string{}
	s.officeChecks.receipts[key] = droppedCap
	require.ErrorIs(t, guard.revalidate(checked, "session"), types.ErrIMSandboxDenied)

	droppedSkill := refreshed
	droppedSkill.installed = map[string]bool{}
	s.officeChecks.receipts[key] = droppedSkill
	require.ErrorIs(t, guard.revalidate(checked, "session"), types.ErrIMSandboxDenied)

	s.now = func() time.Time { return baseNow }
	s.officeChecks.receipts[key] = receipt
	require.NoError(t, guard.revalidate(checked, "session"))
	batch.Action = "revoke"
	require.NoError(t, s.ChangeSkillGrants(admin, 7, batch))
	require.Error(t, guard.revalidate(checked, "session"))
	_, err = s.SelectIMEnvironment(ctx, pinner, all)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	pin, err = pinner.Read(ctx, "session")
	require.NoError(t, err)
	require.Equal(t, a.pin, pin)
	require.Equal(t, 2, stub.probes)
}

func TestIMManagedRejectsUnsafeCandidates(t *testing.T) {
	cfg := types.CustomAgentConfig{SandboxConfigID: "base", IMManagedSandbox: &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"candidate"}}}
	for _, mutate := range []func(*types.TenantSandboxConfigEntity){
		func(c *types.TenantSandboxConfigEntity) { c.TenantID = 8 },
		func(c *types.TenantSandboxConfigEntity) { c.Config.Docker.NetworkMode = "bridge" },
		func(c *types.TenantSandboxConfigEntity) { c.Config.Docker.Host = "other" },
		func(c *types.TenantSandboxConfigEntity) { c.Config.ManagedProfile = "data" },
		func(c *types.TenantSandboxConfigEntity) { c.Config.EnvVars = map[string]string{"test": "value"} },
		func(c *types.TenantSandboxConfigEntity) { c.Config.AllocationMode = "shared" },
	} {
		get := func(_ context.Context, tenant uint64, id string) (*types.TenantSandboxConfigEntity, error) {
			row := &types.TenantSandboxConfigEntity{ID: id, TenantID: tenant, SandboxType: "docker", Config: &types.TenantSandboxConfig{ManagedProfile: "office", SandboxType: "docker", Docker: &types.DockerSandboxConfig{NetworkMode: "none"}}}
			if id == "candidate" {
				mutate(row)
			}
			return row, nil
		}
		require.ErrorIs(t, ValidateIMManagedConfigs(t.Context(), 7, cfg, get), types.ErrIMSandboxDenied)
	}
}
