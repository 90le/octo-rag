//go:build linux

package sandbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func runIMProjectHelper(
	t *testing.T, root, action string, args []string, input io.Reader,
) ([]byte, int) {
	t.Helper()
	python, err := exec.LookPath("python3")
	require.NoError(t, err)
	request := imProjectRequestAt(root, action, args...)
	cmd := exec.CommandContext(t.Context(), python, request.Args...)
	cmd.Stdin = input
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil {
		return stdout.Bytes(), 0
	}
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Empty(t, stderr.String(), "fixed helper must not disclose paths or contents")
	return stdout.Bytes(), exitErr.ExitCode()
}

func imProjectRestoreArgs(rel, digest string, size int64, maxEntries, maxDepth, maxFile, maxTotal int64) []string {
	return []string{
		rel, digest, strconv.FormatInt(size, 10), strconv.FormatInt(maxEntries, 10), strconv.FormatInt(maxDepth, 10),
		strconv.Itoa(IMMaxProjectPathBytes), strconv.FormatInt(maxFile, 10), strconv.FormatInt(maxTotal, 10),
	}
}

func imProjectInspectArgs(maxEntries, maxDepth, maxFile, maxTotal, maxManifest int64) []string {
	return []string{
		strconv.FormatInt(maxEntries, 10), strconv.FormatInt(maxDepth, 10), strconv.Itoa(IMMaxProjectPathBytes),
		strconv.FormatInt(maxFile, 10), strconv.FormatInt(maxTotal, 10), strconv.FormatInt(maxManifest, 10),
	}
}

func imProjectReadArgs(rel, digest string, size int64) []string {
	return []string{
		rel, digest, strconv.FormatInt(size, 10), strconv.Itoa(IMMaxProjectPathBytes),
		strconv.Itoa(IMMaxProjectFileBytes),
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestIMProjectHelperRestoreInspectReadAndLimits(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	inspect := func() IMProjectSnapshot {
		t.Helper()
		out, code := runIMProjectHelper(
			t, root, "inspect",
			imProjectInspectArgs(IMMaxProjectFiles, IMMaxProjectDepth, IMMaxProjectFileBytes, IMMaxProjectBytes, IMMaxProjectManifestBytes),
			nil,
		)
		require.Zero(t, code)
		var snapshot IMProjectSnapshot
		require.NoError(t, json.Unmarshal(out, &snapshot))
		require.NoError(t, validateIMProjectSnapshot(snapshot))
		return snapshot
	}
	empty := inspect()
	require.False(t, empty.Present)
	require.Equal(t, sha256Hex(nil), empty.Digest)
	require.Empty(t, empty.Files)

	content := bytes.Repeat([]byte{0, 255, 1, 2}, 4096)
	digest := sha256Hex(content)
	const rel = "slides/图 片.bin"
	out, code := runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs(rel, digest, int64(len(content)), IMMaxProjectFiles, IMMaxProjectDepth, IMMaxProjectFileBytes, IMMaxProjectBytes),
		bytes.NewReader(content),
	)
	require.Zero(t, code)
	require.Equal(t, digest, string(out))
	stored, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), stored.Mode().Perm())

	_, code = runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs(rel, digest, int64(len(content)), IMMaxProjectFiles, IMMaxProjectDepth, IMMaxProjectFileBytes, IMMaxProjectBytes),
		bytes.NewReader(content),
	)
	require.Equal(t, 5, code, "restore must never overwrite an existing file")

	_, code = runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs("bad-digest", strings.Repeat("a", 64), 1, IMMaxProjectFiles, IMMaxProjectDepth, IMMaxProjectFileBytes, IMMaxProjectBytes),
		strings.NewReader("x"),
	)
	require.Equal(t, 3, code)
	require.NoFileExists(t, filepath.Join(root, "bad-digest"))

	_, code = runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs("truncated", strings.Repeat("b", 64), 5, IMMaxProjectFiles, IMMaxProjectDepth, IMMaxProjectFileBytes, IMMaxProjectBytes),
		strings.NewReader("1234"),
	)
	require.Equal(t, 3, code)
	require.NoFileExists(t, filepath.Join(root, "truncated"))

	extraDigest := sha256Hex([]byte("1234"))
	_, code = runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs("extra", extraDigest, 4, IMMaxProjectFiles, IMMaxProjectDepth, IMMaxProjectFileBytes, IMMaxProjectBytes),
		strings.NewReader("12345"),
	)
	require.Equal(t, 3, code)
	require.NoFileExists(t, filepath.Join(root, "extra"))

	emptyDigest := sha256Hex(nil)
	_, code = runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs("docs/empty.txt", emptyDigest, 0, IMMaxProjectFiles, IMMaxProjectDepth, IMMaxProjectFileBytes, IMMaxProjectBytes),
		strings.NewReader(""),
	)
	require.Zero(t, code)

	snapshot := inspect()
	require.True(t, snapshot.Present)
	require.Len(t, snapshot.Files, 2)
	require.Equal(t, "docs/empty.txt", snapshot.Files[0].Path)
	require.Equal(t, rel, snapshot.Files[1].Path)
	require.Equal(t, int64(len(content)), snapshot.TotalBytes)
	require.Equal(t, emptyDigest, snapshot.Files[0].SHA256)
	require.Equal(t, digest, snapshot.Files[1].SHA256)

	read, code := runIMProjectHelper(t, root, "read", imProjectReadArgs(rel, digest, int64(len(content))), nil)
	require.Zero(t, code)
	require.Equal(t, content, read)
	_, code = runIMProjectHelper(
		t, root, "read",
		imProjectReadArgs(rel, strings.Repeat("c", 64), int64(len(content))), nil,
	)
	require.NotZero(t, code)
	_, code = runIMProjectHelper(
		t, root, "read",
		imProjectReadArgs(rel, digest, int64(len(content))-1), nil,
	)
	require.NotZero(t, code)

	t.Run("entry limit", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "project")
		one := []byte("1")
		for index, name := range []string{"a", "b", "c"} {
			_, code := runIMProjectHelper(
				t, root, "restore",
				imProjectRestoreArgs(name, sha256Hex(one), 1, 2, 16, 4, 128),
				bytes.NewReader(one),
			)
			if index < 2 {
				require.Zero(t, code)
			} else {
				require.Equal(t, 4, code)
			}
		}
	})
	t.Run("depth limit", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "project")
		one := []byte("1")
		_, code := runIMProjectHelper(
			t, root, "restore",
			imProjectRestoreArgs("one/file", sha256Hex(one), 1, 16, 1, 4, 128),
			bytes.NewReader(one),
		)
		require.Zero(t, code)
		_, code = runIMProjectHelper(
			t, root, "restore",
			imProjectRestoreArgs("one/two/file", sha256Hex(one), 1, 16, 1, 4, 128),
			bytes.NewReader(one),
		)
		require.Equal(t, 4, code)
	})
	t.Run("file and total limits", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "project")
		three := []byte("123")
		five := []byte("12345")
		_, code := runIMProjectHelper(
			t, root, "restore",
			imProjectRestoreArgs("a", sha256Hex(three), 3, 16, 16, 4, 5),
			bytes.NewReader(three),
		)
		require.Zero(t, code)
		_, code = runIMProjectHelper(
			t, root, "restore",
			imProjectRestoreArgs("b", sha256Hex(three), 3, 16, 16, 4, 5),
			bytes.NewReader(three),
		)
		require.Equal(t, 4, code)
		_, code = runIMProjectHelper(
			t, root, "restore",
			imProjectRestoreArgs("big", sha256Hex(five), 5, 16, 16, 4, 128),
			bytes.NewReader(five),
		)
		require.Equal(t, 4, code)
	})
	t.Run("manifest limit", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "project")
		data := []byte("x")
		_, code := runIMProjectHelper(
			t, root, "restore",
			imProjectRestoreArgs("a", sha256Hex(data), 1, 16, 16, 4, 128),
			bytes.NewReader(data),
		)
		require.Zero(t, code)
		_, code = runIMProjectHelper(t, root, "inspect", imProjectInspectArgs(16, 16, 4, 128, 32), nil)
		require.Equal(t, 4, code)
	})
}

func TestIMProjectHelperRejectsLinksAndCrossZonePaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "dir"), 0o700))
	data := []byte("source")
	require.NoError(t, os.WriteFile(filepath.Join(root, "source.bin"), data, 0o600))
	digest := sha256Hex(data)
	outside := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.WriteFile(outside, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))
	require.NoError(t, os.Symlink(filepath.Dir(outside), filepath.Join(root, "dir", "link")))
	require.NoError(t, os.Link(filepath.Join(root, "source.bin"), filepath.Join(root, "hard")))

	for _, rel := range []string{"../output/escape", "/workspace/output/escape", "dir/../../escape"} {
		_, code := runIMProjectHelper(
			t, root, "restore",
			imProjectRestoreArgs(rel, digest, int64(len(data)), 16, 16, 1024, 1024),
			bytes.NewReader(data),
		)
		require.Equal(t, 3, code, rel)
	}
	_, code := runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs("dir/link/escape", digest, int64(len(data)), 16, 16, 1024, 1024),
		bytes.NewReader(data),
	)
	require.Equal(t, 3, code)
	preserved, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "keep", string(preserved))
	require.NoFileExists(t, filepath.Join(filepath.Dir(outside), "escape"))

	_, code = runIMProjectHelper(t, root, "inspect", imProjectInspectArgs(16, 16, 1024, 1024, 4096), nil)
	require.Equal(t, 3, code, "tree inspection rejects any symbolic or hard link")
	_, code = runIMProjectHelper(t, root, "read", imProjectReadArgs("hard", digest, int64(len(data))), nil)
	require.Equal(t, 3, code, "hard-linked target is rejected")
	_, code = runIMProjectHelper(t, root, "read", imProjectReadArgs("link", digest, int64(len(data))), nil)
	require.Equal(t, 3, code, "symlink target is rejected")
}

func TestIMProjectHelperExitCodesAreStable(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	data := []byte("ok")
	_, code := runIMProjectHelper(
		t, root, "restore",
		imProjectRestoreArgs("file", sha256Hex(data), 2, 16, 16, 2, 4),
		bytes.NewReader(data),
	)
	require.Zero(t, code)
	_, code = runIMProjectHelper(t, root, "unknown", nil, nil)
	require.Equal(t, 3, code)
}
