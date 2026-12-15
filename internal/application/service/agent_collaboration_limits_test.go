package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type teamModelLookup struct {
	interfaces.ModelService
	model *types.Model
}

type teamSessionLookup struct {
	interfaces.SessionService
	session *types.Session
}

func (s *teamSessionLookup) GetSession(context.Context, string) (*types.Session, error) {
	return s.session, nil
}

func TestCollaborationWorkerDoesNotAdoptAnotherOwnerOrChannel(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"}
	for _, session := range []*types.Session{
		nil,
		{ID: "parent", TenantID: 7, UserID: "other"},
		{ID: "parent", TenantID: 8, UserID: "u"},
		{ID: "parent", TenantID: 7, UserID: "u", IMPlatform: "octo"},
		{ID: "different", TenantID: 7, UserID: "u"},
	} {
		s.sessions = &teamSessionLookup{session: session}
		_, err := s.run(ctx, collaboration.Work{Scope: scope})
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
	otherTenant := context.WithValue(ctx, types.TenantIDContextKey, uint64(8))
	err := s.attach(otherTenant, &agent.AgentEngine{}, tools.NewToolRegistry(), &types.AgentConfig{}, "parent", "turn")
	require.ErrorIs(t, err, collaboration.ErrScope)
}

func (m *teamModelLookup) GetModelByID(context.Context, string) (*types.Model, error) {
	return m.model, nil
}

func teamParentScope() *types.AgentConfig {
	return &types.AgentConfig{
		AssistantAccess: types.AssistantAccessConfirm, SandboxConfigID: "pinned",
		SkillsEnabled: true, AllowedSkills: []string{"review", "other"},
		PinnedSkillNames: []string{"review", "other"},
		TenantSkills: []*types.TenantSkillEntity{
			{Name: "review", Instructions: "private skill body"}, {Name: "other"}, {Name: "disabled"},
		},
		MCPSelectionMode: "selected", MCPServices: []string{"allowed"},
		KnowledgeBases: []string{"full"}, KnowledgeIDs: []string{"doc"},
		SearchTargets: types.SearchTargets{
			{
				KnowledgeBaseID: "limited", TenantID: 7, Type: types.SearchTargetTypeKnowledge,
				KnowledgeIDs: []string{"doc"}, TagIDs: []string{"tag"}, ScopeTagIDs: []string{"selected-tag"},
			},
			{KnowledgeBaseID: "full", TenantID: 7, Type: types.SearchTargetTypeKnowledgeBase},
		},
		WritableKBIDs: []string{"full"},
		Collaboration: &types.CollaborationConfig{
			Mode: types.CollaborationModeRequired, Members: []types.CollaborationMember{{Name: "other_member"}},
		},
	}
}

func TestCollaborationMemberLimitsSurviveSelectionAndLiveReauthorization(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	parent := teamParentScope()
	agents.agent.Config.Collaboration = parent.Collaboration
	agents.agent.Config.MCPSelectionMode = "all"
	agents.agent.Config.KBSelectionMode = "selected"
	agents.agent.Config.KnowledgeBases = []string{"limited", "unavailable"}
	agents.agent.Config.SkillsSelectionMode = "selected"
	agents.agent.Config.SelectedSkills = []string{"review", "disabled"}
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "default"})
	models := &teamModelLookup{model: &types.Model{
		ID: "approved", TenantID: 7, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive,
	}}
	kbs := &tagTargetKnowledgeBaseService{kbs: map[string]*types.KnowledgeBase{
		"limited": {ID: "limited", TenantID: 7},
	}}
	session := &sessionService{modelService: models, knowledgeBaseService: kbs}
	s.Bind(session)
	for _, id := range []string{"", "a"} {
		t.Run("template_"+id, func(t *testing.T) {
			member := types.CollaborationMember{
				Name: "worker", AgentID: id, ModelID: "approved",
				SkillNames: []string{"review"}, KnowledgeBaseIDs: []string{"limited"},
				Pricing: &types.CollaborationPricing{Currency: "CNY", InputPerMillion: 3},
			}
			registry := tools.NewToolRegistry()
			for _, name := range []string{"search_knowledge", tools.ToolSourceBrowse, tools.ToolGitHubReleaseLookup} {
				registry.RegisterTool(&collaborationWriteTool{BaseTool: tools.NewBaseTool(name, name, nil)})
			}
			turn := answerevidence.WithContract(ctx, "上述资料来自哪个文件？")
			raw, err := s.snapshotMember(ctx, parent, agent.TurnTools(turn, registry).ListTools(), member)
			require.NoError(t, err)
			require.NotContains(t, raw, "private skill body")
			require.NotContains(t, raw, "other_member")
			require.NotContains(t, raw, "CNY")
			var saved delegatedConfig
			require.NoError(t, json.Unmarshal([]byte(raw), &saved))
			require.Equal(t, "approved", saved.modelID())
			require.Equal(t, []string{"limited"}, saved.Agent.Config.KnowledgeBases)
			require.Equal(t, []string{"review"}, saved.Agent.Config.SelectedSkills)
			require.Error(t, pinChildModel(ctx, &saved), "an implicit fallback cannot override a chosen model")
			child := context.WithValue(ctx, childSourceKey{}, childSource{ModelID: "approved"})
			require.NoError(t, pinChildModel(child, &saved))
			live := teamParentScope()
			if id == "" {
				require.NotNil(t, saved.Inherited)
				require.Equal(t, []string{"search_knowledge"}, saved.Inherited.ToolNames)
				require.Equal(t, []string{"review"}, saved.Inherited.SkillNames)
				require.Equal(t, []string{"review"}, saved.Inherited.PinnedSkillNames)
				live, err = session.restoreInheritedConfig(ctx, &saved, &types.Tenant{ID: 7})
				require.NoError(t, err)
				require.Error(t, session.applyDelegatedLimits(ctx, &saved, live), "removed skills cannot be restored")
				live.TenantSkills = parent.TenantSkills
			} else {
				require.Nil(t, saved.Inherited)
				revoked := *agents.agent
				revoked.Config.SelectedSkills = nil
				require.Error(t, saved.reauthorizeTemplate(&revoked))
				revoked = *agents.agent
				revoked.Config.KBSelectionMode = "none"
				require.Error(t, saved.reauthorizeTemplate(&revoked))
				revoked = *agents.agent
				revoked.Config.MCPSelectionMode = "none"
				require.Error(t, saved.reauthorizeTemplate(&revoked))
				require.NoError(t, saved.reauthorizeTemplate(agents.agent))
				require.Equal(t, []string{"allowed"}, saved.Agent.Config.MCPServices)
				require.Equal(t, "pinned", saved.Agent.Config.SandboxConfigID)
				require.Equal(t, []string{"search_knowledge"}, saved.Limits.ToolNames)
				// A freshly built template sees the whole KB before applying the parent cap.
				live.SearchTargets = types.SearchTargets{
					{KnowledgeBaseID: "limited", TenantID: 7, Type: types.SearchTargetTypeKnowledgeBase},
				}
				live.WritableKBIDs = []string{"limited"}
			}
			require.NoError(t, session.applyDelegatedLimits(ctx, &saved, live))
			require.Equal(t, parent.SearchTargets[:1], live.SearchTargets)
			require.Equal(t, []string{"doc"}, live.KnowledgeIDs)
			require.Empty(t, live.KnowledgeBases)
			require.Empty(t, live.WritableKBIDs)
			require.Equal(t, []string{"review"}, live.AllowedSkills)
			require.Len(t, live.TenantSkills, 1)
			models.model.TenantID = 9
			require.Error(t, session.applyDelegatedLimits(ctx, &saved, live))
			models.model.TenantID = 7
			kbs.kbs["limited"].TenantID = 9
			if id == "" {
				_, err = session.restoreInheritedConfig(ctx, &saved, &types.Tenant{ID: 7})
			} else {
				err = session.applyDelegatedLimits(ctx, &saved, live)
			}
			require.Error(t, err)
			kbs.kbs["limited"].TenantID = 7
		})
	}
	// Neither child may mutate cached or live parent settings.
	require.Equal(t, teamParentScope(), parent)
	require.Equal(t, []string{"review", "disabled"}, agents.agent.Config.SelectedSkills)
	require.NotNil(t, agents.agent.Config.Collaboration)
}

func TestCollaborationMemberCannotExpandTemplateOrParentScope(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	parent := teamParentScope()
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "default"})
	agents.agent.Config.KBSelectionMode = "none"
	agents.agent.Config.SkillsSelectionMode = "none"
	for _, member := range []types.CollaborationMember{
		{SkillNames: []string{"disabled"}},
		{KnowledgeBaseIDs: []string{"foreign"}},
		{ModelID: "unavailable"},
		{AgentID: "a", SkillNames: []string{"review"}},
		{AgentID: "a", KnowledgeBaseIDs: []string{"full"}},
		{AgentID: "unknown"},
	} {
		_, err := s.snapshotMember(ctx, parent, nil, member)
		require.Error(t, err, "%+v", member)
	}
	agents.agent.Config.SandboxConfigID = "unrelated"
	_, err := s.snapshotMember(ctx, parent, nil, types.CollaborationMember{AgentID: "a"})
	require.ErrorContains(t, err, "sandbox")
}

func TestCollaborationMemberPreservesTagOnlyScopeWithoutPromotingToFullKB(t *testing.T) {
	cfg := teamParentScope()
	targets := append(cfg.SearchTargets, &types.SearchTarget{
		Type: types.SearchTargetTypeKnowledgeBase, TenantID: 7, KnowledgeBaseID: "tagged", TagIDs: []string{"tag"},
	})
	applyMemberTargets(cfg, targets, []string{"full", "limited", "tagged"})
	require.Equal(t, targets, cfg.SearchTargets)
	require.Equal(t, []string{"doc"}, cfg.KnowledgeIDs)
	require.Equal(t, []string{"full"}, cfg.KnowledgeBases)
	require.Equal(t, []string{"full"}, cfg.WritableKBIDs)
}

func TestCollaborationMemberExplicitEmptyRevokesInsteadOfInheritingAll(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	parent := teamParentScope()
	parent.OperationsAgentID = types.BuiltinWeKnoraAssistantID
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "default"})
	for _, id := range []string{"", "a"} {
		raw, err := s.snapshotMember(ctx, parent, nil, types.CollaborationMember{
			AgentID: id, SkillNames: []string{}, KnowledgeBaseIDs: []string{},
		})
		require.NoError(t, err)
		var saved delegatedConfig
		require.NoError(t, json.Unmarshal([]byte(raw), &saved))
		require.Equal(t, []string{}, saved.Limits.KnowledgeBaseIDs)
		require.Equal(t, []string{}, saved.Limits.SkillNames)
		live := teamParentScope()
		session := &sessionService{}
		if id == "" {
			live, err = session.restoreInheritedConfig(ctx, &saved, &types.Tenant{ID: 7})
			require.NoError(t, err)
		}
		require.NoError(t, session.applyDelegatedLimits(ctx, &saved, live))
		require.False(t, live.SkillsEnabled)
		require.Empty(t, live.TenantSkills)
		require.Empty(t, live.PinnedSkillNames)
		require.Empty(t, live.SearchTargets)
		require.Empty(t, live.WritableKBIDs)
		require.Empty(t, live.KnowledgeBases)
		require.Empty(t, live.KnowledgeIDs)
		require.Empty(t, live.OperationsAgentID)
		b := &collaboration.Binding{
			Runtime: s.Runtime,
			Scope:   collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"},
			Child:   &collaboration.Work{Member: collaboration.Member{ConfigJSON: raw}},
		}
		registry := tools.NewToolRegistry()
		registry.RegisterTool(tools.NewReadFileTool(nil))
		err = s.attach(collaboration.WithBinding(ctx, b), &agent.AgentEngine{}, registry, live, "child", "answer")
		require.NoError(t, err)
		require.Equal(t, []string{"send_message"}, registry.ListTools(), "no new tools or nested delegation")
	}
}
