package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type recordedSkillExecution struct {
	calls   int
	command string
	env     map[string]string
}

func (r *recordedSkillExecution) ExecApprovedSkill(
	_ context.Context, _ string, command, _ string, _ time.Duration, env map[string]string,
) (*sandbox.ExecuteResult, error) {
	r.calls++
	r.command, r.env = command, env
	return &sandbox.ExecuteResult{}, nil
}

func TestApprovedSkillBindsOctoDirectoryOnlyForAnAuthorizedScript(t *testing.T) {
	var bundle bytes.Buffer
	w := zip.NewWriter(&bundle)
	for _, name := range []string{"SKILL.md", "scripts/report.py"} {
		_, err := w.Create(name)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	manager := skills.NewManager(&skills.ManagerConfig{Enabled: true, AllowedSkills: []string{"report"}}, nil).
		WithTenantSource(skills.NewTenantSkillSource([]*types.TenantSkillEntity{
			{Name: "report", Status: types.SkillStatusReady, Enabled: true},
		}, func(*types.TenantSkillEntity) ([]byte, error) { return bundle.Bytes(), nil }))
	ctx := types.WithSessionID(context.Background(), "session")
	require.NoError(t, manager.Initialize(ctx))
	recorder := &recordedSkillExecution{}
	approved := false
	tool := NewIMSkillExecTool(manager, recorder, func(_ context.Context, name string) error {
		if !approved || name != "report" {
			return errors.New("not approved")
		}
		return nil
	})
	run := func(script string) *types.ToolResult {
		t.Helper()
		input, err := json.Marshal(map[string]string{"skill_name": "report", "script": script})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, input)
		require.NoError(t, err)
		return result
	}
	require.False(t, run("scripts/report.py").Success)
	approved = true
	require.False(t, run("scripts/unlisted.py").Success)
	require.Zero(t, recorder.calls)
	result := run("scripts/report.py")
	require.True(t, result.Success, result.Error)
	require.Equal(t, 1, recorder.calls)
	require.Contains(t, recorder.command, "${OCTO_SKILL_DIR:?}")
	for _, key := range sandbox.SkillDirEnvNames() {
		require.Equal(t, sandbox.SkillsImageRoot+"/report", recorder.env[key], key)
	}
}
