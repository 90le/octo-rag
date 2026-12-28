package sandbox

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func globalTestConfig() *Config {
	cfg := &Config{
		Type:              SandboxTypeDocker,
		DefaultTimeout:    60 * time.Second,
		DockerImage:       "global-template",
		DockerIdleTTL:     10 * time.Minute,
		DockerHTTPTimeout: 30 * time.Second,
	}
	cfg.Network = resolveNetworkPolicy(nil)
	return cfg
}

func completeDockerTenantConfig() *types.TenantSandboxConfig {
	return &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "tenant-template", Host: "unix:///var/run/docker.sock"}}
}

func TestResolveEffectiveConfigNilTenantKeepsGlobal(t *testing.T) {
	global := globalTestConfig()

	got, err := ResolveEffectiveConfig(nil, global)

	require.NoError(t, err)
	require.Equal(t, *global, *got)
}

func TestResolveEffectiveConfigNilTenantMaterializesNetworkDefaults(t *testing.T) {
	global := &Config{Type: SandboxTypeDisabled, DefaultTimeout: time.Second}

	got, err := ResolveEffectiveConfig(nil, global)

	require.NoError(t, err)
	require.NotNil(t, got.Network.AllowInternetAccess)
	require.True(t, *got.Network.AllowInternetAccess)
	require.NotNil(t, got.Network.AllowPublicTraffic)
	require.False(t, *got.Network.AllowPublicTraffic)
}

func TestDefaultConfigMaterializesNetworkDefaults(t *testing.T) {
	got := DefaultConfig()

	require.NotNil(t, got.Network.AllowInternetAccess)
	require.True(t, *got.Network.AllowInternetAccess)
	require.NotNil(t, got.Network.AllowPublicTraffic)
	require.False(t, *got.Network.AllowPublicTraffic)
}

func TestResolveEffectiveConfigDoesNotMutateGlobal(t *testing.T) {
	global := globalTestConfig()

	_, err := ResolveEffectiveConfig(completeDockerTenantConfig(), global)

	require.NoError(t, err)
	require.Equal(t, "global-template", global.DockerImage,
		"resolution must not leak tenant values into the shared global config")
}

// The point of the whole design: a named config never picks up the deployment's
// endpoint, domain or key, so what it does not state it does not get.
func TestResolveEffectiveConfigDoesNotInheritProviderFields(t *testing.T) {
	global := globalTestConfig()

	got, err := ResolveEffectiveConfig(completeDockerTenantConfig(), global)

	require.NoError(t, err)
	require.Equal(t, "tenant-template", got.DockerImage)
}

func TestResolveEffectiveConfigAppliesTimeoutsAndTTL(t *testing.T) {
	global := globalTestConfig()
	tenantCfg := completeDockerTenantConfig()
	tenantCfg.DefaultTimeoutSec = 90
	tenantCfg.Docker.HTTPTimeoutSec = 15
	tenantCfg.Docker.IdleTTLSeconds = 600
	tenantCfg.TerminalIdleDisconnectSec = 1200

	got, err := ResolveEffectiveConfig(tenantCfg, global)

	require.NoError(t, err)
	require.Equal(t, 90*time.Second, got.DefaultTimeout)
	require.Equal(t, 15*time.Second, got.DockerHTTPTimeout)
	require.Equal(t, 600*time.Second, got.DockerIdleTTL)
	require.Equal(t, 20*time.Minute, got.TerminalIdleDisconnect)
}

func TestResolveEffectiveConfigTerminalIdleFallsBackToBuiltIn(t *testing.T) {
	global := globalTestConfig()
	global.TerminalIdleDisconnect = 3 * time.Hour

	got, err := ResolveEffectiveConfig(completeDockerTenantConfig(), global)

	require.NoError(t, err)
	require.Equal(t, DefaultTerminalIdleDisconnect, got.TerminalIdleDisconnect)
}

func TestResolveEffectiveConfigTuningFallsBackToBuiltIns(t *testing.T) {
	global := globalTestConfig()
	global.DockerIdleTTL = 10 * time.Minute
	global.DockerHTTPTimeout = 90 * time.Second

	got, err := ResolveEffectiveConfig(completeDockerTenantConfig(), global)

	require.NoError(t, err)
	require.Equal(t, DefaultDockerIdleTTL, got.DockerIdleTTL)
	require.Equal(t, DefaultDockerHTTPTimeout, got.DockerHTTPTimeout)
	require.Equal(t, global.DefaultTimeout, got.DefaultTimeout,
		"the execution timeout is deployment policy and does carry over")
}

func TestResolveEffectiveConfigDisabled(t *testing.T) {
	tenantCfg := &types.TenantSandboxConfig{SandboxType: "disabled"}

	got, err := ResolveEffectiveConfig(tenantCfg, globalTestConfig())

	require.NoError(t, err)
	require.Equal(t, SandboxTypeDisabled, got.Type)
}

func TestResolveEffectiveConfigRejectsUnknownType(t *testing.T) {
	tenantCfg := &types.TenantSandboxConfig{SandboxType: "quantum"}

	_, err := ResolveEffectiveConfig(tenantCfg, globalTestConfig())

	require.Error(t, err)
}

func TestResolveEffectiveConfigRejectsDockerHostNetwork(t *testing.T) {
	_, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image:       "weknora:test",
			NetworkMode: "host",
		},
	}, DefaultConfig())
	require.Error(t, err)
}

// A blank host must come out of config resolution already pointing at the
// daemon the Docker CLI would use, because that resolved value is what the
// connectivity check dials. Leaving it empty here is what made the check fail
// on a Colima or Docker Desktop host, where /var/run/docker.sock is absent.
func TestResolveEffectiveConfigDetectsLocalDockerHostWhenBlank(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///tmp/from-env.sock")

	effective, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker:      &types.DockerSandboxConfig{Image: "weknora:test"},
	}, DefaultConfig())

	require.NoError(t, err)
	require.Equal(t, "unix:///tmp/from-env.sock", effective.DockerHost)
}

func TestResolveEffectiveConfigMapsDockerNoneToDeniedEgress(t *testing.T) {
	effective, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image:       "weknora:test",
			NetworkMode: "none",
		},
	}, DefaultConfig())
	require.NoError(t, err)
	require.True(t, effective.Network.DeniesEgressByDefault(),
		"docker network_mode=none is this backend's deny-all switch")
}

func TestResolveEffectiveConfigKeepsDockerBridgeEgressOpen(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///tmp/from-env.sock")
	effective, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image:       "weknora:test",
			NetworkMode: "bridge",
		},
	}, DefaultConfig())
	require.NoError(t, err)
	require.False(t, effective.Network.DeniesEgressByDefault())
}

func TestResolveEffectiveConfigRejectsPlaintextDockerTCP(t *testing.T) {
	t.Setenv("WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS", "true")
	_, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType:           "docker",
		AllowPrivateEndpoints: true,
		Docker: &types.DockerSandboxConfig{
			Image: "weknora:test",
			Host:  "tcp://10.0.0.5:2376",
		},
	}, DefaultConfig())
	require.Error(t, err)
}

// The same bar has to apply to a host nobody typed. A blank field is filled in
// from DOCKER_HOST, and on a deployment pointed at a plaintext daemon that
// resolved value is what gets dialled — so validating only the stored string
// would accept a config that cannot work and say so only at the first sandbox.
func TestResolveEffectiveConfigRejectsResolvedPlaintextDockerTCP(t *testing.T) {
	t.Setenv("WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS", "true")
	t.Setenv("DOCKER_HOST", "tcp://10.0.0.5:2375")

	_, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType:           "docker",
		AllowPrivateEndpoints: true,
		Docker:                &types.DockerSandboxConfig{Image: "weknora:test"},
	}, DefaultConfig())
	require.Error(t, err)
}

// A resolved host is still only a daemon endpoint, so it answers to the same
// outbound policy an explicitly typed one does.
func TestResolveEffectiveConfigRejectsResolvedPrivateDockerHostWithoutOptIn(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://10.0.0.5:2376")

	_, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image:       "weknora:test",
			TLSCertPath: "/etc/weknora/docker-certs",
		},
	}, DefaultConfig())
	require.ErrorIs(t, err, ErrUnsafeOutboundURL)
}

// A missing image is a field the admin can see and fix in the form, so it must
// still be reported ahead of anything about the daemon endpoint.
func TestResolveEffectiveConfigReportsMissingImageBeforeHostProblems(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://10.0.0.5:2375")

	_, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
	}, DefaultConfig())
	require.ErrorIs(t, err, ErrSandboxConfigIncomplete)
}

func TestEffectiveTemplateIDPerProvider(t *testing.T) {
	require.Empty(t, EffectiveTemplateID(&Config{Type: SandboxTypeDisabled}))
	require.Empty(t, EffectiveTemplateID(nil))
}

func TestResolveEffectiveConfigUsesSkillSnapshotAsDockerImage(t *testing.T) {
	global := DefaultConfig()
	base := &types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image: "weknora/sandbox:base",
			Host:  "unix:///var/run/docker.sock",
		},
	}
	fp := SkillImageFingerprint("docker", "", "unix:///var/run/docker.sock")

	t.Run("usable snapshot overrides the base image", func(t *testing.T) {
		cfg := *base
		cfg.Docker = &types.DockerSandboxConfig{
			Image: "weknora/sandbox:base", Host: "unix:///var/run/docker.sock",
		}
		cfg.SkillImage = &types.SkillImageConfig{
			SnapshotID: "weknora-skill/weknora-sk-cfg1-g1", OwnerFingerprint: fp,
		}

		eff, err := ResolveEffectiveConfig(&cfg, global)

		require.NoError(t, err)
		require.Equal(t, "weknora-skill/weknora-sk-cfg1-g1", eff.DockerImage)
	})

	t.Run("fingerprint mismatch falls back to the base image", func(t *testing.T) {
		cfg := *base
		cfg.Docker = &types.DockerSandboxConfig{
			Image: "weknora/sandbox:base", Host: "unix:///var/run/docker.sock",
		}
		cfg.SkillImage = &types.SkillImageConfig{
			SnapshotID: "weknora-skill/weknora-sk-cfg1-g1", OwnerFingerprint: "another-daemon",
		}

		eff, err := ResolveEffectiveConfig(&cfg, global)

		require.NoError(t, err)
		require.Equal(t, "weknora/sandbox:base", eff.DockerImage,
			"a snapshot from another daemon is invisible; the session must still boot")
	})

	// A blank host follows the environment, so binding the fingerprint to the
	// resolved daemon would make "switch docker context" indistinguishable
	// from "rotate the credentials": sessions would silently lose every
	// skill, installs would be refused, and the snapshot prune would skip the
	// config forever. The images are on the same disk either way.
	t.Run("blank host survives a change of local daemon", func(t *testing.T) {
		newConfig := func() *types.TenantSandboxConfig {
			return &types.TenantSandboxConfig{
				SandboxType: "docker",
				Docker:      &types.DockerSandboxConfig{Image: "weknora/sandbox:base"},
				SkillImage: &types.SkillImageConfig{
					SnapshotID: "weknora-skill/weknora-sk-cfg1-g1",
					OwnerFingerprint: SkillOwnerFingerprint(&types.TenantSandboxConfig{
						SandboxType: "docker",
						Docker:      &types.DockerSandboxConfig{Image: "weknora/sandbox:base"},
					}),
				},
			}
		}

		for _, host := range []string{
			"unix:///tmp/colima.sock",
			"unix:///tmp/orbstack.sock",
		} {
			t.Setenv("DOCKER_HOST", host)
			cfg := newConfig()

			eff, err := ResolveEffectiveConfig(cfg, global)

			require.NoError(t, err)
			require.Equal(t, "weknora-skill/weknora-sk-cfg1-g1", eff.DockerImage,
				"DOCKER_HOST=%s must not retire the config's skill image", host)
			require.True(t, SkillImageActive(cfg))
		}
	})

	// An explicit host is still part of the identity: only an admin editing
	// the config can change it, and it may well be another machine.
	t.Run("an explicit host change retires the image", func(t *testing.T) {
		cfg := *base
		cfg.Docker = &types.DockerSandboxConfig{
			Image: "weknora/sandbox:base", Host: "tcp://198.51.100.10:2376",
			TLSCertPath: "/certs",
		}
		cfg.SkillImage = &types.SkillImageConfig{
			SnapshotID: "weknora-skill/weknora-sk-cfg1-g1", OwnerFingerprint: fp,
		}

		eff, err := ResolveEffectiveConfig(&cfg, global)

		require.NoError(t, err)
		require.Equal(t, "weknora/sandbox:base", eff.DockerImage)
	})
}

func TestSkillOwnerFingerprintForDocker(t *testing.T) {
	require.Empty(t, SkillOwnerFingerprint(&types.TenantSandboxConfig{SandboxType: "docker"}),
		"a docker type with no daemon block cannot own a snapshot")
	require.Empty(t, SkillOwnerFingerprint(&types.TenantSandboxConfig{SandboxType: "disabled"}))

	got := SkillOwnerFingerprint(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image: "img", Host: "unix:///var/run/docker.sock", TLSCertPath: "/certs",
		},
	})
	require.Equal(t, SkillImageFingerprint("docker", "/certs", "unix:///var/run/docker.sock"), got)
}

// SkillImageActive is what the agent side asks before telling a model about an
// installed skill, so it must agree with the template ResolveEffectiveConfig
// actually boots. Any disagreement means either skills that are announced and
// cannot run, or skills that are in the image and hidden.
func TestSkillImageActiveAgreesWithTheResolvedTemplate(t *testing.T) {
	global := DefaultConfig()
	fp := SkillOwnerFingerprint(completeDockerTenantConfig())
	cases := map[string]struct {
		config *types.TenantSandboxConfig
		want   bool
	}{
		"snapshot owned by the live credentials": {
			config: func() *types.TenantSandboxConfig {
				cfg := completeDockerTenantConfig()
				cfg.SkillImage = &types.SkillImageConfig{SnapshotID: "snap-1", OwnerFingerprint: fp}
				return cfg
			}(),
			want: true,
		},
		"snapshot from another account": {
			config: func() *types.TenantSandboxConfig {
				cfg := completeDockerTenantConfig()
				cfg.SkillImage = &types.SkillImageConfig{
					SnapshotID: "snap-1", OwnerFingerprint: "another-account",
				}
				return cfg
			}(),
			want: false,
		},
		"snapshot with no recorded owner": {
			config: func() *types.TenantSandboxConfig {
				cfg := completeDockerTenantConfig()
				cfg.SkillImage = &types.SkillImageConfig{SnapshotID: "snap-1"}
				return cfg
			}(),
			want: false,
		},
		"no snapshot yet": {
			config: completeDockerTenantConfig(),
			want:   false,
		},
		"backend that cannot snapshot": {
			config: &types.TenantSandboxConfig{
				SandboxType: "disabled",
				SkillImage: &types.SkillImageConfig{
					SnapshotID: "snap-1", OwnerFingerprint: fp,
				},
			},
			want: false,
		},
		"docker snapshot owned by the live daemon": {
			config: &types.TenantSandboxConfig{
				SandboxType: "docker",
				Docker: &types.DockerSandboxConfig{
					Image: "weknora/sandbox:base",
					Host:  "unix:///var/run/docker.sock",
				},
				SkillImage: &types.SkillImageConfig{
					SnapshotID: "weknora-skill/weknora-sk-cfg1-g1",
					OwnerFingerprint: SkillImageFingerprint(
						"docker", "", "unix:///var/run/docker.sock",
					),
				},
			},
			want: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			active := SkillImageActive(tc.config)
			require.Equal(t, tc.want, active)

			eff, err := ResolveEffectiveConfig(tc.config, global)
			require.NoError(t, err)
			booted := EffectiveTemplateID(eff)
			if active {
				require.Equal(t, tc.config.SkillImage.SnapshotID, booted)
				return
			}
			if tc.config.SkillImage != nil && tc.config.SkillImage.SnapshotID != "" {
				require.NotEqual(t, tc.config.SkillImage.SnapshotID, booted,
					"a skill declared unusable must not be the image the session boots")
			}
		})
	}

	require.False(t, SkillImageActive(nil))
}

func TestSkillImageFingerprintIsStableAndDiscriminating(t *testing.T) {
	a := SkillImageFingerprint("docker", "key-1", "https://a.example.com")
	require.Equal(t, a, SkillImageFingerprint("docker", "key-1", "https://a.example.com"))
	require.NotEqual(t, a, SkillImageFingerprint("docker", "key-2", "https://a.example.com"))
	require.NotEqual(t, a, SkillImageFingerprint("other", "key-1", "https://a.example.com"))
}

func TestParseSandboxTypeAcceptsHost(t *testing.T) {
	got, err := ParseSandboxType("host")
	require.NoError(t, err)
	require.Equal(t, SandboxTypeHost, got)
}

// host carries no endpoint or credential, so a bare config is complete.
func TestHostConfigNeedsNoProviderFields(t *testing.T) {
	require.Empty(t, MissingRequiredFields(&Config{Type: SandboxTypeHost}))
}

func TestResolveEffectiveConfigRequiresDeploymentOptInForStoredPrivateConfig(t *testing.T) {
	t.Setenv("WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS", "")
	_, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{AllowPrivateEndpoints: true}, globalTestConfig())
	require.ErrorIs(t, err, ErrUnsafeOutboundURL)
}
