package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestExecutionOutputDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  *ExecuteConfig
		want string
	}{
		{
			name: "default when env missing",
			cfg:  &ExecuteConfig{},
			want: SessionOutputRoot,
		},
		{
			name: "uses env override under workspace",
			cfg: &ExecuteConfig{
				Env: map[string]string{
					skillOutputEnvVar: "/workspace/custom-output",
				},
			},
			want: "/workspace/custom-output",
		},
		{
			name: "rejects path outside workspace",
			cfg: &ExecuteConfig{
				Env: map[string]string{
					skillOutputEnvVar: "/tmp/weknora-skill-output",
				},
			},
			want: SessionOutputRoot,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, executionOutputDir(tt.cfg))
		})
	}
}

func TestSessionBoundManagerExecuteEnsuresOutputDir(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	checker := &fakeSessionExistenceChecker{exists: true}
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

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	_, err = mgr.Execute(ctx, &ExecuteConfig{
		SessionID:      "session-a",
		SkipValidation: true,
		ScriptContent:  "print('ok')\n",
		Script:         "hello.py",
		Env: map[string]string{
			skillOutputEnvVar: SessionOutputRoot,
		},
	})
	require.NoError(t, err)

	client.mu.Lock()
	execs := append([]RemoteExecRequest(nil), client.execRequests...)
	client.mu.Unlock()
	require.NotEmpty(t, execs)
	require.True(t, execs[0].Shell)
	require.Contains(t, execs[0].Command, SessionOutputRoot)
	require.Contains(t, execs[0].Command, SessionInputRoot,
		"the attachment directory is prepared alongside the artifact one; a "+
			"snapshot-derived image carries neither")
	require.Equal(t, DefaultSandboxExecUser, execs[0].User,
		"the bootstrap names its account like every other caller, so the directories "+
			"it creates belong to whoever the execs that follow will run as")
}

func TestWorkspaceBootstrapPreservesExistingData(t *testing.T) {
	cmd := workspaceBootstrapCommand(SessionInputRoot, SessionOutputRoot)
	require.Contains(t, cmd, "for d in /workspace/input /workspace/output")
	require.Contains(t, cmd, `mkdir -p -- "$d"`)
	require.Contains(t, cmd, `[ -L "$d" ]`)
	for _, destructive := range []string{"mv ", "rm ", "chown ", "chmod "} {
		require.NotContains(t, cmd, destructive)
	}
}

// The agent can delete /workspace/output between turns. Preparing only once
// per process would leave later writes failing until WeKnora restarted.
func TestSessionBoundManagerPreparesWorkspaceOnEveryCall(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	for i := 0; i < 3; i++ {
		_, err := mgr.ExecShellCommand(ctx, "session-a", "echo hi", "", time.Second, nil)
		require.NoError(t, err)
	}

	client.mu.Lock()
	execs := append([]RemoteExecRequest(nil), client.execRequests...)
	client.mu.Unlock()

	bootstraps := 0
	for _, exec := range execs {
		if strings.Contains(exec.Command, SessionInputRoot) {
			bootstraps++
		}
	}
	require.Equal(t, 3, bootstraps)
}

// shell_exec carries a command line the model wrote, which makes it the exec
// path an injected prompt reaches most directly. The account it runs as is
// pinned here rather than left to each adapter, so that reading this call site
// answers "as whom does model-authored input run" without having to trust that
// all three adapters agree on what a blank user means.
func TestSessionBoundManagerShellExecRunsAsSandboxUser(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	_, err = mgr.ExecShellCommand(
		ctx, "session-shell", "id -un", SessionWorkspaceRoot, time.Minute, nil,
	)
	require.NoError(t, err)

	client.mu.Lock()
	execs := append([]RemoteExecRequest(nil), client.execRequests...)
	client.mu.Unlock()

	var shell []RemoteExecRequest
	for _, req := range execs {
		if req.Shell && req.Command == "id -un" {
			shell = append(shell, req)
		}
	}
	require.Len(t, shell, 1)
	require.Equal(t, DefaultSandboxExecUser, shell[0].User)
}

func TestCleanSessionWorkDirAcceptsSandboxSkillRoot(t *testing.T) {
	skillDir := mustSkillDir(t, "sk-1")
	_, err := cleanSessionWorkDir(skillDir, false)
	require.NoError(t, err, "ordinary sessions may use any directory in their sandbox")

	got, err := cleanSessionWorkDir(skillDir, true)
	require.NoError(t, err, "install sessions need to work inside the skills root")
	require.Equal(t, skillDir, got)
}

func TestCleanSessionWorkDirStillRejectsArbitraryPathsInInstallMode(t *testing.T) {
	_, err := cleanSessionWorkDir("/etc", true)
	require.Error(t, err, "install mode widens the allowlist, it does not remove it")
}

func TestExecShellCommandWithOptionsSelectsMaintenanceBootstrap(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommandWithOptions(ctx, "sess-1", "echo hi", ShellExecOptions{})
	require.NoError(t, err)
	last := lastExecRequest(t, client)
	require.Equal(t, DefaultSandboxExecUser, last.User,
		"ordinary shell_exec must stay on the default sandbox account rather than "+
			"taking the install-mode escape")

	skillDir := mustSkillDir(t, "sk-1")
	_, err = mgr.ExecShellCommandWithOptions(ctx, "sess-1", "echo hi", ShellExecOptions{
		AsRoot:          true,
		AllowSkillsRoot: true,
		WorkDir:         skillDir,
	})
	require.NoError(t, err)
	last = lastExecRequest(t, client)
	require.Equal(t, "root", last.User)
	require.Equal(t, skillDir, last.WorkDir)
	client.mu.Lock()
	execs := append([]RemoteExecRequest(nil), client.execRequests...)
	client.mu.Unlock()
	require.Len(t, execs, 4, "each command has one bootstrap and one execution")
	ordinaryBootstrap := workspaceBootstrapCommand(SessionInputRoot, SessionOutputRoot, SessionWorkspaceRoot)
	require.Equal(t, ordinaryBootstrap, execs[0].Command)
	require.Equal(t, workspaceBootstrapCommand(skillDir), execs[2].Command)
}

func TestExecShellCommandSkipWorkspacePrepOmitsBootstrap(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommandWithOptions(ctx, "sess-1", "echo hi", ShellExecOptions{
		SkipWorkspacePrep: true,
		Timeout:           time.Second,
	})
	require.NoError(t, err)

	client.mu.Lock()
	execs := append([]RemoteExecRequest(nil), client.execRequests...)
	client.mu.Unlock()
	require.Len(t, execs, 1, "exec with SkipWorkspacePrep must not mkdir /workspace first")
	require.Equal(t, "echo hi", execs[0].Command)
	require.Equal(t, SessionWorkspaceRoot, execs[0].WorkDir)
	require.Equal(t, DefaultSandboxExecUser, execs[0].User)
}

func TestExecShellCommandSkipWorkspacePrepStillRejectsRelativeWorkDir(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, _ := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommandWithOptions(ctx, "sess-1", "echo hi", ShellExecOptions{
		SkipWorkspacePrep: true,
		WorkDir:           "relative",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "must be absolute")
}

func TestExecShellCommandWithoutSkipStillBootstraps(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommandWithOptions(ctx, "sess-1", "echo hi", ShellExecOptions{})
	require.NoError(t, err)

	client.mu.Lock()
	execs := append([]RemoteExecRequest(nil), client.execRequests...)
	client.mu.Unlock()
	require.Len(t, execs, 2)
	require.Equal(t,
		workspaceBootstrapCommand(SessionInputRoot, SessionOutputRoot, SessionWorkspaceRoot),
		execs[0].Command)
	require.Equal(t, "echo hi", execs[1].Command)
}

func TestExecShellCommandKeepsOrdinaryRemoteRequest(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)
	env := map[string]string{"A": "B"}

	_, err := mgr.ExecShellCommand(ctx, "sess-1", "echo hi", "/workspace/project", time.Second, env)
	require.NoError(t, err)

	last := lastExecRequest(t, client)
	require.Equal(t, RemoteExecRequest{
		Command: "echo hi",
		Shell:   true,
		Env: map[string]string{
			"A":                    "B",
			"WEKNORA_SESSION_ID":   "sess-1",
			"WEKNORA_BROWSER_ROOT": "/var/lib/weknora/browser/session",
		},
		WorkDir: "/workspace/project",
		User:    DefaultSandboxExecUser,
		Timeout: time.Second,
	}, last)
	require.Equal(t, map[string]string{"A": "B"}, env, "caller map must not be mutated")
	require.Equal(t, "/var/lib/weknora/browser/session", last.Env["WEKNORA_BROWSER_ROOT"])
	require.NotEmpty(t, last.Env["WEKNORA_SESSION_ID"])
}

func TestExecShellCommandEmptyWorkDirUsesWorkspace(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommand(ctx, "sess-1", "echo hi", "", time.Second, nil)
	require.NoError(t, err)

	last := lastExecRequest(t, client)
	require.Equal(t, SessionWorkspaceRoot, last.WorkDir)
	require.Equal(t, DefaultSandboxExecUser, last.User)
}

func TestExecShellCommandAllowsTemporaryWorkDir(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommand(ctx, "sess-1", "echo hi", "/tmp/task", time.Second, nil)
	require.NoError(t, err)
	require.Equal(t, "/tmp/task", lastExecRequest(t, client).WorkDir)
}

// The manager is what the skill install flow holds, so the path from "the
// image changed" to "this session runs on a new sandbox" has to work through
// it, not only through the lifecycle it wraps.
func TestSessionBoundManagerInvalidateConfigSandboxesRebuildsOnNextUse(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	client := newFakeRemoteClient(SandboxTypeDocker)
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
		ConfigID:        "cfg-1",
	})
	require.NoError(t, err)

	_, err = mgr.ExecShellCommand(ctx, "sess-1", "echo hi", "", time.Second, nil)
	require.NoError(t, err)
	before, err := store.Get(ctx, SessionSandboxKey{TenantID: 10000, SessionID: "sess-1"})
	require.NoError(t, err)
	require.NotNil(t, before)

	marked, err := mgr.InvalidateConfigSandboxes(ctx, 10000, "cfg-1")
	require.NoError(t, err)
	require.Equal(t, 1, marked)

	_, err = mgr.ExecShellCommand(ctx, "sess-1", "echo hi", "", time.Second, nil)
	require.NoError(t, err)
	after, err := store.Get(ctx, SessionSandboxKey{TenantID: 10000, SessionID: "sess-1"})
	require.NoError(t, err)
	require.NotEqual(t, before.SandboxID, after.SandboxID)
	require.False(t, client.hasSandbox(before.SandboxID),
		"the sandbox on the old image must be released, not left billing")
}

func TestSessionBoundManagerEndSessionTurnIgnoresCancel(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          newFakeRemoteClient(SandboxTypeDocker),
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	cancelled, cancel := context.WithCancel(ctx)
	_, end, err := mgr.BeginSessionTurn(cancelled, "sess-1")
	require.NoError(t, err)
	cancel()
	end()

	active, _, err := store.TurnState(ctx, SessionSandboxKey{TenantID: 10000, SessionID: "sess-1"})
	require.NoError(t, err)
	require.False(t, active)
}

func TestCleanSessionWorkspaceWritePathAcceptsWorkspaceAndRefusesInput(t *testing.T) {
	got, err := cleanSessionWorkspaceWritePath("/workspace/output/generate_ppt.py")
	require.NoError(t, err)
	require.Equal(t, "/workspace/output/generate_ppt.py", got)

	got, err = cleanSessionWorkspaceWritePath("/workspace/scratch/gen.py")
	require.NoError(t, err)
	require.Equal(t, "/workspace/scratch/gen.py", got)

	_, err = cleanSessionWorkspaceWritePath("/workspace/input/report.txt")
	require.Error(t, err)
	_, err = cleanSessionWorkspaceWritePath("/workspace/output")
	require.Error(t, err)
	got, err = cleanSessionWorkspaceWritePath("/tmp/task/check.txt")
	require.NoError(t, err)
	require.Equal(t, "/tmp/task/check.txt", got)
	_, err = cleanSessionWorkspaceWritePath("/tmp/../workspace/input/report.txt")
	require.Error(t, err)
	got, err = cleanSessionWorkspaceWritePath("relative.py")
	require.NoError(t, err)
	require.Equal(t, "/workspace/relative.py", got)
}

func TestWriteSessionWorkspaceFileWritesSandboxPaths(t *testing.T) {
	for _, filePath := range []string{"/workspace/output/generate_ppt.py", "/tmp/task/generate_ppt.py"} {
		t.Run(filePath, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
			mgr, client := newSessionManagerExecTestHarness(t)

			require.NoError(t, mgr.WriteSessionWorkspaceFile(
				ctx, "sess-1", filePath, []byte("print(1)\n"),
			))

			client.mu.Lock()
			writes := append([]fakeRemoteWriteFile(nil), client.writeFiles...)
			execs := len(client.execRequests)
			client.mu.Unlock()
			require.Len(t, writes, 1)
			require.Equal(t, filePath, writes[0].path)
			require.Equal(t, []byte("print(1)\n"), writes[0].content)
			require.Equal(t, 1, execs)
		})
	}
}

func TestWriteSessionWorkspaceFilesPreparesLayoutOnce(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)

	require.NoError(t, mgr.WriteSessionWorkspaceFiles(ctx, "sess-1", []SessionWorkspaceFile{
		{Path: "/workspace/.skills/host/rev/SKILL.md", Content: []byte("skill")},
		{Path: "/workspace/.skills/host/rev/scripts/a.py", Content: []byte("a")},
		{Path: "/workspace/.skills/host/rev/scripts/b.py", Content: []byte("b")},
	}))

	client.mu.Lock()
	writes := append([]fakeRemoteWriteFile(nil), client.writeFiles...)
	execs := append([]RemoteExecRequest(nil), client.execRequests...)
	dirs := append([]string(nil), client.makeDirPaths...)
	client.mu.Unlock()
	require.Len(t, writes, 3)
	require.Len(t, execs, 1, "workspace bootstrap must run once for the whole tree")
	require.Contains(t, execs[0].Command, "mkdir -p")
	require.ElementsMatch(t, []string{
		"/workspace/.skills/host/rev",
		"/workspace/.skills/host/rev/scripts",
	}, dirs)
}

func TestWriteSessionWorkspaceFileRefusesSessionInput(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)

	err := mgr.WriteSessionWorkspaceFile(
		ctx, "sess-1", "/workspace/input/secret.txt", []byte("nope"),
	)
	require.Error(t, err)
	client.mu.Lock()
	n := len(client.writeFiles)
	client.mu.Unlock()
	require.Zero(t, n)
}

func TestWriteSessionFileSucceedsWhenInstallDirectoryAlreadyExists(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	mgr, client := newSessionManagerExecTestHarness(t)
	client.failMakeDirIfExists = true

	skillDir, err := SkillDirFor("0d3390ab-6fba-4c8f-8571-30076da51010")
	require.NoError(t, err)
	require.NoError(t, client.MakeDir(ctx, nil, skillDir),
		"resetSkillDir has already created this directory via mkdir -p")

	require.NoError(t,
		mgr.WriteSessionFile(ctx, "sess-1", skillDir+"/SKILL.md", []byte("---\nname: pptx\n")),
		"seeding SKILL.md must not fail just because the skill dir exists")

	client.mu.Lock()
	writes := append([]fakeRemoteWriteFile(nil), client.writeFiles...)
	client.mu.Unlock()
	require.Len(t, writes, 1)
	require.Equal(t, skillDir+"/SKILL.md", writes[0].path)
}

// The whole feature is inert without this: RemoteNetworkPolicy already existed
// and both adapters already forwarded it, but nothing ever filled it in.
func TestBuildSessionCreateRequestCarriesNetworkPolicy(t *testing.T) {
	denied := false
	cfg := DefaultConfig()
	cfg.DockerImage = "img-1"
	cfg.Network = RemoteNetworkPolicy{
		AllowInternetAccess: &denied,
		AllowOut:            []string{"api.example.com"},
		DenyOut:             []string{"0.0.0.0/0"},
	}

	for _, provider := range []RemoteProvider{
		SandboxTypeDocker,
	} {
		request, err := buildSessionCreateRequest(provider, cfg)
		require.NoError(t, err, "provider %s", provider)
		require.NotNil(t, request.Network.AllowInternetAccess, "provider %s", provider)
		require.False(t, *request.Network.AllowInternetAccess, "provider %s", provider)
		require.Equal(t, []string{"api.example.com"}, request.Network.AllowOut,
			"provider %s", provider)
		require.Equal(t, []string{"0.0.0.0/0"}, request.Network.DenyOut,
			"provider %s", provider)
	}
}

func newSessionManagerExecTestHarness(t *testing.T) (*SessionBoundManager, *fakeRemoteClient) {
	t.Helper()

	client := newFakeRemoteClient(SandboxTypeDocker)
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)
	return mgr, client
}

func lastExecRequest(t *testing.T, client *fakeRemoteClient) RemoteExecRequest {
	t.Helper()

	client.mu.Lock()
	defer client.mu.Unlock()
	require.NotEmpty(t, client.execRequests)
	return client.execRequests[len(client.execRequests)-1]
}

// Direct callers of OpenSessionTerminal (tests, a future handler that skips
// the service layer) must not see "no live sandbox" when the backend simply
// cannot stream PTYs. The service layer already maps this, but the manager
// is the source of truth.
func TestSessionBoundManagerOpenSessionTerminalUnsupportedBackend(t *testing.T) {
	mgr, _ := newSessionManagerExecTestHarness(t)
	_, err := mgr.OpenSessionTerminal(context.Background(), "session-a", RemoteTerminalOptions{})
	require.ErrorIs(t, err, ErrTerminalUnsupported)
	require.NotErrorIs(t, err, ErrNoLiveSessionSandbox)
}

func TestBoundSandboxIDReadsBindingWithoutConnect(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	key := SessionSandboxKey{TenantID: 10000, SessionID: "session-a"}
	binding := validSessionSandboxBinding(key, "sbx-existing")
	binding.Provider = client.Provider()
	created, err := store.Create(ctx, key, binding)
	require.NoError(t, err)
	require.True(t, created)

	id, ok := mgr.BoundSandboxID(ctx, "session-a")
	require.True(t, ok)
	require.Equal(t, "sbx-existing", id)

	client.mu.Lock()
	connects := append([]string(nil), client.connectIDs...)
	client.mu.Unlock()
	require.Empty(t, connects, "BoundSandboxID must not Connect")
}

func TestBoundSandboxIDReportsUnbound(t *testing.T) {
	mgr, client := newSessionManagerExecTestHarness(t)
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))

	id, ok := mgr.BoundSandboxID(ctx, "session-a")
	require.False(t, ok)
	require.Empty(t, id)

	client.mu.Lock()
	connects := append([]string(nil), client.connectIDs...)
	client.mu.Unlock()
	require.Empty(t, connects)
}

func TestHasActiveTurnReportsLeaseState(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          newFakeRemoteClient(SandboxTypeDocker),
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	busy, err := mgr.HasActiveTurn(ctx, "sess-1")
	require.NoError(t, err)
	require.False(t, busy)

	_, endTurn, err := mgr.BeginSessionTurn(ctx, "sess-1")
	require.NoError(t, err)
	defer endTurn()
	busy, err = mgr.HasActiveTurn(ctx, "sess-1")
	require.NoError(t, err)
	require.True(t, busy)
}

func TestTryLockRewindIsExclusive(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          newFakeRemoteClient(SandboxTypeDocker),
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	unlock, err := mgr.TryLockRewind(ctx, "sess-1")
	require.NoError(t, err)
	_, err = mgr.TryLockRewind(ctx, "sess-1")
	require.ErrorIs(t, err, ErrSessionRewindLocked)
	unlock()
}

func TestBeginSessionTurnFailsWhenRewindLocked(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          newFakeRemoteClient(SandboxTypeDocker),
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	unlock, err := mgr.TryLockRewind(ctx, "sess-1")
	require.NoError(t, err)
	held, err := mgr.HasRewindLock(ctx, "sess-1")
	require.NoError(t, err)
	require.True(t, held)
	_, _, err = mgr.BeginSessionTurn(ctx, "sess-1")
	require.ErrorIs(t, err, ErrSessionRewindLocked)
	unlock()
	_, endTurn, err := mgr.BeginSessionTurn(ctx, "sess-1")
	require.NoError(t, err)
	endTurn()
}

func TestTryLockRewindFailsWhenTurnActive(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          newFakeRemoteClient(SandboxTypeDocker),
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	_, endTurn, err := mgr.BeginSessionTurn(ctx, "sess-1")
	require.NoError(t, err)
	_, err = mgr.TryLockRewind(ctx, "sess-1")
	require.ErrorIs(t, err, ErrSessionTurnActive)
	endTurn()
	unlock, err := mgr.TryLockRewind(ctx, "sess-1")
	require.NoError(t, err)
	unlock()
}

func TestHasActiveTurnWithoutLeaseStoreIsNotBusy(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	store := leaseFreeBindingStore{SessionSandboxBindingStore: NewMemorySessionSandboxBindingStore()}
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          newFakeRemoteClient(SandboxTypeDocker),
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	busy, err := mgr.HasActiveTurn(ctx, "sess-1")
	require.NoError(t, err)
	require.False(t, busy)
}

func TestCreateForkSnapshotSnapshotsBoundSandboxWithoutProvisioning(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	client.capabilities.SupportsSnapshots = true
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	key := SessionSandboxKey{TenantID: 10000, SessionID: "session-a"}
	binding := validSessionSandboxBinding(key, "sbx-existing")
	binding.Provider = client.Provider()
	created, err := store.Create(ctx, key, binding)
	require.NoError(t, err)
	require.True(t, created)

	id, err := mgr.CreateForkSnapshot(ctx, "session-a", "fork-session-a-1")
	require.NoError(t, err)
	require.Equal(t, "snap-1", id)

	creates, connects, _, _, _ := client.counts()
	require.Zero(t, creates, "CreateForkSnapshot must not provision")
	require.Zero(t, connects, "CreateForkSnapshot must not Connect")
	client.mu.Lock()
	src := client.snapshots[id]
	client.mu.Unlock()
	require.Equal(t, "sbx-existing", src)
}

func TestCreateForkSnapshotErrorsWhenUnbound(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	client.capabilities.SupportsSnapshots = true
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	_, err = mgr.CreateForkSnapshot(ctx, "session-a", "fork-session-a-1")
	require.Error(t, err)

	creates, connects, _, _, _ := client.counts()
	require.Zero(t, creates)
	require.Zero(t, connects)
}

func TestCreateForkSnapshotErrorsWhenUnsupported(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	key := SessionSandboxKey{TenantID: 10000, SessionID: "session-a"}
	binding := validSessionSandboxBinding(key, "sbx-existing")
	binding.Provider = client.Provider()
	created, err := store.Create(ctx, key, binding)
	require.NoError(t, err)
	require.True(t, created)

	_, err = mgr.CreateForkSnapshot(ctx, "session-a", "fork-session-a-1")
	require.Error(t, err)

	creates, connects, _, _, _ := client.counts()
	require.Zero(t, creates)
	require.Zero(t, connects)
}

type recordingForkSnapshotClient struct {
	*fakeRemoteClient
	forkCalls int
	forkName  string
	forkSrc   string
}

func (c *recordingForkSnapshotClient) CreateForkSnapshot(
	_ context.Context, sandboxID, name string,
) (RemoteSnapshotRef, error) {
	c.forkCalls++
	c.forkName = name
	c.forkSrc = sandboxID
	return RemoteSnapshotRef{ID: "fork-" + sandboxID, Names: []string{name}}, nil
}

func TestCreateForkSnapshotPrefersClientCreateForkSnapshot(t *testing.T) {
	inner := newFakeRemoteClient(SandboxTypeDocker)
	inner.capabilities.SupportsSnapshots = true
	client := &recordingForkSnapshotClient{fakeRemoteClient: inner}
	store := NewMemorySessionSandboxBindingStore()
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           store,
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	key := SessionSandboxKey{TenantID: 10000, SessionID: "session-a"}
	binding := validSessionSandboxBinding(key, "sbx-existing")
	binding.Provider = client.Provider()
	created, err := store.Create(ctx, key, binding)
	require.NoError(t, err)
	require.True(t, created)

	id, err := mgr.CreateForkSnapshot(ctx, "session-a", "fork-session-a-1")
	require.NoError(t, err)
	require.Equal(t, "fork-sbx-existing", id)
	require.Equal(t, 1, client.forkCalls)
	require.Equal(t, "fork-session-a-1", client.forkName)
	require.Equal(t, "sbx-existing", client.forkSrc)

	creates, connects, _, _, _ := inner.counts()
	require.Zero(t, creates, "CreateForkSnapshot must not provision")
	require.Zero(t, connects, "CreateForkSnapshot must not Connect")
	inner.mu.Lock()
	_, usedCreateSnapshot := inner.snapshots["snap-1"]
	inner.mu.Unlock()
	require.False(t, usedCreateSnapshot, "Docker must not fall back to skill CreateSnapshot")
}

type clientBoundRecordingState struct {
	withClientCalls int
	afterExecs      int
}

type clientBoundRecordingBootstrapper struct {
	state  *clientBoundRecordingState
	client RemoteSandboxClient
}

func (b *clientBoundRecordingBootstrapper) WithClient(client RemoteSandboxClient) SessionBootstrapper {
	b.state.withClientCalls++
	cp := *b
	cp.client = client
	return &cp
}

func (b *clientBoundRecordingBootstrapper) TemplateOverride(
	context.Context, SessionSandboxKey,
) (string, error) {
	return "", nil
}

func (b *clientBoundRecordingBootstrapper) AfterCreate(
	ctx context.Context, _ SessionSandboxKey, handle RemoteSandboxHandle,
) error {
	if b.client == nil || handle == nil {
		return errors.New("AfterCreate must use the bound remote client")
	}
	_, err := b.client.Exec(ctx, handle, RemoteExecRequest{
		Command: "echo weknora-fork-after-create",
		Shell:   true,
		WorkDir: SessionWorkspaceRoot,
		Timeout: time.Second,
		User:    DefaultSandboxExecUser,
	})
	if err != nil {
		return err
	}
	b.state.afterExecs++
	return nil
}

var _ SessionBootstrapper = (*clientBoundRecordingBootstrapper)(nil)

var _ SessionBootstrapperWithClient = (*clientBoundRecordingBootstrapper)(nil)

func TestNewSessionBoundManagerBindsBootstrapperToClient(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	state := &clientBoundRecordingState{}
	boot := &clientBoundRecordingBootstrapper{state: state}
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
		Bootstrapper:    boot,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	_, err = mgr.Execute(ctx, &ExecuteConfig{
		SessionID:      "session-fork-boot",
		SkipValidation: true,
		ScriptContent:  "print('ok')\n",
		Script:         "hello.py",
	})
	require.NoError(t, err)
	require.Equal(t, 1, state.withClientCalls)
	require.Equal(t, 1, state.afterExecs)

	found := false
	client.mu.Lock()
	for _, req := range client.execRequests {
		if strings.Contains(req.Command, "weknora-fork-after-create") {
			found = true
			require.True(t, req.Shell)
			require.Equal(t, SessionWorkspaceRoot, req.WorkDir)
			require.Equal(t, DefaultSandboxExecUser, req.User)
		}
	}
	client.mu.Unlock()
	require.True(t, found, "AfterCreate must Exec on the handle's client")
}

// leaseFreeBindingStore implements only SessionSandboxBindingStore so the
// optional turn-lease type assert fails.
type leaseFreeBindingStore struct {
	SessionSandboxBindingStore
}

func TestWithBrowserEnvOverridesCallerValues(t *testing.T) {
	in := map[string]string{
		"WEKNORA_SESSION_ID":   "spoofed",
		"WEKNORA_BROWSER_ROOT": "/tmp/spoofed",
		"KEEP":                 "1",
	}
	out := withBrowserEnv(in, "sid-1", RemoteWorkspaceLayout())
	require.Equal(t, "sid-1", out["WEKNORA_SESSION_ID"])
	require.Equal(t, "/var/lib/weknora/browser/session", out["WEKNORA_BROWSER_ROOT"])
	require.Equal(t, "1", out["KEEP"])
	require.Equal(t, "spoofed", in["WEKNORA_SESSION_ID"], "input map must not be mutated")
}

func TestWithBrowserEnvLeavesLayoutsWithoutBrowserRootAlone(t *testing.T) {
	out := withBrowserEnv(map[string]string{"A": "b"}, "sid-1", WorkspaceLayout{})
	require.Equal(t, map[string]string{"A": "b"}, out)
}

func TestSessionSandboxLifecycleIsIndependentForSameOwner(t *testing.T) {
	mgr, _ := newSessionManagerExecTestHarness(t)
	ctx := context.WithValue(terminalTestContext(), types.UserIDContextKey, "one-owner")
	a, err := mgr.resolveSession(ctx, "a")
	require.NoError(t, err)
	b, err := mgr.resolveSession(ctx, "b")
	require.NoError(t, err)
	require.NotEqual(t, a.ID(), b.ID())
	require.NoError(t, mgr.DestroySession(ctx, "a"))
	_, ok := mgr.BoundSandboxID(ctx, "a")
	require.False(t, ok)
	id, ok := mgr.BoundSandboxID(ctx, "b")
	require.True(t, ok)
	require.Equal(t, b.ID(), id)
}

func TestSessionExecGetsItsOwnBrowserEnv(t *testing.T) {
	mgr, client := newSessionManagerExecTestHarness(t)
	ctx := terminalTestContext()
	_, err := mgr.ExecShellCommand(ctx, "s-b", "true", "", time.Second, map[string]string{
		"WEKNORA_SESSION_ID": "s-a", // a model-supplied value must not win
	})
	require.NoError(t, err)
	req := lastExecRequest(t, client)
	require.Equal(t, "s-b", req.Env["WEKNORA_SESSION_ID"])
	require.Equal(t, "/var/lib/weknora/browser/session", req.Env["WEKNORA_BROWSER_ROOT"])
}

func TestSkipWorkspacePrepCarriesTheSessionIdentity(t *testing.T) {
	mgr, client := newSessionManagerExecTestHarness(t)
	_, err := mgr.ExecShellCommandWithOptions(terminalTestContext(), "s-b", "true", ShellExecOptions{
		Timeout: time.Second, SkipWorkspacePrep: true,
	})
	require.NoError(t, err)
	req := lastExecRequest(t, client)
	require.Equal(t, "s-b", req.Env["WEKNORA_SESSION_ID"],
		"workspace selection requires the session identity")
}

func TestIMNeverReceivesABrowserRoot(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(terminalTestContext(), nil)
	env := map[string]string{"KEEP": "1"}
	mgr, _ := newSessionManagerExecTestHarness(t)
	require.Equal(t, env, mgr.browserEnvForSession(ctx, env, "s-a", RemoteWorkspaceLayout()))
}

func TestRequireRunningSessionSandboxRefusesPausedWithoutConnect(t *testing.T) {
	ctx := terminalTestContext()
	mgr, inner := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommand(ctx, "sess-paused", "true", "", time.Second, nil)
	require.NoError(t, err)
	pauseAllFakeSandboxes(t, inner)
	connectsBefore := fakeConnectCount(t, inner)

	err = mgr.RequireRunningSessionSandbox(ctx, "sess-paused")
	require.ErrorIs(t, err, ErrSandboxPaused)
	require.Equal(t, connectsBefore, fakeConnectCount(t, inner),
		"lookup-only access must List a paused sandbox instead of Connect, which would resume it")
}

func TestRequireRunningSessionSandboxAcceptsRunning(t *testing.T) {
	ctx := terminalTestContext()
	mgr, _ := newSessionManagerExecTestHarness(t)

	_, err := mgr.ExecShellCommand(ctx, "sess-live", "true", "", time.Second, nil)
	require.NoError(t, err)

	require.NoError(t, mgr.RequireRunningSessionSandbox(ctx, "sess-live"))
}

func TestRequireRunningSessionSandboxNoBindingIsNotPaused(t *testing.T) {
	ctx := terminalTestContext()
	mgr, _ := newSessionManagerExecTestHarness(t)

	err := mgr.RequireRunningSessionSandbox(ctx, "sess-missing")
	require.ErrorIs(t, err, ErrNoLiveSessionSandbox)
	require.NotErrorIs(t, err, ErrSandboxPaused)
}

type failingCheckedStore struct{ SessionSandboxBindingStore }

func (failingCheckedStore) Get(context.Context, SessionSandboxKey) (*SessionSandboxBinding, error) {
	return nil, context.DeadlineExceeded
}

func TestBoundSandboxIDChecked(t *testing.T) {
	mgr, _ := newSessionManagerExecTestHarness(t)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	_, ok, err := mgr.BoundSandboxIDChecked(ctx, "session")
	require.NoError(t, err)
	require.False(t, ok)
	mgr.bindings = failingCheckedStore{mgr.bindings}
	_, ok, err = mgr.BoundSandboxIDChecked(ctx, "session")
	require.False(t, ok)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, ok = mgr.BoundSandboxID(ctx, "session")
	require.False(t, ok)
}

type recordingSessionWalker struct {
	*fakeRemoteClient
	visited []string
}

func (c *recordingSessionWalker) ListDir(_ context.Context, _ RemoteSandboxHandle, dir string) ([]RemoteDirEntry, error) {
	c.visited = append(c.visited, dir)
	switch dir {
	case "/workspace":
		var entries []RemoteDirEntry
		for _, name := range []string{"input", "output", ".skills", "Output", "code"} {
			entries = append(entries, RemoteDirEntry{Name: name, Type: RemoteEntryDir})
		}
		return entries, nil
	case "/workspace/code":
		return []RemoteDirEntry{{Path: dir + "/.git", Type: RemoteEntryDir}, {Name: "file", Type: RemoteEntryFile}}, nil
	default:
		return []RemoteDirEntry{{Name: "report.md", Type: RemoteEntryFile}}, nil
	}
}

func TestSessionBoundManagerListSessionFilesPruned(t *testing.T) {
	c := &recordingSessionWalker{fakeRemoteClient: newFakeRemoteClient(SandboxTypeDocker)}
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{Config: cfg, Client: c, Store: NewMemorySessionSandboxBindingStore(), Checker: &fakeSessionExistenceChecker{exists: true}, SkipHealthProbe: true})
	require.NoError(t, err)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	_, err = mgr.ExecShellCommand(ctx, "session-a", "true", "", time.Second, nil)
	require.NoError(t, err)
	c.visited = nil
	skip := func(dir string) bool {
		return dir == "/workspace/input" || dir == "/workspace/output" || dir == "/workspace/.skills" || strings.HasSuffix(dir, "/.git")
	}
	files, err := mgr.ListSessionFilesPruned(ctx, "session-a", "/workspace", skip)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"/workspace", "/workspace/Output", "/workspace/code"}, c.visited)
	require.Len(t, files, 2)
	require.ElementsMatch(t, []string{"/workspace/Output/report.md", "/workspace/code/file"}, []string{files[0].Path, files[1].Path})
	c.visited = nil
	_, err = mgr.ListSessionFiles(ctx, "session-a", "/workspace")
	require.NoError(t, err)
	require.Len(t, c.visited, 7)
	require.Contains(t, c.visited, "/workspace/code/.git")
}
