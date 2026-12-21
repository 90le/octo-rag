package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func teamPolicyContext(user string, role types.TenantRole) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, user)
	return context.WithValue(ctx, types.TenantRoleContextKey, role)
}

func teamPolicyAgent() *types.CustomAgent {
	return &types.CustomAgent{
		ID: "parent", Name: "team", TenantID: 7, CreatedBy: "creator",
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, MaxConcurrency: 2, TimeoutSeconds: 120,
				Members: []types.CollaborationMember{{
					Name: "review", Role: "private", SkillNames: []string{},
					KnowledgeBaseIDs: []string{"docs"}, Pricing: &types.CollaborationPricing{Currency: "CNY", InputPerMillion: 3},
				}},
			},
		},
	}
}

func TestCollaborationWebTurnLimitsAndSuspend(t *testing.T) {
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	req := &types.QARequest{CustomAgent: teamPolicyAgent(), Collaboration: &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, MaxConcurrency: 4, TimeoutSeconds: 30,
	}}
	effective, err := resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeRequired, effective.Mode)
	require.Equal(t, 2, effective.MaxConcurrency)
	require.Equal(t, 30, effective.TimeoutSeconds)
	require.Equal(t, req.CustomAgent.Config.Collaboration.Members, effective.Members)
	effective.Members[0].KnowledgeBaseIDs[0] = "detached"
	require.Equal(t, "docs", req.CustomAgent.Config.Collaboration.Members[0].KnowledgeBaseIDs[0])

	saved := resumableAgentRequest(types.WithCollaborationConfig(ctx, effective), req)
	require.Nil(t, saved.Collaboration.Members, "inherit the live team without serializing private definitions")
	require.Equal(t, 2, saved.Collaboration.MaxConcurrency)
	require.Equal(t, 30, saved.Collaboration.TimeoutSeconds)

	req.Collaboration.Members = []types.CollaborationMember{}
	effective, err = resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, effective.Members)
	require.Empty(t, effective.Members)
	raw, err := json.Marshal(resumableAgentRequest(types.WithCollaborationConfig(ctx, effective), req))
	require.NoError(t, err)
	var resumed types.ResumableAgentRequest
	require.NoError(t, json.Unmarshal(raw, &resumed))
	require.NotNil(t, resumed.Collaboration.Members)
	req.Collaboration = resumed.Collaboration
	req.CustomAgent.Config.Collaboration.Mode = types.CollaborationModeOff
	effective, err = resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, effective.Mode)
	require.Empty(t, effective.Members)
}

func TestCollaborationMemberAgentChecks(t *testing.T) {
	a := teamPolicyAgent()
	require.True(t, collaborationMemberAllowed(7, a.ID, a))
	require.False(t, collaborationMemberAllowed(8, a.ID, a))
	require.False(t, collaborationMemberAllowed(7, "unrelated", a))
	require.False(t, collaborationMemberAllowed(7, a.ID, nil))
	a.Config.AgentMode = types.AgentModeQuickAnswer
	require.False(t, collaborationMemberAllowed(7, a.ID, a))
	a.Config.AgentMode, a.IsBuiltin = types.AgentModeSmartReasoning, true
	for _, id := range []string{types.BuiltinWikiFixerID, types.BuiltinSkillInstallerID, types.BuiltinWeKnoraAssistantID} {
		a.ID = id
		require.False(t, collaborationMemberAllowed(7, id, a))
	}
}

func TestCollaborationAgentPolicyPermissionAndLegacy(t *testing.T) {
	agent := teamPolicyAgent()
	req := &types.QARequest{CustomAgent: agent, Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeRequired}}
	viewer := teamPolicyContext("reader", types.TenantRoleViewer)
	for _, ctx := range []context.Context{
		viewer, teamPolicyContext("other", types.TenantRoleContributor), teamPolicyContext("creator", types.TenantRoleViewer),
		types.WithExecutionTenant(viewer, 8),
		types.WithTenantAPIKeyScope(teamPolicyContext("creator", types.TenantRoleAdmin), types.TenantAPIKeyScope{FullAccess: true}),
	} {
		view := AgentCollaborationView(ctx, agent)
		require.Nil(t, view.Config.Collaboration.Members)
		require.Equal(t, 2, view.Config.Collaboration.MaxConcurrency)
	}
	require.Nil(t, receiverAgentView(agent).Config.Collaboration)
	orgView := (&agentShareService{}).sharedAgentInfo(viewer, &types.AgentShare{
		Agent: agent, SourceTenantID: agent.TenantID,
	}, types.OrgRoleViewer, map[string]bool{})
	require.Nil(t, orgView.Agent.Config.Collaboration.Members)
	for _, ctx := range []context.Context{
		teamPolicyContext("creator", types.TenantRoleContributor), teamPolicyContext("admin", types.TenantRoleAdmin),
	} {
		require.Len(t, AgentCollaborationView(ctx, agent).Config.Collaboration.Members, 1)
	}

	_, err := resolveTurnCollaboration(viewer, req)
	require.Error(t, err)
	for _, upgrade := range []*types.CollaborationConfig{{MaxConcurrency: 3}, {TimeoutSeconds: 121}} {
		req.Collaboration = upgrade
		_, err = resolveTurnCollaboration(viewer, req)
		require.Error(t, err)
	}
	req.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 1}
	effective, err := resolveTurnCollaboration(viewer, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeAuto, effective.Mode)
	require.Equal(t, 1, effective.MaxConcurrency)
	require.Len(t, effective.Members, 1)
	req.Collaboration.Members = []types.CollaborationMember{}
	_, err = resolveTurnCollaboration(viewer, req)
	require.Error(t, err)
	req.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	req.CustomAgent.Config.Collaboration.Mode = types.CollaborationModeRequired
	effective, err = resolveTurnCollaboration(viewer, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, effective.Mode)
	req.Collaboration = nil
	req.SharedAgentReadOnly = true
	effective, err = resolveTurnCollaboration(viewer, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, effective.Mode)
	req.SharedAgentReadOnly = false
	req.CustomAgent.Config.Collaboration = nil
	effective, err = resolveTurnCollaboration(viewer, req)
	require.NoError(t, err)
	require.Nil(t, effective, "no new policy for an existing Web conversation")
}

func TestCollaborationScheduledRunRetainsAutomaticMode(t *testing.T) {
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "creator", ActingVia: "automation:a"})
	req := &types.QARequest{CustomAgent: teamPolicyAgent(), Mode: types.RunModeDeferred}
	req.CustomAgent.Config.Collaboration.Mode = types.CollaborationModeRequired
	require.False(t, CanEditCollaboration(ctx, req.CustomAgent))
	effective, err := resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 2, TimeoutSeconds: 120,
	}, effective)
	req.CustomAgent.Config.Collaboration.Mode = types.CollaborationModeOff
	effective, err = resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, effective.Mode)
}

func TestCollaborationTrustedIMPolicyOnly(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(teamPolicyContext("sender", types.TenantRoleViewer), []string{"docs"})
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
	req := &types.QARequest{
		CustomAgent: teamPolicyAgent(), Session: &types.Session{ID: "chat", IMPlatform: "octo"}, SharedAgentReadOnly: true,
		Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeRequired, MaxConcurrency: 4},
	}
	ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 1, TimeoutSeconds: 600,
	})
	for _, channel := range []*types.ChannelCollaboration{
		nil, {TenantID: 9, SessionID: "chat"}, {TenantID: 7, SessionID: "other"},
	} {
		effective, err := resolveTurnCollaboration(types.WithChannelCollaboration(ctx, channel), req)
		require.NoError(t, err)
		require.Equal(t, types.CollaborationModeOff, effective.Mode)
	}
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{TenantID: 7, SessionID: "chat"})
	effective, err := resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeAuto, effective.Mode)
	require.Equal(t, 1, effective.MaxConcurrency)
	require.Equal(t, 120, effective.TimeoutSeconds)
	req.CustomAgent.Config.Collaboration.Mode = types.CollaborationModeOff
	effective, err = resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, effective.Mode)
}

type teamPolicyRepository struct {
	interfaces.CustomAgentRepository
	stored *types.CustomAgent
}

func (r *teamPolicyRepository) GetAgentByID(context.Context, string, uint64) (*types.CustomAgent, error) {
	if r.stored == nil {
		return nil, nil
	}
	row := *r.stored
	return &row, nil
}

func (r *teamPolicyRepository) CreateAgent(_ context.Context, a *types.CustomAgent) error {
	r.stored = a
	return nil
}

func (r *teamPolicyRepository) UpdateAgent(_ context.Context, a *types.CustomAgent) error {
	r.stored = a
	return nil
}

func TestCollaborationPreservesBuiltinDefaultsOnFirstSave(t *testing.T) {
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "..", "config")))
	const id = types.BuiltinSmartReasoningID
	defaults := &types.CollaborationConfig{Mode: types.CollaborationModeOff, MaxConcurrency: 2}
	t.Cleanup(types.OverrideBuiltinAgentEntriesForTest(map[string]*types.BuiltinAgentEntry{
		id: {
			ID: id, IsBuiltin: true,
			Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, Collaboration: defaults},
		},
	}))
	svc := &customAgentService{repo: &teamPolicyRepository{}}
	edit := &types.CustomAgent{ID: id, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
	saved, err := svc.UpdateAgent(teamPolicyContext("admin", types.TenantRoleAdmin), edit, nil)
	require.NoError(t, err)
	require.Equal(t, defaults, saved.Config.Collaboration)
	require.NotSame(t, defaults, saved.Config.Collaboration)
}

func TestCollaborationAgentSaveCopyAndLegacyEdit(t *testing.T) {
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	repo := &teamPolicyRepository{}
	svc := &customAgentService{repo: repo}
	a := teamPolicyAgent()
	a.Config.Collaboration.Mode = types.CollaborationModeOff
	created, err := svc.CreateAgent(ctx, a)
	require.NoError(t, err)
	value, err := created.Config.Value()
	require.NoError(t, err)
	var scanned types.CustomAgentConfig
	require.NoError(t, scanned.Scan(value))
	require.Equal(t, a.Config.Collaboration, scanned.Collaboration)
	require.NotNil(t, scanned.Collaboration.Members[0].SkillNames)

	edited := &types.CustomAgent{ID: a.ID, Name: "renamed", Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
	saved, err := svc.UpdateAgent(ctx, edited, nil)
	require.NoError(t, err)
	require.Equal(t, scanned.Collaboration, saved.Config.Collaboration)
	edited.Config.Collaboration = &types.CollaborationConfig{TimeoutSeconds: 30}
	saved, err = svc.UpdateAgent(ctx, edited, nil)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, saved.Config.Collaboration.Mode)
	require.Equal(t, 2, saved.Config.Collaboration.MaxConcurrency)
	require.Equal(t, 30, saved.Config.Collaboration.TimeoutSeconds)
	require.Len(t, saved.Config.Collaboration.Members, 1)
	edited.Config.Collaboration = &types.CollaborationConfig{MaxConcurrency: 5}
	_, err = svc.UpdateAgent(ctx, edited, nil)
	require.Error(t, err)

	clone, err := svc.CopyAgent(teamPolicyContext("other", types.TenantRoleContributor), a.ID)
	require.NoError(t, err)
	require.Nil(t, clone.Config.Collaboration.Members)
	require.Equal(t, types.CollaborationModeOff, clone.Config.Collaboration.Mode)
	require.Len(t, saved.Config.Collaboration.Members, 1)
}

func TestEmbedAndMCPSandboxBlockedWithoutSession(t *testing.T) {
	for _, source := range []string{types.AuthSourceEmbed, types.AuthSourceMCPEndpoint} {
		require.True(t, agentSandboxBlocked(types.WithPrincipalAuthSource(context.Background(), source)))
	}
	for _, kind := range []string{types.PrincipalEmbedSession, types.PrincipalEmbedChannel, types.PrincipalEmbedVisitor, types.PrincipalEmbedUser, types.PrincipalMCPEndpoint} {
		require.True(t, agentSandboxBlocked(types.WithPrincipal(context.Background(), types.Principal{Type: kind, ID: "owner"})))
	}
	require.False(t, agentSandboxBlocked(context.Background()))
}
