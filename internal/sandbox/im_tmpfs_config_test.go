package sandbox

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	dockerimage "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
)

func TestValidateDockerWorkspaceTmpfsMB(t *testing.T) {
	// Default (0) is always allowed.
	require.NoError(t, ValidateDockerWorkspaceTmpfsMB(0, 0))
	require.NoError(t, ValidateDockerWorkspaceTmpfsMB(0, 2048<<20))

	// Valid bounds against default 2048 MiB memory (max allowed = 1024 MiB).
	require.NoError(t, ValidateDockerWorkspaceTmpfsMB(256, 0))
	require.NoError(t, ValidateDockerWorkspaceTmpfsMB(512, 0))
	require.NoError(t, ValidateDockerWorkspaceTmpfsMB(1024, 0))

	// Reject below min, negative, or above containerMemoryMB/2.
	for _, bad := range []int{-1, 128, 255, 1025, 2048} {
		err := ValidateDockerWorkspaceTmpfsMB(bad, 2048<<20)
		require.ErrorIs(t, err, ErrInvalidDockerConfig, "tmpfsMB=%d", bad)
	}

	// Higher memory allows up to 2048 MiB cap.
	require.NoError(t, ValidateDockerWorkspaceTmpfsMB(2048, 4096<<20))
	require.ErrorIs(t, ValidateDockerWorkspaceTmpfsMB(2049, 8192<<20), ErrInvalidDockerConfig)
}

func TestResolveEffectiveConfig_WorkspaceTmpfsMB(t *testing.T) {
	cfg, err := ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image:            "octo-sandbox:test",
			MemoryLimitMB:    3072,
			WorkspaceTmpfsMB: 1024,
		},
	}, DefaultConfig())
	require.NoError(t, err)
	require.Equal(t, int64(1024)<<20, cfg.DockerWorkspaceTmpfsBytes)

	_, err = ResolveEffectiveConfig(&types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image:            "octo-sandbox:test",
			MemoryLimitMB:    2048,
			WorkspaceTmpfsMB: 1536, // exceeds 2048/2
		},
	}, DefaultConfig())
	require.ErrorIs(t, err, ErrInvalidDockerConfig)
}

func TestRestrictIMSandboxConfig_ClampsTmpfsToIMMemoryHalf(t *testing.T) {
	cleanID := "sha256:" + strings.Repeat("a", 64)
	t.Setenv(IMTrustedImageEnv, cleanID)

	ctx := types.WithIMKnowledgeScope(context.Background(), []string{"kb-1"})
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID:  "s-1",
		TenantID:   7,
		ConfigID:   "cfg-1",
		AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	})
	tenantCfg := &types.TenantSandboxConfig{
		SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{
			Image:            "octo-sandbox:test",
			MemoryLimitMB:    4096,
			WorkspaceTmpfsMB: 2048,
		},
	}
	effective, err := ResolveEffectiveConfig(tenantCfg, DefaultConfig())
	require.NoError(t, err)
	require.NoError(t, restrictIMSandboxConfig(ctx, "cfg-1", tenantCfg, effective))
	require.Equal(t, IMMaxMemoryBytes, effective.DockerMemoryBytes)
	// IM caps container memory at 3 GiB, so tmpfs is clamped to 1536 MiB (half of 3 GiB).
	require.Equal(t, IMMaxMemoryBytes/2, effective.DockerWorkspaceTmpfsBytes)
}

func TestIMLimitedDockerEngine_PropagatesConfiguredTmpfs(t *testing.T) {
	var captured client.ContainerCreateOptions
	fake := &fakeDockerEngineAPI{
		containerCreate: func(_ context.Context, opts client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
			captured = opts
			return client.ContainerCreateResult{ID: "ctr-1"}, nil
		},
	}
	c := newDockerRemoteClientWithAPI(fake, dockerRuntimeSettings{
		Image:               "sha256:" + strings.Repeat("b", 64),
		MemoryBytes:         3072 << 20,
		WorkspaceTmpfsBytes: 1024 << 20,
		PidsLimit:           256,
		CPULimit:            2,
		NetworkMode:         "none",
	})
	c.restrictToIM()

	_, err := c.api.ContainerCreate(context.Background(), client.ContainerCreateOptions{
		HostConfig: &container.HostConfig{},
	})
	require.NoError(t, err)
	require.Equal(t, formatIMWorkspaceTmpfs(1024<<20), captured.HostConfig.Tmpfs[SessionWorkspaceRoot])
	require.Equal(t, imTmpTmpfs, captured.HostConfig.Tmpfs["/tmp"])
}

func TestVerifyIMDockerContainerForTmpfs(t *testing.T) {
	imageID := "sha256:" + strings.Repeat("c", 64)
	policy := strings.Repeat("d", 64)
	key := SessionSandboxKey{TenantID: 7, SessionID: "sess-1"}
	binding := SessionSandboxBinding{
		SandboxID: "ctr-1",
		ConfigID:  "cfg-1",
		Provider:  SandboxTypeDocker,
	}
	pids := int64(256)
	makeContainer := func(tmpfsOpt string) container.InspectResponse {
		return container.InspectResponse{
			ID:    "ctr-1",
			Image: imageID,
			Config: &container.Config{
				Labels: map[string]string{
					dockerManagedLabel:           "true",
					remoteMetadataTenantID:       "7",
					remoteMetadataSessionID:      "sess-1",
					remoteMetadataConfigID:       "cfg-1",
					remoteMetadataProvider:       string(SandboxTypeDocker),
					remoteMetadataBindingVersion: "1",
					remoteMetadataIMPolicy:       policy,
				},
				Env: []string{
					skillOutputEnvVar + "=" + SessionOutputRoot,
					sessionInputEnvVar + "=" + SessionInputRoot,
				},
			},
			HostConfig: &container.HostConfig{
				NetworkMode:    "none",
				ReadonlyRootfs: true,
				Tmpfs: map[string]string{
					SessionWorkspaceRoot: tmpfsOpt,
					"/tmp":               imTmpTmpfs,
				},
				ShmSize:     64 << 20,
				CapDrop:     []string{"ALL"},
				SecurityOpt: []string{"no-new-privileges"},
				Resources: container.Resources{
					Memory:     3072 << 20,
					MemorySwap: 3072 << 20,
					NanoCPUs:   int64(2 * 1e9),
					PidsLimit:  &pids,
				},
			},
		}
	}
	img := image.InspectResponse{ID: imageID, Config: &dockerimage.DockerOCIImageConfig{}}

	// Exact configured 1024 MiB passes active check.
	require.NoError(t, verifyIMDockerContainerForTmpfs(
		makeContainer(formatIMWorkspaceTmpfs(1024<<20)), img, binding, key, imageID, policy, 1024<<20, false,
	))
	// Mismatched 1024 MiB fails active check when 512 MiB is expected.
	require.Error(t, verifyIMDockerContainerForTmpfs(
		makeContainer(formatIMWorkspaceTmpfs(1024<<20)), img, binding, key, imageID, policy, 512<<20, false,
	))
	// During policy rotation (allowLegacyTmpfs=true), prior valid 512 MiB or 1024 MiB is allowed to stop/rotate.
	require.NoError(t, verifyIMDockerContainerForTmpfs(
		makeContainer(formatIMWorkspaceTmpfs(512<<20)), img, binding, key, imageID, policy, 1024<<20, true,
	))
	// Tampered oversized tmpfs (> memory/2) is rejected even during rotation.
	require.Error(t, verifyIMDockerContainerForTmpfs(
		makeContainer(formatIMWorkspaceTmpfs(2048<<20)), img, binding, key, imageID, policy, 1024<<20, true,
	))
}

func TestEffectiveIMProjectLimits(t *testing.T) {
	// Default fallback.
	proj, file := EffectiveIMProjectLimits(context.Background())
	require.Equal(t, int64(IMMaxProjectBytes), proj)
	require.Equal(t, int64(IMMaxProjectFileBytes), file)

	// Custom limits propagate; file is capped at project total.
	ctx := types.WithIMProjectLimits(context.Background(), types.IMProjectLimits{
		MaxProjectBytes: 768 << 20,
		MaxFileBytes:    200 << 20,
	})
	proj, file = EffectiveIMProjectLimits(ctx)
	require.Equal(t, int64(768)<<20, proj)
	require.Equal(t, int64(200)<<20, file)

	tightCtx := types.WithIMProjectLimits(context.Background(), types.IMProjectLimits{
		MaxProjectBytes: 150 << 20,
		MaxFileBytes:    200 << 20,
	})
	proj, file = EffectiveIMProjectLimits(tightCtx)
	require.Equal(t, int64(150)<<20, proj)
	require.Equal(t, int64(150)<<20, file)
}

type fakeDockerEngineAPI struct {
	dockerEngineAPI
	containerCreate func(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error)
}

func (f *fakeDockerEngineAPI) ContainerCreate(ctx context.Context, opts client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	return f.containerCreate(ctx, opts)
}
