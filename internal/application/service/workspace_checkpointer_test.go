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

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type fakeShellRunner struct {
	calls   []string
	result  *sandbox.ExecuteResult
	err     error
	timeout time.Duration
	workDir string
}

func (f *fakeShellRunner) ExecShellCommand(
	_ context.Context, _ string, command, workDir string,
	timeout time.Duration, _ map[string]string,
) (*sandbox.ExecuteResult, error) {
	f.calls = append(f.calls, command)
	f.timeout = timeout
	f.workDir = workDir
	return f.result, f.err
}

func TestCheckpointReturnsShaFromLastStdoutLine(t *testing.T) {
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 0,
		Stdout:   "Initialized empty Git repository\n1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b\n",
	}}
	cp := NewWorkspaceCheckpointer(runner)

	got := cp.Checkpoint(context.Background(), "s1", "sbx-1", "msg-1")

	require.NotNil(t, got)
	require.Equal(t, "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b", got.CommitSHA)
	require.Equal(t, "sbx-1", got.SandboxID)
	require.False(t, got.CommittedAt.IsZero())
}

func TestCheckpointScriptShape(t *testing.T) {
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 0, Stdout: strings.Repeat("a", 40) + "\n",
	}}
	cp := NewWorkspaceCheckpointer(runner)

	cp.Checkpoint(context.Background(), "s1", "sbx-1", "msg-42")

	require.Len(t, runner.calls, 1)
	script := runner.calls[0]

	// safe.directory must precede the rev-parse probe: the probe itself is
	// what dubious-ownership blocks. -c, not --add: writing global config
	// every turn would grow ~/.gitconfig (safe.directory is multi-valued).
	require.Less(t,
		strings.Index(script, "safe.directory"),
		strings.Index(script, "rev-parse --git-dir"),
	)
	require.NotContains(t, script, "--add safe.directory")
	require.Contains(t, script, "--allow-empty")
	require.Contains(t, script, "turn:msg-42")
	require.NotContains(t, script, ".gitignore")
	require.NotContains(t, script, "printf 'input/\\noutput/\\n'")
	require.Equal(t, workspaceCheckpointTimeout, runner.timeout)
	require.Equal(t, sandbox.SessionWorkspaceRoot, runner.workDir)
	assertWorkspaceGitLayout(t, script)
}

func TestCheckpointReturnsNilWhenExecFails(t *testing.T) {
	runner := &fakeShellRunner{err: errors.New("sandbox unreachable")}
	cp := NewWorkspaceCheckpointer(runner)

	require.Nil(t, cp.Checkpoint(context.Background(), "s1", "sbx-1", "msg-1"))
}

func TestCheckpointReturnsNilOnNonZeroExit(t *testing.T) {
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 128, Stderr: "fatal: not a git repository",
	}}
	cp := NewWorkspaceCheckpointer(runner)

	require.Nil(t, cp.Checkpoint(context.Background(), "s1", "sbx-1", "msg-1"))
}

func TestCheckpointReturnsNilWhenStdoutIsNotASha(t *testing.T) {
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 0, Stdout: "warning: something odd\n",
	}}
	cp := NewWorkspaceCheckpointer(runner)

	require.Nil(t, cp.Checkpoint(context.Background(), "s1", "sbx-1", "msg-1"))
}

func TestCheckpointReturnsNilWhenRunnerMissing(t *testing.T) {
	require.Nil(t, NewWorkspaceCheckpointer(nil).Checkpoint(
		context.Background(), "s1", "sbx-1", "msg-1"))

	var nilCheckpointer *WorkspaceCheckpointer
	require.Nil(t, nilCheckpointer.Checkpoint(context.Background(), "s1", "sbx-1", "msg-1"))
}

func TestCheckpointReturnsNilWithoutSandboxID(t *testing.T) {
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 0, Stdout: strings.Repeat("a", 40) + "\n",
	}}
	cp := NewWorkspaceCheckpointer(runner)

	// No bound sandbox means there is nothing to check point, and a checkpoint
	// without a sandbox ID could never be validated at fork time.
	require.Nil(t, cp.Checkpoint(context.Background(), "s1", "", "msg-1"))
	require.Empty(t, runner.calls)
}

type hostShellRunner struct {
	fakeShellRunner
}

func (h *hostShellRunner) VersionsWorkspace(context.Context, string) bool { return false }

func TestCheckpointSkippedWhenBackendDoesNotVersionWorkspace(t *testing.T) {
	runner := &hostShellRunner{fakeShellRunner: fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 0, Stdout: strings.Repeat("a", 40) + "\n",
	}}}
	cp := NewWorkspaceCheckpointer(runner)

	require.Nil(t, cp.Checkpoint(context.Background(), "s1", "sbx-1", "msg-1"))
	require.Empty(t, runner.calls, "must not git commit the user's real project")
}

func shaRunner() *fakeShellRunner {
	return &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0, Stdout: strings.Repeat("a", 40) + "\n"}}
}

func TestCheckpointFlagsCommitTakenWhileBackgroundWorkIsLive(t *testing.T) {
	reg := liveActivityRegistry(t, interfaces.SessionRef{TenantID: 7, SessionID: "s1"})
	cp := NewWorkspaceCheckpointer(shaRunner()).WithActivityRegistry(reg)

	got := cp.Checkpoint(types.WithSandboxTenantID(context.Background(), 7), "s1", "sbx-1", "msg-1")

	require.NotNil(t, got)
	require.True(t, got.BackgroundActive)
}

func TestCheckpointLeavesFlagOffWithoutLiveBackgroundWork(t *testing.T) {
	reg := liveActivityRegistry(t,
		interfaces.SessionRef{TenantID: 7, SessionID: "s2"},
		interfaces.SessionRef{TenantID: 8, SessionID: "s1"},
	)
	cp := NewWorkspaceCheckpointer(shaRunner()).WithActivityRegistry(reg)

	got := cp.Checkpoint(types.WithSandboxTenantID(context.Background(), 7), "s1", "sbx-1", "msg-1")

	require.NotNil(t, got)
	require.False(t, got.BackgroundActive)
}

func TestCheckpointFlagsCommitWhenBackgroundLookupFails(t *testing.T) {
	cp := NewWorkspaceCheckpointer(shaRunner()).
		WithActivityRegistry(failingActivityRegistry{err: errors.New("redis down")})

	got := cp.Checkpoint(types.WithSandboxTenantID(context.Background(), 7), "s1", "sbx-1", "msg-1")

	require.NotNil(t, got)
	require.True(t, got.BackgroundActive)
}

func TestCheckpointWithoutRegistryIsUnflagged(t *testing.T) {
	got := NewWorkspaceCheckpointer(shaRunner()).
		Checkpoint(types.WithSandboxTenantID(context.Background(), 7), "s1", "sbx-1", "msg-1")

	require.NotNil(t, got)
	require.False(t, got.BackgroundActive)
}

func TestWorkspaceCheckpointerDetachedTurn(t *testing.T) {
	for _, state := range []any{nil, `{"agent_id":"old","agent_enabled":true}`} {
		ctx, agents, m, w := webToolsFixture(t)
		const file = "/workspace/first.md"
		require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("first")))
		head, err := w.ws.manifest(ctx, w.ws.scope, "")
		require.NoError(t, err)
		require.NoError(t, agents.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("agent_config", state).Error)
		svc := &sessionService{agentService: agents, sandboxResolver: m, sandboxPinner: agents.sandboxPinner, busyGate: NewSessionBusyGate()}
		req := &types.QARequest{Session: &types.Session{ID: webSID, TenantID: 7, UserID: "operator", OwnerAuthSource: types.AuthSourceWeb}, CustomAgent: &types.CustomAgent{ID: "agent", TenantID: 7, Config: types.CustomAgentConfig{SandboxConfigID: "cfg", AgentMode: "smart-reasoning"}}}
		turn, release, err := svc.HoldWebAgentTurn(ctx, req)
		require.NoError(t, err)
		checkpoint := NewWorkspaceCheckpointer(nil).WithWorkspace(agents.db, agents.fileService, nil, nil)
		cp := checkpoint.Checkpoint(logger.CloneContext(turn), webSID, "", "first")
		release()
		require.NotNil(t, cp)
		require.Equal(t, workspaceScopeDigest(w.ws.scope), cp.WorkspaceScopeKey)
		require.Equal(t, head.RevisionID, cp.WorkspaceRevision)
		require.Equal(t, "agent", cp.WorkspaceAgentID)
		require.Equal(t, "cfg", cp.WorkspaceConfigID)
		require.EqualValues(t, 7, cp.WorkspaceConfigTenantID)
		require.Zero(t, m.starts)
	}
}

func TestWorkspaceCheckpointerExcludesScopeEvenIfPreviouslyTracked(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	if _, err = exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, webScopeFile), []byte("scope"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "notes.md"), []byte("keep"), 0o600))
	script := checkpointScript(filepath.ToSlash(root), filepath.ToSlash(filepath.Join(dir, "repo")), "turn")
	run := func(command string) string {
		cmd := exec.CommandContext(t.Context(), sh, "-ec", command)
		cmd.Dir = root
		cmd.Env = isolatedGitEnv(t)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	require.Contains(t, script, "':!.octo-restore-*'")
	chunk := webRestorePrefix + "part-0"
	require.NoError(t, os.WriteFile(filepath.Join(root, chunk), []byte("partial"), 0o600))
	run(strings.Replace(script, "git_ws add -A -- . ':!.octo-workspace-scope' ':!.octo-restore-*'", "git_ws add -A", 1))
	out := run(script + "\ngit_ws ls-tree --name-only HEAD\n")
	require.Contains(t, out, "notes.md")
	require.NotContains(t, out, webScopeFile)
	require.NotContains(t, out, chunk)
	require.FileExists(t, filepath.Join(root, chunk))
	require.FileExists(t, filepath.Join(root, webScopeFile))
}

func TestWorkspaceCheckpointerSharedGitFailure(t *testing.T) {
	ctx, s, _, _ := webToolsFixture(t)
	layout, err := sandbox.UserWorkspaceLayout("0f8fad5b-d9cb-469f-a165-70867728950e")
	require.NoError(t, err)
	runner := &layoutRunner{layout: layout, exitCode: 3}
	cp := NewWorkspaceCheckpointer(runner).WithWorkspace(s.db, s.fileService, nil, nil).Checkpoint(ctx, webSID, "sbx-1", "a")
	require.Len(t, runner.cmds, 1)
	require.Nil(t, cp)
	layout = sandbox.RemoteWorkspaceLayout()
	layout.Origin = sandbox.WorkspaceOriginHost
	runner.layout = layout
	require.Nil(t, NewWorkspaceCheckpointer(runner).WithWorkspace(s.db, s.fileService, nil, nil).Checkpoint(ctx, webSID, "", "a"))
}

type checkpointStorage struct {
	interfaces.StorageBackendResolver
	provider string
	err      error
}

func (r checkpointStorage) ResolveFileService(context.Context, *types.Tenant, string, string, string) (interfaces.FileService, string, error) {
	return nil, r.provider, r.err
}

func TestWorkspaceCheckpointerUnavailable(t *testing.T) {
	for _, mode := range []string{"storage", "layout", "open", "unpinned", "s3", "plain"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, _, _ := webToolsFixture(t)
			var source types.Session
			require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
			var resolver interfaces.StorageBackendResolver
			var runner SandboxShellRunner = shaRunner()
			switch mode {
			case "storage":
				resolver = checkpointStorage{err: context.DeadlineExceeded}
			case "layout":
				runner = &failedLayoutRewindPort{newFakeRewindPort()}
			case "open":
				require.NoError(t, s.db.Model(&types.TenantMember{}).Where("tenant_id=?", 7).Update("status", "revoked").Error)
			case "unpinned":
				require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("sandbox_config_id", "").Error)
			case "s3":
				resolver = checkpointStorage{provider: "s3"}
			case "plain":
				require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("agent_config", nil).Error)
			}
			cp := NewWorkspaceCheckpointer(runner).WithWorkspace(s.db, s.fileService, resolver, nil).Checkpoint(ctx, webSID, "sbx-1", "a")
			require.NotNil(t, cp)
			if mode == "unpinned" || mode == "s3" || mode == "plain" {
				require.NotEmpty(t, cp.CommitSHA)
				require.False(t, hasPersistentWorkspace(cp))
				return
			}
			require.True(t, hasPersistentWorkspace(cp))
			require.False(t, hasWorkspaceSnapshot(cp))
			require.Equal(t, "agent", cp.WorkspaceAgentID)
			require.Equal(t, "cfg", cp.WorkspaceConfigID)
			require.EqualValues(t, 7, cp.WorkspaceConfigTenantID)
			if mode != "storage" {
				return
			}
			require.Empty(t, cp.CommitSHA)
			require.Empty(t, cp.SandboxID)
			require.NoError(t, s.db.AutoMigrate(&types.Message{}))
			pair := rewindCompletedTurn("u", "a", "sbx-1", cp.CommitSHA, 0)
			pair[0].SessionID, pair[1].SessionID = webSID, webSID
			pair[1].SandboxCheckpoint = cp
			msgs := newFakeMessageStore(pair)
			port := &fakeForkSandboxPort{bound: true, boundID: "sbx-1", snapshotID: "snapshot"}
			fork := NewSessionForkService(newFakeSessionStore(&source), msgs, port).WithWorkspace(s.db, s.fileService, nil, nil)
			got, err := fork.Fork(ctx, 7, "operator", webSID, "a", "child")
			require.NoError(t, err)
			require.True(t, got.Degraded)
			require.Equal(t, ForkDegradeSnapshotUnsupported, got.Reason)
			require.Zero(t, port.snapshotCalls)
			rewind := NewSessionRewindService(newFakeSessionStore(&source), msgs, newFakeRewindPort(), nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
			_, err = rewind.Rewind(ctx, 7, "operator", webSID, "a")
			require.ErrorIs(t, err, ErrRewindNoCheckpoint)
			require.Len(t, msgs.messages, 2)
		})
	}
}

func TestWorkspaceCheckpointerUnavailableTurnIdentity(t *testing.T) {
	ctx, s, _, _ := webToolsFixture(t)
	ctx = withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: "current", Pin: SandboxPin{ConfigID: "shared-config", TenantID: 8}})
	runner := &failedLayoutRewindPort{newFakeRewindPort()}
	cp := NewWorkspaceCheckpointer(runner).WithWorkspace(s.db, s.fileService, nil, nil).Checkpoint(ctx, webSID, "", "message")
	require.NotNil(t, cp)
	require.Equal(t, unavailableWorkspaceScope, cp.WorkspaceScopeKey)
	require.Equal(t, "current", cp.WorkspaceAgentID)
	require.Equal(t, "shared-config", cp.WorkspaceConfigID)
	require.EqualValues(t, 8, cp.WorkspaceConfigTenantID)
}

type scopeCheckpointManager struct {
	*webTestManager
	calls int
	exit  int
}

func (m *scopeCheckpointManager) ExecShellCommandWithOptions(context.Context, string, string, sandbox.ShellExecOptions) (*sandbox.ExecuteResult, error) {
	m.calls++
	return &sandbox.ExecuteResult{ExitCode: m.exit, Stdout: rewindSHA1}, nil
}

func TestWorkspaceCheckpointerForeignSandbox(t *testing.T) {
	for _, mode := range []string{"stopped", "paused", "foreign", "missing", "changed", "match"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "other", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
			require.NoError(t, s.db.Create(other).Error)
			turn := withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: other.ID, Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}})
			branch := s.webWorkspaceDeps().tools(turn, webSID, m)
			require.NoError(t, branch.WriteSessionWorkspaceFile(turn, webSID, "/workspace/b.md", []byte("second")))
			manager := &scopeCheckpointManager{webTestManager: m}
			const marker = "/workspace/" + webScopeFile
			m.files[marker] = workspaceScopeDigest(w.ws.scope)
			m.running = true
			var runner SandboxShellRunner = manager
			switch mode {
			case "stopped", "paused":
				m.probeErr = sandbox.ErrSandboxStopped
				if mode == "paused" {
					m.probeErr = sandbox.ErrSandboxPaused
				}
				runner = NewPinnedSessionSandbox(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil)
			case "missing":
				delete(m.files, marker)
			case "match", "changed":
				m.files[marker] = workspaceScopeDigest(branch.ws.scope)
				if mode == "changed" {
					manager.exit = 74
				}
			}
			cp := NewWorkspaceCheckpointer(runner).WithWorkspace(s.db, s.fileService, nil, nil).Checkpoint(turn, webSID, "sbx-1", "a")
			require.NotNil(t, cp)
			require.Equal(t, other.ID, cp.WorkspaceAgentID)
			require.NotEmpty(t, cp.WorkspaceRevision)
			if mode == "match" {
				require.Equal(t, rewindSHA1, cp.CommitSHA)
				return
			}
			require.Empty(t, cp.SandboxID)
			require.Empty(t, cp.CommitSHA)
			if mode == "changed" {
				require.Equal(t, 1, manager.calls)
				return
			}
			require.Zero(t, manager.calls)
			if mode != "stopped" {
				return
			}
			require.NoError(t, s.db.AutoMigrate(&types.Message{}))
			var source types.Session
			require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
			history := rewindCompletedTurn("u", "a", "sbx-1", rewindSHA1, 0)
			history[0].SessionID, history[1].SessionID = webSID, webSID
			history[1].SandboxCheckpoint = cp
			store := &workspaceForkStore{fakeSessionStore: newFakeSessionStore(&source), db: s.db}
			port := &fakeForkSandboxPort{bound: true, boundID: "sbx-1", snapshotID: "snapshot"}
			result, err := NewSessionForkService(store, newFakeMessageStore(history), port).WithWorkspace(s.db, s.fileService, nil, nil).Fork(ctx, 7, "operator", webSID, "a", "branch")
			require.NoError(t, err)
			require.False(t, result.Degraded)
			require.Zero(t, port.snapshotCalls)
			require.Nil(t, store.created.ForkBootstrap)
		})
	}
}

func TestWorkspaceCheckpointerLayoutErrorChecksEligibility(t *testing.T) {
	ctx, s, _, _ := webToolsFixture(t)
	cp := NewWorkspaceCheckpointer(&failedLayoutRewindPort{newFakeRewindPort()}).WithWorkspace(s.db, s.fileService, nil, nil)
	got := cp.Checkpoint(ctx, webSID, "sbx-1", "first")
	require.NotNil(t, got)
	require.Equal(t, unavailableWorkspaceScope, got.WorkspaceScopeKey)
	policy := TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(s.db), now: time.Now}
	_, err := policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "", policyPatch(1, `{"web":false}`))
	require.NoError(t, err)
	require.Nil(t, cp.Checkpoint(ctx, webSID, "sbx-1", "second"))
}
