package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSandboxConfigForResponseMasksSecrets(t *testing.T) {
	cfg := &TenantSandboxConfig{
		SandboxType: "docker",
		EnvVars:     map[string]string{"HF_TOKEN": "hf-secret"},
	}

	out := SandboxConfigForResponse(cfg, true)

	require.Equal(t, RedactedSecretPlaceholder, out.EnvVars["HF_TOKEN"])
	// Non-secret fields stay visible.
	require.Equal(t, "docker", out.SandboxType)
	// Original must be untouched.
	require.Equal(t, "hf-secret", cfg.EnvVars["HF_TOKEN"])
}

func TestSandboxConfigForResponseSkipsMaskingWhenDisabled(t *testing.T) {
	cfg := &TenantSandboxConfig{EnvVars: map[string]string{"HF_TOKEN": "value"}}

	out := SandboxConfigForResponse(cfg, false)

	require.Equal(t, "value", out.EnvVars["HF_TOKEN"])
}

func TestSandboxConfigForResponseEmptySecretStaysEmpty(t *testing.T) {
	cfg := &TenantSandboxConfig{EnvVars: map[string]string{"HF_TOKEN": ""}}

	out := SandboxConfigForResponse(cfg, true)

	require.Empty(t, out.EnvVars["HF_TOKEN"], "an unset secret must not become a placeholder")
}

func TestSandboxConfigForResponseNil(t *testing.T) {
	require.Nil(t, SandboxConfigForResponse(nil, true))
}

func TestMergeSandboxConfigForUpdatePreservesRedactedSecrets(t *testing.T) {
	existing := &TenantSandboxConfig{
		EnvVars: map[string]string{"HF_TOKEN": "old-hf", "GONE": "old-gone"},
	}
	incoming := &TenantSandboxConfig{
		EnvVars: map[string]string{"HF_TOKEN": RedactedSecretPlaceholder},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, "old-hf", out.EnvVars["HF_TOKEN"])
	require.NotContains(t, out.EnvVars, "GONE", "env vars removed by the user must not resurrect")
}

func TestMergeSandboxConfigForUpdateClearsPublicInbound(t *testing.T) {
	incoming := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{AllowPublicInbound: true, AllowOut: []string{"1.1.1.1"}},
	}

	out := mustMergeSandbox(t, incoming, nil)

	require.NotNil(t, out.Network)
	require.False(t, out.Network.AllowPublicInbound,
		"inbound cannot be opened from a saved payload; the field is accepted then cleared")
	require.Equal(t, []string{"1.1.1.1"}, out.Network.AllowOut)
}

func TestMergeSandboxConfigForUpdateDropsNetworkWhenIncomingOmitsIt(t *testing.T) {
	existing := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{DenyEgressByDefault: true},
	}

	out := mustMergeSandbox(t, &TenantSandboxConfig{}, existing)

	require.Nil(t, out.Network,
		"network is an editor-owned field: omitting it must clear it, unlike SkillImage")
}

func TestMergeSandboxConfigForUpdateHandlesNilExisting(t *testing.T) {
	incoming := &TenantSandboxConfig{EnvVars: map[string]string{"HF_TOKEN": RedactedSecretPlaceholder}}

	out, err := MergeSandboxConfigForUpdate(incoming, nil)
	require.Error(t, err)
	require.Nil(t, out)
}

func TestMergeSandboxConfigForUpdateNilIncoming(t *testing.T) {
	require.Nil(t, mustMergeSandbox(t, nil, &TenantSandboxConfig{}))
}

func TestMergeSandboxConfigForUpdatePreservesSkillImage(t *testing.T) {
	existing := &TenantSandboxConfig{
		SkillImage: &SkillImageConfig{SnapshotID: "snap-1", OwnerFingerprint: "fp-1", Generation: 3},
	}
	incoming := &TenantSandboxConfig{
		SkillImage: &SkillImageConfig{SnapshotID: "forged-snap", OwnerFingerprint: "forged-fp"},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, "snap-1", out.SkillImage.SnapshotID,
		"a settings save must not replace the install-owned snapshot pointer")
	require.Equal(t, "fp-1", out.SkillImage.OwnerFingerprint)
	require.Equal(t, 3, out.SkillImage.Generation)
	out.SkillImage.SnapshotID = "mutated"
	require.Equal(t, "snap-1", existing.SkillImage.SnapshotID,
		"merge must copy SkillImage so later mutation cannot touch the stored row")
}

func TestMergeSandboxConfigForUpdateIgnoresIncomingSkillImageOnCreate(t *testing.T) {
	incoming := &TenantSandboxConfig{
		SkillImage: &SkillImageConfig{SnapshotID: "forged-snap"},
	}

	out := mustMergeSandbox(t, incoming, nil)

	require.Nil(t, out.SkillImage, "create must not accept a client-supplied skill image")
}

// The editor never sends skill_image: that pointer is written only by an
// install or a removal. A merge that copied the incoming payload as-is would
// therefore wipe a live snapshot on every "保存运行配置", leaving the skill
// rows in place while every session fell back to the base template. VolumeMount
// is covered here too because the editor omits it for the same reason.
func TestMergeSandboxConfigForUpdateKeepsSkillImageWhenEditorOmitsIt(t *testing.T) {
	existing := &TenantSandboxConfig{
		SandboxType: "docker",
		SkillImage: &SkillImageConfig{
			SnapshotID:       "snap-2",
			Generation:       2,
			BaseTemplateID:   "base-template",
			OwnerFingerprint: "fp-1",
		},
		VolumeMount: &VolumeMountConfig{Enabled: true, VolumeID: "vol-1"},
	}
	incoming := &TenantSandboxConfig{
		SandboxType: "docker",
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.NotNil(t, out.SkillImage)
	require.Equal(t, "snap-2", out.SkillImage.SnapshotID)
	require.Equal(t, 2, out.SkillImage.Generation)
	require.Equal(t, "base-template", out.SkillImage.BaseTemplateID)
	require.Equal(t, "fp-1", out.SkillImage.OwnerFingerprint)
	require.NotNil(t, out.VolumeMount)
	require.Equal(t, "vol-1", out.VolumeMount.VolumeID)

	out.SkillImage.SnapshotID = "mutated"
	require.Equal(t, "snap-2", existing.SkillImage.SnapshotID,
		"merge must copy the stored image, not share the pointer")
}

func TestMergeSandboxConfigForUpdateKeepsSkillRolloutWhenEditorOmitsIt(t *testing.T) {
	existing := &TenantSandboxConfig{
		SandboxType:  "docker",
		SkillRollout: SkillRolloutNewSession,
	}
	incoming := &TenantSandboxConfig{
		SandboxType: "docker",
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, SkillRolloutNewSession, out.SkillRollout,
		"a runtime save must not reset the skills-panel rollout choice")
}

func TestMergeSandboxConfigForUpdateHonoursExplicitSkillRollout(t *testing.T) {
	existing := &TenantSandboxConfig{SkillRollout: SkillRolloutNewSession}
	incoming := &TenantSandboxConfig{SkillRollout: SkillRolloutNextTurn}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, SkillRolloutNextTurn, out.SkillRollout)
}

func TestMergeSandboxConfigForUpdateDoesNotMutateInputs(t *testing.T) {
	existing := &TenantSandboxConfig{
		EnvVars: map[string]string{"HF_TOKEN": "old-token"},
	}
	incoming := &TenantSandboxConfig{
		EnvVars: map[string]string{"HF_TOKEN": RedactedSecretPlaceholder},
	}

	_ = mustMergeSandbox(t, incoming, existing)

	require.Equal(t, RedactedSecretPlaceholder, incoming.EnvVars["HF_TOKEN"],
		"merge must not mutate the incoming payload")
	require.Equal(t, "old-token", existing.EnvVars["HF_TOKEN"],
		"merge must not mutate the stored config")
}

func TestMergeSandboxConfigForUpdateKeepsAllocationPolicyWhenOmitted(t *testing.T) {
	existing := &TenantSandboxConfig{AllocationMode: SandboxAllocationUser, UserSandboxEmptyRetentionDays: 30}
	out := mustMergeSandbox(t, &TenantSandboxConfig{}, existing)
	require.Equal(t, SandboxAllocationUser, out.AllocationMode)
	require.Equal(t, 30, out.UserSandboxEmptyRetentionDays)
}

func TestMergeSandboxConfigForUpdateHonoursExplicitSessionMode(t *testing.T) {
	existing := &TenantSandboxConfig{AllocationMode: SandboxAllocationUser}
	out := mustMergeSandbox(t, &TenantSandboxConfig{AllocationMode: SandboxAllocationSession}, existing)
	require.Equal(t, SandboxAllocationSession, out.AllocationMode)
}

func mustMergeSandbox(t *testing.T, next, old *TenantSandboxConfig) *TenantSandboxConfig {
	t.Helper()
	out, err := MergeSandboxConfigForUpdate(next, old)
	require.NoError(t, err)
	return out
}

func TestMergeSandboxConfigRejectsCredentialRetargeting(t *testing.T) {
	old := &TenantSandboxConfig{SandboxType: "docker", Docker: &DockerSandboxConfig{Host: "unix:///a", TLSCertPath: "original"}, EnvVars: map[string]string{"TOKEN": "secret"}}
	for name, edit := range map[string]func(*TenantSandboxConfig){
		"host":    func(c *TenantSandboxConfig) { c.Docker.Host = "unix:///other" },
		"TLS":     func(c *TenantSandboxConfig) { c.Docker.TLSCertPath = "other" },
		"backend": func(c *TenantSandboxConfig) { c.SandboxType = "disabled" },
		"policy":  func(c *TenantSandboxConfig) { c.AllowPrivateEndpoints = true },
	} {
		t.Run(name, func(t *testing.T) {
			for _, value := range []string{"", RedactedSecretPlaceholder} {
				next := *SandboxConfigForResponse(old, true)
				docker := *next.Docker
				next.Docker = &docker
				next.EnvVars["TOKEN"] = value
				edit(&next)
				out, err := MergeSandboxConfigForUpdate(&next, old)
				require.ErrorContains(t, err, "re-enter")
				require.Nil(t, out)
			}
		})
	}
}
