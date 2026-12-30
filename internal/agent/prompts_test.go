package agent

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/stretchr/testify/require"
)

func TestIMLegacyProjectLayoutGuidance(t *testing.T) {
	for _, collect := range []bool{true, false} {
		normal := IMWorkspaceGuidance(false, collect)
		require.Contains(t, normal, "directly under /workspace/<filename>")
		require.NotContains(t, normal, "/workspace/project")
		require.Contains(t, IMWorkspaceGuidance(true, collect), "under /workspace/project/<filename>")
		opts := BuildSystemPromptOptions{SelectedTools: []string{"write_sandbox_file", "shell_exec", "deliver_artifact"}, IMProjectActive: true, IMOutputCollectActive: collect, WorkspaceLayout: sandbox.RemoteWorkspaceLayout()}
		render := func() string { return BuildSystemPromptWithOptions(nil, false, &opts) }
		require.Contains(t, render(), "directly under /workspace/<filename>")
		require.Contains(t, render(), "workspace_path='/workspace/<filename>'")
		checkLegacy := func() {
			t.Helper()
			prompt := render()
			require.Contains(t, prompt, "under /workspace/project/<filename>")
			require.Contains(t, prompt, "workspace_path='/workspace/project/<filename>'")
			require.Contains(t, prompt, "root are temporary")
			require.NotContains(t, prompt, "directly under /workspace/<filename>")
			require.NotContains(t, prompt, "compatible alias")
			if collect {
				require.Contains(t, prompt, "/workspace/output/")
			} else {
				require.NotContains(t, prompt, "/workspace/output/")
			}
		}
		opts.IMLegacyProjectLayout = true
		checkLegacy()
		opts.IMLegacyProjectLayout = false
		opts.WorkspaceLayout.Hint = sandbox.SessionProjectRoot
		checkLegacy()
		require.False(t, opts.IMLegacyProjectLayout)
	}
}
