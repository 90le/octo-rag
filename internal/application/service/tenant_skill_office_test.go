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
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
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
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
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
	for _, edit := range []func(*types.TenantSandboxConfigEntity){
		func(c *types.TenantSandboxConfigEntity) { c.Config.ManagedProfile = "data" },
		func(c *types.TenantSandboxConfigEntity) { c.Config.Docker.Runtime = "runsc" },
		func(c *types.TenantSandboxConfigEntity) { c.UpdatedAt = c.UpdatedAt.Add(time.Hour) },
	} {
		copyEntity := *config
		copyConfig := *config.Config
		copyDocker := *config.Config.Docker
		copyConfig.Docker = &copyDocker
		copyEntity.Config = &copyConfig
		edit(&copyEntity)
		require.NoError(t, db.Model(&types.TenantSandboxConfigEntity{}).Where("id = ?", "cfg").UpdateColumns(map[string]any{"config": copyEntity.Config, "updated_at": copyEntity.UpdatedAt}).Error)
		verify("untested")
		require.NoError(t, db.Model(&types.TenantSandboxConfigEntity{}).Where("id = ?", "cfg").UpdateColumns(map[string]any{"config": config.Config, "updated_at": config.UpdatedAt}).Error)
		verify("untested")
		_, err = s.CheckOfficeEnvironment(admin, 7, "cfg")
		require.NoError(t, err)
		verify("passed")
	}
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{disabled: true}
	verify("untested")
	s.sandboxPolicy = stubWorkspaceSandboxPolicy{}
	verify("untested")
	_, err = s.CheckOfficeEnvironment(admin, 7, "cfg")
	require.NoError(t, err)
	verify("passed")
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
	const reportJSON = `{"platform":"linux-amd64","capabilities":{"command/node":"v20.0.0","command/python3":"v3.12.1","library/python-pptx":"v1.0.2","library/openpyxl":"v3.1.5","library/python-docx":"v1.2.0","library/pillow":"v12.0.0","library/pymupdf":"v1.28.2","renderer/weasyprint":"v66.0.0","font/noto-cjk":""},"checks":{"office-v1":true,"spreadsheet-v1":true,"render-v1":true},"failure":""}`
	const manifest = `{"platforms":["linux-amd64"],"offline":true,"requires":[{"kind":"command","name":"node","max":"v21"},{"kind":"font","name":"noto-cjk"},{"kind":"renderer","name":"weasyprint","min":"v65"}],"inputs":["csv"],"outputs":["html"],"check_id":"render-v1"}`
	for _, scenario := range []struct{ name, reason string }{
		{"working", ""},
		{"legacy-failure", "office peer verification failed"},
		{"node-upgrade", "incompatible_version"},
		{"renderer-downgrade", "incompatible_version"},
		{"missing-font", "office candidate probe failed"},
		{"unknown-check", "probe_failed"},
		{"wrong-platform", "platform_or_network"},
		{"new-skill", "incompatible_version"},
		{"template", "office template changed"},
	} {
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
		oldSpec := manifest
		probe := reportJSON
		switch scenario.name {
		case "node-upgrade":
			probe = strings.Replace(probe, "v20.0.0", "v22.0.0", 1)
		case "renderer-downgrade":
			probe = strings.Replace(probe, "v66.0.0", "v64.0.0", 1)
		case "missing-font":
			probe = strings.Replace(probe, `"failure":""`, `"failure":"missing_font"`, 1)
		case "unknown-check":
			oldSpec = strings.Replace(oldSpec, "render-v1", "other-v1", 1)
		case "wrong-platform":
			probe = strings.Replace(probe, "linux-amd64", "linux-arm64", 1)
		case "template":
			oldSpec = strings.Replace(oldSpec, "{", `{"templates":{"base.html":"`+skillArchiveSHA256([]byte("approved"))+`"},`, 1)
		case "new-skill":
			fx.bundle.Runtime, err = skillruntime.Parse(map[string][]byte{skillruntime.Manifest: []byte(strings.Replace(manifest, "v21", "v20", 1))})
			require.NoError(t, err)
		}
		fx.execResultCommand = sandbox.OfficeCandidateProbeCommand()
		fx.execResult = &sandbox.ExecuteResult{Stdout: probe}
		raw := zipBundle(t, map[string]string{"SKILL.md": strings.Replace(validSkillMD, "pdf-tools", peer.Name, 1), "scripts/extract.py": "pass", skillruntime.Manifest: oldSpec, "base.html": "approved"})
		peer.BundleSHA256 = skillArchiveSHA256(raw)
		peer.Status = types.SkillStatusReady
		require.NoError(t, fx.skillRepo.UpdateSkill(t.Context(), peer))
		fx.storedBundles = map[string][]byte{peer.BundleRef: raw}
		dir, err := sandbox.SkillDirFor(peer.Name)
		require.NoError(t, err)
		report := `{"commands":[],"blockers":[]}`
		if scenario.name == "legacy-failure" {
			report = `{"commands":[],"blockers":["missing dependency"]}`
		}
		fx.sandboxMgr.files = map[string][]byte{path.Join(dir, ".weknora", "install-report.json"): []byte(report)}
		err = fx.svc.runInstall(t.Context(), 7, "cfg-1", "sk-1", fx.bundle)
		if scenario.reason != "" {
			require.ErrorContains(t, err, scenario.reason, scenario.name)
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
