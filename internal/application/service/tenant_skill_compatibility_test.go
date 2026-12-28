package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSkillVersionRuntimeDeclaration(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	archive := func(declaration string) []byte {
		files := map[string]string{"SKILL.md": validSkillMD, "scripts/run.py": "pass"}
		if declaration != "" {
			files[skillruntime.Manifest] = declaration
		}
		return zipBundle(t, files)
	}
	declaration := `{"platforms":["linux-amd64"],"offline":true,"requires":[{"kind":"command","name":"python3","min":"v3.11"}],"inputs":["xlsx"],"outputs":["html"],"check_id":"render-v1"}`
	_, err := s.RegisterCatalogFromArchive(ctx, 7, archive(strings.Replace(declaration, "python3", "python3 --version", 1)))
	require.ErrorIs(t, err, ErrSkillBundleInvalid)
	require.Zero(t, fx.savedBundles)
	c, err := s.RegisterCatalogFromArchive(ctx, 7, archive(declaration))
	require.NoError(t, err)
	approved := c.BundleSHA256
	originalRef := c.BundleRef
	s.configs = repository.NewTenantSandboxConfigRepository(db)
	require.NoError(t, db.Create(usableSkillImageConfig("cfg", 7)).Error)
	config := types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg", SkillsSelectionMode: "none"}
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "alpha").Update("config", config).Error)
	row := &types.TenantSkillEntity{
		ID: "installed", TenantID: 7, SandboxConfigID: "cfg", CatalogID: c.ID,
		Name: c.Name, BundleSHA256: approved, Status: types.SkillStatusReady, Enabled: true,
	}
	require.NoError(t, db.Create(row).Error)
	batch := SkillGrantBatch{Action: "enable", AgentIDs: []string{"alpha"}, Skills: []SkillGrantItem{{c.ID, approved}}}
	require.NoError(t, s.ChangeSkillGrants(skillActivationAdmin(ctx), 7, batch))

	// Replacing the catalog never advances an already serving installation.
	_, err = s.RegisterCatalogFromArchive(ctx, 7, archive(""))
	require.NoError(t, err)
	history, err := s.SkillVersions(ctx, 7, c.ID)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Nil(t, history[0].Runtime)
	require.Equal(t, "undeclared", history[0].Compatibility.Reason)
	require.Equal(t, approved, history[1].BundleSHA256)
	require.NotNil(t, history[1].Runtime)
	require.Equal(t, "render-v1", history[1].Runtime.CheckID)
	require.Equal(t, "unknown_environment", history[1].Compatibility.Reason)
	env := skillruntime.Environment{
		Tenant: 7, Channel: "web", ConfigID: "cfg", Platform: "linux-amd64", Image: "snap-3",
		StagingPolicy: "web-snapshot-v1", Verifier: "runtime-v1", Capabilities: map[string]string{"command/python3": "v3.11.0"},
	}
	env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(usableSkillImageConfig("cfg", 7).Config)
	proof := skillruntime.Evidence{Fingerprint: env.Fingerprint(), BundleSHA256: approved, CheckID: "render-v1", CheckedAt: time.Now(), Passed: true}
	require.Empty(t, history[0].Environments)
	require.Len(t, history[1].Environments, 2)
	require.Equal(t, "web", history[1].Environments[0].Channel)
	require.Equal(t, "octo-im", history[1].Environments[1].Channel)
	require.Equal(t, "unknown_inventory", history[1].Environments[0].Compatibility.Reason)
	s.WithSkillRuntimeObservation(func(context.Context, skillruntime.Environment, string, string) (string, map[string]string, *skillruntime.Evidence) {
		return env.Platform, env.Capabilities, &proof
	})
	history, err = s.SkillVersions(ctx, 7, c.ID)
	require.NoError(t, err)
	require.Len(t, history[1].Environments, 2)
	compatibility := history[1].Environments[0].Compatibility
	require.Equal(t, "passed", compatibility.Status)
	require.False(t, compatibility.Executable || compatibility.Deliverable, "catalog preview does not grant execution")
	access := skillruntime.Access{Read: true, Execute: true}
	decision, err := s.AssessInstalledSkill(ctx, "alpha", c.Name, env, &proof, access)
	require.NoError(t, err)
	require.True(t, decision.Readable && decision.Executable)
	require.False(t, decision.Deliverable)
	env.Capabilities["command/python3"] = "v3.12.0"
	stale, err := s.AssessInstalledSkill(ctx, "alpha", c.Name, env, &proof, access)
	require.NoError(t, err)
	require.Equal(t, "stale", stale.Status)
	require.False(t, stale.Executable)
	env.Capabilities["command/python3"] = "v3.11.0"
	// A network-only config change must invalidate both the catalog receipt
	// and the execution diagnostic while the installed snapshot stays fixed.
	docker := usableSkillImageConfig("cfg", 7)
	docker.SandboxType = "docker"
	docker.Config.SandboxType = "docker"

	docker.Config.Docker = &types.DockerSandboxConfig{Image: "example:base", Host: "unix:///var/run/docker.sock", NetworkMode: "bridge"}
	docker.Config.SkillImage.OwnerFingerprint = sandbox.SkillOwnerFingerprint(docker.Config)
	require.NoError(t, s.configs.Update(ctx, docker))
	env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(docker.Config)
	require.False(t, env.Offline)
	require.NotEmpty(t, env.NetworkFingerprint)
	proof.Fingerprint = env.Fingerprint()
	decision, err = s.AssessInstalledSkill(ctx, "alpha", c.Name, env, &proof, access)
	require.NoError(t, err)
	require.True(t, decision.Executable)
	docker.Config.Docker.NetworkMode = "none"
	require.NoError(t, s.configs.Update(ctx, docker))
	history, err = s.SkillVersions(ctx, 7, c.ID)
	require.NoError(t, err)
	require.Len(t, history[1].Environments, 2)
	require.Equal(t, "stale", history[1].Environments[0].Compatibility.Status)
	stale, err = s.AssessInstalledSkill(ctx, "alpha", c.Name, env, &proof, access)
	require.NoError(t, err)
	require.Equal(t, "network_changed", stale.Reason)
	require.False(t, stale.Executable)
	env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(docker.Config)
	require.True(t, env.Offline)
	require.NotEqual(t, proof.Fingerprint, env.Fingerprint())

	env.Channel, env.StagingPolicy, env.NetworkFingerprint = "octo-im", "im-staging-v1", "im-none"
	env.Image = "sha256:" + strings.Repeat("d", 64)
	t.Setenv(sandbox.IMTrustedImageEnv, env.Image)
	proof.Fingerprint = env.Fingerprint()
	for _, selection := range []struct {
		mode    string
		names   []string
		allowed bool
	}{
		{"", nil, false},
		{"unknown", []string{c.Name}, false},
		{"selected", nil, false},
		{"selected", []string{"other"}, false},
		{"selected", []string{c.Name}, true},
		{"all", nil, true},
	} {
		grant := types.IMSandboxGrant{
			SessionID: "test", AgentID: "alpha", TenantID: 7, ConfigID: "cfg", AllowSkills: true,
			SkillsSelectionMode: selection.mode, SelectedSkillNames: selection.names,
			Revalidate: func(context.Context) error { return nil },
		}
		turn := types.WithIMSandboxGrant(types.WithIMKnowledgeScope(ctx, nil), grant)
		got, err := s.AssessInstalledSkill(turn, "alpha", c.Name, env, &proof, access)
		require.NoError(t, err)
		require.Equal(t, selection.allowed, got.Executable, "IM selection %q %v", selection.mode, selection.names)
	}
	env.Channel, env.StagingPolicy, env.Image = "web", "web-snapshot-v1", "snap-3"
	env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(docker.Config)
	proof.Fingerprint = env.Fingerprint()

	batch.Action = "disable"
	require.NoError(t, s.ChangeSkillGrants(skillActivationAdmin(ctx), 7, batch))
	denied, err := s.AssessInstalledSkill(ctx, "alpha", c.Name, env, &proof, access)
	require.NoError(t, err)
	require.False(t, denied.Readable || denied.Executable || denied.Deliverable)
	fx.storedBundles[originalRef] = []byte("changed")
	history, err = s.SkillVersions(ctx, 7, c.ID)
	require.NoError(t, err)
	require.Nil(t, history[1].Runtime)
	require.Equal(t, "unavailable", history[1].Compatibility.Reason)
	require.Empty(t, fx.sessionCalls)
	require.Empty(t, fx.commands)
}
