package workspace

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCleanWriteFileInRemoteMatchesHistoricalErrors(t *testing.T) {
	l := Remote()
	got, err := CleanWriteFileIn(l, "notes/a.md")
	require.NoError(t, err)
	require.Equal(t, "/workspace/notes/a.md", got)

	got, err = CleanWriteFileIn(l, "/opt/elsewhere.txt")
	require.NoError(t, err, "a session-owned machine still lets the manager write anywhere; tools enforce WriteRoots")
	require.Equal(t, "/opt/elsewhere.txt", got)

	_, err = CleanWriteFileIn(l, "/workspace/output")
	require.EqualError(t, err, `sandbox: workspace write path "/workspace/output" is a directory, not a file`)
	_, err = CleanWriteFileIn(l, "/workspace/input/a.pdf")
	require.EqualError(t, err, "sandbox: session input /workspace/input is read-only")
	_, err = CleanWriteFileIn(l, "/workspace/project/deck.pptx")
	require.ErrorContains(t, err, "controlled project helper")
	_, err = CleanWriteFileIn(l, "/")
	require.EqualError(t, err, `sandbox: workspace write path "/" must be an absolute file path`)
}

func TestCleanWorkDirIn(t *testing.T) {
	remote := Remote()
	got, err := CleanWorkDirIn(remote, "/opt/build", false)
	require.NoError(t, err)
	require.Equal(t, "/opt/build", got)
	_, err = CleanWorkDirIn(remote, "/opt/build", true)
	require.EqualError(t, err,
		`sandbox: work dir "/opt/build" is outside allowed roots (/workspace, /opt/weknora/tenant/skills)`)
	_, err = CleanWorkDirIn(remote, "rel", false)
	require.EqualError(t, err, `sandbox: work dir "rel" must be absolute`)
}

func TestCleanInputPathIn(t *testing.T) {
	remote := Remote()
	got, err := CleanInputPathIn(remote, remote.InputDir+"/a.pdf")
	require.NoError(t, err)
	require.Equal(t, remote.InputDir+"/a.pdf", got)
	_, err = CleanInputPathIn(remote, "/workspace/output/a.pdf")
	require.Error(t, err)
}

func TestValidOutputDirAndRunnableScript(t *testing.T) {
	remote := Remote()
	got, ok := ValidOutputDirIn(remote, "/workspace/out2/")
	require.True(t, ok)
	require.Equal(t, "/workspace/out2", got)
	_, ok = ValidOutputDirIn(remote, "/workspace")
	require.False(t, ok)

	_, ok = ValidOutputDirIn(remote, "/workspace/project")
	require.False(t, ok, "the project working copy is not an output root")
	_, ok = RunnableScriptIn(remote, remote.Root+"/run.py")
	require.True(t, ok)
	_, ok = RunnableScriptIn(remote, remote.InputDir+"/run.py")
	require.False(t, ok)
	_, ok = RunnableScriptIn(remote, "/outside/run.py")
	require.False(t, ok)
	_, ok = RunnableScriptIn(remote, remote.ProjectDir+"/run.py")
	require.False(t, ok, "restored project content cannot run as an approved script")
}

func TestCleanProjectRelativePathInStaysInsideProjectRoot(t *testing.T) {
	l := Remote()
	for _, good := range []string{"deck.pptx", "slides/1.png", "数据/sheet.xlsx"} {
		got, err := CleanProjectRelativePathIn(l, good)
		require.NoError(t, err, good)
		require.Equal(t, good, got)
		absolute, err := ProjectPathIn(l, good)
		require.NoError(t, err)
		require.Equal(t, l.ProjectDir+"/"+good, absolute)
	}
	for _, bad := range []string{
		"", "/workspace/project/deck.pptx", "../output/deck.pptx", "slides/../../output/deck.pptx",
		"slides//1.png", "./deck.pptx", "slides/./1.png", `slides\1.png`, "slides/\x00x",
		".git/config", "slides/.GIT/config", " /deck.pptx", "deck.pptx ", strings.Repeat("x", 1025),
	} {
		_, err := CleanProjectRelativePathIn(l, bad)
		require.Error(t, err, bad)
	}
	_, err := ProjectPathIn(Layout{Root: Root}, "deck.pptx")
	require.Error(t, err, "a layout without a project root cannot address project files")
}

func TestIsProjectPathInResolvesRelativeAndAbsolutePaths(t *testing.T) {
	l := Remote()
	for _, value := range []string{
		ProjectDir, ProjectDir + "/nested", "project", "project/nested/file.txt",
		"/workspace/output/../project/file.txt",
	} {
		require.True(t, IsProjectPathIn(l, value), value)
	}
	for _, value := range []string{
		"", "/workspace/input/project", "project-copy/file.txt", "/workspace/output/file.txt",
	} {
		require.False(t, IsProjectPathIn(l, value), value)
	}
}

func TestIMWorkspaceRelative(t *testing.T) {
	for _, value := range []string{"dir/x", "/workspace/dir/x", "/workspace/project/dir/x"} {
		got, err := IMWorkspaceRelative(value)
		require.NoError(t, err)
		require.Equal(t, "dir/x", got)
	}
	for _, value := range []string{"", "/workspace", "/tmp/file", "/workspace/project", "../x", "a/../x", "/workspace//x", "tmp/file", "/workspace/tmp/file", "input/file", "output/file", ".skills/a", "project/main", ".git/refs", "/workspace/project/input/x", "/workspace/project/.git/x", "/workspace/project/project/a"} {
		_, err := IMWorkspaceRelative(value)
		require.Error(t, err, value)
	}
}

func TestIMOutputRelative(t *testing.T) {
	for value, want := range map[string]string{
		"/workspace/output/deck.html":     "deck.html",
		"output/deck.html":                "deck.html",
		"/workspace/output/sub/deck.html": "sub/deck.html",
		"output/sub/report.pdf":           "sub/report.pdf",
	} {
		got, err := IMOutputRelative(value)
		require.NoError(t, err, value)
		require.Equal(t, want, got)
	}
	for _, bad := range []string{
		"", "/workspace/output", "output", "/workspace/output/", "output/",
		"/workspace/output/../deck.html", "output/../deck.html",
		"/workspace/output/tmp/draft.html", "output/tmp/draft.html", "output/TMP/draft.html",
		"/workspace/output/.git/config", "/workspace/deck.html", "deck.html",
		"/workspace/input/a.pdf", "/tmp/a.pdf",
	} {
		_, err := IMOutputRelative(bad)
		require.Error(t, err, bad)
	}
}

func TestLegacyIMWorkspaceRelative(t *testing.T) {
	for _, value := range []string{"notes.md", Root + "/notes.md", Root + "/nested/notes.md"} {
		_, err := IMWorkspaceRelativeIn(value, true)
		require.Error(t, err, value)
		_, err = IMWorkspaceRelativeIn(value, false)
		require.NoError(t, err, value)
	}
	for _, prefix := range []string{"input", "output", ".skills", "project", "tmp"} {
		rel := prefix + "/file"
		got, err := IMWorkspaceRelativeIn(ProjectDir+"/"+rel, true)
		require.NoError(t, err)
		require.Equal(t, rel, got)
		_, err = IMWorkspaceRelativeIn(rel, true)
		require.Error(t, err)
		_, err = IMWorkspaceRelative(ProjectDir + "/" + rel)
		require.Error(t, err)
	}
	for _, value := range []string{ProjectDir + "/input/../x", ProjectDir + "/.git/x", InputDir + "/x", OutputDir + "/x"} {
		_, err := IMWorkspaceRelativeIn(value, true)
		require.Error(t, err)
	}
}
