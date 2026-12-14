//go:build docker_integration

package sandbox

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// Exercise the provider boundary below HTTP authorization. The ordinary
// container models a legacy conflicting Web binding, not permission to open
// a terminal on an IM conversation. Both managers share the same store.
func TestDockerIMIsolationIntegration(t *testing.T) {
	isolateDockerEnabled(t)
	t.Setenv(DockerBackendEnabledEnv, "true")
	image := integrationEnv(t, IMTrustedImageEnv)
	require.Regexp(t, imImageID, image)
	for _, first := range []string{"web-first", "im-first"} {
		t.Run(first, func(t *testing.T) {
			cfg := dockerIntegrationConfig(t)
			cfg.DockerNetworkMode = "none"
			web := newDockerIntegrationManager(t, cfg)
			ctx, cancel := context.WithTimeout(types.WithSandboxTenantID(t.Context(), dockerIntegrationTenantID), 3*time.Minute)
			defer cancel()
			inspected, err := web.dockerClient.api.ImageInspect(ctx, cfg.DockerImage)
			require.NoError(t, err)
			require.Equal(t, image, inspected.InspectResponse.ID, "the IM image must be the local CI build")
			const filename = SessionOutputRoot + "/report.txt"
			sid := "isolation-" + uuid.NewString()
			otherID := "history-" + uuid.NewString()
			for _, id := range []string{sid, otherID} {
				t.Cleanup(func() {
					cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
					defer done()
					require.NoError(t, web.DestroySession(cleanup, id))
				})
			}
			seed := func(id, value string) string {
				t.Helper()
				out := runDockerScript(t, ctx, web, id, fmt.Sprintf("open(%q, 'w').write(%q)", filename, value))
				require.True(t, out.IsSuccess())
				bound, ok := web.BoundSandboxID(ctx, id)
				require.True(t, ok)
				require.NotEmpty(t, bound)
				return bound
			}
			history := seed(otherID, "other user history")
			checkWeb := func(id, bound, value string) {
				t.Helper()
				current, ok := web.BoundSandboxID(ctx, id)
				require.True(t, ok)
				require.Equal(t, bound, current)
				data, err := web.ReadSessionFileBounded(ctx, id, filename, 1024)
				require.NoError(t, err)
				require.Equal(t, sha256.Sum256([]byte(value)), sha256.Sum256(data))
			}
			checkWeb(otherID, history, "other user history")
			var webID string
			if first == "web-first" {
				webID = seed(sid, "old Web report")
			}
			const configID = "docker-conformance"
			key := SessionSandboxKey{TenantID: dockerIntegrationTenantID, SessionID: sid}
			imCtx := types.WithIMKnowledgeScope(types.WithSessionID(ctx, sid), []string{"test-kb"})
			imCtx = types.WithIMSandboxPolicy(imCtx, strings.Repeat("a", 64))
			imCtx = types.WithIMSandboxGrant(imCtx, types.IMSandboxGrant{
				TenantID: key.TenantID, SessionID: sid, ConfigID: configID, AllowShell: true,
				Revalidate: func(context.Context) error { return nil },
			})
			resolver, err := NewTenantSandboxResolver(TenantSandboxResolverDeps{
				GlobalConfig: cfg, DefaultManager: NewDisabledManager(), Store: web.bindings, Checker: imOriginalSession{key},
				Loader: &stubTenantConfigLoader{result: ResolvedTenantSandboxConfig{Found: true, Config: &types.TenantSandboxConfig{
					SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: cfg.DockerImage, Host: cfg.DockerHost, CPULimit: 4, MemoryLimitMB: 4096, PidsLimit: 512},
				}}},
			})
			require.NoError(t, err)
			manager, err := resolver.Resolve(imCtx, key.TenantID, configID)
			require.NoError(t, err)
			im, ok := manager.(*SessionBoundManager)
			require.True(t, ok)
			prepared, err := im.PrepareIMBinding(imCtx, sid, webID != "")
			require.NoError(t, err)
			_, err = im.EnsureIMSession(prepared, sid, false)
			require.ErrorIs(t, err, ErrIMSandboxNotFound)
			imID, err := im.EnsureIMSession(prepared, sid, true)
			require.NoError(t, err)
			require.NotEmpty(t, imID)
			t.Cleanup(func() {
				cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer done()
				// Only remove the exact synthetic IM object for this random key.
				obj, err := im.dockerClient.api.ContainerInspect(cleanup, imID, client.ContainerInspectOptions{})
				require.NoError(t, err)
				require.Equal(t, imID, obj.Container.ID)
				require.NotNil(t, obj.Container.Config)
				require.Equal(t, imPhysicalKey(key).SessionID, obj.Container.Config.Labels[remoteMetadataSessionID])
				require.Equal(t, types.IMSandboxPolicyFromContext(imCtx), obj.Container.Config.Labels[remoteMetadataIMPolicy])
				require.NoError(t, im.dockerClient.Delete(cleanup, imID))
			})
			live, err := im.dockerClient.api.ContainerInspect(ctx, imID, client.ContainerInspectOptions{})
			require.NoError(t, err)
			host := live.Container.HostConfig
			require.NotNil(t, host)
			require.Equal(t, "none", string(host.NetworkMode))
			require.True(t, host.ReadonlyRootfs)
			require.Empty(t, host.Binds)
			require.Equal(t, imWorkspaceTmpfs, host.Tmpfs[SessionWorkspaceRoot])
			require.Equal(t, int64(IMMaxCPU*1e9), host.NanoCPUs)
			require.Equal(t, IMMaxMemoryBytes, host.Memory)
			require.NotNil(t, host.PidsLimit)
			require.Equal(t, IMMaxPIDs, *host.PidsLimit)

			safe := WithIMExpectedSandbox(prepared, sid, imID)
			res, err := im.ExecIMShell(safe, sid, imID, "printf 'IM report' > "+filename, SessionWorkspaceRoot, 30*time.Second, nil)
			require.NoError(t, err)
			require.True(t, res.IsSuccess())
			if first == "im-first" {
				webID = seed(sid, "old Web report")
			}
			require.NotEqual(t, webID, imID)
			require.NotEqual(t, history, imID)
			wrong := WithIMExpectedSandbox(prepared, sid, webID)
			_, err = im.ReadSessionFileBounded(wrong, sid, filename, 1024)
			require.Error(t, err)
			require.Error(t, im.StopIMSession(wrong, sid, webID))
			_, err = im.EnsureIMSession(types.WithSandboxTenantID(safe, key.TenantID+1), sid, false)
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			checkWeb(sid, webID, "old Web report")
			// Two readers use the same logical ID and file name concurrently.
			type digestResult struct {
				sum [sha256.Size]byte
				err error
			}
			read := func(c context.Context, m *SessionBoundManager) <-chan digestResult {
				ch := make(chan digestResult, 1)
				go func() {
					data, readErr := m.ReadSessionFileBounded(c, sid, filename, 1024)
					ch <- digestResult{sha256.Sum256(data), readErr}
				}()
				return ch
			}
			a, b := read(ctx, web), read(safe, im)
			webData, imData := <-a, <-b
			require.NoError(t, webData.err)
			require.NoError(t, imData.err)
			require.Equal(t, sha256.Sum256([]byte("old Web report")), webData.sum)
			require.Equal(t, sha256.Sum256([]byte("IM report")), imData.sum)
			require.NoError(t, im.StopIMSession(safe, sid, imID))
			_, err = web.dockerClient.Connect(ctx, RemoteConnectRequest{SandboxID: imID})
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			stopped, err := im.dockerClient.api.ContainerInspect(ctx, imID, client.ContainerInspectOptions{})
			require.NoError(t, err)
			require.NotNil(t, stopped.Container.State)
			require.False(t, stopped.Container.State.Running)
			checkWeb(sid, webID, "old Web report")
			checkWeb(otherID, history, "other user history")
		})
	}
}
