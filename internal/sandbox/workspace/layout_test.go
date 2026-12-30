package workspace

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRemoteLayoutKeepsTheHistoricalContract(t *testing.T) {
	l := Remote()
	require.Equal(t, OriginRemote, l.Origin)
	require.Equal(t, "/workspace", l.Root)
	require.Equal(t, []string{"/workspace", "/workspace/output"}, l.WriteRoots)
	require.Equal(t, []string{"/workspace/output", "/workspace/input", "/workspace"}, l.ReadRoots)
	require.Equal(t, "/workspace/input", l.InputDir)
	require.Equal(t, "/workspace/output", l.OutputDir)
	require.Equal(t, "/workspace/project", l.ProjectDir)
	require.Equal(t, "/workspace", l.Hint)
	require.Equal(t, "/var/lib/weknora/workspace.git", l.GitDir)
}

func TestNormalizedCleansNewFields(t *testing.T) {
	l := Layout{
		ProjectDir: " /workspace/project/ ", GitDir: " /var/lib/x.git/ ",
	}.Normalized()
	require.Equal(t, "/workspace/project", l.ProjectDir)
	require.Equal(t, "/var/lib/x.git", l.GitDir)
}

func TestBrowserRootLivesOutsideTheCheckpointedWorkTree(t *testing.T) {
	remote := Remote()
	require.Equal(t, "/var/lib/weknora/browser/session", remote.BrowserRoot)
	require.False(t, IsUnder(remote.BrowserRoot, Root))
}

func TestBrowserRootKeepsTheDaemonSocketUnderSunPathLimit(t *testing.T) {
	sock := Remote().BrowserRoot + "/home/.agent-browser/main.sock"
	require.LessOrEqual(t, len(sock), 104, "sun_path is 108 bytes: %s", sock)
}

func TestNormalizedCleansBrowserRoot(t *testing.T) {
	l := Layout{BrowserRoot: " /var/lib/weknora/browser//session/ "}.Normalized()
	require.Equal(t, "/var/lib/weknora/browser/session", l.BrowserRoot)
}
