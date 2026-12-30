package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/client"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestAtomicWorkspaceRequest(t *testing.T) {
	m, client := newSessionManagerExecTestHarness(t)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("old")))
	code := 0
	called := 0
	client.execHook = func(req RemoteExecRequest) (*RemoteExecResult, error) {
		if len(req.Args) < 8 || req.Args[3] != atomicWorkspaceHelper {
			return &RemoteExecResult{}, nil
		}
		called++
		require.False(t, req.Shell)
		require.Equal(t, "/bin/sh", req.Command)
		require.Equal(t, []string{"-c", workspacePythonProbe, "_"}, req.Args[:3])
		require.Equal(t, "/workspace/shared.md", req.Args[4])
		require.Equal(t, digest, req.Args[5])
		require.Equal(t, "new", req.Stdin)
		return &RemoteExecResult{ExitCode: code, Stdout: req.Args[6]}, nil
	}
	write := func(file string) error {
		return m.WriteSessionWorkspaceFileIfMatch(ctx, "session", file, []byte("new"), digest)
	}
	require.Error(t, write("/workspace/input/no"))
	require.Error(t, write("/workspace/project/no"))
	require.NoError(t, write("/workspace/shared.md"))
	code = workspaceConflictExit
	require.ErrorIs(t, write("/workspace/shared.md"), ErrSandboxFileConflict)
	code = 127
	require.ErrorIs(t, write("/workspace/shared.md"), ErrSandboxCASUnsupported)
	require.Equal(t, 3, called)
	err := imProjectResultError(&ExecuteResult{ExitCode: workspaceConflictExit})
	require.ErrorIs(t, err, ErrIMProjectInvalid)
	require.ErrorIs(t, err, ErrSandboxFileConflict)
}

func TestAtomicHostFileStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.md")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("old")))
	open := func(_ context.Context, sid, p string) (*os.Root, string, error) {
		if p != "test.md" || sid != "parent" {
			return nil, "", os.ErrPermission
		}
		root, err := os.OpenRoot(dir)
		return root, p, err
	}
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, v := range []string{"first", "second"} {
		wg.Go(func() {
			host := HostFileStore{OpenForReplacement: open}
			errs <- host.WriteSessionWorkspaceFileIfMatch(t.Context(), "parent", "test.md", []byte(v), digest)
		})
	}
	wg.Wait()
	require.ElementsMatch(t, []error{nil, ErrSandboxFileConflict}, []error{<-errs, <-errs})
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, []string{"first", "second"}, string(data))
}

func TestAtomicWorkspaceHelper(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux helper requires directory descriptors and flock")
	}
	root := t.TempDir()
	path := filepath.Join(root, "file")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))
	run := func(file string) error {
		cmd := exec.CommandContext(t.Context(), "python3", "-I", "-B", "-S", "-c", atomicWorkspaceHelper, file, fmt.Sprintf("%x", sha256.Sum256([]byte("old"))), fmt.Sprintf("%x", sha256.Sum256([]byte("new"))), "3")
		cmd.Stdin = bytes.NewReader([]byte("new"))
		return cmd.Run()
	}
	require.NoError(t, run(path))
	var exit *exec.ExitError
	require.ErrorAs(t, run(path), &exit)
	require.Equal(t, workspaceConflictExit, exit.ExitCode())
	require.NoError(t, os.Symlink(path, path+"-link"))
	require.ErrorAs(t, run(path+"-link"), &exit)
	require.NotEqual(t, workspaceConflictExit, exit.ExitCode())
}

func TestAtomicWorkspacePythonProbe(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell unavailable")
	}
	// Exercise the second absolute path even on systems with both interpreters.
	py, err := exec.LookPath("python3")
	if runtime.GOOS == "windows" || err != nil {
		py, err = exec.LookPath("python")
	}
	require.NoError(t, err)
	require.Contains(t, workspacePythonProbe, "/usr/local/bin/python3 /usr/bin/python3")
	probe := strings.Replace(workspacePythonProbe, "/usr/local/bin/python3 /usr/bin/python3", `/missing/python3 "$TEST_PYTHON"`, 1)
	cmd := exec.CommandContext(t.Context(), sh, "-c", probe, "_", `import sys;print(sys.argv[1])`, "file $(echo wrong)", "hash", "new", "3")
	cmd.Env = append(os.Environ(), "TEST_PYTHON="+filepath.ToSlash(py), "MSYS2_ARG_CONV_EXCL=*")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	require.Equal(t, "file $(echo wrong)", strings.TrimSpace(string(output)))
}

func TestAtomicWorkspaceIMBinding(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	ctx := WithIMExpectedSandbox(f.ctx, sid, id)
	old := fmt.Sprintf("%x", sha256.Sum256([]byte("old")))
	write := func(call context.Context, file string) error {
		return f.mgr.WriteSessionWorkspaceFileIfMatch(call, sid, file, []byte("new"), old)
	}
	for _, file := range []string{"/workspace/input/x", "/workspace/project/x", "/tmp/x", "/workspace/../x"} {
		require.Error(t, write(ctx, file))
	}
	require.Error(t, write(f.ctx, "/workspace/output/x"))
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	grant.AllowShell = false
	grant.AllowSkills = true
	require.ErrorIs(t, write(types.WithIMSandboxGrant(ctx, grant), "/workspace/output/x"), types.ErrIMSandboxDenied)
	before := len(f.engine.executed)
	limited := f.mgr.dockerClient.api.(*imLimitedDockerEngine)
	limited.dockerEngineAPI = &workspaceProbeEngine{imBindingEngine: f.engine}
	f.engine.casDigest = fmt.Sprintf("%x", sha256.Sum256([]byte("new")))
	require.NoError(t, write(ctx, "/workspace/output/x"))
	f.engine.execExit = workspaceConflictExit
	require.ErrorIs(t, write(ctx, "/workspace/draft.md"), ErrSandboxFileConflict)
	f.engine.execExit = 127
	require.ErrorIs(t, write(ctx, "/workspace/draft.md"), ErrSandboxCASUnsupported)
	require.Equal(t, []string{id, id, id}, f.engine.executed[before:])
	for _, opts := range f.engine.execOptions[len(f.engine.execOptions)-3:] {
		require.Contains(t, opts.Cmd, workspacePythonProbe)
		require.Contains(t, opts.Cmd, atomicWorkspaceHelper)
	}
	require.Empty(t, f.engine.stopped)
}

// Simulate the fixed shell probe on the inspected Docker binding.
type workspaceProbeEngine struct{ *imBindingEngine }

func (e *workspaceProbeEngine) ExecCreate(ctx context.Context, id string, opts client.ExecCreateOptions) (client.ExecCreateResult, error) {
	result, err := e.imBindingEngine.ExecCreate(ctx, id, opts)
	if id != "web" && slices.Contains(opts.Cmd, workspacePythonProbe) && slices.Contains(opts.Cmd, atomicWorkspaceHelper) {
		e.execStdout = e.casDigest
	}
	return result, err
}

func TestAtomicWorkspaceFreshUserSession(t *testing.T) {
	h := newUserManagerHarness(t, userAssignmentFor(userSessionA))
	root := userSessionRoot(userSessionA)
	var prepared, written bool
	h.client.execHook = func(req RemoteExecRequest) (*RemoteExecResult, error) {
		if req.Shell && req.Command == workspaceBootstrapCommand(root+"/input", root+"/output") {
			prepared = true
		}
		if slices.Contains(req.Args, atomicWorkspaceHelper) {
			require.True(t, prepared)
			require.Equal(t, root, req.WorkDir)
			require.Empty(t, req.Args[5])
			written = true
			return &RemoteExecResult{Stdout: fmt.Sprintf("%x", sha256.Sum256([]byte("first")))}, nil
		}
		return &RemoteExecResult{}, nil
	}
	require.NoError(t, h.mgr.WriteSessionWorkspaceFileIfMatch(ownerCtx(), userSessionA, root+"/first.md", []byte("first"), ""))
	require.True(t, written)
}

func TestAtomicHostPlainCreateAndReplace(t *testing.T) {
	path := t.TempDir()
	h := HostFileStore{OpenForReplacement: func(context.Context, string, string) (*os.Root, string, error) {
		dir, err := os.OpenRoot(path)
		return dir, "draft", err
	}}
	write := func(content, expected string) error {
		return h.WriteSessionWorkspaceFileIfMatch(t.Context(), "parent", "draft", []byte(content), expected)
	}
	require.ErrorIs(t, write("missing", strings.Repeat("a", 64)), ErrSandboxFileConflict)
	require.NoError(t, write("first", ""))
	require.NoError(t, write("second", ""))
	require.Error(t, write("bad", "invalid"))
	got, err := os.ReadFile(filepath.Join(path, "draft"))
	require.NoError(t, err)
	require.Equal(t, "second", string(got))
}

func TestAtomicWorkspaceCreateOnly(t *testing.T) {
	m, c := newSessionManagerExecTestHarness(t)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	created := false
	c.execHook = func(req RemoteExecRequest) (*RemoteExecResult, error) {
		if len(req.Args) < 8 || req.Args[3] != atomicWorkspaceHelper {
			return &RemoteExecResult{}, nil
		}
		require.Equal(t, AtomicCreateOnly, req.Args[5])
		if created {
			return &RemoteExecResult{ExitCode: workspaceConflictExit}, nil
		}
		created = true
		return &RemoteExecResult{Stdout: req.Args[6]}, nil
	}
	write := func() error {
		return m.WriteSessionWorkspaceFileIfMatch(ctx, "session", "/workspace/new/doc", []byte("body"), AtomicCreateOnly)
	}
	require.NoError(t, write())
	require.ErrorIs(t, write(), ErrSandboxFileConflict)
	require.Error(t, m.WriteSessionWorkspaceFileIfMatch(ctx, "session", "/workspace/new/doc", nil, "invalid"))
}

func TestAtomicWorkspaceCreateOnlyPython(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX directory descriptors")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	file := filepath.Join(t.TempDir(), "new", "doc")
	run := func(text string) error {
		cmd := exec.CommandContext(t.Context(), python, "-I", "-B", "-S", "-c", atomicWorkspaceHelper, file, AtomicCreateOnly, fmt.Sprintf("%x", sha256.Sum256([]byte(text))), fmt.Sprint(len(text)))
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	}
	require.NoError(t, run("first"))
	var exit *exec.ExitError
	require.ErrorAs(t, run("second"), &exit)
	require.Equal(t, workspaceConflictExit, exit.ExitCode())
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "first", string(data))
}
