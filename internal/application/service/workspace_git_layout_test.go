package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/stretchr/testify/require"
)

func TestSessionGitDirLivesOutsideWorkspace(t *testing.T) {
	require.True(t, strings.HasPrefix(sandbox.SessionGitDir, "/"))
	require.NotEqual(t, sandbox.SessionWorkspaceRoot, sandbox.SessionGitDir)
	require.False(t,
		strings.HasPrefix(sandbox.SessionGitDir, sandbox.SessionWorkspaceRoot+"/"),
		"checkpoint git dir %q must not live under %s",
		sandbox.SessionGitDir, sandbox.SessionWorkspaceRoot)
}

func TestCheckpointScriptUsesExternalGitDir(t *testing.T) {
	runner := &fakeShellRunner{result: &sandbox.ExecuteResult{
		ExitCode: 0, Stdout: strings.Repeat("a", 40) + "\n",
	}}
	NewWorkspaceCheckpointer(runner).Checkpoint(context.Background(), "s1", "sbx-1", "msg-1")

	require.Len(t, runner.calls, 1)
	assertWorkspaceGitLayout(t, runner.calls[0])
	require.Contains(t, runner.calls[0], "config user.name 'Octo Agent'")
	require.Contains(t, runner.calls[0], "config user.email agent@weknora.local")
	require.NotContains(t, runner.calls[0], "git init -q "+sandbox.SessionWorkspaceRoot)
	require.NotContains(t, runner.calls[0], "git -C "+sandbox.SessionWorkspaceRoot)
}

func TestForkAndRewindResetScriptUsesExternalGitDir(t *testing.T) {
	script, err := workspaceResetScript(
		sandbox.SessionWorkspaceRoot, sandbox.SessionGitDir, strings.Repeat("a", 40),
	)
	require.NoError(t, err)
	assertWorkspaceGitLayout(t, script)
	require.NotContains(t, script, sandbox.SessionWorkspaceRoot+"/.git")
	require.NotContains(t, script, "git -C "+sandbox.SessionWorkspaceRoot)
}

func TestCheckpointInitLeavesGitDirOutsideWorkTree(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	require.NoError(t, os.WriteFile(filepath.Join(workspace, "keep.txt"), []byte("v1"), 0o644))
	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-1"))

	_, err := os.Stat(filepath.Join(workspace, ".git"))
	require.True(t, os.IsNotExist(err), "work tree must not grow a .git directory")
	require.FileExists(t, filepath.Join(gitDir, "HEAD"))
	body, err := os.ReadFile(filepath.Join(workspace, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "v1", string(body))
}

func TestCheckpointKeepsAgentGitOnceWeKnoraRepoExists(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	require.NoError(t, os.WriteFile(filepath.Join(workspace, "keep.txt"), []byte("v1"), 0o644))
	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-1"))

	runGitAt(t, env, workspace, "init", "-q")
	runGitAt(t, env, workspace, "config", "user.email", "dev@example.com")
	runGitAt(t, env, workspace, "config", "user.name", "Dev")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "app.txt"), []byte("mine"), 0o644))
	runGitAt(t, env, workspace, "add", "-A")
	runGitAt(t, env, workspace, "commit", "-q", "-m", "agent")
	agentHEAD := strings.TrimSpace(runGitAt(t, env, workspace, "rev-parse", "HEAD"))

	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-2"))

	require.DirExists(t, filepath.Join(workspace, ".git"))
	gotAgent := strings.TrimSpace(runGitAt(t, env, workspace, "rev-parse", "HEAD"))
	require.Equal(t, agentHEAD, gotAgent, "WeKnora must not delete or rewrite the agent's work-tree git")
	require.FileExists(t, filepath.Join(gitDir, "HEAD"))
	ls := runGitSplit(t, env, workspace, gitDir, "ls-files")
	require.NotContains(t, ls, ".git/", "checkpoint must not ingest the agent's .git as tracked files")
}

func TestResetPrunesLaterCommitsFromExternalGitDir(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	runGitSplit(t, env, workspace, gitDir, "init", "-q")
	runGitSplit(t, env, workspace, gitDir, "config", "user.email", "agent@weknora.local")
	runGitSplit(t, env, workspace, gitDir, "config", "user.name", "WeKnora Agent")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "keep.txt"), []byte("early"), 0o644))
	runGitSplit(t, env, workspace, gitDir, "add", "-A")
	runGitSplit(t, env, workspace, gitDir, "commit", "-q", "-m", "early")
	early := strings.TrimSpace(runGitSplit(t, env, workspace, gitDir, "rev-parse", "HEAD"))
	if !gitSHAPattern.MatchString(early) {
		t.Skip("host git is not using SHA-1 object names")
	}

	require.NoError(t, os.WriteFile(filepath.Join(workspace, "secret.txt"), []byte("later-secret"), 0o644))
	runGitSplit(t, env, workspace, gitDir, "add", "-A")
	runGitSplit(t, env, workspace, gitDir, "commit", "-q", "-m", "later")
	later := strings.TrimSpace(runGitSplit(t, env, workspace, gitDir, "rev-parse", "HEAD"))
	require.NotEqual(t, early, later)

	script, err := workspaceResetScript(workspace, gitDir, early)
	require.NoError(t, err)
	runWorkspaceGitScript(t, env, script)

	cmd := exec.Command("git", "--git-dir", gitDir, "--work-tree", workspace, "cat-file", "-t", later)
	cmd.Env = env
	require.Error(t, cmd.Run(), "later-turn commit must be unreachable after prune")
	_, err = os.Stat(filepath.Join(workspace, "secret.txt"))
	require.True(t, os.IsNotExist(err))
	body, err := os.ReadFile(filepath.Join(workspace, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "early", string(body))
	_, err = os.Stat(filepath.Join(workspace, ".git"))
	require.True(t, os.IsNotExist(err))
}

func TestEmptyResetWipesWorkTreeAndReinitializesGitDir(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	runGitSplit(t, env, workspace, gitDir, "init", "-q")
	runGitSplit(t, env, workspace, gitDir, "config", "user.email", "agent@weknora.local")
	runGitSplit(t, env, workspace, gitDir, "config", "user.name", "WeKnora Agent")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "keep.txt"), []byte("early"), 0o644))
	runGitSplit(t, env, workspace, gitDir, "add", "-A")
	runGitSplit(t, env, workspace, gitDir, "commit", "-q", "-m", "early")
	early := strings.TrimSpace(runGitSplit(t, env, workspace, gitDir, "rev-parse", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "untracked.txt"), []byte("tmp"), 0o644))

	runWorkspaceGitScript(t, env, workspaceEmptyResetScript(workspace, gitDir))

	_, err := os.Stat(filepath.Join(workspace, "keep.txt"))
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(workspace, "untracked.txt"))
	require.True(t, os.IsNotExist(err))
	require.FileExists(t, filepath.Join(gitDir, "HEAD"))
	cmd := exec.Command("git", "--git-dir", gitDir, "--work-tree", workspace, "cat-file", "-t", early)
	cmd.Env = env
	require.Error(t, cmd.Run(), "pre-rewind commits must be unreachable after prune")
	_, err = os.Stat(filepath.Join(workspace, ".git"))
	require.True(t, os.IsNotExist(err))
}

func TestCheckpointSurvivesWipedWorkTree(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	require.NoError(t, os.WriteFile(filepath.Join(workspace, "keep.txt"), []byte("v1"), 0o644))
	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-1"))
	first := strings.TrimSpace(runGitSplit(t, env, workspace, gitDir, "rev-parse", "HEAD"))

	require.NoError(t, os.RemoveAll(workspace))
	_, err := os.Stat(filepath.Join(workspace, ".git"))
	require.True(t, os.IsNotExist(err))

	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-2"))

	require.DirExists(t, workspace)
	_, err = os.Stat(filepath.Join(workspace, ".git"))
	require.True(t, os.IsNotExist(err))
	got := strings.TrimSpace(runGitSplit(t, env, workspace, gitDir, "rev-parse", "HEAD"))
	require.NotEqual(t, first, got)
	require.Equal(t, "commit", strings.TrimSpace(
		runGitSplit(t, env, workspace, gitDir, "cat-file", "-t", first),
	), "wiping /workspace must not drop earlier checkpoint objects")
}

func assertWorkspaceGitLayout(t *testing.T, script string) {
	t.Helper()
	require.Contains(t, script, "--git-dir=")
	require.Contains(t, script, sandbox.SessionGitDir)
	require.Contains(t, script, "--work-tree=")
	require.Contains(t, script, sandbox.SessionWorkspaceRoot)
	require.NotContains(t, script, sandbox.SessionWorkspaceRoot+"/.git")
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

func splitGitDirs(t *testing.T) (workspace, gitDir string, env []string) {
	t.Helper()
	workspace = filepath.Join(t.TempDir(), "workspace")
	gitDir = filepath.Join(t.TempDir(), "workspace.git")
	require.NoError(t, os.MkdirAll(workspace, 0o755))
	return workspace, gitDir, isolatedGitEnv(t)
}

func runWorkspaceGitScript(t *testing.T, env []string, script string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func runGitAt(t *testing.T, env []string, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

func runGitSplit(t *testing.T, env []string, workspace, gitDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{
		"--git-dir", gitDir, "--work-tree", workspace,
	}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

// A sandbox provisioned before GIT_DIR moved out of /workspace still has its
// checkpoints in the work tree, and the SHAs on those turns only resolve
// there. Rewind and fork must still be able to reset to them.
func TestAdoptsLegacyWorkTreeCheckpointRepo(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	// The pre-move layout: checkpoints committed into $WORK_TREE/.git under
	// the checkpointer's identity.
	runGitAt(t, env, workspace, "init", "-q")
	runGitAt(t, env, workspace, "config", "user.email", "agent@weknora.local")
	runGitAt(t, env, workspace, "config", "user.name", "WeKnora Agent")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "keep.txt"), []byte("early"), 0o644))
	runGitAt(t, env, workspace, "add", "-A")
	runGitAt(t, env, workspace, "commit", "-q", "-m", "turn:msg-1")
	legacy := strings.TrimSpace(runGitAt(t, env, workspace, "rev-parse", "HEAD"))
	if !gitSHAPattern.MatchString(legacy) {
		t.Skip("host git is not using SHA-1 object names")
	}

	require.NoError(t, os.WriteFile(filepath.Join(workspace, "later.txt"), []byte("later"), 0o644))
	runGitAt(t, env, workspace, "add", "-A")
	runGitAt(t, env, workspace, "commit", "-q", "-m", "turn:msg-2")

	script, err := workspaceResetScript(workspace, gitDir, legacy)
	require.NoError(t, err)
	runWorkspaceGitScript(t, env, script)

	require.FileExists(t, filepath.Join(gitDir, "HEAD"), "legacy repo must move to the new git dir")
	_, statErr := os.Stat(filepath.Join(workspace, ".git"))
	require.True(t, os.IsNotExist(statErr), "adopted repo must not be left in the work tree")
	require.Equal(t, legacy, strings.TrimSpace(
		runGitSplit(t, env, workspace, gitDir, "rev-parse", "HEAD"),
	), "reset must land on the pre-move checkpoint instead of failing on a bad object")
	body, err := os.ReadFile(filepath.Join(workspace, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "early", string(body))
	_, statErr = os.Stat(filepath.Join(workspace, "later.txt"))
	require.True(t, os.IsNotExist(statErr))
}

// Adoption keys on the checkpointer's committer identity, so a repository the
// agent created for its own work in /workspace is never swallowed.
func TestDoesNotAdoptAgentOwnedWorkTreeRepo(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	runGitAt(t, env, workspace, "init", "-q")
	runGitAt(t, env, workspace, "config", "user.email", "dev@example.com")
	runGitAt(t, env, workspace, "config", "user.name", "Dev")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "app.txt"), []byte("mine"), 0o644))
	runGitAt(t, env, workspace, "add", "-A")
	runGitAt(t, env, workspace, "commit", "-q", "-m", "agent")
	agentHEAD := strings.TrimSpace(runGitAt(t, env, workspace, "rev-parse", "HEAD"))

	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-1"))

	require.DirExists(t, filepath.Join(workspace, ".git"))
	require.Equal(t, agentHEAD, strings.TrimSpace(
		runGitAt(t, env, workspace, "rev-parse", "HEAD"),
	), "the agent's own repository must be left exactly as it was")
	require.FileExists(t, filepath.Join(gitDir, "HEAD"))
	require.NotEqual(t, agentHEAD, strings.TrimSpace(
		runGitSplit(t, env, workspace, gitDir, "rev-parse", "HEAD"),
	))
}

// Once adopted, the work tree has no .git left, so a later turn must not try
// to adopt anything again.
func TestAdoptionIsOnlyAttemptedWhileTheNewGitDirIsMissing(t *testing.T) {
	requireGit(t)
	workspace, gitDir, env := splitGitDirs(t)

	runGitAt(t, env, workspace, "init", "-q")
	runGitAt(t, env, workspace, "config", "user.email", "agent@weknora.local")
	runGitAt(t, env, workspace, "config", "user.name", "WeKnora Agent")
	runGitAt(t, env, workspace, "commit", "-q", "--allow-empty", "-m", "turn:msg-0")
	legacy := strings.TrimSpace(runGitAt(t, env, workspace, "rev-parse", "HEAD"))

	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-1"))
	require.Equal(t, "commit", strings.TrimSpace(
		runGitSplit(t, env, workspace, gitDir, "cat-file", "-t", legacy),
	), "the adopted history must still be reachable")

	// The agent now starts its own repository in the work tree.
	runGitAt(t, env, workspace, "init", "-q")
	runGitAt(t, env, workspace, "config", "user.email", "agent@weknora.local")
	runGitAt(t, env, workspace, "config", "user.name", "WeKnora Agent")
	runGitAt(t, env, workspace, "commit", "-q", "--allow-empty", "-m", "agent")
	agentHEAD := strings.TrimSpace(runGitAt(t, env, workspace, "rev-parse", "HEAD"))

	runWorkspaceGitScript(t, env, checkpointScript(workspace, gitDir, "msg-2"))

	require.DirExists(t, filepath.Join(workspace, ".git"))
	require.Equal(t, agentHEAD, strings.TrimSpace(runGitAt(t, env, workspace, "rev-parse", "HEAD")))
}

// layoutRunner records the checkpoint command. It does not embed
// hostShellRunner: that fake returns VersionsWorkspace=false and would skip
// the checkpoint before the layout is consulted.
type layoutRunner struct {
	layout   sandbox.WorkspaceLayout
	cmds     []string
	dirs     []string
	exitCode int
}

func (r *layoutRunner) SessionWorkspaceLayout(context.Context, string) (sandbox.WorkspaceLayout, error) {
	return r.layout, nil
}

func (r *layoutRunner) ExecShellCommand(
	_ context.Context, _ string, command, workDir string, _ time.Duration, _ map[string]string,
) (*sandbox.ExecuteResult, error) {
	r.cmds = append(r.cmds, command)
	r.dirs = append(r.dirs, workDir)
	return &sandbox.ExecuteResult{ExitCode: r.exitCode, Stdout: strings.Repeat("a", 40) + "\n"}, nil
}

func (r *layoutRunner) VersionsWorkspace(context.Context, string) bool { return true }

func TestCheckpointUsesTheSessionLayout(t *testing.T) {
	l, err := sandbox.UserWorkspaceLayout("0f8fad5b-d9cb-469f-a165-70867728950e")
	require.NoError(t, err)
	runner := &layoutRunner{layout: l}
	cp := NewWorkspaceCheckpointer(runner).Checkpoint(
		context.Background(), l.Root[len("/workspace/sessions/"):], "sb-1", "m-1")
	require.NotNil(t, cp)
	require.Contains(t, runner.cmds[0], "WORK_TREE='"+l.Root+"'")
	require.Contains(t, runner.cmds[0], "GIT_DIR='"+l.GitDir+"'")
	require.NotContains(t, runner.cmds[0], "legacy_git_dir", "a shared machine never adopts a work-tree .git")
	require.Equal(t, l.Root, runner.dirs[0])
}

func TestCheckpointScriptForRemoteLayoutIsUnchanged(t *testing.T) {
	require.Equal(t,
		checkpointScript(sandbox.SessionWorkspaceRoot, sandbox.SessionGitDir, "m-1"),
		checkpointScriptFor(sandbox.RemoteWorkspaceLayout(), "m-1"))
}

func TestResetScriptChecksTheCommitFirst(t *testing.T) {
	script, err := workspaceResetScriptFor(sandbox.RemoteWorkspaceLayout(), strings.Repeat("b", 40))
	require.NoError(t, err)
	require.Contains(t, script, `cat-file -e "`+strings.Repeat("b", 40)+`^{commit}" 2>/dev/null || exit 3`)
	require.Less(t, strings.Index(script, "cat-file -e"), strings.Index(script, "reset --hard"))
}

func TestResetMapsMissingCommitToErrWorkspaceCommitMissing(t *testing.T) {
	l, err := sandbox.UserWorkspaceLayout("0f8fad5b-d9cb-469f-a165-70867728950e")
	require.NoError(t, err)
	runner := &layoutRunner{layout: l, exitCode: 3}
	err = resetWorkspaceToCommit(context.Background(), runner, "s", strings.Repeat("c", 40), "sb")
	require.ErrorIs(t, err, errWorkspaceCommitMissing)
	require.Contains(t, runner.cmds[0], "GIT_DIR='"+l.GitDir+"'")
	require.Contains(t, runner.cmds[0], "WORK_TREE='"+l.Root+"'")
	require.Equal(t, l.Root, runner.dirs[0])
}

func TestWorkspaceGitLayoutCommitPreservesScope(t *testing.T) {
	requireGit(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	root, repo, env := splitGitDirs(t)
	layout := sandbox.RemoteWorkspaceLayout()
	layout.Root, layout.GitDir = filepath.ToSlash(root), filepath.ToSlash(repo)
	run := func(script string) string {
		cmd := exec.CommandContext(t.Context(), sh, "-ec", script)
		// Git Bash would expand Git's root-anchored exclude into a
		// Windows absolute filename. Pass the Git pattern through verbatim.
		cmd.Dir, cmd.Env = root, append(env, "MSYS2_ARG_CONV_EXCL=/.octo-workspace-scope")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return lastNonEmptyLine(string(out))
	}
	put := func(name, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(body), 0o600))
	}
	put(webScopeFile, "scope")
	put("notes", "one")
	sha := run(checkpointScriptFor(layout, "first"))
	put("notes", "two")
	put("later", "later")
	run(checkpointScriptFor(layout, "second"))
	put("untracked", "discard")
	script, err := workspaceResetScriptFor(layout, sha)
	require.NoError(t, err)
	run(script)
	for file, want := range map[string]string{webScopeFile: "scope", "notes": "one"} {
		data, err := os.ReadFile(filepath.Join(root, file))
		require.NoError(t, err)
		require.Equal(t, want, string(data))
	}
	require.NoFileExists(t, filepath.Join(root, "later"))
	require.NoFileExists(t, filepath.Join(root, "untracked"))
	// Simulate a legacy reset where the active marker was absent.
	require.NoError(t, os.Rename(filepath.Join(root, webScopeFile), filepath.Join(root, "old-marker")))
	runner := &layoutRunner{layout: layout}
	digest := digestOf("child")
	require.NoError(t, resetWorkspaceToScopedCommit(t.Context(), runner, "child", sha, "bound", digest))
	run(runner.cmds[0])
	marker, err := os.ReadFile(filepath.Join(root, webScopeFile))
	require.NoError(t, err)
	require.Equal(t, digest, string(marker))
	run(workspaceEmptyResetScriptFor(layout))
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestWorkspaceGitLayoutCheckpointScope(t *testing.T) {
	requireGit(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	root, repo, env := splitGitDirs(t)
	layout := sandbox.RemoteWorkspaceLayout()
	layout.Root, layout.GitDir = filepath.ToSlash(root), filepath.ToSlash(repo)
	expected := digestOf("current")
	marker := filepath.Join(root, webScopeFile)
	run := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), sh, "-ec", checkpointScriptForScope(layout, "turn", expected))
		cmd.Dir, cmd.Env = root, env
		return cmd.CombinedOutput()
	}
	for _, value := range []string{"", digestOf("foreign"), expected + "\n"} {
		if value != "" {
			require.NoError(t, os.WriteFile(marker, []byte(value), 0o600))
		}
		out, err := run()
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, string(out))
		require.Equal(t, 74, exit.ExitCode())
		require.NoFileExists(t, filepath.Join(repo, "HEAD"))
	}
	require.NoError(t, os.WriteFile(marker, []byte(expected), 0o600))
	out, err := run()
	require.NoError(t, err, string(out))
	require.True(t, gitSHAPattern.MatchString(lastNonEmptyLine(string(out))))
}

func TestWorkspaceGitLayoutManagedEmptyReset(t *testing.T) {
	requireGit(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	for _, tc := range []struct {
		name, file      string
		tagged, blocked bool
	}{
		{"legacy", "notes.md", false, true},
		{"hidden", "dir/.draft", false, true},
		{"legacy-project", "project/old.md", false, true},
		{"nonempty-output", "output/report.md", false, true},
		{"managed", "notes.md", true, false},
		{"inputs-only", "input/upload", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo, env := splitGitDirs(t)
			layout := sandbox.RemoteWorkspaceLayout()
			layout.Root, layout.GitDir = filepath.ToSlash(root), filepath.ToSlash(repo)
			for _, dir := range []string{"output", "project", ".skills", "input", "dir"} {
				require.NoError(t, os.Mkdir(filepath.Join(root, dir), 0o700))
			}
			file := filepath.Join(root, tc.file)
			require.NoError(t, os.WriteFile(file, []byte("original"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, ".octo-restore-test"), []byte("part"), 0o600))
			if tc.tagged {
				require.NoError(t, os.WriteFile(filepath.Join(root, webScopeFile), []byte(digestOf("managed")), 0o600))
			}
			cmd := exec.CommandContext(t.Context(), sh, "-ec", workspaceManagedEmptyResetScriptFor(layout))
			cmd.Dir, cmd.Env = root, env
			out, err := cmd.CombinedOutput()
			if tc.blocked {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit, string(out))
				require.Equal(t, exitUntaggedLegacyWorkspace, exit.ExitCode(), string(out))
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				require.Equal(t, "original", string(data))
				require.NoFileExists(t, filepath.Join(repo, "HEAD"))
				return
			}
			require.NoError(t, err, string(out))
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestWorkspaceGitLayoutNestedRepositoryReset(t *testing.T) {
	requireGit(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	for _, mode := range []string{"commit", "empty"} {
		t.Run(mode, func(t *testing.T) {
			root, repo, env := splitGitDirs(t)
			layout := sandbox.RemoteWorkspaceLayout()
			layout.Root, layout.GitDir = filepath.ToSlash(root), filepath.ToSlash(repo)
			run := func(script string) string {
				cmd := exec.CommandContext(t.Context(), sh, "-ec", script)
				cmd.Dir, cmd.Env = root, append(env, "MSYS2_ARG_CONV_EXCL=/.octo-workspace-scope")
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, string(out))
				return lastNonEmptyLine(string(out))
			}
			marker := filepath.Join(root, webScopeFile)
			scope := digestOf("managed")
			require.NoError(t, os.WriteFile(marker, []byte(scope), 0o600))
			sha := run(checkpointScriptForScope(layout, "first", scope))
			run("git init -q code")
			nested := filepath.Join(root, "code")
			require.DirExists(t, filepath.Join(nested, ".git"))
			require.NoError(t, os.WriteFile(filepath.Join(nested, "a.txt"), []byte("later"), 0o600))
			if mode == "commit" {
				runner := &layoutRunner{layout: layout}
				require.NoError(t, resetWorkspaceToScopedCommit(t.Context(), runner, "session", sha, "bound", scope))
				run(runner.cmds[0])
				got, err := os.ReadFile(marker)
				require.NoError(t, err)
				require.Equal(t, scope, string(got))
			} else {
				run(workspaceManagedEmptyResetScriptFor(layout))
				require.NoFileExists(t, marker)
			}
			require.NoDirExists(t, nested)
		})
	}
}
