package sandbox

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingExistenceChecker struct {
	exists bool
	calls  atomic.Int32
}

func (c *countingExistenceChecker) SessionExists(context.Context, SessionSandboxKey) (bool, error) {
	c.calls.Add(1)
	return c.exists, nil
}

type countingExecClient struct {
	*fakeRemoteClient
	mu             sync.Mutex
	bootstrapExecs int
	failNextWrite  map[string]bool
	recursiveCalls atomic.Int32
	listDirCalls   atomic.Int32
	recursiveFiles []RemoteDirEntry
}

func (c *countingExecClient) Exec(ctx context.Context, handle RemoteSandboxHandle, req RemoteExecRequest) (*RemoteExecResult, error) {
	if strings.Contains(req.Command, "mkdir -p --") {
		c.mu.Lock()
		c.bootstrapExecs++
		c.mu.Unlock()
	}
	return c.fakeRemoteClient.Exec(ctx, handle, req)
}

func (c *countingExecClient) WriteFile(ctx context.Context, handle RemoteSandboxHandle, p string, data []byte) error {
	c.mu.Lock()
	shouldFail := c.failNextWrite[handle.ID()]
	if shouldFail {
		delete(c.failNextWrite, handle.ID())
	}
	c.mu.Unlock()
	if shouldFail {
		return &RemoteError{
			Kind:     RemoteErrorKindNotFound,
			Provider: SandboxTypeDocker,
			Op:       "WriteFile",
			Message:  "container vanished",
		}
	}
	return c.fakeRemoteClient.WriteFile(ctx, handle, p, data)
}

func (c *countingExecClient) ListDir(ctx context.Context, handle RemoteSandboxHandle, dir string) ([]RemoteDirEntry, error) {
	c.listDirCalls.Add(1)
	return c.fakeRemoteClient.ListDir(ctx, handle, dir)
}

func (c *countingExecClient) ListFilesRecursive(_ context.Context, _ RemoteSandboxHandle, _ string) ([]RemoteDirEntry, error) {
	c.recursiveCalls.Add(1)
	return append([]RemoteDirEntry(nil), c.recursiveFiles...), nil
}

func (c *countingExecClient) bootstrapCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bootstrapExecs
}

func newTurnCacheTestManager(t *testing.T, client RemoteSandboxClient, checker SessionExistenceChecker) *SessionBoundManager {
	t.Helper()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         checker,
		SkipHealthProbe: true,
	})
	require.NoError(t, err)
	return mgr
}

func TestWebTurnCacheDeduplicatesResolveAndDirPrepAcrossConcurrentWrites(t *testing.T) {
	client := &countingExecClient{
		fakeRemoteClient: newFakeRemoteClient(SandboxTypeDocker),
		failNextWrite:    map[string]bool{},
	}
	checker := &countingExistenceChecker{exists: true}
	mgr := newTurnCacheTestManager(t, client, checker)

	baseCtx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	turnCtx, endTurn, err := mgr.BeginSessionTurn(baseCtx, "sess-web-fast")
	require.NoError(t, err)
	defer endTurn()

	// Warm initial handle & dir bootstrap (lifecycle.Resolve checks existence
	// before and after initial container creation).
	require.NoError(t, mgr.WriteSessionWorkspaceFile(turnCtx, "sess-web-fast", "/workspace/init.txt", []byte("0")))
	initialResolveChecks := checker.calls.Load()
	require.GreaterOrEqual(t, initialResolveChecks, int32(1))
	require.Equal(t, 1, client.bootstrapCount())

	// 10 concurrent writes in the same turn reuse the cached handle and prepared dirs.
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := fmt.Sprintf("/workspace/file_%d.txt", i)
			errs <- mgr.WriteSessionWorkspaceFile(turnCtx, "sess-web-fast", path, []byte("hello"))
		}()
	}
	wg.Wait()
	close(errs)
	for werr := range errs {
		require.NoError(t, werr)
	}

	assert.Equal(t, initialResolveChecks, checker.calls.Load(),
		"subsequent concurrent writes in one Web turn must reuse cached handle without re-resolving")
	assert.Equal(t, 1, client.bootstrapCount(),
		"consecutive writes to the same container must skip redundant prepareSessionDirs execs")

	// Running a shell command invalidates preparedDirs (command could rm/symlink dirs),
	// so the next write re-verifies directories while still keeping the cached handle.
	_, _, err = mgr.ExecShellCommandWithOutputSnapshot(turnCtx, "sess-web-fast", "echo hi", ShellExecOptions{
		WorkDir: "/workspace",
		Timeout: 5 * time.Second,
	}, "")
	require.NoError(t, err)
	require.NoError(t, mgr.WriteSessionWorkspaceFile(turnCtx, "sess-web-fast", "/workspace/after_shell.txt", []byte("1")))
	assert.Equal(t, initialResolveChecks, checker.calls.Load())
	assert.GreaterOrEqual(t, client.bootstrapCount(), 2,
		"shell command execution must invalidate preparedDirs so the next write re-checks directories")
}

func TestWebTurnCacheInvalidatesAndRebuildsOnLostBinding(t *testing.T) {
	client := &countingExecClient{
		fakeRemoteClient: newFakeRemoteClient(SandboxTypeDocker),
		failNextWrite:    map[string]bool{},
	}
	checker := &countingExistenceChecker{exists: true}
	mgr := newTurnCacheTestManager(t, client, checker)

	baseCtx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	turnCtx, endTurn, err := mgr.BeginSessionTurn(baseCtx, "sess-lost")
	require.NoError(t, err)
	defer endTurn()

	require.NoError(t, mgr.WriteSessionWorkspaceFile(turnCtx, "sess-lost", "/workspace/a.txt", []byte("1")))
	firstHandle, ok, err := mgr.lookupSessionHandle(turnCtx, "sess-lost")
	require.NoError(t, err)
	require.True(t, ok)

	// Simulate the cached container vanishing externally.
	client.mu.Lock()
	client.failNextWrite[firstHandle.ID()] = true
	client.mu.Unlock()

	require.NoError(t, mgr.WriteSessionWorkspaceFile(turnCtx, "sess-lost", "/workspace/b.txt", []byte("2")))
	secondHandle, ok, err := mgr.lookupSessionHandle(turnCtx, "sess-lost")
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotEqual(t, firstHandle.ID(), secondHandle.ID(),
		"lost cached container must be dropped and replaced with a fresh sandbox")
}

func TestIMTurnNeverUsesWebTurnCache(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	checker := &countingExistenceChecker{exists: true}
	mgr := newTurnCacheTestManager(t, client, checker)

	imCtx := types.WithIMKnowledgeScope(
		context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000)),
		[]string{"kb-im-1"},
	)
	turnCtx, endTurn, err := mgr.BeginSessionTurn(imCtx, "sess-im")
	require.NoError(t, err)
	defer endTurn()

	assert.Nil(t, turnSandboxCacheFromContext(turnCtx),
		"IM turns must never attach or consult the Web turn handle cache")
}

func TestWalkSessionFilesUsesRecursiveListerWhenSupported(t *testing.T) {
	client := &countingExecClient{
		fakeRemoteClient: newFakeRemoteClient(SandboxTypeDocker),
		recursiveFiles: []RemoteDirEntry{
			{Path: "/workspace/output/a.pptx", Name: "a.pptx", Type: RemoteEntryFile, Size: 100},
			{Path: "/workspace/output/sub/b.png", Name: "b.png", Type: RemoteEntryFile, Size: 200},
		},
	}
	mgr := newTurnCacheTestManager(t, client, &countingExistenceChecker{exists: true})
	handle := &fakeRemoteHandle{id: "sb-rec", provider: SandboxTypeDocker}

	files, err := mgr.walkSessionFiles(context.Background(), handle, SessionOutputRoot, nil)
	require.NoError(t, err)
	require.Len(t, files, 2)
	assert.Equal(t, int32(1), client.recursiveCalls.Load(), "recursive lister must complete in a single call")
	assert.Equal(t, int32(0), client.listDirCalls.Load(), "single-exec recursive lister must not fall back to per-dir ListDir")
}
