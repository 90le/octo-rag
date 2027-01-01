package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type multiModelLookup struct {
	teamModelLookup
	models map[string]*types.Model
}

func (m *multiModelLookup) GetModelByID(_ context.Context, id string) (*types.Model, error) {
	if model, ok := m.models[id]; ok {
		return model, nil
	}
	return nil, errors.New("model not found")
}

func TestLightweightWorkerProfileStrictMonotonicAttenuation(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	parent := teamParentScope()
	parent.MaxIterations = 24
	parent.ReasoningEffort = "high"
	parent.OperationsAgentID = "ops-parent"
	agents.agent.Config.Collaboration = nil

	tenant := &types.Tenant{
		ID: 7,
		DefaultSettings: &types.DefaultSettings{
			UtilityModelID: "utility-fast",
		},
	}
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
	ctx = withChildSource(ctx, childSource{Agent: agents.agent, ModelID: "primary-heavy", SandboxConfigID: "pinned"})

	models := &multiModelLookup{
		models: map[string]*types.Model{
			"primary-heavy": {ID: "primary-heavy", TenantID: 7, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive},
			"utility-fast":  {ID: "utility-fast", TenantID: 7, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive},
		},
	}
	kbs := &tagTargetKnowledgeBaseService{kbs: map[string]*types.KnowledgeBase{
		"limited": {ID: "limited", TenantID: 7},
		"full":    {ID: "full", TenantID: 7},
	}}
	session := &sessionService{modelService: models, knowledgeBaseService: kbs}
	s.Bind(session)

	parentTools := []string{
		tools.ToolSearchKnowledge,
		tools.ToolReadDocument,
		tools.ToolDataAnalysis,
		tools.ToolWikiSearch,
		tools.ToolShellExec,
		tools.ToolWriteSandboxFile,
		tools.ToolWikiWritePage,
		tools.ToolCallMCPTool,
		tools.ToolRunOperation,
	}

	raw, err := s.snapshotMember(ctx, parent, parentTools, types.CollaborationMember{
		Name:        "map_doc_1",
		Lightweight: true,
	})
	require.NoError(t, err)
	require.NotContains(t, raw, "private skill body")

	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &saved))
	require.NotNil(t, saved.Inherited)
	require.NotNil(t, saved.Limits)
	require.True(t, saved.Limits.Lightweight)

	// Strict monotonic read-only tool attenuation (no shell/write/wiki-edit/MCP/ops).
	require.Equal(t, []string{
		tools.ToolSearchKnowledge,
		tools.ToolReadDocument,
		tools.ToolDataAnalysis,
		tools.ToolWikiSearch,
	}, saved.Inherited.ToolNames)

	// Zero-Docker, read-only access, skills & MCP disabled.
	require.Equal(t, types.AssistantAccessReadOnly, saved.Access)
	require.False(t, saved.SharedSandbox)
	require.False(t, saved.AssistantParent)
	require.Empty(t, saved.Inherited.SandboxConfigID)
	require.Empty(t, saved.Inherited.Config.SandboxConfigID)
	require.Empty(t, saved.Agent.Config.SandboxConfigID)
	require.False(t, saved.Inherited.Config.SkillsEnabled)
	require.Empty(t, saved.Inherited.SkillNames)
	require.Empty(t, saved.Inherited.PinnedSkillNames)
	require.Equal(t, "none", saved.Inherited.Config.MCPSelectionMode)
	require.Empty(t, saved.Inherited.Config.MCPServices)
	require.Empty(t, saved.Inherited.PinnedMCPServiceIDs)
	require.Empty(t, saved.Inherited.WritableKBIDs)
	require.Empty(t, saved.Inherited.Config.WritableKBIDs)
	require.Empty(t, saved.Inherited.OperationsAgentID)

	// Iteration cap & reasoning effort cap.
	require.Equal(t, lightweightWorkerMaxIterations, saved.Inherited.Config.MaxIterations)
	require.Equal(t, "low", saved.Inherited.Config.ReasoningEffort)
	require.Equal(t, "low", saved.Agent.Config.ReasoningEffort)

	// Authorized workspace utility model routing.
	require.Equal(t, "utility-fast", saved.modelID())
	require.Equal(t, "utility-fast", saved.Limits.ModelID)
	require.Equal(t, "utility-fast", saved.Inherited.ModelID)
	require.Equal(t, "utility-fast", saved.Agent.Config.ModelID)
	require.NoError(t, pinChildModel(withChildSource(ctx, childSource{ModelID: "utility-fast"}), &saved))
	require.Error(t, pinChildModel(withChildSource(ctx, childSource{ModelID: "primary-heavy"}), &saved))

	// Exact parent document/tag-level SearchTargets preserved verbatim.
	require.Equal(t, parent.SearchTargets, saved.Inherited.SearchTargets)

	// Restoring inherited config + applying limits succeeds and preserves read-only guarantees.
	restored, err := session.restoreInheritedConfig(ctx, &saved, tenant)
	require.NoError(t, err)
	require.NoError(t, session.applyDelegatedLimits(ctx, &saved, restored))
	require.Equal(t, types.AssistantAccessReadOnly, restored.AssistantAccess)
	require.Empty(t, restored.SandboxConfigID)
	require.Empty(t, restored.WritableKBIDs)
	require.False(t, restored.SkillsEnabled)
	require.Equal(t, "none", restored.MCPSelectionMode)
	require.Equal(t, parent.SearchTargets, restored.SearchTargets)

	// Cross-turn continuation keeps lightweight workers compatible with lightweight
	// snapshots and rejects mixing lightweight with full snapshots.
	fullRaw, err := s.snapshotMember(ctx, parent, parentTools, types.CollaborationMember{Name: "map_doc_1"})
	require.NoError(t, err)
	require.True(t, canContinueDelegation(raw, raw))
	require.False(t, canContinueDelegation(raw, fullRaw))
	require.False(t, canContinueDelegation(fullRaw, raw))
}

func TestLightweightWorkerFallbacksAndValidation(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	parent := teamParentScope()
	parent.MaxIterations = 5
	parent.ReasoningEffort = ""
	disabled := false
	parent.Thinking = &disabled
	agents.agent.Config.Collaboration = nil

	// UtilityModelID points to an unauthorized/deleted model: must gracefully
	// keep the parent's already-authorized model without failing spawn.
	tenant := &types.Tenant{
		ID: 7,
		DefaultSettings: &types.DefaultSettings{
			UtilityModelID: "deleted-utility",
		},
	}
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
	ctx = withChildSource(ctx, childSource{Agent: agents.agent, ModelID: "primary-heavy"})
	models := &multiModelLookup{
		models: map[string]*types.Model{
			"primary-heavy": {ID: "primary-heavy", TenantID: 7, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive},
		},
	}
	s.Bind(&sessionService{modelService: models})

	raw, err := s.snapshotMember(ctx, parent, []string{tools.ToolSearchKnowledge, tools.ToolShellExec}, types.CollaborationMember{
		Name:        "map_fallback",
		Lightweight: true,
	})
	require.NoError(t, err)

	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &saved))
	require.Equal(t, "primary-heavy", saved.modelID())
	require.Equal(t, 5, saved.Inherited.Config.MaxIterations, "must not widen parent MaxIterations")
	require.Equal(t, "off", saved.Inherited.Config.ReasoningEffort, "must not widen parent Thinking=false to low")
	require.NotNil(t, saved.Inherited.Config.Thinking)
	require.False(t, *saved.Inherited.Config.Thinking)

	// Reject combining lightweight with an independent template agent_id.
	_, err = s.snapshotMember(ctx, parent, []string{tools.ToolSearchKnowledge}, types.CollaborationMember{
		Name:        "bad_template",
		AgentID:     "a",
		Lightweight: true,
	})
	require.Error(t, err)

	// Reject explicitly requesting skills on a lightweight worker.
	_, err = s.snapshotMember(ctx, parent, []string{tools.ToolSearchKnowledge}, types.CollaborationMember{
		Name:        "bad_skill",
		SkillNames:  []string{"review"},
		Lightweight: true,
	})
	require.Error(t, err)
}
