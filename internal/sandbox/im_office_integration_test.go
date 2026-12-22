//go:build docker_integration

package sandbox

import (
	"context"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestDockerOfficeProbeIntegration(t *testing.T) {
	isolateDockerEnabled(t)
	t.Setenv(DockerBackendEnabledEnv, "true")
	image := integrationEnv(t, IMTrustedImageEnv)
	cfg := dockerIntegrationConfig(t)
	cfg.DockerNetworkMode = "bridge"
	config := &types.TenantSandboxConfig{
		ManagedProfile: "office", SandboxType: "docker",
		Docker:  &types.DockerSandboxConfig{Image: cfg.DockerImage, Host: cfg.DockerHost, NetworkMode: "bridge"},
		EnvVars: map[string]string{"OFFICE_CREDENTIAL_SENTINEL": "must-not-enter"},
	}
	resolver, err := NewTenantSandboxResolver(TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: NewDisabledManager(), Store: NewMemorySessionSandboxBindingStore(),
		Checker: officeProbeSession{}, Loader: &stubTenantConfigLoader{result: ResolvedTenantSandboxConfig{Found: true, Config: config}},
	})
	require.NoError(t, err)
	backend := resolver.(*tenantSandboxResolver)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	validate := func(context.Context) error { return nil }
	grantDenied := func(context.Context) error { return types.ErrIMSandboxDenied }
	_, err = backend.ProbeIMOffice(ctx, dockerIntegrationTenantID, "office", grantDenied)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	observer := newDockerIntegrationManager(t, cfg)
	for _, cancelAfterCreate := range []bool{false, true} {
		failed, abort := context.WithCancel(ctx)
		verifier := &officeFailAfterCreate{}
		if cancelAfterCreate {
			verifier.abort = abort
		}
		backend.deps.IMDiskVerifier = verifier
		_, err := backend.ProbeIMOffice(failed, dockerIntegrationTenantID, "office", validate)
		abort()
		require.Error(t, err)
		require.NotEmpty(t, verifier.id)
		requireOfficeDeleted(t, ctx, observer, verifier.id)
	}
	verified := &officeFailAfterCreate{allow: true}
	backend.deps.IMDiskVerifier = verified
	result, err := backend.ProbeIMOffice(ctx, dockerIntegrationTenantID, "office", validate)
	require.NotEmpty(t, verified.id)
	requireOfficeDeleted(t, ctx, observer, verified.id)
	require.NoError(t, err)
	require.Equal(t, image, result.Image)
	require.Empty(t, result.Failure)
	require.Equal(t, map[string]bool{"office-v1": true, "spreadsheet-v1": true, "render-v1": true}, result.Checks)
	require.Contains(t, result.Capabilities, "font/noto-cjk")
	require.Contains(t, result.Capabilities, "renderer/weasyprint")
}

type officeFailAfterCreate struct {
	abort context.CancelFunc
	id    string
	allow bool
}

func (v *officeFailAfterCreate) VerifyIMSandboxDisk(_ context.Context, _ uint64, _, _ string, c container.InspectResponse) error {
	v.id = c.ID
	if v.allow {
		return nil
	}
	if v.abort != nil {
		v.abort()
	}
	return ErrIMDiskLimitUnavailable
}

func requireOfficeDeleted(t *testing.T, ctx context.Context, observer *SessionBoundManager, id string) {
	t.Helper()
	results, err := observer.dockerClient.api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("id", id)})
	require.NoError(t, err)
	require.Empty(t, results.Items)
}
