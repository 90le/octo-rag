package service

import (
	"context"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

type officeProbeStub struct {
	sandbox.TenantSandboxResolver
	probes int
	result sandbox.OfficeProbeResult
}

func (p *officeProbeStub) ProbeIMOffice(ctx context.Context, _ uint64, _ string, check func(context.Context) error) (sandbox.OfficeProbeResult, error) {
	p.probes++
	return p.result, check(ctx)
}

func TestOfficeEnvironmentEvidence(t *testing.T) {
	fx, db, ctx := skillCenterFixture(t)
	s := fx.svc
	s.configs = repository.NewTenantSandboxConfigRepository(db)
	config := usableSkillImageConfig("cfg", 7)
	config.SandboxType, config.Config.SandboxType = "docker", "docker"
	config.Config.E2B = nil
	config.Config.Docker = &types.DockerSandboxConfig{Host: "unix:///var/run/docker.sock", Image: "office:latest"}
	config.Config.ManagedProfile = "office"
	config.Config.SkillImage.OwnerFingerprint = sandbox.SkillOwnerFingerprint(config.Config)
	require.NoError(t, db.Create(config).Error)
	register := func(name, check string) {
		raw := zipBundle(t, map[string]string{
			"SKILL.md":           strings.Replace(validSkillMD, "pdf-tools", name, 1),
			"scripts/extract.py": "pass",
			"octo-runtime.json":  `{"platforms":["linux-amd64"],"offline":true,"requires":[{"kind":"font","name":"noto-cjk"}],"inputs":["csv"],"outputs":["html"],"check_id":"` + check + `"}`,
		})
		cat, err := s.RegisterCatalogFromArchive(ctx, 7, raw)
		require.NoError(t, err)
		require.NoError(t, db.Create(&types.TenantSkillEntity{ID: name, TenantID: 7, SandboxConfigID: "cfg", CatalogID: cat.ID, Name: name, BundleSHA256: cat.BundleSHA256, Status: types.SkillStatusReady, Enabled: true}).Error)
	}
	register("deck", "render-v1")
	register("sheet", "spreadsheet-v1")
	image := "sha256:" + strings.Repeat("d", 64)
	t.Setenv(sandbox.IMTrustedImageEnv, image)
	stub := &officeProbeStub{result: sandbox.OfficeProbeResult{
		Platform: "linux-amd64", Image: image, Capabilities: map[string]string{"font/noto-cjk": ""},
		Checks: map[string]bool{"render-v1": true, "spreadsheet-v1": true},
	}}
	s.sandboxes = stub
	admin := skillActivationAdmin(ctx)
	for _, denied := range []context.Context{ctx, types.WithTenantAPIKeyScope(admin, types.TenantAPIKeyScope{KeyID: 1, FullAccess: false}), types.WithIMKnowledgeScope(admin, nil)} {
		_, err := s.CheckOfficeEnvironment(denied, 7, "cfg")
		require.Error(t, err)
	}
	require.Zero(t, stub.probes)
	verify := func(status string) {
		t.Helper()
		for _, name := range []string{"deck", "sheet"} {
			cat, err := s.skills.GetCatalogByName(ctx, 7, name)
			require.NoError(t, err)
			versions, err := s.SkillVersions(ctx, 7, cat.ID)
			require.NoError(t, err)
			require.Len(t, versions, 1)
			require.Len(t, versions[0].Environments, 2)
			require.Equal(t, "untested", versions[0].Environments[0].Compatibility.Status)
			im := versions[0].Environments[1]
			require.Equal(t, "octo-im", im.Channel)
			require.Equal(t, status, im.Compatibility.Status)
			require.False(t, im.Compatibility.Executable || im.Compatibility.Deliverable)
		}
	}
	verify("untested")
	now := time.Now()
	s.now = func() time.Time { return now }
	_, err := s.CheckOfficeEnvironment(admin, 7, "cfg")
	require.NoError(t, err)
	verify("passed")
	verify("passed")
	require.Equal(t, 1, stub.probes)
	now = now.Add(time.Hour)
	verify("untested")
	stub.result.Failure = "missing_font"
	delete(stub.result.Capabilities, "font/noto-cjk")
	_, err = s.CheckOfficeEnvironment(admin, 7, "cfg")
	require.NoError(t, err)
	verify("failed")
	t.Setenv(sandbox.IMTrustedImageEnv, "sha256:"+strings.Repeat("b", 64))
	verify("untested")
}

func TestOfficeCandidateRegression(t *testing.T) {
	for _, broken := range []bool{false, true} {
		fx := newInstallFixture(t)
		cfg := fx.configRepo.entity
		cfg.SandboxType, cfg.Config.SandboxType = "docker", "docker"
		cfg.Config.E2B = nil
		cfg.Config.ManagedProfile = "office"
		cfg.Config.Docker = &types.DockerSandboxConfig{Image: "office:latest", Host: "unix:///var/run/docker.sock"}
		fx.fingerprint = sandbox.SkillOwnerFingerprint(cfg.Config)
		fx.seedInstalledSkill("old", "snap-old", 1)
		peer, err := fx.skillRepo.GetSkill(t.Context(), 7, "cfg-1", "old")
		require.NoError(t, err)
		raw := zipBundle(t, map[string]string{"SKILL.md": strings.Replace(validSkillMD, "pdf-tools", peer.Name, 1), "scripts/extract.py": "pass"})
		peer.BundleSHA256 = skillArchiveSHA256(raw)
		peer.Status = types.SkillStatusReady
		require.NoError(t, fx.skillRepo.UpdateSkill(t.Context(), peer))
		fx.storedBundles = map[string][]byte{peer.BundleRef: raw}
		dir, err := sandbox.SkillDirFor(peer.Name)
		require.NoError(t, err)
		report := `{"commands":[],"blockers":[]}`
		if broken {
			report = `{"commands":[],"blockers":["missing dependency"]}`
		}
		fx.sandboxMgr.files = map[string][]byte{path.Join(dir, ".weknora", "install-report.json"): []byte(report)}
		err = fx.svc.runInstall(t.Context(), 7, "cfg-1", "sk-1", fx.bundle)
		if broken {
			require.ErrorContains(t, err, "office peer verification failed")
			require.Zero(t, fx.configRepo.updates)
			require.Equal(t, "snap-old", currentSnapshotID(cfg))
			require.NotContains(t, fx.events, "create-snapshot")
		} else {
			require.NoError(t, err)
			require.Equal(t, 1, fx.configRepo.updates)
		}
		require.Contains(t, fx.events, "destroy-sandbox")
	}
}
