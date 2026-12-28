package sandbox

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSkillWebNetwork(t *testing.T) {
	cfg := &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{}}
	offline, open := SkillWebNetwork(cfg)
	require.False(t, offline)
	require.NotEmpty(t, open)
	cfg.Network = &types.SandboxNetworkPolicy{DenyEgressByDefault: true}
	offline, closed := SkillWebNetwork(cfg)
	require.True(t, offline)
	require.NotEmpty(t, closed)
	require.NotEqual(t, open, closed)
	cfg.Network = &types.SandboxNetworkPolicy{DenyOut: []string{types.DenyAllIPv4}}
	_, explicit := SkillWebNetwork(cfg)

	require.Empty(t, explicit, "per-domain policy cannot be enforced by Docker")
	cfg.Network = nil
	cfg.Docker.NetworkMode = "host"
	_, invalid := SkillWebNetwork(cfg)
	require.Empty(t, invalid)
	_, unknown := SkillWebNetwork(&types.TenantSandboxConfig{SandboxType: "unknown"})
	require.Empty(t, unknown)
}
