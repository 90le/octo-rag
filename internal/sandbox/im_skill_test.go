package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestIMSkillBatchGuardsAndDigest(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	ctx := WithIMExpectedSandbox(f.ctx, sid, id)
	dir := SessionWorkspaceRoot + "/.skills/sample/" + strings.Repeat("a", 32)
	files := []SessionWorkspaceFile{
		{Path: dir + "/note", Content: []byte("private\n")},
		{Path: dir + "/asset", Content: []byte{0, 255}},
	}
	stage := func(ctx context.Context, target string) error {
		return f.mgr.StageIMSkillBatch(ctx, sid, id, target, files, true)
	}
	require.ErrorIs(t, stage(WithIMSkillStaging(ctx), dir), types.ErrIMSandboxDenied)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowSkills = false, true
	ctx = types.WithIMSandboxGrant(ctx, grant)
	require.ErrorIs(t, stage(ctx, dir), types.ErrIMSandboxDenied)
	ctx = WithIMSkillStaging(ctx)
	require.Error(t, stage(WithIMExpectedSandbox(ctx, sid, "other"), dir))
	for _, bad := range []string{dir + "/extra", dir[:len(dir)-1], strings.Replace(dir, "sample", "..", 1)} {
		require.Error(t, checkIMSkillTarget(ctx, sid, bad))
	}
	for _, bad := range []string{dir + "other/x", dir + "/../x", dir + "/a//b", dir + "/x\\y", dir + "/x\x00"} {
		_, err = imSkillBatchInput(dir, []SessionWorkspaceFile{{Path: bad}})
		require.Error(t, err)
	}
	_, err = imSkillBatchInput(dir, []SessionWorkspaceFile{
		{Path: dir + "/asset", Content: make([]byte, IMMaxSkillFileBytes)}, files[0],
	})
	require.Error(t, err)
	require.Empty(t, f.engine.executed)

	response := "ok"
	f.engine.execCreateHook = func(client.ExecCreateOptions) { f.engine.execStdout = response }
	require.NoError(t, stage(ctx, dir))
	require.Equal(t, []string{id}, f.engine.executed)
	require.Equal(t, "4 8\nnoteprivate\n5 2\nasset\x00\xff", f.engine.execStdin.String())
	opts := f.engine.execOptions[0]
	require.True(t, opts.AttachStdin)
	require.Equal(t, []string{"python3", "-I", "-S", "-c"}, opts.Cmd[4:8])
	require.NotContains(t, strings.Join(opts.Cmd, " "), "private\n")

	digest := strings.Repeat("c", 64)
	response = digest
	intact, err := f.mgr.VerifyIMSkill(ctx, sid, id, dir, digest)
	require.NoError(t, err)
	require.True(t, intact)
	require.Len(t, f.engine.executed, 2, "one Docker exec to verify the whole tree")
	require.NotContains(t, f.engine.execOptions[1].Cmd, digest)
	require.False(t, f.engine.execOptions[1].AttachStdin)
	response = strings.Repeat("b", 64)
	intact, err = f.mgr.VerifyIMSkill(ctx, sid, id, dir, digest)
	require.NoError(t, err)
	require.False(t, intact)
	response = "incomplete"
	_, err = f.mgr.VerifyIMSkill(ctx, sid, id, dir, digest)
	require.Error(t, err)
	response, f.engine.execExit = "", 3
	intact, err = f.mgr.VerifyIMSkill(ctx, sid, id, dir, digest)
	require.NoError(t, err)
	require.False(t, intact)
	f.engine.execExit = 4
	require.ErrorContains(t, stage(ctx, dir), "insufficient workspace")
}

// Run only the embedded transport helper against an empty temporary directory.
// Never execute any staged resource.
func TestIMSkillHelperPOSIX(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("IM Docker requires Linux directory descriptors")
	}
	python, err := exec.LookPath("python3")
	require.NoError(t, err)
	base := t.TempDir()
	dir := filepath.Join(base, "test", "skill")
	run := func(action string, files []SessionWorkspaceFile) (string, error) {
		t.Helper()
		req := imSkillRequest(dir, action, len(files))
		cmd := exec.CommandContext(t.Context(), python, req.Args...)
		if len(files) > 0 {
			input, err := imSkillBatchInput(dir, files)
			require.NoError(t, err)
			cmd.Stdin = strings.NewReader(input)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	file := func(rel string, content []byte) SessionWorkspaceFile {
		return SessionWorkspaceFile{Path: dir + "/" + rel, Content: content}
	}
	binary := bytes.Repeat([]byte{0, 255, 1}, 100000)
	rel := "assets/图 片\n$.bin"
	first := []SessionWorkspaceFile{file(rel, binary)}
	_, err = run("append", first)
	require.Error(t, err, "append cannot allocate a new directory")
	out, err := run("create", first)
	require.NoError(t, err, out)
	require.Equal(t, "ok", out)
	_, err = run("create", first)
	require.Error(t, err)
	_, err = run("append", first)
	require.Error(t, err, "must refuse to replace an existing file")
	out, err = run("append", []SessionWorkspaceFile{file("SKILL.md", []byte("abc")), file("empty", nil)})
	require.NoError(t, err, out)
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "8:SKILL.md:3:abc%d:%s:%d:", len(rel), rel, len(binary))
	h.Write(binary)
	h.Write([]byte("5:empty:0:"))
	expected := fmt.Sprintf("%x", h.Sum(nil))
	out, err = run("verify", nil)
	require.NoError(t, err, out)
	require.Equal(t, expected, out)
	require.NoError(t, os.WriteFile(dir+"/SKILL.md", []byte("xyz"), 0o600))
	out, err = run("verify", nil)
	require.NoError(t, err, out)
	require.NotEqual(t, expected, out)
	require.NoError(t, os.Symlink(base, dir+"/link"))
	_, err = run("append", []SessionWorkspaceFile{file("link/outside", nil)})
	require.Error(t, err)
	require.NoFileExists(t, base+"/outside")
	_, err = run("verify", nil)
	require.Error(t, err)
}

// A full filesystem can reject mkdir before the first byte is consumed.
// Inject that condition without filling the host's filesystem.
func TestIMSkillHelperFullWorkspaceDrainsBoundedInput(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("IM Docker requires Linux directory descriptors")
	}
	python, err := exec.LookPath("python3")
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "skill")
	req := imSkillRequest(dir, "create", 1)
	const full = `import os, errno
def full(*args, **kwargs):
    raise OSError(errno.ENOSPC, "no space")
os.mkdir = full
`
	req.Args[3] = full + imSkillHelper
	cmd := exec.CommandContext(t.Context(), python, req.Args...)
	data, err := imSkillBatchInput(dir, []SessionWorkspaceFile{{Path: dir + "/asset", Content: make([]byte, 4<<20)}})
	require.NoError(t, err)
	input := strings.NewReader(data)
	cmd.Stdin = input
	out, err := cmd.CombinedOutput()
	require.Error(t, err)
	require.Equal(t, 4, cmd.ProcessState.ExitCode(), string(out))
	require.Zero(t, input.Len())
}

func TestIMSkillHelperRejectedPathDrainsBatch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("IM Docker requires Linux directory descriptors")
	}
	python, err := exec.LookPath("python3")
	require.NoError(t, err)
	for _, rel := range []string{"existing/child", strings.Repeat("x", 256)} {
		dir := t.TempDir()
		existing := filepath.Join(dir, "existing")
		require.NoError(t, os.WriteFile(existing, []byte("keep"), 0o600))
		req := imSkillRequest(dir, "append", 1)
		cmd := exec.CommandContext(t.Context(), python, req.Args...)
		content := strings.Repeat("x", 4<<20)
		input := strings.NewReader(fmt.Sprintf("%d %d\n%s%s", len(rel), len(content), rel, content))
		cmd.Stdin = input
		out, err := cmd.CombinedOutput()
		require.Error(t, err)
		require.Equal(t, 1, cmd.ProcessState.ExitCode())
		require.Empty(t, out)
		require.Zero(t, input.Len())
		preserved, err := os.ReadFile(existing)
		require.NoError(t, err)
		require.Equal(t, "keep", string(preserved))
	}
}

type blockedIMSkillUpload struct {
	*fakeDockerEngine
	conn net.Conn
}

func (e *blockedIMSkillUpload) ExecAttach(
	context.Context, string, client.ExecAttachOptions,
) (client.ExecAttachResult, error) {
	return client.ExecAttachResult{HijackedResponse: client.HijackedResponse{
		Conn: e.conn, Reader: bufio.NewReader(e.conn),
	}}, nil
}

func TestIMSkillUploadCancellationInterruptsStdin(t *testing.T) {
	conn, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	engine := &blockedIMSkillUpload{fakeDockerEngine: newFakeDockerEngine(), conn: conn}
	c := &DockerRemoteClient{api: engine}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := c.streamExec(ctx, "exec", "upload", IMMaxOutputBytes)
		done <- err
	}()
	require.NoError(t, peer.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err := peer.Read(make([]byte, 1)) // backpressure the remainder
	require.NoError(t, err)
	cancel()
	select {
	case err = <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Docker upload was not interrupted")
	}
}
