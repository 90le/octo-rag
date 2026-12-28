package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkspaceBootstrapDoesNotRemoveOrMoveFiles(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "existing-file")
	require.NoError(t, os.WriteFile(blocked, []byte("keep this"), 0o600))
	cmd := exec.Command("sh", "-c", workspaceBootstrapCommand(filepath.ToSlash(blocked)))
	require.Error(t, cmd.Run())
	content, err := os.ReadFile(blocked)
	require.NoError(t, err)
	require.Equal(t, "keep this", string(content))
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(root, link))
	require.Error(t, exec.Command("sh", "-c", workspaceBootstrapCommand(filepath.ToSlash(link))).Run())
	_, err = os.Lstat(link)
	require.NoError(t, err)
	valid := filepath.Join(root, "space ' quote", "nested")
	require.NoError(t, exec.Command("sh", "-c", workspaceBootstrapCommand(filepath.ToSlash(valid))).Run())
	info, err := os.Stat(valid)
	require.NoError(t, err)
	require.True(t, info.IsDir())
}
