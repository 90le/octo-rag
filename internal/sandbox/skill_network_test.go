package sandbox

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSkillWebNetwork(t *testing.T) {
	for _, cfg := range []*types.TenantSandboxConfig{
		{SandboxType: "cube", Cube: &types.CubeSandboxConfig{}},
		{SandboxType: "e2b", E2B: &types.E2BSandboxConfig{}},
		{SandboxType: "docker", Docker: &types.DockerSandboxConfig{}},
	} {
		offline, open := SkillWebNetwork(cfg)
		require.False(t, offline)
		require.NotEmpty(t, open)
		cfg.Network = &types.SandboxNetworkPolicy{DenyEgressByDefault: true}
		offline, closed := SkillWebNetwork(cfg)
		require.True(t, offline)
		require.NotEmpty(t, closed)
		require.NotEqual(t, open, closed)
		cfg.Network = &types.SandboxNetworkPolicy{DenyOut: []string{types.DenyAllIPv4}}
		offline, explicit := SkillWebNetwork(cfg)
		if cfg.Docker != nil {
			require.Empty(t, explicit, "per-domain policy cannot be enforced by Docker")
			cfg.Network = nil
			cfg.Docker.NetworkMode = "host"
			_, invalid := SkillWebNetwork(cfg)
			require.Empty(t, invalid)
			continue
		}
		require.True(t, offline)
		require.NotEmpty(t, explicit)
		cfg.Network.AllowOut = []string{"example.org"}
		_, restricted := SkillWebNetwork(cfg)
		require.NotEmpty(t, restricted)
		require.NotEqual(t, explicit, restricted)
	}
	_, unknown := SkillWebNetwork(&types.TenantSandboxConfig{SandboxType: "unknown"})
	require.Empty(t, unknown)
}
