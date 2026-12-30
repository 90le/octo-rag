package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func forkTestCommitSHA() string {
	return strings.Repeat("a", 40)
}

type fakeSnapshotDeleter struct {
	deleted []string
	err     error
}

func (f *fakeSnapshotDeleter) DeleteSnapshot(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return f.err
}

type fakeHandle struct {
	id string
}

func (h fakeHandle) ID() string                       { return h.id }
func (h fakeHandle) Provider() sandbox.RemoteProvider { return sandbox.SandboxTypeDocker }
func (h fakeHandle) Metadata() map[string]string      { return nil }

func pendingForkSession() *types.Session {
	return &types.Session{
		ID: "fork-1", TenantID: 1,
		ForkBootstrap: &types.ForkBootstrap{
			SnapshotID: "snap-1", CommitSHA: forkTestCommitSHA(),
			SourceSandboxID: "sbx-1", CreatedAt: time.Now().UTC(),
		},
	}
}

func forkKey() sandbox.SessionSandboxKey {
	return sandbox.SessionSandboxKey{TenantID: 1, SessionID: "fork-1"}
}

func TestTemplateOverrideReturnsSnapshotForPendingFork(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	b := NewForkBootstrapper(sessions, nil, nil, nil)

	got, err := b.TemplateOverride(context.Background(), forkKey())

	require.NoError(t, err)
	require.Equal(t, "snap-1", got)
}

func TestTemplateOverrideIsEmptyForOrdinarySession(t *testing.T) {
	sessions := newFakeSessionStore(&types.Session{ID: "fork-1", TenantID: 1})
	b := NewForkBootstrapper(sessions, nil, nil, nil)

	got, err := b.TemplateOverride(context.Background(), forkKey())

	require.NoError(t, err)
	require.Empty(t, got)
}

func TestTemplateOverrideIsEmptyForConsumedFork(t *testing.T) {
	s := pendingForkSession()
	at := time.Now().UTC()
	s.ForkBootstrap.ConsumedAt = &at
	sessions := newFakeSessionStore(s)
	b := NewForkBootstrapper(sessions, nil, nil, nil)

	got, err := b.TemplateOverride(context.Background(), forkKey())

	require.NoError(t, err)
	require.Empty(t, got)
}

func TestTemplateOverridePropagatesLookupError(t *testing.T) {
	sessions := newFakeSessionStore(nil)
	sessions.getErr = errors.New("db down")
	b := NewForkBootstrapper(sessions, nil, nil, nil)

	_, err := b.TemplateOverride(context.Background(), forkKey())

	require.Error(t, err)
}

func TestAfterCreateResetsWorkspaceThenConsumesAndDeletesSnapshot(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, snapshots)

	require.NoError(t, b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"}))

	require.Len(t, runner.calls, 1)
	script := runner.calls[0]
	require.Contains(t, script, "reset --hard "+forkTestCommitSHA())
	require.Contains(t, script, "reflog expire --expire=now --all")
	require.Contains(t, script, "gc --prune=now")
	require.Contains(t, script, "clean -fdx")
	require.Contains(t, script, "ORIG_HEAD")
	assertWorkspaceGitLayout(t, script)

	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
	require.NotNil(t, sessions.updatedBootstrap)
	require.True(t, sessions.updatedBootstrap.Consumed())
}

func TestAfterCreateConsumesWhenSnapshotDeleteFailsAfterReset(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	snapshots := &fakeSnapshotDeleter{err: sandbox.NewRemoteError(
		sandbox.SandboxTypeDocker, "DeleteSnapshot", sandbox.RemoteErrorKindConflict,
		"CubeMaster returned error code 130409: template attempt is already in progress: "+
			"snapshot snap-1 still has 2 active runtime ref(s): src@host, fork@host (HTTP 500)",
		nil,
	)}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, snapshots)

	err := b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"})

	require.NoError(t, err, "git reset succeeded; an in-use Cube snapshot must not destroy the sandbox")
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
	require.False(t, sessions.bootstrapCleared)
	require.True(t, sessions.updatedBootstrap.Consumed())
	require.Equal(t, "snap-1", sessions.updatedBootstrap.SnapshotID)

	got, overrideErr := b.TemplateOverride(context.Background(), forkKey())
	require.NoError(t, overrideErr)
	require.Empty(t, got, "retry must not boot another sandbox from the same snapshot")
}

func TestAfterCreateSkipsDeleteWhenSiblingStillNeedsSnapshot(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	sessions.unconsumed = []*types.Session{{
		ID: "fork-2", TenantID: 1,
		ForkBootstrap: &types.ForkBootstrap{
			SnapshotID: "snap-1", CreatedAt: time.Now().UTC(),
		},
	}}
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, snapshots)

	require.NoError(t, b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"}))

	require.Empty(t, snapshots.deleted, "a sibling still boots from this snapshot")
	require.True(t, sessions.updatedBootstrap.Consumed())
	require.Equal(t, "snap-1", sessions.updatedBootstrap.SnapshotID)
}

func TestAfterCreateResetFailKeepsSnapshotWhenClearFails(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	sessions.clearErr = errors.New("db down")
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 128, Stderr: "fatal: bad object " + forkTestCommitSHA(),
	}}
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, snapshots)

	err := b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"})

	require.Error(t, err)
	require.False(t, sessions.bootstrapCleared)
	require.Empty(t, snapshots.deleted)
	require.NotNil(t, sessions.source.ForkBootstrap)
}

func TestAfterCreateRewritesCopiedCheckpointsToNewSandboxID(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	committedAt := time.Date(2026, 9, 10, 9, 0, 1, 0, time.UTC)
	messages := newFakeMessageStore([]*types.Message{{
		ID: "a1", SessionID: "fork-1", Role: "assistant",
		SandboxCheckpoint: &types.SandboxCheckpoint{
			SandboxID: "sbx-1", CommitSHA: forkTestCommitSHA(), CommittedAt: committedAt,
		},
	}})
	b := NewForkBootstrapper(sessions, messages, runner, &fakeSnapshotDeleter{})

	require.NoError(t, b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"}))

	require.Equal(t, "sbx-2", messages.messages[0].SandboxCheckpoint.SandboxID)
	require.Equal(t, forkTestCommitSHA(), messages.messages[0].SandboxCheckpoint.CommitSHA)
	require.Equal(t, committedAt, messages.messages[0].SandboxCheckpoint.CommittedAt)
	require.True(t, sessions.updatedBootstrap.Consumed())
}

func TestAfterCreateRewriteFailureDoesNotConsumeBootstrap(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	snapshots := &fakeSnapshotDeleter{}
	messages := newFakeMessageStore([]*types.Message{{
		ID: "a1", SessionID: "fork-1", Role: "assistant",
		SandboxCheckpoint: &types.SandboxCheckpoint{
			SandboxID: "sbx-1", CommitSHA: "abc123",
		},
	}})
	messages.rewriteErr = errors.New("db down")
	b := NewForkBootstrapper(sessions, messages, runner, snapshots)

	err := b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"})

	require.Error(t, err)
	require.False(t, sessions.bootstrapCleared)
	require.Nil(t, sessions.updatedBootstrap)
	require.False(t, sessions.source.ForkBootstrap.Consumed())
	require.Empty(t, snapshots.deleted)
	require.Equal(t, "sbx-1", messages.messages[0].SandboxCheckpoint.SandboxID)

	got, overrideErr := b.TemplateOverride(context.Background(), forkKey())
	require.NoError(t, overrideErr)
	require.Equal(t, "snap-1", got, "retry must boot from the same snapshot")
}

func TestAfterCreateIsNoOpForOrdinarySession(t *testing.T) {
	sessions := newFakeSessionStore(&types.Session{ID: "fork-1", TenantID: 1})
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, &fakeSnapshotDeleter{})

	require.NoError(t, b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"}))
	require.Empty(t, runner.calls)
}

// 全有或全无：reset 失败必须返回 error，让 lifecycle 销毁这个沙箱。
func TestAfterCreateFailsWhenResetFails(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 128, Stderr: "fatal: bad object " + forkTestCommitSHA(),
	}}
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, snapshots)

	err := b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"})

	require.Error(t, err)
	// 引导失败时清空 bootstrap 并回收快照：下次 resolve 走全新沙箱路径。
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
	require.True(t, sessions.bootstrapCleared)
}

func TestAfterCreateRejectsInvalidCommitSHAWithoutExec(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	sessions.source.ForkBootstrap.CommitSHA = "HEAD; echo pwned"
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, snapshots)

	err := b.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"})

	require.Error(t, err)
	require.Empty(t, runner.calls)
	require.Contains(t, err.Error(), "invalid commit sha")
}

func TestForkResetScriptRejectsNonHexSHA(t *testing.T) {
	_, err := workspaceResetScript(sandbox.SessionWorkspaceRoot, sandbox.SessionGitDir, "abc123")
	require.Error(t, err)
	_, err = workspaceResetScript(sandbox.SessionWorkspaceRoot, sandbox.SessionGitDir, "")
	require.Error(t, err)
	_, err = workspaceResetScript(sandbox.SessionWorkspaceRoot, sandbox.SessionGitDir, forkTestCommitSHA()+";rm")
	require.Error(t, err)
}

func isolatedGitEnv(t *testing.T) []string {
	t.Helper()
	// Neither the temporary repository commands nor the reset script may
	// inherit the caller's repository, index, object store or config overrides.
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			env = append(env, entry)
		}
	}
	return append(env,
		"GIT_CONFIG_GLOBAL="+filepath.Join(t.TempDir(), "gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=WeKnora Agent",
		"GIT_AUTHOR_EMAIL=agent@weknora.local",
		"GIT_COMMITTER_NAME=WeKnora Agent",
		"GIT_COMMITTER_EMAIL=agent@weknora.local",
	)
}

func TestWithClientNilReceiver(t *testing.T) {
	var b *ForkBootstrapper
	require.Nil(t, b.WithClient(&recordingRemoteClient{}))
}

func TestOnCreateFailedAbandonsWhenSnapshotIsGone(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, nil, nil, snapshots)

	b.OnCreateFailed(context.Background(), forkKey(), sandbox.NewRemoteError(
		sandbox.SandboxTypeDocker, "Create", sandbox.RemoteErrorKindNotFound, "template gone", nil,
	))

	require.True(t, sessions.bootstrapCleared)
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)

	got, err := b.TemplateOverride(context.Background(), forkKey())
	require.NoError(t, err)
	require.Empty(t, got, "retry must boot an ordinary sandbox, not the dead snapshot")
}

func TestOnCreateFailedAbandonsWhenTemplateIsInvalid(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, nil, nil, snapshots)

	// Create HTTP 404 is classified as invalid_request, not not_found.
	b.OnCreateFailed(context.Background(), forkKey(), sandbox.NewRemoteError(
		sandbox.SandboxTypeDocker, "Create", sandbox.RemoteErrorKindInvalidRequest, "unknown template", nil,
	))

	require.True(t, sessions.bootstrapCleared)
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
}

func TestOnCreateFailedKeepsBootstrapOnTransientError(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, nil, nil, snapshots)

	b.OnCreateFailed(context.Background(), forkKey(), sandbox.NewRemoteError(
		sandbox.SandboxTypeDocker, "Create", sandbox.RemoteErrorKindUnavailable, "provider down", nil,
	))

	require.False(t, sessions.bootstrapCleared)
	require.Empty(t, snapshots.deleted)

	got, err := b.TemplateOverride(context.Background(), forkKey())
	require.NoError(t, err)
	require.Equal(t, "snap-1", got)
}

func TestOnCreateFailedIsNoOpWithoutPendingBootstrap(t *testing.T) {
	sessions := newFakeSessionStore(&types.Session{ID: "fork-1", TenantID: 1})
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, nil, nil, snapshots)

	b.OnCreateFailed(context.Background(), forkKey(), sandbox.NewRemoteError(
		sandbox.SandboxTypeDocker, "Create", sandbox.RemoteErrorKindNotFound, "template gone", nil,
	))

	require.False(t, sessions.bootstrapCleared)
	require.Empty(t, snapshots.deleted)
}

func TestAfterCreateWithClientUsesHandleNotRunner(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}}
	client := &recordingRemoteClient{execResult: &sandbox.RemoteExecResult{ExitCode: 0}}
	snapshots := &fakeSnapshotDeleter{}
	b := NewForkBootstrapper(sessions, newFakeMessageStore(nil), runner, snapshots)

	bound, ok := b.WithClient(client).(*ForkBootstrapper)
	require.True(t, ok)
	require.Same(t, client, bound.client)

	require.NoError(t, bound.AfterCreate(context.Background(), forkKey(), fakeHandle{id: "sbx-2"}))

	require.Empty(t, runner.calls, "AfterCreate must not Resolve via the session runner")
	require.Len(t, client.execs, 1)
	require.True(t, client.execs[0].Shell)
	require.Equal(t, sandbox.SessionWorkspaceRoot, client.execs[0].WorkDir)
	require.Equal(t, sandbox.DefaultSandboxExecUser, client.execs[0].User)
	require.Equal(t, workspaceResetTimeout, client.execs[0].Timeout)
	require.Contains(t, client.execs[0].Command, "reset --hard "+forkTestCommitSHA())
	require.Contains(t, client.execs[0].Command, "gc --prune=now")
	assertWorkspaceGitLayout(t, client.execs[0].Command)
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
	require.True(t, sessions.updatedBootstrap.Consumed())
}

type recordingRemoteClient struct {
	execs      []sandbox.RemoteExecRequest
	execResult *sandbox.RemoteExecResult
	execErr    error
}

func (c *recordingRemoteClient) Provider() sandbox.RemoteProvider { return sandbox.SandboxTypeDocker }
func (c *recordingRemoteClient) Capabilities() sandbox.RemoteSandboxCapabilities {
	return sandbox.RemoteSandboxCapabilities{}
}
func (c *recordingRemoteClient) Health(context.Context) error { return nil }
func (c *recordingRemoteClient) Create(
	context.Context, sandbox.RemoteCreateRequest,
) (sandbox.RemoteSandboxHandle, error) {
	panic("Create should not be called from AfterCreate")
}

func (c *recordingRemoteClient) Connect(
	context.Context, sandbox.RemoteConnectRequest,
) (sandbox.RemoteSandboxHandle, error) {
	panic("Connect should not be called from AfterCreate")
}

func (c *recordingRemoteClient) Get(context.Context, string) (*sandbox.RemoteSandboxSummary, error) {
	panic("Get should not be called from AfterCreate")
}

func (c *recordingRemoteClient) List(
	context.Context, sandbox.RemoteListFilter,
) ([]sandbox.RemoteSandboxSummary, error) {
	panic("List should not be called from AfterCreate")
}

func (c *recordingRemoteClient) Delete(context.Context, string) error {
	panic("Delete should not be called from AfterCreate")
}

func (c *recordingRemoteClient) Exec(
	_ context.Context, _ sandbox.RemoteSandboxHandle, req sandbox.RemoteExecRequest,
) (*sandbox.RemoteExecResult, error) {
	c.execs = append(c.execs, req)
	if c.execErr != nil {
		return nil, c.execErr
	}
	if c.execResult != nil {
		return c.execResult, nil
	}
	return &sandbox.RemoteExecResult{ExitCode: 0}, nil
}

func (c *recordingRemoteClient) WriteFile(context.Context, sandbox.RemoteSandboxHandle, string, []byte) error {
	panic("WriteFile should not be called from AfterCreate")
}

func (c *recordingRemoteClient) ReadFile(context.Context, sandbox.RemoteSandboxHandle, string) ([]byte, error) {
	panic("ReadFile should not be called from AfterCreate")
}

func (c *recordingRemoteClient) ListDir(
	context.Context, sandbox.RemoteSandboxHandle, string,
) ([]sandbox.RemoteDirEntry, error) {
	panic("ListDir should not be called from AfterCreate")
}

func (c *recordingRemoteClient) MakeDir(context.Context, sandbox.RemoteSandboxHandle, string) error {
	panic("MakeDir should not be called from AfterCreate")
}

func (c *recordingRemoteClient) Remove(context.Context, sandbox.RemoteSandboxHandle, string) error {
	panic("Remove should not be called from AfterCreate")
}

func (c *recordingRemoteClient) Stat(
	context.Context, sandbox.RemoteSandboxHandle, string,
) (*sandbox.RemoteStatEntry, error) {
	panic("Stat should not be called from AfterCreate")
}

var _ sandbox.RemoteSandboxClient = (*recordingRemoteClient)(nil)

// The existing three-argument fork fixture uses the "agent" checkpoint
// from TestSessionForkPersistentWorkspace. Runtime callers supply the ID.
func forkScopeMarker(sessionID, snapshotID, sha string, sourceAgentID ...string) string {
	if len(sourceAgentID) == 0 {
		return forkScopeMarkerForAgent(sessionID, snapshotID, sha, "agent")
	}
	return forkScopeMarkerForAgent(sessionID, snapshotID, sha, sourceAgentID[0])
}

func TestForkBootstrapperWritesMarkerOnOriginalHandle(t *testing.T) {
	session := pendingForkSession()
	session.ForkBootstrap.SourceAgentID = "agent-a"
	sessions := newFakeSessionStore(session)
	client := &recordingRemoteClient{}
	boot := NewForkBootstrapper(sessions, newFakeMessageStore(nil), nil, nil).WithClient(client)
	require.NoError(t, boot.AfterCreate(t.Context(), forkKey(), fakeHandle{id: "child"}))
	require.Len(t, client.execs, 1)
	cmd := client.execs[0].Command
	expected := forkScopeMarker(session.ID, "snap-1", forkTestCommitSHA(), session.ForkBootstrap.SourceAgentID)
	require.Equal(t, "fork:"+workspaceDigest([]byte("octo-fork-scope-v2:"+session.ID+":snap-1:"+forkTestCommitSHA()+":agent-a")), expected)
	require.NotEqual(t, expected, forkScopeMarkerForAgent(session.ID, "snap-1", forkTestCommitSHA(), "agent-b"))
	require.Equal(t, "agent-a", sessions.updatedBootstrap.SourceAgentID)
	require.Contains(t, cmd, expected)
	require.Less(t, strings.Index(cmd, "reset --hard"), strings.Index(cmd, expected))
	require.True(t, sessions.updatedBootstrap.Consumed())
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("shell unavailable")
	}
	root := t.TempDir()
	name := filepath.Join(root, webScopeFile)
	require.NoError(t, os.WriteFile(name, []byte("parent"), 0o600))
	// Execute the actual marker epilogue with a temporary work tree.
	start := strings.Index(cmd, "test ! -L")
	require.Positive(t, start)
	run := exec.CommandContext(t.Context(), shell, "-ec", "WORK_TREE=.\n"+cmd[start:])
	run.Dir = root
	out, err := run.CombinedOutput()
	require.NoError(t, err, string(out))
	data, err := os.ReadFile(name)
	require.NoError(t, err)
	require.Equal(t, expected, string(data))
}

func TestForkBootstrapperMarkerFailureKeepsSnapshot(t *testing.T) {
	sessions := newFakeSessionStore(pendingForkSession())
	snapshots := &fakeSnapshotDeleter{}
	client := &recordingRemoteClient{execResult: &sandbox.RemoteExecResult{ExitCode: forkMarkerFailureExit}}
	boot := NewForkBootstrapper(sessions, nil, nil, snapshots).WithClient(client)
	require.ErrorIs(t, boot.AfterCreate(t.Context(), forkKey(), fakeHandle{id: "child"}), errForkMarkerWrite)
	require.False(t, sessions.bootstrapCleared)
	require.False(t, sessions.source.ForkBootstrap.Consumed())
	require.Empty(t, snapshots.deleted)
}

func TestForkBootstrapperSourceAgent(t *testing.T) {
	source := pendingForkSession()
	source.LastRequestState = &types.SessionLastRequestState{AgentEnabled: true, AgentID: "later"}
	source.ForkBootstrap.SourceAgentID = "inherited"
	cp := &types.SandboxCheckpoint{CommitSHA: forkTestCommitSHA(), SandboxID: "sbx-1"}
	inherited := inheritUnconsumedForkSnapshot(source, cp)
	require.NotNil(t, inherited)
	require.Equal(t, "inherited", inherited.SourceAgentID)
	source.ForkBootstrap = nil
	port := &fakeForkSandboxPort{bound: true, boundID: cp.SandboxID, snapshotID: "snapshot"}
	svc := NewSessionForkService(newFakeSessionStore(source), newFakeMessageStore(nil), port)
	for _, agent := range []string{"", "original"} {
		cp.WorkspaceAgentID = agent
		pending, reason, created, err := svc.prepareBootstrap(t.Context(), source, []*types.Message{{Role: "assistant", SandboxCheckpoint: cp}})
		require.NoError(t, err)
		require.Empty(t, reason)
		require.True(t, created)
		require.NotNil(t, pending)
		if agent == "" {
			require.Equal(t, "later", pending.SourceAgentID)
		} else {
			require.Equal(t, agent, pending.SourceAgentID)
		}
	}
}

func TestForkBootstrapperAdoptionAfterReap(t *testing.T) {
	ctx, agents, m, w := webToolsFixture(t)
	session := pendingForkSession()
	session.ID, session.TenantID = webSID, 7
	session.ForkBootstrap.SourceAgentID = "agent"
	marker := forkScopeMarkerForAgent(webSID, session.ForkBootstrap.SnapshotID, session.ForkBootstrap.CommitSHA, "agent")
	store := newFakeSessionStore(session)
	client := &recordingRemoteClient{}
	boot := NewForkBootstrapper(store, newFakeMessageStore(nil), nil, nil).WithClient(client)
	require.NoError(t, boot.AfterCreate(ctx, sandbox.SessionSandboxKey{TenantID: 7, SessionID: webSID}, fakeHandle{id: "child"}))
	require.Contains(t, client.execs[0].Command, marker)
	require.Equal(t, marker, session.ForkBootstrap.ScopeMarker)
	// A bootstrap consumed before the marker field was added can still
	// recover the same proof while the snapshot metadata exists.
	session.ForkBootstrap.ScopeMarker = ""
	store.unconsumed = []*types.Session{session}
	snapshots := &fakeSnapshotDeleter{}
	n, err := NewForkSnapshotReaper(store, snapshots, time.Hour).ReapOnce(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
	fork := session.ForkBootstrap
	require.NotNil(t, fork)
	require.Empty(t, fork.SnapshotID)
	require.Empty(t, fork.CommitSHA)
	require.Empty(t, fork.SourceSandboxID)
	require.Equal(t, marker, fork.ScopeMarker)
	require.True(t, fork.Consumed())
	require.NoError(t, agents.db.Model(&types.Session{}).Where("id=?", webSID).Updates(map[string]any{"parent_session_id": "parent", "fork_bootstrap": fork}).Error)
	m.running = true
	m.files["/workspace/"+webScopeFile] = marker
	m.files["/workspace/inherited.md"] = "inherited"
	other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "other", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
	require.NoError(t, agents.db.Create(other).Error)
	turn := withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: other.ID, Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}})
	switched := agents.webWorkspaceDeps().tools(turn, webSID, m)
	require.NotNil(t, switched.ws)
	require.False(t, switched.isTrustedForkMarker(turn, marker))
	_, err = w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.NoError(t, err)
	require.Equal(t, workspaceScopeDigest(w.ws.scope), m.files["/workspace/"+webScopeFile])
	require.Equal(t, "inherited", m.files["/workspace/inherited.md"])
}
