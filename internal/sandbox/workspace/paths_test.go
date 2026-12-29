package workspace

import (
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func userLayout(t *testing.T) Layout {
	t.Helper()
	l, err := UserSession(testSessionID)
	require.NoError(t, err)
	return l
}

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

func TestCleanWriteFileInSharedStaysInsideTheSession(t *testing.T) {
	l := userLayout(t)
	got, err := CleanWriteFileIn(l, "report.md")
	require.NoError(t, err)
	require.Equal(t, l.Root+"/report.md", got)

	_, err = CleanWriteFileIn(l, "/workspace/sessions/11111111-2222-4333-8444-555555555555/a.md")
	require.ErrorContains(t, err, "outside the session workspace")
	_, err = CleanWriteFileIn(l, "../11111111-2222-4333-8444-555555555555/a.md")
	require.ErrorContains(t, err, "outside the session workspace")
	_, err = CleanWriteFileIn(l, l.InputDir+"/x")
	require.ErrorContains(t, err, "read-only")
}

func TestSharedWritesProtectEverySessionInput(t *testing.T) {
	l := userLayout(t)
	sibling, err := UserSession("7c9e6679-7425-40de-944b-e07fc1f90ae7")
	require.NoError(t, err)
	for _, p := range []string{
		l.InputDir + "/original.txt",
		sibling.InputDir,
		sibling.InputDir + "/original.txt",
		sibling.InputDir + "/nested/original.txt",
		sibling.Root + "/output/../input/original.txt",
		"../" + path.Base(sibling.Root) + "/input/original.txt",
		InputDir + "/original.txt",
	} {
		_, err := CleanWriteFileIn(l, p)
		require.ErrorContains(t, err, "read-only", p)
	}
	for _, p := range []string{
		sibling.Root + "/notes.txt",
		sibling.OutputDir + "/report.txt",
		sibling.Root + "/input-copy/original.txt",
		sibling.Root + "/project/input/data.txt",
	} {
		_, err := CleanWriteFileIn(l, p)
		require.ErrorContains(t, err, "outside the session workspace", p)
	}
	// A host project may legitimately contain a sessions/name/input tree.
	host := Layout{Origin: OriginHost, Root: Root}
	require.Empty(t, host.ReadOnlyInputRoot(sibling.InputDir+"/data.txt"))
	require.Empty(t, Remote().ReadOnlyInputRoot(sibling.InputDir+"/data.txt"))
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

	shared := userLayout(t)
	for _, ok := range []string{shared.Root, shared.Root + "/src", "/tmp", "/tmp/x", SkillsImageRoot + "/pdf"} {
		_, err := CleanWorkDirIn(shared, ok, false)
		require.NoError(t, err, ok)
	}
	for _, bad := range []string{"/workspace", "/workspace/sessions", "/opt", "/"} {
		_, err := CleanWorkDirIn(shared, bad, false)
		require.Error(t, err, bad)
	}
}

func TestCleanInputPathIn(t *testing.T) {
	shared := userLayout(t)
	got, err := CleanInputPathIn(shared, shared.InputDir+"/a.pdf")
	require.NoError(t, err)
	require.Equal(t, shared.InputDir+"/a.pdf", got)
	_, err = CleanInputPathIn(shared, "/workspace/input/a.pdf")
	require.Error(t, err)
}

func TestValidOutputDirAndRunnableScript(t *testing.T) {
	remote := Remote()
	got, ok := ValidOutputDirIn(remote, "/workspace/out2/")
	require.True(t, ok)
	require.Equal(t, "/workspace/out2", got)
	_, ok = ValidOutputDirIn(remote, "/workspace")
	require.False(t, ok)

	shared := userLayout(t)
	_, ok = ValidOutputDirIn(shared, "/workspace/output")
	require.False(t, ok, "another session's tree is not a delivery directory")
	_, ok = ValidOutputDirIn(remote, "/workspace/project")
	require.False(t, ok, "the project working copy is not an output root")
	_, ok = RunnableScriptIn(shared, shared.Root+"/run.py")
	require.True(t, ok)
	_, ok = RunnableScriptIn(shared, shared.InputDir+"/run.py")
	require.False(t, ok)
	_, ok = RunnableScriptIn(shared, "/workspace/run.py")
	require.False(t, ok)
	_, ok = RunnableScriptIn(shared, shared.ProjectDir+"/run.py")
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
	for _, value := range []string{"", "/workspace", "/tmp/file", "/workspace/project", "../x", "a/../x", "/workspace//x", "input/file", "output/file", ".skills/a", "project/main", ".git/refs", "/workspace/project/input/x", "/workspace/project/.git/x", "/workspace/project/project/a"} {
		_, err := IMWorkspaceRelative(value)
		require.Error(t, err, value)
	}
}

func TestLegacyIMWorkspaceRelative(t *testing.T) {
	for _, value := range []string{"notes.md", Root + "/notes.md", Root + "/nested/notes.md"} {
		_, err := IMWorkspaceRelativeIn(value, true)
		require.Error(t, err, value)
		_, err = IMWorkspaceRelativeIn(value, false)
		require.NoError(t, err, value)
	}
	for _, prefix := range []string{"input", "output", ".skills", "project"} {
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
