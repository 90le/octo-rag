package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCollaborationOffSkipsParentAndRequiredCannotSilentlyDowngrade(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	for _, tc := range []struct {
		mode   string
		shared bool
		fail   bool
	}{
		{types.CollaborationModeOff, false, false},
		{types.CollaborationModeAuto, true, false},
		{types.CollaborationModeRequired, true, true},
	} {
		cfg := &types.AgentConfig{
			Collaboration:       &types.CollaborationConfig{Mode: tc.mode},
			SharedAgentReadOnly: tc.shared,
		}
		engine, registry := &agent.AgentEngine{}, tools.NewToolRegistry()
		err := s.attach(ctx, engine, registry, cfg, "parent", "turn")
		if tc.fail {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		require.False(t, engine.HasCollaboration())
		require.Empty(t, registry.ListTools())
	}
	var count int64
	require.NoError(t, s.db.Model(&collaboration.Record{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestCollaborationLegacyFollowupRespectsCurrentTurnGrants(t *testing.T) {
	for _, tc := range []struct {
		name   string
		narrow func(*types.AgentConfig)
		want   int
	}{
		{"unchanged", func(*types.AgentConfig) {}, 1},
		{"different_document", func(c *types.AgentConfig) { c.SearchTargets[0].KnowledgeIDs = []string{"new"} }, 0},
		{"different_tag", func(c *types.AgentConfig) { c.SearchTargets[0].TagIDs = []string{"new"} }, 0},
		{"skills_off", func(c *types.AgentConfig) { c.SkillsEnabled = false }, 0},
		{"different_sandbox", func(c *types.AgentConfig) { c.SandboxConfigID = "other" }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, agents, _, ctx := collaborationService(t)
			ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "model"})
			first := teamParentScope()
			first.Collaboration = nil
			scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "previous"}
			b, err := s.Runtime.AcquireParent(ctx, scope)
			require.NoError(t, err)
			raw, err := s.snapshotMember(ctx, first, nil, types.CollaborationMember{Name: "reader"})
			require.NoError(t, err)
			_, err = s.Runtime.Spawn(b.Context(ctx), scope, "id", "reader", "", raw, "read")
			require.NoError(t, err)
			require.NoError(t, s.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
				g.Status = "completed"
				g.Members[0].Runs[0].State = "succeeded"
				return nil
			}))
			next := teamParentScope()
			next.Collaboration = nil
			tc.narrow(next)
			require.NoError(t, s.attach(ctx, &agent.AgentEngine{}, tools.NewToolRegistry(), next, scope.SessionID, "next"))
			old, err := s.Runtime.Store.Read(ctx, scope)
			require.NoError(t, err)
			require.Len(t, old.Members, 1, "the old transcript remains available")
			scope.ID = "next"
			group, err := s.Runtime.Store.Read(ctx, scope)
			require.NoError(t, err)
			require.Len(t, group.Members, tc.want)
		})
	}
}

func TestCollaborationRequiredDispatchesOnceBeforeAnyModelToolAndReportsUsage(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "model"})
	ctx = types.WithCollaborationQuery(ctx, "compare the documents")
	cfg := &types.AgentConfig{Collaboration: &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, MaxConcurrency: 2, TimeoutSeconds: 90,
	}}
	engine := &agent.AgentEngine{}
	require.NoError(t, s.attach(ctx, engine, tools.NewToolRegistry(), cfg, "parent", "turn"))
	require.True(t, engine.HasCollaboration())
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"}
	g, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.NotNil(t, g.Config)
	require.Equal(t, 2, g.Config.MaxConcurrency)
	require.Equal(t, 90, g.Config.TimeoutSeconds)
	require.Len(t, g.Members, 2)
	require.NotEqual(t, g.Members[0].Runs[0].Query, g.Members[1].Runs[0].Query)
	for _, member := range g.Members {
		require.Equal(t, "queued", member.Runs[0].State)
		require.Contains(t, member.Runs[0].Query, "compare the documents")
		var saved delegatedConfig
		require.NoError(t, json.Unmarshal([]byte(member.ConfigJSON), &saved))
		require.NotNil(t, saved.Inherited)
		require.Nil(t, saved.Inherited.Config.Collaboration)
		require.Nil(t, saved.Agent.Config.Collaboration)
	}
	// An approval or scheduler resume keeps the pinned plan. No new resolver
	// is needed to repeat an already committed admission.
	parent := &collaboration.Binding{Runtime: s.Runtime, Scope: scope, ParentOwner: g.ParentOwner}
	resumed := &types.AgentConfig{Collaboration: g.Config.Clone()}
	resumed.Collaboration.Members = append(resumed.Collaboration.Members, types.CollaborationMember{Name: "extra"})
	require.NoError(t, configureCollaboration(ctx, parent, resumed, "changed question", false, nil))
	require.Equal(t, g.Config, resumed.Collaboration)
	started, release := make(chan string, 2), make(chan struct{})
	s.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		if req.SummaryModelID != "model" || req.CustomAgent.Config.Collaboration != nil {
			return errors.New("wrong model or recursive team")
		}
		started <- req.Session.ID
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return bus.Emit(ctx, event.Event{
			Type: event.EventAgentComplete,
			Data: event.AgentCompleteData{
				FinalAnswer: "checked", ModelID: "actual-model",
				Usage: &types.TokenUsage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10},
			},
		})
	}})
	s.Runtime.Poll = 5 * time.Millisecond
	s.Runtime.Start(ctx)
	t.Cleanup(func() { stopCollaborationTestRuntime(t, s.Runtime) })
	var sessions []string
	for range 2 {
		select {
		case id := <-started:
			sessions = append(sessions, id)
		case <-time.After(5 * time.Second):
			t.Fatal("required workers did not execute in parallel")
		}
	}
	close(release)
	require.NotEqual(t, sessions[0], sessions[1])
	require.Eventually(t, func() bool {
		group, err := s.Runtime.Store.Read(ctx, scope)
		return err == nil && len(group.Members) == 2 &&
			group.Members[0].Runs[0].State == "succeeded" && group.Members[1].Runs[0].State == "succeeded"
	}, 5*time.Second, 10*time.Millisecond)
	g, err = s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	for i, task := range g.StatusViewForAdmin().Tasks {
		require.Equal(t, "actual-model", g.Members[i].Runs[0].Result.ModelID)
		require.Equal(t, &collaboration.Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10}, task.Usage)
		require.Nil(t, g.StatusView().Tasks[i].Usage)
	}
	events, err := parent.BeforeFinish(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, events, "the parent must consume child outcomes before finalization")
}

func TestDelegatedUsageDoesNotQuoteUnreportedCalibration(t *testing.T) {
	require.Nil(t, delegatedUsage(nil))
	require.Nil(t, delegatedUsage(&types.TokenUsage{ContextTokenScale: 1.4}))
	require.Equal(t, &collaboration.Usage{TotalTokens: 17}, delegatedUsage(&types.TokenUsage{TotalTokens: 17}))
}

func TestCollaborationRecoveryDoesNotReinstateRemovedGrants(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"}
	b, err := s.Runtime.AcquireParent(ctx, scope)
	require.NoError(t, err)
	policy := &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 3, TimeoutSeconds: 300,
		Members: []types.CollaborationMember{{Name: "reader", KnowledgeBaseIDs: []string{"docs"}}},
	}
	require.NoError(t, s.Runtime.Configure(ctx, scope, b.ParentOwner, policy))
	limited := &types.AgentConfig{Collaboration: policy.Clone()}
	limited.Collaboration.MaxConcurrency, limited.Collaboration.TimeoutSeconds = 1, 30
	require.NoError(t, configureCollaboration(ctx, b, limited, "resume", false, nil))
	require.Equal(t, 1, limited.Collaboration.MaxConcurrency)
	require.Equal(t, 30, limited.Collaboration.TimeoutSeconds)
	for _, edit := range []func(*types.CollaborationConfig){
		func(c *types.CollaborationConfig) { c.Members = nil },
		func(c *types.CollaborationConfig) { c.Members[0].KnowledgeBaseIDs = []string{} },
		func(c *types.CollaborationConfig) { c.Members[0].SkillNames = []string{} },
		func(c *types.CollaborationConfig) { c.Members[0].AgentID = "different" },
	} {
		changed := &types.AgentConfig{Collaboration: policy.Clone()}
		edit(changed.Collaboration)
		require.Error(t, configureCollaboration(ctx, b, changed, "resume", false, nil))
	}
	off := &types.AgentConfig{Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeOff}}
	registry := tools.NewToolRegistry()
	err = s.attach(collaboration.WithBinding(ctx, b), &agent.AgentEngine{}, registry, off, "parent", "turn")
	require.Error(t, err)
	require.Empty(t, registry.ListTools())
}

func TestCollaborationRequiredRejectsInvalidMemberBeforeEnqueue(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "model"})
	ctx = types.WithCollaborationQuery(ctx, "question")
	cfg := &types.AgentConfig{Collaboration: &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired,
		Members: []types.CollaborationMember{
			{Name: "allowed"},
			{Name: "outside", KnowledgeBaseIDs: []string{"not-granted"}},
		},
	}}
	err := s.attach(ctx, &agent.AgentEngine{}, tools.NewToolRegistry(), cfg, "parent", "turn")
	require.ErrorContains(t, err, "outside")
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"}
	g, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Empty(t, g.Members)
	require.NotEqual(t, "active", g.Status, "failed parent must release its lease")
}

func TestCollaborationAutoUsesOnlyConfiguredMembersWhenCalled(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "model"})
	registry := tools.NewToolRegistry()
	cfg := &types.AgentConfig{Collaboration: &types.CollaborationConfig{
		Mode:    types.CollaborationModeAuto,
		Members: []types.CollaborationMember{{Name: "review", AgentID: "a", Role: "check", SkillNames: []string{}}},
	}}
	require.NoError(t, s.attach(ctx, &agent.AgentEngine{}, registry, cfg, "parent", "turn"))
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"}
	g, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Empty(t, g.Members, "auto waits for the model to delegate")
	call := tools.WithToolExecContext(ctx, &tools.ToolExecContext{AssistantMessageID: "turn", ToolCallID: "1"})
	blocked, err := registry.ExecuteTool(call, "spawn_agent", json.RawMessage(`{"task_name":"free","message":"go"}`))
	require.NoError(t, err)
	require.False(t, blocked.Success)
	started, err := registry.ExecuteTool(call, "spawn_agent", json.RawMessage(`{"task_name":"review","message":"go"}`))
	require.NoError(t, err)
	require.True(t, started.Success, "%+v", started)
	g, err = s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Len(t, g.Members, 1)
	require.Equal(t, "a", g.Members[0].AgentID)
	require.Equal(t, "check\n\ngo", g.Members[0].Runs[0].Query)
	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(g.Members[0].ConfigJSON), &saved))
	require.Nil(t, saved.Inherited)
	require.NotNil(t, saved.Limits)
	require.Equal(t, []string{}, saved.Limits.SkillNames)
}

func TestT0435SimpleRequestStaysDirectWhileRequiredAndOffRemainBound(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "model"})

	// Auto is on-demand: attaching exposes tools but creates no virtual members
	// for a simple request, which can finish directly.
	simpleRegistry := tools.NewToolRegistry()
	simpleCfg := &types.AgentConfig{Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeAuto}}
	require.NoError(t, s.attach(ctx, &agent.AgentEngine{}, simpleRegistry, simpleCfg, "simple-parent", "simple-turn"))
	simpleScope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "simple-parent", ID: "simple-turn"}
	group, err := s.Runtime.Store.Read(ctx, simpleScope)
	require.NoError(t, err)
	require.Empty(t, group.Members, "a simple request must not create a worker")
	finished, err := s.Runtime.Finish(ctx, simpleScope, group.NextSequence)
	require.NoError(t, err)
	require.True(t, finished)

	// Off still disables delegation entirely.
	offRegistry := tools.NewToolRegistry()
	offCfg := &types.AgentConfig{Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeOff}}
	require.NoError(t, s.attach(ctx, &agent.AgentEngine{}, offRegistry, offCfg, "off-parent", "off-turn"))
	require.Empty(t, offRegistry.ListTools())

	// Required keeps its existing mandatory dispatch behavior.
	requiredCtx := types.WithCollaborationQuery(ctx, "compare two authorized reports")
	requiredRegistry := tools.NewToolRegistry()
	requiredCfg := &types.AgentConfig{Collaboration: &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, MaxConcurrency: 2,
	}}
	require.NoError(t, s.attach(requiredCtx, &agent.AgentEngine{}, requiredRegistry, requiredCfg, "required-parent", "required-turn"))
	requiredScope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "required-parent", ID: "required-turn"}
	requiredGroup, err := s.Runtime.Store.Read(requiredCtx, requiredScope)
	require.NoError(t, err)
	require.Len(t, requiredGroup.Members, 2)
	require.Equal(t, types.CollaborationModeRequired, requiredGroup.Config.Mode)
}

func TestCollaborationInheritedChildDefaultsSufficientMaxIterations(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: agents.agent, ModelID: "default"})

	// When parent omits MaxIterations (0), inherited child must get >= 30 rather
	// than letting ValidateConfig clamp 0 -> 5 or a low cap.
	parent := teamParentScope()
	parent.MaxIterations = 0
	raw, err := s.snapshotMember(ctx, parent, nil, types.CollaborationMember{Name: "worker"})
	require.NoError(t, err)
	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &saved))
	require.NotNil(t, saved.Inherited)
	require.GreaterOrEqual(t, saved.Inherited.Config.MaxIterations, agent.DefaultAgentMaxIterations)

	// Explicit UnlimitedMaxIterations (-1) is preserved.
	parent.MaxIterations = types.UnlimitedMaxIterations
	rawUnlimited, err := s.snapshotMember(ctx, parent, nil, types.CollaborationMember{Name: "worker"})
	require.NoError(t, err)
	var savedUnlimited delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(rawUnlimited), &savedUnlimited))
	require.Equal(t, types.UnlimitedMaxIterations, savedUnlimited.Inherited.Config.MaxIterations)

	// Template child with unset MaxIterations (0) also defaults to >= 30.
	agents.agent.Config.MaxIterations = 0
	rawTpl, err := s.snapshotMember(ctx, parent, nil, types.CollaborationMember{Name: "tpl", AgentID: "a", SkillNames: []string{}, KnowledgeBaseIDs: []string{}})
	require.NoError(t, err)
	var savedTpl delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(rawTpl), &savedTpl))
	require.GreaterOrEqual(t, savedTpl.Agent.Config.MaxIterations, agent.DefaultAgentMaxIterations)
}

func TestCollaborationChildFailureSynthesizesPartialSummary(t *testing.T) {
	// Zero-step / zero-reference startup failures preserve cause.Error() verbatim.
	require.Equal(t, "executor unavailable", summarizePartialChildOutcome(nil, errors.New("executor unavailable")))
	require.Equal(t, "executor unavailable", summarizePartialChildOutcome(&types.Message{}, errors.New("executor unavailable")))

	answer := &types.Message{
		AgentSteps: []types.AgentStep{
			{
				Iteration: 1,
				Thought:   "已核对产品手册第3章，基础指标口径一致。",
				ToolCalls: []types.ToolCall{
					{Name: "search_knowledge", Result: &types.ToolResult{Success: true}},
				},
			},
		},
		KnowledgeReferences: []*types.SearchResult{
			{KnowledgeID: "doc-1", KnowledgeTitle: "产品口径白皮书"},
		},
	}
	summary := summarizePartialChildOutcome(answer, errors.New("parent iteration budget exhausted"))
	require.NotEmpty(t, summary)
	require.Contains(t, summary, "已执行 1 轮（1 次工具调用）")
	require.Contains(t, summary, "已核对产品手册第3章")
	require.Contains(t, summary, "产品口径白皮书")
	require.Contains(t, summary, "parent iteration budget exhausted")
}
