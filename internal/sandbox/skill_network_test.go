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

// These are the pre-retirement JSON digests stored on existing workspaces.
func TestSkillWebNetworkDockerFingerprintCompatibility(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		offline bool
		want    string
	}{
		{"", false, "docker:ee35c9210e35ac9799b70cc9237c58b0c0a20e62d932c6aeac56a6fb1db6f781"},
		{"bridge", false, "docker:ee35c9210e35ac9799b70cc9237c58b0c0a20e62d932c6aeac56a6fb1db6f781"},
		{"none", true, "docker:33c43c6c2610652324b142fc961a047b7398dc9b42275ed5093a456462dc36e2"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			offline, got := SkillWebNetwork(&types.TenantSandboxConfig{
				SandboxType: "docker", Docker: &types.DockerSandboxConfig{NetworkMode: tc.mode},
			})
			require.Equal(t, tc.offline, offline)
			require.Equal(t, tc.want, got)
		})
	}
}
