package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestChannelExpertRosterOnlyPersistsAdmittedAssignments(t *testing.T) {
	for _, mode := range []string{types.CollaborationModeAuto, types.CollaborationModeRequired} {
		t.Run(mode, func(t *testing.T) { checkExpertRoster(t, mode) })
	}
}

func checkExpertRoster(t *testing.T, mode string) {
	f := newChannelTestTurn(t)
	f.cfg.Collaboration = &types.CollaborationConfig{Mode: mode}
	var candidates []types.CollaborationMember
	for i := range 20 {
		candidates = append(candidates, types.CollaborationMember{Name: fmt.Sprintf("candidate_%d", i+1), Role: fmt.Sprintf("private role %d", i+1), KnowledgeBaseIDs: []string{}})
	}
	f.capability.ExpertRoster = func() []types.CollaborationMember { return candidates }
	var selected []string
	f.capability.SelectExpert = func(_ context.Context, name string) error {
		if name == "candidate_3" {
			return collaboration.ErrScope
		}
		selected = append(selected, name)
		return nil
	}
	f.ctx = types.WithChannelCollaboration(f.ctx, f.capability)
	registry := tools.NewToolRegistry()
	registry.RegisterTool(tools.NewTodoWriteTool())
	registry.RegisterTool(tools.NewReadFileTool(nil))
	require.NoError(t, f.service.attach(f.ctx, &agent.AgentEngine{}, registry, f.cfg, "parent", "message"))
	turn := f.service.channelTurn(f.scope)
	require.NotNil(t, turn)
	defer turn.parent.End(false)
	require.Empty(t, selected)
	g := f.group(t)
	require.Empty(t, g.Members)
	require.Empty(t, g.Config.Members)
	require.Equal(t, mode, g.Config.Mode)
	required := mode == types.CollaborationModeRequired
	require.Equal(t, required, turn.parent.RequireSelection)
	pending, err := turn.parent.PendingAnswer(f.ctx)
	require.NoError(t, err)
	require.Equal(t, required, pending)
	if required {
		_, err = turn.parent.BeforeFinish(f.ctx)
		require.ErrorIs(t, err, collaboration.ErrExpertSelectionRequired)
		require.Equal(t, "active", f.group(t).Status)
	}

	spawn := func(name string) *types.ToolResult {
		ctx := tools.WithToolExecContext(f.ctx, &tools.ToolExecContext{AssistantMessageID: "message", ToolCallID: name})
		in, err := json.Marshal(map[string]string{"task_name": name, "message": "assignment"})
		require.NoError(t, err)
		result, err := registry.ExecuteTool(ctx, "spawn_agent", in)
		require.NoError(t, err)
		require.NotNil(t, result)
		return result
	}
	require.False(t, spawn("forged").Success)
	require.False(t, spawn("candidate_3").Success)
	require.True(t, spawn("candidate_17").Success)
	require.Equal(t, []string{"candidate_17"}, selected)
	g = f.group(t)
	require.Len(t, g.Members, 1)
	require.Equal(t, "candidate_17", g.Members[0].Name)
	payload, err := json.Marshal(g)
	require.NoError(t, err)
	require.NotContains(t, string(payload), "private role 3")
	require.NotContains(t, string(payload), "candidate_3")
	_, ok := turn.worker("candidate_2", "")
	require.False(t, ok)
	grant, ok := turn.worker("candidate_17", "")
	require.True(t, ok)
	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(grant.snapshot), &saved))
	require.Empty(t, saved.Inherited.SearchTargets)
	require.Equal(t, "none", saved.Agent.Config.KBSelectionMode)
	require.Equal(t, []string{tools.ToolTodoWrite}, grant.tools)
	// Recovery rebinds only the persisted handle. Never admit a new role.
	d, _, err := newChannelExpertWorkers(f.ctx, f.capability, f.cfg, turn.workers[""])
	require.NoError(t, err)
	restored, err := d.restore(f.ctx, turn.parent)
	require.NoError(t, err)
	require.Equal(t, []types.CollaborationMember{candidates[16]}, restored)
	delete(d.offers, "candidate_17")
	_, err = d.restore(f.ctx, turn.parent)
	require.ErrorIs(t, err, collaboration.ErrScope)
}

func TestDelegationVetoIgnoresExamplesAndPreservesActualDenials(t *testing.T) {
	for _, text := range []string{
		"解释“禁止使用沙箱”这句话", "如何禁用沙箱？", "翻译 `no sandbox`", "Explain no sandbox", "解释「不要使用技能」的含义",
	} {
		ctx := types.WithCollaborationQuery(t.Context(), text)
		require.False(t, delegatedSkillsProhibited(ctx), text)
	}
	for _, text := range []string{
		"不要使用技能，直接核对", "禁止使用沙箱", "请翻译“不要使用技能”，但本轮不要使用沙箱", "do not use the sandbox",
	} {
		require.True(t, delegatedSkillsProhibited(types.WithCollaborationQuery(t.Context(), text)), text)
	}
	require.True(t, delegatedSkillsProhibited(types.WithIMKnowledgeScope(t.Context(), nil)))
}
