//go:build docker_integration

package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
)

type imProjectBlockingAttach struct {
	dockerEngineAPI
	started chan struct{}
	once    sync.Once
}

func (e *imProjectBlockingAttach) ExecAttach(
	ctx context.Context, execID string, options client.ExecAttachOptions,
) (client.ExecAttachResult, error) {
	e.once.Do(func() { close(e.started) })
	<-ctx.Done()
	return client.ExecAttachResult{}, ctx.Err()
}

func TestDockerIMProjectIntegration(t *testing.T) {
	isolateDockerEnabled(t)
	t.Setenv(DockerBackendEnabledEnv, "true")
	cfg := dockerIntegrationConfig(t)
	cfg.DockerNetworkMode = "none"
	sid := "project-" + uuid.NewString()
	key := SessionSandboxKey{TenantID: dockerIntegrationTenantID, SessionID: sid}
	ctx, cancel := context.WithTimeout(types.WithSandboxTenantID(t.Context(), key.TenantID), 4*time.Minute)
	defer cancel()
	ctx = types.WithIMKnowledgeScope(types.WithSessionID(ctx, sid), []string{"kb"})
	ctx = context.WithValue(ctx, types.TenantIDContextKey, key.TenantID)
	ctx = types.WithIMSandboxPolicy(ctx, strings.Repeat("a", 64))
	var allowed atomic.Bool
	allowed.Store(true)
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		TenantID: key.TenantID, SessionID: sid, ConfigID: "project", AllowProject: true,
		Revalidate: func(context.Context) error {
			if !allowed.Load() {
				return types.ErrIMSandboxDenied
			}
			return nil
		},
	})
	resolver, err := NewTenantSandboxResolver(TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: NewDisabledManager(), Store: NewMemorySessionSandboxBindingStore(),
		Checker: imOriginalSession{key},
		Loader: &stubTenantConfigLoader{result: ResolvedTenantSandboxConfig{Found: true, Config: &types.TenantSandboxConfig{
			SandboxType: "docker",
			Docker:      &types.DockerSandboxConfig{Image: cfg.DockerImage, Host: cfg.DockerHost, NetworkMode: "none"},
		}}},
	})
	require.NoError(t, err)
	manager, err := resolver.Resolve(ctx, key.TenantID, "project")
	require.NoError(t, err)
	im, ok := manager.(*SessionBoundManager)
	require.True(t, ok)
	prepared, err := im.PrepareIMBinding(ctx, sid, false)
	require.NoError(t, err)
	id, err := im.EnsureIMSession(prepared, sid, true)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer done()
		require.NoError(t, im.dockerClient.Delete(cleanup, id))
	})
	safe := WithIMExpectedSandbox(prepared, sid, id)

	content := bytes.Repeat([]byte("synthetic-project-content\n"), 8192)
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	require.NoError(t, im.RestoreIMProjectFile(
		safe, sid, id, "slides/deck.bin", digest, int64(len(content)), bytes.NewReader(content),
	))
	require.ErrorIs(t, im.RestoreIMProjectFile(
		safe, sid, id, "slides/deck.bin", digest, int64(len(content)), bytes.NewReader(content),
	), ErrIMProjectExists, "restore must never replace an existing project file")
	emptyDigest := fmt.Sprintf("%x", sha256.Sum256(nil))
	require.NoError(t, im.RestoreIMProjectFile(
		safe, sid, id, "notes/empty.txt", emptyDigest, 0, bytes.NewReader(nil),
	))
	snapshot, err := im.InspectIMProject(safe, sid, id)
	require.NoError(t, err)
	require.True(t, snapshot.Present)
	require.Len(t, snapshot.Files, 2)
	require.Equal(t, int64(len(content)), snapshot.TotalBytes)
	require.Equal(t, "notes/empty.txt", snapshot.Files[0].Path)
	require.Equal(t, "slides/deck.bin", snapshot.Files[1].Path)
	require.Equal(t, digest, snapshot.Files[1].SHA256)
	read, err := im.ReadIMProjectFile(safe, sid, id, "slides/deck.bin", digest, int64(len(content)), int64(len(content))+1024)
	require.NoError(t, err)
	require.Equal(t, content, read)
	require.Equal(t, emptyDigest, snapshot.Files[0].SHA256)

	for _, rel := range []string{"../output/escape", "/workspace/output/escape", "slides/../../escape"} {
		require.ErrorIs(t, im.RestoreIMProjectFile(
			safe, sid, id, rel, digest, int64(len(content)), bytes.NewReader(content),
		), ErrIMProjectInvalid, rel)
	}
	require.ErrorIs(t, im.RestoreIMProjectFile(
		safe, sid, id, "bad-digest.bin", strings.Repeat("a", 64), 1, strings.NewReader("x"),
	), ErrIMProjectInvalid)
	require.ErrorIs(t, im.RestoreIMProjectFile(
		safe, sid, id, "truncated.bin", strings.Repeat("b", 64), 10, strings.NewReader("short"),
	), ErrIMProjectInvalid)
	require.ErrorIs(t, im.RestoreIMProjectFile(
		safe, sid, id, "extra.bin", fmt.Sprintf("%x", sha256.Sum256([]byte("1234"))), 4, strings.NewReader("12345"),
	), ErrIMProjectInvalid)

	link := SessionProjectRoot + "/link"
	hard := SessionProjectRoot + "/hard"
	run := func(command string) {
		t.Helper()
		result, runErr := im.ExecIMShell(safe, sid, id, command, SessionWorkspaceRoot, 30*time.Second, nil)
		require.NoError(t, runErr)
		require.True(t, result.IsSuccess(), result.Stderr)
	}
	run("ln -s /etc/passwd " + link)
	_, err = im.InspectIMProject(safe, sid, id)
	require.ErrorIs(t, err, ErrIMProjectInvalid)
	_, err = im.ReadIMProjectFile(safe, sid, id, "link", strings.Repeat("a", 64), 1, 16)
	require.ErrorIs(t, err, ErrIMProjectInvalid)
	run("rm -- " + link)
	run("ln " + SessionProjectRoot + "/slides/deck.bin " + hard)
	_, err = im.InspectIMProject(safe, sid, id)
	require.ErrorIs(t, err, ErrIMProjectInvalid)
	_, err = im.ReadIMProjectFile(safe, sid, id, "hard", digest, int64(len(content)), int64(len(content))+1024)
	require.ErrorIs(t, err, ErrIMProjectInvalid)
	run("rm -- " + hard)

	wrong := WithIMExpectedSandbox(prepared, sid, "wrong-"+id)
	_, err = im.InspectIMProject(wrong, sid, id)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = im.ReadIMProjectFile(wrong, sid, id, "slides/deck.bin", digest, int64(len(content)), int64(len(content))+1024)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)

	allowed.Store(false)
	_, err = im.InspectIMProject(safe, sid, id)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	allowed.Store(true)

	live, err := im.dockerClient.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.True(t, live.Container.State.Running)

	limited, ok := im.dockerClient.api.(*imLimitedDockerEngine)
	require.True(t, ok)
	original := limited.dockerEngineAPI
	blocking := &imProjectBlockingAttach{
		dockerEngineAPI: original, started: make(chan struct{}),
	}
	limited.dockerEngineAPI = blocking
	defer func() { limited.dockerEngineAPI = original }()
	readCtx, cancelRead := context.WithCancel(safe)
	readDone := make(chan error, 1)
	go func() {
		_, readErr := im.ReadIMProjectFile(
			readCtx, sid, id, "slides/deck.bin", digest, int64(len(content)), int64(len(content))+1024,
		)
		readDone <- readErr
	}()
	select {
	case <-blocking.started:
	case <-time.After(10 * time.Second):
		t.Fatal("project read didn't start before cancellation")
	}
	cancelRead()
	select {
	case err = <-readDone:
		require.Error(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("canceled project read did not abort")
	}
	stopped, err := im.dockerClient.api.ContainerInspect(context.WithoutCancel(ctx), id, client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.NotNil(t, stopped.Container.State)
	require.False(t, stopped.Container.State.Running, "canceled project read must stop the bound container")
	stoppedCtx := WithIMRequireRunning(safe)
	_, err = im.InspectIMProject(stoppedCtx, sid, id)
	require.Error(t, err, "a stopped project container must not become a fresh empty snapshot")
	_, err = im.ReadIMProjectFile(
		stoppedCtx, sid, id, "slides/deck.bin", digest, int64(len(content)), int64(len(content))+1024,
	)
	require.Error(t, err)
	stillStopped, err := im.dockerClient.api.ContainerInspect(context.WithoutCancel(ctx), id, client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.NotNil(t, stillStopped.Container.State)
	require.False(t, stillStopped.Container.State.Running, "project read must never restart the frozen container")
}

func TestDockerIMProjectTwoTurnIntegration(t *testing.T) {
	isolateDockerEnabled(t)
	t.Setenv(DockerBackendEnabledEnv, "true")
	cfg := dockerIntegrationConfig(t)
	cfg.DockerNetworkMode = "none"
	sid := "project-turns-" + uuid.NewString()
	key := SessionSandboxKey{TenantID: dockerIntegrationTenantID, SessionID: sid}
	base, cancel := context.WithTimeout(types.WithSandboxTenantID(t.Context(), key.TenantID), 4*time.Minute)
	defer cancel()
	base = context.WithValue(base, types.TenantIDContextKey, key.TenantID)
	base = types.WithSessionID(base, sid)
	base = types.WithIMKnowledgeScope(base, []string{"kb"})
	base = types.WithIMSandboxPolicy(base, strings.Repeat("c", 64))
	grantForTurn := func() context.Context {
		return types.WithIMSandboxGrant(base, types.IMSandboxGrant{
			TenantID: key.TenantID, SessionID: sid, ConfigID: "project", AllowProject: true,
			Revalidate: func(context.Context) error { return nil },
		})
	}
	resolver, err := NewTenantSandboxResolver(TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: NewDisabledManager(), Store: NewMemorySessionSandboxBindingStore(),
		Checker: imOriginalSession{key},
		Loader: &stubTenantConfigLoader{result: ResolvedTenantSandboxConfig{Found: true, Config: &types.TenantSandboxConfig{
			SandboxType: "docker",
			Docker:      &types.DockerSandboxConfig{Image: cfg.DockerImage, Host: cfg.DockerHost, NetworkMode: "none"},
		}}},
	})
	require.NoError(t, err)
	manager, err := resolver.Resolve(grantForTurn(), key.TenantID, "project")
	require.NoError(t, err)
	im, ok := manager.(*SessionBoundManager)
	require.True(t, ok)

	firstCtx := grantForTurn()
	prepared1, err := im.PrepareIMBinding(firstCtx, sid, false)
	require.NoError(t, err)
	id1, err := im.EnsureIMSession(prepared1, sid, true)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.WithoutCancel(base), time.Minute)
		defer done()
		require.NoError(t, im.dockerClient.Delete(cleanup, id1))
	})
	safe1 := WithIMExpectedSandbox(prepared1, sid, id1)
	content1 := bytes.Repeat([]byte("first-turn-project\n"), 2048)
	digest1 := fmt.Sprintf("%x", sha256.Sum256(content1))
	require.NoError(t, im.RestoreIMProjectFile(
		safe1, sid, id1, "slides/deck.bin", digest1, int64(len(content1)), bytes.NewReader(content1),
	))
	read1, err := im.ReadIMProjectFile(
		safe1, sid, id1, "slides/deck.bin", digest1, int64(len(content1)), int64(len(content1))+1024,
	)
	require.NoError(t, err)
	require.Equal(t, content1, read1)
	require.NoError(t, im.StopIMSession(safe1, sid, id1))
	stopped1, err := im.dockerClient.api.ContainerInspect(context.WithoutCancel(base), id1, client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.False(t, stopped1.Container.State.Running)

	// A new turn uses the same session, config, policy and native grant rules.
	// Preparation confirms the old container is stopped before the first
	// project write may start it with a clean tmpfs.
	secondCtx := grantForTurn()
	prepared2, err := im.PrepareIMBinding(secondCtx, sid, true)
	require.NoError(t, err)
	quiescedID, err := im.QuiesceIMSession(prepared2, sid, nil)
	require.NoError(t, err)
	require.Equal(t, id1, quiescedID)
	checkedID, err := im.EnsureIMSession(prepared2, sid, true)
	require.NoError(t, err)
	require.Equal(t, id1, checkedID)

	safe2 := WithIMExpectedSandbox(prepared2, sid, id1)
	content2 := bytes.Repeat([]byte("second-turn-project\n"), 2048)
	digest2 := fmt.Sprintf("%x", sha256.Sum256(content2))
	require.NoError(t, im.StartIMSession(safe2, sid, id1), "the new turn may start the prepared stopped container once")
	require.NoError(t, im.RestoreIMProjectFile(
		safe2, sid, id1, "slides/deck.bin", digest2, int64(len(content2)), bytes.NewReader(content2),
	), "a new turn must receive a clean tmpfs and restore the same path without overwriting old bytes")
	snapshot, err := im.InspectIMProject(safe2, sid, id1)
	require.NoError(t, err)
	require.True(t, snapshot.Present)
	require.Len(t, snapshot.Files, 1)
	require.Equal(t, digest2, snapshot.Files[0].SHA256)
	read2, err := im.ReadIMProjectFile(
		safe2, sid, id1, "slides/deck.bin", digest2, int64(len(content2)), int64(len(content2))+1024,
	)
	require.NoError(t, err)
	require.Equal(t, content2, read2)

	// Once this turn has bound the container, an exit is final: no restart,
	// replacement or cached snapshot may continue the turn.
	require.NoError(t, im.StopIMSession(safe2, sid, id1))
	strict := WithIMRequireRunning(WithIMExpectedSandbox(prepared2, sid, id1))
	require.Error(t, im.RestoreIMProjectFile(
		strict, sid, id1, "slides/late.bin", digest2, int64(len(content2)), bytes.NewReader(content2),
	))
	after, err := im.dockerClient.api.ContainerInspect(context.WithoutCancel(base), id1, client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.False(t, after.Container.State.Running, "a bound project container must not be restarted after it stops")
}
