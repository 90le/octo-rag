package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
