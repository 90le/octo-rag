package sandbox

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// Identity comes from the stored row alone. Nothing about the deployment can
// change it, which is what makes "did this edit strand a sandbox" answerable
// without reaching for process-level sandbox configuration.
func TestIdentityOfReadsStoredFieldsOnly(t *testing.T) {
	cfg := &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Host: "unix:///a", TLSCertPath: "certs"}}
	require.Equal(t, SandboxIdentity{Provider: "docker", APIURL: "unix:///a", APIKey: "certs"}, IdentityOf(cfg))
	blank := IdentityOf(&types.TenantSandboxConfig{SandboxType: "docker"})
	require.NotEqual(t, blank, IdentityOf(cfg))
	cfg.SandboxType = "disabled"
	require.Equal(t, SandboxIdentity{Provider: "disabled"}, IdentityOf(cfg))
}

func TestIdentityOfDockerWithoutHostCarriesProviderOnly(t *testing.T) {
	docker := IdentityOf(&types.TenantSandboxConfig{SandboxType: "docker"})
	disabled := IdentityOf(&types.TenantSandboxConfig{SandboxType: "disabled"})

	require.Equal(t, SandboxIdentity{Provider: "docker"}, docker)
	require.NotEqual(t, docker, disabled)
}

// A nil config must not panic: Update compares against it when creating.
func TestIdentityOfToleratesNilConfig(t *testing.T) {
	require.Equal(t, SandboxIdentity{}, IdentityOf(nil))
}
