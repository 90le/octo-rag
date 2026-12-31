package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestWebProjectFileSurvivesSessionTurnReuse(t *testing.T) {
	mgr, client := newSessionManagerExecTestHarness(t)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	const file = "/workspace/project/report.md"
	var body []byte
	client.execHook = func(req RemoteExecRequest) (*RemoteExecResult, error) {
		if len(req.Args) < 7 || req.Args[4] != imProjectHelper {
			return &RemoteExecResult{}, nil // standard workspace bootstrap
		}
		require.Equal(t, SessionProjectRoot, req.Args[5])
		switch req.Args[6] {
		case "write":
			data, err := io.ReadAll(req.officeInput)
			require.NoError(t, err)
			body = data
			return &RemoteExecResult{Stdout: fmt.Sprintf("%x", sha256.Sum256(data))}, nil
		case "working-stat":
			require.EqualValues(t, 256, req.MaxOutputBytes)
			return &RemoteExecResult{Stdout: fmt.Sprintf(`{"size":%d,"sha256":"%x"}`, len(body), sha256.Sum256(body))}, nil
		case "working-read":
			return &RemoteExecResult{Stdout: string(body) + fmt.Sprintf("%x", sha256.Sum256(body))}, nil
		}
		return nil, ErrIMProjectInvalid
	}
	first, endFirst, err := mgr.BeginSessionTurn(ctx, "web")
	require.NoError(t, err)
	err = mgr.WriteWorkingProjectFile(first, "web", file, []byte("draft"), "")
	endFirst()
	require.NoError(t, err)
	id, bound := mgr.BoundSandboxID(ctx, "web")
	require.True(t, bound)
	second, endSecond, err := mgr.BeginSessionTurn(ctx, "web")
	require.NoError(t, err)
	defer endSecond()
	size, digest, err := mgr.StatWorkingProjectFile(second, "web", file, 1024)
	require.NoError(t, err)
	require.EqualValues(t, 5, size)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte("draft"))), digest)
	got, err := mgr.ReadWorkingProjectFile(second, "web", file, 1024)
	require.NoError(t, err)
	require.Equal(t, "draft", string(got))
	reused, bound := mgr.BoundSandboxID(second, "web")
	require.True(t, bound)
	require.Equal(t, id, reused)
	require.Equal(t, 1, client.createCount)
}

func TestIMProjectWorkingHelperRejectsLinksAndStaleEdits(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fixed Docker helper requires Linux directory descriptors and flock")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	outside := filepath.Join(dir, "outside")
	require.NoError(t, os.WriteFile(outside, []byte("private"), 0o600))
	run := func(action, rel, previous string, data []byte) ([]byte, error) {
		args := []string{rel, "32", "1024", "32"}
		if action == "write" {
			args = []string{rel, fmt.Sprintf("%x", sha256.Sum256(data)), fmt.Sprint(len(data)), "4", "2", "1024", "32", "32", previous}
		}
		req := imProjectRequestAt(root, action, args...)
		cmd := exec.CommandContext(t.Context(), "python3", req.Args...)
		cmd.Stdin = bytes.NewReader(data)
		return cmd.Output()
	}
	sha, err := run("write", "report", "", []byte("old"))
	require.NoError(t, err)
	_, err = run("write", "report", string(sha), []byte("new"))
	require.NoError(t, err)
	_, err = run("write", "report", string(sha), []byte("stale"))
	require.Error(t, err)
	got, err := run("working-read", "report", "", nil)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("new%x", sha256.Sum256([]byte("new"))), string(got))
	info, err := run("working-stat", "report", "", nil)
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`{"size":3,"sha256":"%x"}`, sha256.Sum256([]byte("new"))), string(info))
	_, err = run("working-stat", "missing", "", nil)
	require.Error(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "large"), bytes.Repeat([]byte("x"), 33), 0o600))
	_, err = run("working-stat", "large", "", nil)
	require.Error(t, err)
	require.NoError(t, os.Remove(filepath.Join(root, "large")))
	for _, link := range []func(string, string) error{os.Symlink, os.Link} {
		path := filepath.Join(root, "link")
		require.NoError(t, link(outside, path))
		for _, rel := range []string{"link", "../outside"} {
			for _, action := range []string{"write", "working-read", "working-stat"} {
				out, err := run(action, rel, "", []byte("x"))
				require.Error(t, err)
				require.Empty(t, out)
			}
		}
		require.NoError(t, os.Remove(path))
	}
	got, err = os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "private", string(got))
}

func TestIMProjectRejectsWrongSandboxBinding(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	grant, ok := types.IMSandboxGrantFromContext(f.ctx)
	require.True(t, ok)
	grant.AllowProject = true
	projectCtx := types.WithIMSandboxGrant(f.ctx, grant)
	wrongClaim := WithIMExpectedSandbox(projectCtx, sid, "different")
	_, err = f.mgr.InspectIMProject(wrongClaim, sid, id)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	err = f.mgr.RestoreIMProjectFile(
		wrongClaim, sid, id, "deck.txt", strings.Repeat("a", 64), 1, strings.NewReader("x"),
	)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.ReadIMProjectFile(wrongClaim, sid, id, "deck.txt", strings.Repeat("a", 64), 1, 16)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.InspectIMProject(WithIMExpectedSandbox(projectCtx, sid, "different"), sid, "different")
	require.Error(t, err)
	require.Empty(t, f.engine.executed)
}

func TestIMProjectBackendRejectsUnsafeInputBeforeExecution(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	grant, ok := types.IMSandboxGrantFromContext(f.ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowSkills, grant.AllowProject = false, false, true
	ctx := WithIMExpectedSandbox(types.WithIMSandboxGrant(f.ctx, grant), sid, id)
	for _, rel := range []string{"../output/x", "/workspace/output/x", "a/../../x", ".git/config"} {
		require.ErrorIs(t, f.mgr.RestoreIMProjectFile(
			ctx, sid, id, rel, strings.Repeat("a", 64), 1, bytes.NewReader([]byte("x")),
		), ErrIMProjectInvalid, rel)
	}
	require.ErrorIs(t, f.mgr.RestoreIMProjectFile(
		ctx, sid, id, "deck.txt", "not-a-digest", 1, strings.NewReader("x"),
	), ErrIMProjectInvalid)
	require.ErrorIs(t, f.mgr.RestoreIMProjectFile(
		ctx, sid, id, "deck.txt", strings.Repeat("a", 64), IMMaxProjectFileBytes+1, strings.NewReader("x"),
	), ErrIMProjectCapacity)
	_, err = f.mgr.ReadIMProjectFile(ctx, sid, id, "deck.txt", strings.Repeat("a", 64), 2, 1)
	require.ErrorIs(t, err, ErrIMProjectCapacity)
	require.Empty(t, f.engine.executed)
}

func TestIMProjectSnapshotCapacity(t *testing.T) {
	// Exercise the exact ceilings without allocating the file bodies.
	check := func(sizes ...int64) error {
		snapshot := IMProjectSnapshot{Present: true}
		for i, size := range sizes {
			snapshot.Files = append(snapshot.Files, IMProjectFile{
				Path: fmt.Sprintf("%d.bin", i), Size: size, SHA256: strings.Repeat("a", 64),
			})
			snapshot.TotalBytes += size
		}
		snapshot.Digest = imProjectDigest(snapshot.Files)
		return validateIMProjectSnapshot(snapshot)
	}
	const maxFile = 100 << 20
	const remaining = (384 << 20) - 3*maxFile
	require.NoError(t, check(maxFile, maxFile, maxFile, remaining))
	require.ErrorIs(t, check(maxFile, maxFile, maxFile, remaining+1), ErrIMProjectInvalid)
	require.ErrorIs(t, check(maxFile+1), ErrIMProjectInvalid)
}

func TestIMProjectSnapshotRejectsTampering(t *testing.T) {
	fileDigest := strings.Repeat("a", 64)
	files := []IMProjectFile{
		{Path: "a.txt", Size: 1, SHA256: fileDigest},
		{Path: "dir/b.txt", Size: 2, SHA256: fileDigest},
	}
	canonical := fmt.Sprintf("5:a.txt:1:%s\n9:dir/b.txt:2:%s\n", fileDigest, fileDigest)
	sum := sha256.Sum256([]byte(canonical))
	digest := hex.EncodeToString(sum[:])
	if got := imProjectDigest(files); got != digest {
		t.Fatalf("canonical digest mismatch: %s != %s", got, digest)
	}
	valid := IMProjectSnapshot{Present: true, Digest: digest, TotalBytes: 3, Files: files}
	require.NoError(t, validateIMProjectSnapshot(valid))

	for name, mutate := range map[string]func(*IMProjectSnapshot){
		"digest": func(s *IMProjectSnapshot) { s.Digest = strings.Repeat("b", 64) },
		"total":  func(s *IMProjectSnapshot) { s.TotalBytes = 4 },
		"unsorted": func(s *IMProjectSnapshot) {
			s.Files[0], s.Files[1] = s.Files[1], s.Files[0]
		},
		"escape": func(s *IMProjectSnapshot) { s.Files[1].Path = "../output/b.txt" },
		"size":   func(s *IMProjectSnapshot) { s.Files[1].Size = IMMaxProjectFileBytes + 1 },
		"absent": func(s *IMProjectSnapshot) { s.Present = false },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			candidate.Files = append([]IMProjectFile(nil), valid.Files...)
			mutate(&candidate)
			require.ErrorIs(t, validateIMProjectSnapshot(candidate), ErrIMProjectInvalid)
		})
	}
}

func TestIMProjectRejectsGenericDirectoryAndWriteEntryPoints(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	_, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	for _, dir := range []string{SessionProjectRoot, SessionProjectRoot + "/nested", "project/child"} {
		require.Error(t, f.mgr.EnsureSessionDir(f.ctx, sid, dir), dir)
	}
	require.Error(t, f.mgr.WriteSessionWorkspaceFile(f.ctx, sid, SessionProjectRoot+"/x", []byte("x")))
	require.Empty(t, f.engine.executed)
}

func TestIMProjectRunningRequiredNeverStartsContainer(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	grant, ok := types.IMSandboxGrantFromContext(f.ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowSkills, grant.AllowProject = false, false, true
	projectCtx := types.WithIMSandboxGrant(f.ctx, grant)

	current := f.engine.inspect[id]
	state := *current.State
	state.Status = "exited"
	state.Running = false
	current.State = &state
	f.engine.inspect[id] = current
	starts := len(f.engine.started)
	checkCtx := WithIMRequireRunning(WithIMExpectedSandbox(projectCtx, sid, id))
	_, err = f.mgr.EnsureIMSession(checkCtx, sid, false)
	require.Error(t, err)
	require.Len(t, f.engine.started, starts, "project verification must not restart an exited container")
}

func TestIMProjectUnifiedProtocol(t *testing.T) {
	barrier := types.NewIMSandboxTurnBarrier()
	g := types.IMSandboxGrant{AllowProject: true, TurnBarrier: barrier, SessionID: "session", ConfigID: "config", TenantID: 1, Revalidate: func(context.Context) error { return nil }}
	ctx := types.WithIMSandboxGrant(t.Context(), g)
	require.NoError(t, barrier.ClaimLazyProjectTurn())
	for _, action := range []string{"prepare", "restore", "inspect", "working-stat", "working-read", "write", "read"} {
		req := projectRequestForTurn(ctx, SessionProjectRoot, action)
		require.Equal(t, []string{SessionWorkspaceRoot, "unified-" + action}, req.Args[5:])
		require.Equal(t, []string{SessionProjectRoot, action}, projectRequestForTurn(t.Context(), SessionProjectRoot, action).Args[5:])
	}
}

func TestIMProjectUnifiedHelper(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux directory descriptors and flock")
	}
	root := t.TempDir()
	run := func(body string, args ...string) ([]byte, error) {
		req := imProjectRequestAt(root, "unified-"+args[0], args[1:]...)
		cmd := exec.CommandContext(t.Context(), "python3", req.Args...)
		cmd.Stdin = strings.NewReader(body)
		return cmd.Output()
	}
	_, err := run("", "prepare")
	require.NoError(t, err)
	_, err = run("", "prepare")
	require.Error(t, err, "alias creation must be exclusive")
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("one")))
	_, err = run("one", "restore", "notes.md", digest, "3", "10", "3", "1024", "32", "64")
	require.NoError(t, err)
	alias := filepath.Join(root, "project")
	got, err := os.ReadFile(filepath.Join(alias, "notes.md"))
	require.NoError(t, err)
	require.Equal(t, "one", string(got))
	require.NoError(t, os.WriteFile(filepath.Join(alias, "notes.md"), []byte("two"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "summary.txt"), []byte("two"), 0o600))
	for _, dir := range []string{"input", ".skills", "output", ".git"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, dir), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(root, dir, "hidden"), []byte("data"), 0o600))
		_, err = run("", "working-read", dir+"/hidden", "32", "1024", "32")
		require.Error(t, err)
	}
	inspect := func() ([]byte, error) { return run("", "inspect", "10", "3", "1024", "32", "64", "4096") }
	raw, err := inspect()
	require.NoError(t, err)
	var snapshot IMProjectSnapshot
	require.NoError(t, json.Unmarshal(raw, &snapshot))
	require.NoError(t, validateIMProjectSnapshot(snapshot))
	require.Len(t, snapshot.Files, 2)
	require.Equal(t, "notes.md", snapshot.Files[0].Path)
	require.Equal(t, "summary.txt", snapshot.Files[1].Path)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte("two"))), snapshot.Files[0].SHA256)
	for _, link := range []func(string, string) error{os.Symlink, os.Link} {
		dst := filepath.Join(root, "link")
		require.NoError(t, link(filepath.Join(root, "input", "hidden"), dst))
		_, err = inspect()
		require.Error(t, err)
		_, err = run("", "working-read", "link", "32", "1024", "32")
		require.Error(t, err)
		require.NoError(t, os.Remove(dst))
	}
	require.NoError(t, os.Remove(alias))
	require.NoError(t, os.Symlink(t.TempDir(), alias))
	_, err = inspect()
	require.Error(t, err)
}

func TestIMProjectLegacyProtocol(t *testing.T) {
	barrier := types.NewIMSandboxTurnBarrier()
	require.NoError(t, barrier.ClaimLazyProjectTurn())
	g := types.IMSandboxGrant{AllowProject: true, TurnBarrier: barrier, SessionID: "session", ConfigID: "config", TenantID: 1, Revalidate: func(context.Context) error { return nil }}
	ctx := types.WithIMSandboxGrant(t.Context(), g)
	legacy := WithLegacyIMProject(ctx, barrier)
	for _, action := range []string{"restore", "inspect", "working-stat", "working-read", "write", "read"} {
		require.Equal(t, []string{SessionProjectRoot, action}, projectRequestForTurn(legacy, SessionProjectRoot, action).Args[5:])
		require.Equal(t, []string{SessionWorkspaceRoot, "unified-" + action}, projectRequestForTurn(ctx, SessionProjectRoot, action).Args[5:])
	}
}
