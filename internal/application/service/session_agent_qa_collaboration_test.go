package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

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

func (r *teamPolicyRepository) UpdateAgent(_ context.Context, a *types.CustomAgent, _ time.Time) error {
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
	saved, err := svc.UpdateAgent(teamPolicyContext("admin", types.TenantRoleAdmin), edit, nil, "")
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
	saved, err := svc.UpdateAgent(ctx, edited, nil, "")
	require.NoError(t, err)
	require.Equal(t, scanned.Collaboration, saved.Config.Collaboration)
	edited.Config.Collaboration = &types.CollaborationConfig{TimeoutSeconds: 30}
	saved, err = svc.UpdateAgent(ctx, edited, nil, "")
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, saved.Config.Collaboration.Mode)
	require.Equal(t, 2, saved.Config.Collaboration.MaxConcurrency)
	require.Equal(t, 30, saved.Config.Collaboration.TimeoutSeconds)
	require.Len(t, saved.Config.Collaboration.Members, 1)
	edited.Config.Collaboration = &types.CollaborationConfig{MaxConcurrency: 5}
	_, err = svc.UpdateAgent(ctx, edited, nil, "")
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

func TestCollaborationForUpdatePreservesQuotaFieldsAndExplicitClears(t *testing.T) {
	current := &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 2, TimeoutSeconds: 120,
		ModelCallLimit: 120, TokenLimit: 5_000_000, CostLimitMicros: 900_000, CostCurrency: "USD",
	}
	// A legacy editor that does not know quota fields must not erase them.
	old := CollaborationForUpdate(current, &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, MaxConcurrency: 1,
	})
	require.Equal(t, types.CollaborationModeRequired, old.Mode)
	require.Equal(t, 1, old.MaxConcurrency)
	require.Equal(t, 120, old.TimeoutSeconds)
	require.Equal(t, 120, old.ModelCallLimit)
	require.Equal(t, int64(5_000_000), old.TokenLimit)
	require.Equal(t, int64(900_000), old.CostLimitMicros)
	require.Equal(t, "USD", old.CostCurrency)

	// A v1.4 update that only changes the mode still keeps omitted fields.
	partial := CollaborationForUpdate(current, &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, PolicyVersion: types.CollaborationPolicyVersion,
	})
	require.Equal(t, 120, partial.ModelCallLimit)
	require.Equal(t, int64(5_000_000), partial.TokenLimit)
	require.Equal(t, int64(900_000), partial.CostLimitMicros)
	require.Equal(t, "USD", partial.CostCurrency)

	// Explicit zero is the only way to clear a positive quota.
	cleared := CollaborationForUpdate(current, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, PolicyVersion: types.CollaborationPolicyVersion,
		PolicyExplicit: []string{
			types.CollaborationFieldModelCallLimit,
			types.CollaborationFieldTokenLimit,
			types.CollaborationFieldCostLimit,
		},
	})
	require.Zero(t, cleared.ModelCallLimit)
	require.Zero(t, cleared.TokenLimit)
	require.Zero(t, cleared.CostLimitMicros)
	require.Empty(t, cleared.CostCurrency)
	require.True(t, cleared.HasExplicit(types.CollaborationFieldTokenLimit))

	legacyZero := &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
	explicitUnlimited := CollaborationForUpdate(legacyZero, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, TimeoutSeconds: 0,
		PolicyVersion:  types.CollaborationPolicyVersion,
		PolicyExplicit: []string{types.CollaborationFieldTimeoutSeconds},
	})
	require.Zero(t, explicitUnlimited.TimeoutSeconds)
	require.Equal(t, types.CollaborationPolicyVersion, explicitUnlimited.PolicyVersion)
	require.True(t, explicitUnlimited.HasExplicit(types.CollaborationFieldTimeoutSeconds))

	omitted := CollaborationForUpdate(legacyZero, &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, PolicyVersion: types.CollaborationPolicyVersion,
	})
	require.Equal(t, types.CollaborationLegacyTimeoutSeconds, omitted.TimeoutSeconds,
		"upgrading a legacy row without touching timeout must keep its effective 600s")
	require.Equal(t, types.CollaborationWebLegacyConcurrency, omitted.MaxConcurrency,
		"upgrading a legacy row without touching concurrency must keep its effective 3")
}

func TestCollaborationWebDefaultsLegacyViewAndViewerGuard(t *testing.T) {
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	viewer := teamPolicyContext("reader", types.TenantRoleViewer)
	agent := teamPolicyAgent()
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, PolicyVersion: types.CollaborationPolicyVersion,
	}
	effective, err := resolveTurnCollaboration(ctx, &types.QARequest{CustomAgent: agent})
	require.NoError(t, err)
	require.Equal(t, 4, effective.MaxConcurrency)
	require.Zero(t, effective.TimeoutSeconds)

	legacy := teamPolicyAgent()
	legacy.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
	view := AgentCollaborationView(ctx, legacy)
	require.Equal(t, types.CollaborationLegacyTimeoutSeconds, view.Config.Collaboration.TimeoutSeconds)
	require.Equal(t, types.CollaborationWebLegacyConcurrency, view.Config.Collaboration.MaxConcurrency)
	require.Equal(t, types.CollaborationWebLegacyConcurrency,
		AgentCollaborationView(viewer, legacy).Config.Collaboration.MaxConcurrency)
	require.Zero(t, legacy.Config.Collaboration.MaxConcurrency, "the stored row is not rewritten by a view")
	legacyEffective, err := resolveTurnCollaboration(ctx, &types.QARequest{CustomAgent: legacy})
	require.NoError(t, err)
	require.Equal(t, 3, legacyEffective.MaxConcurrency)
	require.Equal(t, types.CollaborationLegacyTimeoutSeconds, legacyEffective.TimeoutSeconds)

	// Confirm-without-change from the materialized view keeps 3/600; only
	// an explicit edit to 4 widens the saved policy.
	confirmed := CollaborationForUpdate(legacy.Config.Collaboration, &types.CollaborationConfig{
		Mode:           view.Config.Collaboration.Mode,
		MaxConcurrency: view.Config.Collaboration.MaxConcurrency,
		TimeoutSeconds: view.Config.Collaboration.TimeoutSeconds,
		PolicyVersion:  types.CollaborationPolicyVersion,
		PolicyExplicit: []string{
			types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
			types.CollaborationFieldTimeoutSeconds,
		},
	})
	confirmedResolution, err := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
		Surface: "web", Agent: confirmed,
	})
	require.NoError(t, err)
	require.Equal(t, int64(3), confirmedResolution.View.MaxConcurrency.Value)
	require.Equal(t, int64(types.CollaborationLegacyTimeoutSeconds), confirmedResolution.View.TimeoutSeconds.Value)
	require.Equal(t, 3, confirmedResolution.Config.MaxConcurrency)

	widened := CollaborationForUpdate(legacy.Config.Collaboration, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4,
		TimeoutSeconds: types.CollaborationLegacyTimeoutSeconds,
		PolicyVersion:  types.CollaborationPolicyVersion,
		PolicyExplicit: []string{
			types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
			types.CollaborationFieldTimeoutSeconds,
		},
	})
	require.Equal(t, 4, widened.MaxConcurrency)

	agent.Config.Collaboration.ModelCallLimit = 100
	agent.Config.Collaboration.TokenLimit = 1_000_000
	agent.Config.Collaboration.CostLimitMicros, agent.Config.Collaboration.CostCurrency = 500_000, "CNY"
	for _, turn := range []*types.CollaborationConfig{
		{
			PolicyVersion:  types.CollaborationPolicyVersion,
			PolicyExplicit: []string{types.CollaborationFieldModelCallLimit},
		},
		{
			PolicyVersion:  types.CollaborationPolicyVersion,
			PolicyExplicit: []string{types.CollaborationFieldTokenLimit},
		},
		{
			PolicyVersion:  types.CollaborationPolicyVersion,
			PolicyExplicit: []string{types.CollaborationFieldCostLimit},
		},
	} {
		_, err = resolveTurnCollaboration(viewer, &types.QARequest{
			CustomAgent: agent, Collaboration: turn,
		})
		require.Error(t, err, "a viewer must not clear an explicit quota ceiling")
	}
	// A viewer may still narrow within the stored ceilings.
	effective, err = resolveTurnCollaboration(viewer, &types.QARequest{
		CustomAgent: agent,
		Collaboration: &types.CollaborationConfig{
			Mode: types.CollaborationModeAuto, MaxConcurrency: 2, TimeoutSeconds: 30,
			ModelCallLimit: 10, TokenLimit: 1000, CostLimitMicros: 100, CostCurrency: "CNY",
		},
	})
	require.NoError(t, err)
	require.Equal(t, 10, effective.ModelCallLimit)
	require.Equal(t, int64(1000), effective.TokenLimit)
	require.Equal(t, int64(100), effective.CostLimitMicros)
	require.Equal(t, 2, effective.MaxConcurrency)
	require.Equal(t, 30, effective.TimeoutSeconds)
}

func TestCollaborationViewAndNeedsEditorDelegateToSSOT(t *testing.T) {
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	viewer := teamPolicyContext("reader", types.TenantRoleViewer)
	agent := teamPolicyAgent()
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode:    types.CollaborationModeAuto,
		Members: []types.CollaborationMember{{Name: "review", Role: "check"}},
	}

	view := AgentCollaborationView(ctx, agent)
	want := types.CollaborationViewConfig(agent.Config.Collaboration, true)
	require.Equal(t, want, view.Config.Collaboration)

	viewerView := AgentCollaborationView(viewer, agent)
	wantViewer := types.CollaborationViewConfig(agent.Config.Collaboration, false)
	require.Equal(t, wantViewer, viewerView.Config.Collaboration)

	for _, turn := range []*types.CollaborationConfig{
		nil,
		{Mode: types.CollaborationModeAuto, MaxConcurrency: 3, TimeoutSeconds: 600},
		{Mode: types.CollaborationModeAuto, MaxConcurrency: 4},
		{Mode: types.CollaborationModeRequired},
		{PolicyVersion: types.CollaborationPolicyVersion, PolicyExplicit: []string{types.CollaborationFieldTimeoutSeconds}},
		{CostLimitMicros: 100, CostCurrency: "USD"},
	} {
		expands, err := types.CollaborationTurnExpandsCeiling("web", agent.Config.Collaboration, turn)
		require.Equal(t, err != nil || expands, CollaborationNeedsEditor(agent.Config.Collaboration, turn))
	}
}
