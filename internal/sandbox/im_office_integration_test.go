//go:build docker_integration

package sandbox

import (
	"context"
	"testing"
	"time"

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
	result, err := backend.ProbeIMOffice(ctx, dockerIntegrationTenantID, "office", validate)
	require.NoError(t, err)
	require.Equal(t, image, result.Image)
	require.Empty(t, result.Failure)
	require.Equal(t, map[string]bool{"office-v1": true, "spreadsheet-v1": true, "render-v1": true}, result.Checks)
	require.Contains(t, result.Capabilities, "font/noto-cjk")
	require.Contains(t, result.Capabilities, "renderer/weasyprint")
}
