package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCollaborationEmptyKBRoleReuse(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	a := agents.agent
	a.Config.ModelID = "chat"
	a.Config.WebSearchProviderID = "unused"
	a.Config.KBSelectionMode = "none"
	a.Config.KnowledgeBases = []string{"stale"}
	a.Config.AllowedTools = []string{tools.ToolSearchKnowledge}
	require.True(t, WebCollaborationAllowed(ctx, a))
	req := &types.QARequest{CustomAgent: a, Session: &types.Session{ID: "entry", TenantID: 7}}
	policy, err := resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Nil(t, policy)
	a.Config.Collaboration = &types.CollaborationConfig{
		Mode:    types.CollaborationModeRequired,
		Members: []types.CollaborationMember{{Name: "editor"}},
	}
	req.Session.ID = "lead"
	policy, err = resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeRequired, a.Config.Collaboration.Mode)
	require.Zero(t, a.Config.Collaboration.TimeoutSeconds, "resolution must not rewrite the stored legacy policy")
	require.Zero(t, a.Config.Collaboration.MaxConcurrency)
	require.Equal(t, []types.CollaborationMember{{Name: "editor"}}, a.Config.Collaboration.Members)
	require.Equal(t, types.CollaborationModeRequired, policy.Mode)
	require.Equal(t, 3, policy.MaxConcurrency, "legacy Web groups retain the effective three-child default")
	require.Equal(t, types.CollaborationLegacyTimeoutSeconds, policy.TimeoutSeconds)
	require.Equal(t, a.Config.Collaboration.Members, policy.Members)
	require.Equal(t, types.PolicySourceLegacyAuto, policy.PolicySources[types.CollaborationFieldTimeoutSeconds])
	require.Equal(t, types.PolicySourceLegacyAuto, policy.PolicySources[types.CollaborationFieldMaxConcurrency])
	lead := context.WithValue(ctx, childSourceKey{}, childSource{Agent: a, ModelID: "chat"})
	lead = types.WithCollaborationQuery(lead, "format this answer")
	require.NoError(t, s.attach(lead, &agent.AgentEngine{}, tools.NewToolRegistry(),
		&types.AgentConfig{Collaboration: policy}, "lead", "lead-turn"))
	group, err := s.Runtime.Store.Read(ctx, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "lead", ID: "lead-turn"})
	require.NoError(t, err)
	require.Len(t, group.Members, 1)
	require.Equal(t, "editor", group.Members[0].Name)

	session := &sessionService{cfg: &config.Config{}}
	for _, tc := range []struct{ name, id, mode string }{
		{"unbound", a.ID, "none"}, {"no_targets", a.ID, "all"}, {"inherited", "", "all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.Config.KBSelectionMode = tc.mode
			parent := teamParentScope()
			parent.WebSearchProviderID = "unused"
			if tc.mode == "all" {
				parent.SearchTargets = nil // stale convenience lists must never re-enable a search
			}
			source := lead
			if tc.id != "" {
				host := *a
				host.ID = "other-lead"
				source = context.WithValue(ctx, childSourceKey{}, childSource{Agent: &host, ModelID: "chat"})
			}
			member := types.CollaborationMember{Name: "layout", AgentID: tc.id}
			raw, err := s.snapshotMember(source, parent, []string{tools.ToolSearchKnowledge}, member)
			require.NoError(t, err)
			var saved delegatedConfig
			require.NoError(t, json.Unmarshal([]byte(raw), &saved))
			require.Nil(t, saved.Agent.Config.Collaboration)
			require.NotNil(t, a.Config.Collaboration)
			require.Equal(t, "none", saved.Agent.Config.KBSelectionMode)
			require.False(t, agentRequiresRerankModel(&saved.Agent))
			require.Empty(t, saved.Agent.Config.KnowledgeBases)
			b := &collaboration.Binding{Runtime: s.Runtime, Scope: collaboration.Scope{
				TenantID: 7, UserID: "u", SessionID: "other", ID: "turn",
			}, Child: &collaboration.Work{Member: collaboration.Member{ConfigJSON: raw}}}
			child := collaboration.WithBinding(lead, b)
			live, err := session.buildAgentConfig(child, &types.QARequest{
				CustomAgent: &saved.Agent, Session: &types.Session{ID: "child", TenantID: 7, Kind: types.SessionKindAgentDelegated},
			}, &types.Tenant{ID: 7}, 7)
			require.NoError(t, err)
			require.NoError(t, session.applyDelegatedLimits(child, &saved, live))
			require.False(t, agentHasKnowledgeScope(live))
			require.Empty(t, live.SearchTargets)
			require.Empty(t, live.WritableKBIDs)
			require.Nil(t, live.Collaboration)
			registry := tools.NewToolRegistry()
			require.NoError(t, s.attach(child, &agent.AgentEngine{}, registry, live, "child", "answer"))
			require.Equal(t, []string{"send_message"}, registry.ListTools())
			member.KnowledgeBaseIDs = []string{"full"}
			_, err = s.snapshotMember(source, parent, nil, member)
			require.Error(t, err)
		})
	}
}

func TestCollaborationSpecialistSkillRevocationAndRegrant(t *testing.T) {
	fx, db, _ := skillCenterFixture(t)
	s, agents, _, ctx := collaborationService(t)
	svc := fx.svc
	c, err := svc.RegisterCatalogFromArchive(ctx, 7, zipBundle(t, map[string]string{
		"SKILL.md": validSkillMD, "scripts/layout.py": "pass",
	}))
	require.NoError(t, err)
	require.NoError(t, db.Create(usableSkillImageConfig("cfg", 7)).Error)
	row := &types.TenantSkillEntity{
		ID: "installed", TenantID: 7, SandboxConfigID: "cfg", CatalogID: c.ID,
		Name: c.Name, BundleSHA256: c.BundleSHA256, Status: types.SkillStatusReady, Enabled: true, Instructions: "private body",
	}
	require.NoError(t, db.Create(row).Error)
	a := agents.agent
	a.ID = "alpha"
	enabled := true
	a.Config.AllowAsSubagent = &enabled
	a.Config.SandboxConfigID = "cfg"
	a.Config.SkillsSelectionMode = "selected"
	a.Config.SelectedSkills = []string{c.Name}
	a.Config.KBSelectionMode = "none"
	a.Config.WebSearchProviderID = "unused"
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", a.ID).Update("config", a.Config).Error)
	change := func(action string) {
		require.NoError(t, svc.ChangeSkillGrants(ctx, 7, SkillGrantBatch{
			Action:   action,
			AgentIDs: []string{a.ID}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}},
		}))
	}
	session := &sessionService{
		cfg: &config.Config{}, tenantSkillRepo: svc.skills,
		sandboxConfigRepo: repository.NewTenantSandboxConfigRepository(db),
	}
	s.Bind(session)
	host := &types.CustomAgent{ID: "lead", TenantID: 7, Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, SandboxConfigID: "cfg", SkillsSelectionMode: "none",
	}}
	agents.lead = host
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: host, ModelID: "chat"})
	parent := &types.AgentConfig{SandboxConfigID: "cfg", AssistantAccess: types.AssistantAccessConfirm, WebSearchProviderID: "unused"}
	member := types.CollaborationMember{Name: "layout", AgentID: a.ID, SkillNames: []string{c.Name}}
	snapshot := func(turn context.Context, m types.CollaborationMember) (string, error) {
		return s.snapshotMember(turn, parent, []string{tools.ToolReadFile}, m)
	}
	host.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{member}}
	_, err = snapshot(ctx, member)
	require.Error(t, err, "a managed installation alone grants nothing")
	change("grant")
	raw, err := snapshot(ctx, member)
	require.NoError(t, err)
	require.NotContains(t, raw, "private body")
	require.False(t, parent.SkillsEnabled)
	require.Empty(t, parent.TenantSkills)
	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &saved))
	require.Equal(t, c.BundleSHA256, saved.Limits.SkillRefs[c.Name].Digest)
	require.Equal(t, []string{tools.ToolReadFile}, saved.Limits.ToolNames)
	require.NoError(t, saved.reauthorizeTemplate(a))
	live, err := session.buildAgentConfig(ctx, &types.QARequest{
		CustomAgent: &saved.Agent,
		Session:     &types.Session{ID: "child", TenantID: 7, Kind: types.SessionKindAgentDelegated},
	}, &types.Tenant{ID: 7}, 7)
	require.NoError(t, err)
	require.NoError(t, session.applyDelegatedLimits(ctx, &saved, live))
	require.Equal(t, []string{c.Name}, effectiveMemberSkills(live))

	host.Config.SkillsSelectionMode = "selected"
	auto := member
	auto.SkillNames = nil
	automatic, err := snapshot(ctx, auto)
	require.NoError(t, err)
	require.Contains(t, automatic, c.BundleSHA256)
	auto.SkillNames = []string{}
	empty, err := snapshot(ctx, auto)
	require.NoError(t, err)
	require.NotContains(t, empty, c.BundleSHA256)
	_, err = snapshot(ctx, types.CollaborationMember{Name: "copy", SkillNames: member.SkillNames})
	require.Error(t, err, "an inherited worker cannot borrow a specialist grant")
	for _, denied := range []context.Context{
		context.WithValue(ctx, agentSandboxBlockedKey{}, true),
		types.WithCollaborationQuery(ctx, "不要使用技能，直接排版"),
		types.WithCollaborationQuery(ctx, "禁止使用沙箱"),
		types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
			TenantID: 7, SessionID: "im", ConfigID: "cfg",
			AllowShell: true, AllowSkills: false, Revalidate: func(context.Context) error { return nil },
		}),
	} {
		_, err = snapshot(denied, member)
		require.Error(t, err)
	}
	session.sandboxPolicy = disabledPolicy{}
	_, err = snapshot(ctx, member)
	require.Error(t, err)
	session.sandboxPolicy = nil
	parent.SandboxConfigID = ""
	_, err = snapshot(ctx, member)
	require.Error(t, err)
	parent.SandboxConfigID = "cfg"
	parent.SharedAgentReadOnly = true
	_, err = snapshot(ctx, member)
	require.Error(t, err)
	parent.SharedAgentReadOnly = false

	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"}
	require.NoError(t, s.Runtime.Store.Ensure(ctx, scope))
	_, err = s.Runtime.Spawn(ctx, scope, "spawn", member.Name, a.ID, raw, "layout")
	require.NoError(t, err)
	require.NoError(t, s.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		r := g.Members[0].Runs[0]
		r.State, r.Owner, r.Lease = "running", "owner", time.Now().Add(time.Minute)
		return nil
	}))
	g, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	work := &collaboration.Work{Scope: scope, Member: *g.Members[0], Run: *g.Members[0].Runs[0]}
	child := collaboration.WithBinding(ctx, &collaboration.Binding{Runtime: s.Runtime, Scope: scope, Child: work})
	registry := tools.NewToolRegistry()
	reader := &collaborationWriteTool{BaseTool: tools.NewBaseTool(tools.ToolReadFile, "read", nil)}
	registry.RegisterTool(reader)
	registry.RegisterTool(&collaborationWriteTool{BaseTool: tools.NewBaseTool(tools.ToolShellExec, "shell", nil)})
	require.NoError(t, s.attach(child, &agent.AgentEngine{}, registry, live, work.Member.SessionID, "answer"))
	require.NotContains(t, registry.ListTools(), tools.ToolShellExec)
	_, err = registry.ExecuteTool(child, tools.ToolReadFile, json.RawMessage("{}"))
	require.NoError(t, err)
	require.True(t, reader.called)
	reader.called = false
	no := false
	host.Config.AllowAsTeamLead = &no
	_, err = registry.ExecuteTool(child, tools.ToolReadFile, json.RawMessage("{}"))
	require.Error(t, err)
	require.False(t, reader.called)
	host.Config.AllowAsTeamLead = nil
	a.Config.AllowedTools = []string{}
	_, err = registry.ExecuteTool(child, tools.ToolReadFile, json.RawMessage("{}"))
	require.Error(t, err)
	require.False(t, reader.called)
	a.Config.AllowedTools = nil
	change("revoke")
	_, err = registry.ExecuteTool(child, tools.ToolReadFile, json.RawMessage("{}"))
	require.ErrorIs(t, err, errDelegatedSkill)
	require.False(t, reader.called)
	require.ErrorIs(t, session.applyDelegatedLimits(ctx, &saved, live), errDelegatedSkill)
	_, err = snapshot(ctx, member)
	require.Error(t, err)
	change("grant")
	fresh, err := snapshot(ctx, member)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(fresh), &saved))
	require.NoError(t, session.applyDelegatedLimits(ctx, &saved, live))
	require.Equal(t, []string{c.Name}, effectiveMemberSkills(live))
}

func TestCollaborationRoleRestrictionsSurviveLegacyUpdate(t *testing.T) {
	no, yes := false, true
	tag := "资料核对"
	a := teamPolicyAgent()
	a.Config.AllowAsEntry = &no
	a.Config.AllowAsTeamLead = &no
	a.Config.AllowAsSubagent = &yes
	a.Config.DepartmentTag = &tag
	a.Config = agentConfigForUpdate(a.Config, types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning})
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	require.False(t, a.Config.EntryEnabled())
	require.False(t, WebCollaborationAllowed(ctx, a))
	require.True(t, collaborationMemberAllowed(7, a.ID, a))
	require.False(t, collaborationMemberAllowed(8, a.ID, a))
	require.Equal(t, &tag, a.Config.DepartmentTag)
	req := &types.QARequest{Session: &types.Session{ID: "entry"}, CustomAgent: a}
	svc := &sessionService{}
	require.ErrorIs(t, svc.AgentQA(ctx, req, nil), collaboration.ErrScope)
	require.Error(t, svc.KnowledgeQA(ctx, req, nil))
	a.Config.AllowAsEntry = &yes
	require.True(t, a.Config.EntryEnabled())
	policy, err := resolveTurnCollaboration(ctx, req)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeOff, policy.Mode)
	prior := delegatedConfig{Agent: *a}
	a.Config.AllowAsTeamLead = &yes
	a.Config.AllowAsSubagent = &no
	require.True(t, WebCollaborationAllowed(ctx, a))
	require.False(t, collaborationMemberAllowed(7, a.ID, a))
	require.Error(t, prior.reauthorizeTemplate(a))
	require.NoError(t, a.Config.ValidateDepartmentTag())
	tag = "administrators\nextra"
	require.Error(t, a.Config.ValidateDepartmentTag())
}

func TestCollaborationMemberInstructionsWithoutSandbox(t *testing.T) {
	fx, db, _ := skillCenterFixture(t)
	s, agents, _, ctx := collaborationService(t)
	svc := fx.svc
	c, err := svc.RegisterCatalogFromArchive(ctx, 7, skillCenterManifest("1.0"))
	require.NoError(t, err)
	member := types.CollaborationMember{Name: "layout", AgentID: "alpha", SkillNames: []string{c.Name}}
	a := agents.agent
	a.ID = member.AgentID
	a.Config.KBSelectionMode = "none"
	a.Config.SkillsSelectionMode = "selected"
	a.Config.SelectedSkills = []string{c.Name}
	grant := SkillGrantBatch{Action: "grant", AgentIDs: []string{a.ID}, Skills: []SkillGrantItem{{c.ID, c.BundleSHA256}}}
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, grant))
	session := &sessionService{cfg: &config.Config{}, tenantSkillRepo: svc.skills}
	s.Bind(session)
	host := &types.CustomAgent{ID: "lead", TenantID: 7, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, SkillsSelectionMode: "none"}}
	agents.lead = host
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: host, ModelID: "chat"})
	_, err = s.snapshotMember(ctx, &types.AgentConfig{}, nil, member)
	require.Error(t, err, "legacy member receives no new independent permission")
	yes := true
	a.Config.AllowAsSubagent = &yes
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id=?", a.ID).Update("config", a.Config).Error)
	_, err = s.snapshotMember(ctx, &types.AgentConfig{}, nil, member)
	require.Error(t, err, "a model-supplied agent ID is not a member grant")
	host.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{member}}
	raw, err := s.snapshotMember(ctx, &types.AgentConfig{}, nil, member)
	require.NoError(t, err)
	require.NotContains(t, raw, "Use plain language")
	var pinned delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &pinned))
	cfg := &types.AgentConfig{SkillsEnabled: true}
	require.NoError(t, session.applyDelegatedLimits(ctx, &pinned, cfg))
	require.False(t, cfg.SkillsEnabled)
	require.Empty(t, cfg.TenantSkills)
	require.Empty(t, cfg.SandboxConfigID)
	require.True(t, pinned.Limits.SkillRefs[c.Name].Prompt)
	require.Nil(t, skills.InstructionSourceFromContext(ctx))
	require.NoError(t, s.recheckMember(ctx, &pinned))
	host.Config.Collaboration.Members[0].SkillNames = []string{}
	require.ErrorIs(t, s.recheckMember(ctx, &pinned), errDelegatedSkill)
	host.Config.Collaboration.Members[0] = member
	// Only a trusted channel admission can bind the same instruction. The
	// child gets neither the parent's prompt capabilities nor shell access.
	ch := newChannelTestTurn(t)
	workers := map[string]channelWorkerGrant{"layout": {}}
	require.NoError(t, s.bindChannelInstructions(ch.ctx, ch.capability, workers))
	require.Empty(t, workers["layout"].prompts)
	ch.capability.MemberPrompts = func(string) (string, []string) { return a.ID, []string{c.Name} }
	require.Error(t, s.bindChannelInstructions(ctx, ch.capability, workers))
	require.Error(t, s.bindChannelInstructions(types.WithCollaborationQuery(ch.ctx, "不要使用技能"), ch.capability, workers))
	require.NoError(t, s.bindChannelInstructions(ch.ctx, ch.capability, workers))
	w := workers["layout"]
	require.Equal(t, pinned.Limits.SkillRefs, w.prompts)
	require.NoError(t, s.checkChannelInstructions(ch.ctx, w))
	for _, base := range []context.Context{ctx, ch.ctx} {
		turn, err := session.memberInstructions(base, 7, a.ID, pinned.Limits.SkillRefs)
		require.NoError(t, err)
		registry := tools.NewToolRegistry()
		manager, err := (&agentService{}).initializeSkillsManager(turn, "worker", cfg, registry)
		require.NoError(t, err)
		skill, err := manager.LoadSkill(turn, c.Name)
		require.NoError(t, err)
		require.Contains(t, skill.Instructions, "Use plain language 1.0")
		require.ElementsMatch(t, []string{tools.ToolReadFile}, registry.ListTools())
		_, err = manager.LoadSkill(turn, "unapproved")
		require.Error(t, err)
	}
	grant.Action = "revoke"
	require.NoError(t, svc.ChangeSkillGrants(ctx, 7, grant))
	require.ErrorIs(t, s.recheckMember(ctx, &pinned), errDelegatedSkill)
	require.ErrorIs(t, s.checkChannelInstructions(ch.ctx, w), errDelegatedSkill)
	_, err = session.memberInstructions(ctx, 7, a.ID, pinned.Limits.SkillRefs)
	require.ErrorIs(t, err, errDelegatedSkill)
	require.Empty(t, fx.sessionCalls)
}
