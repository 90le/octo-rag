package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

type channelTestSecret struct{}

type channelTestTurn struct {
	webCtx     context.Context
	service    *AgentCollaboration
	ctx        context.Context
	cfg        *types.AgentConfig
	capability *types.ChannelCollaboration
	scope      collaboration.Scope
	control    types.ChannelCollaborationControl
	revoked    atomic.Bool
	mu         sync.Mutex
	progress   []types.ChannelCollaborationStatus
}

func newChannelTestTurn(t *testing.T) *channelTestTurn {
	t.Helper()
	s, agents, _, webCtx := collaborationService(t)
	s.Runtime.Store.OnStatus = s.publishStatus
	f := &channelTestTurn{service: s, webCtx: webCtx}
	f.capability = &types.ChannelCollaboration{
		TenantID: 7, Platform: "native", ChannelID: "channel", AccountID: "bot",
		SenderID: "sender", ChatID: "room", ThreadID: "thread", ScopeID: "subarea",
		SessionID: "parent", Bind: func(c types.ChannelCollaborationControl) { f.control = c },
		Reauthorize: func(context.Context) error {
			if f.revoked.Load() {
				return errors.New("private internal reason")
			}
			return nil
		},
		RoleLabel: func(name string) string {
			if name == "research" {
				return "Research"
			}
			return ""
		},
		Progress: func(status types.ChannelCollaborationStatus) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.progress = append(f.progress, status)
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ctx = context.WithValue(ctx, types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "system-7")
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
	ctx = context.WithValue(ctx, channelTestSecret{}, "private delivery handle")
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "7:channel:native:sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb", "other"})
	ctx = types.WithChannelCollaboration(ctx, f.capability)
	ctx = types.WithCollaborationQuery(ctx, "compare two reports")
	f.ctx = context.WithValue(ctx, childSourceKey{}, childSource{
		Agent: agents.agent, ModelID: "chat", SandboxConfigID: "parent-pin",
	})
	f.cfg = &types.AgentConfig{
		SharedAgentReadOnly: true, SystemPrompt: "private system prompt",
		KnowledgeBases: []string{"kb", "other"}, SandboxConfigID: "parent-pin", WritableKBIDs: []string{"kb"},
		MCPSelectionMode: "all", MCPServices: []string{"parent-mcp"}, SkillsEnabled: true, WebSearchEnabled: true,
		SearchTargets: types.SearchTargets{
			{
				KnowledgeBaseID: "kb", TenantID: 7, Type: types.SearchTargetTypeKnowledge,
				KnowledgeIDs: []string{"document"}, ScopeTagIDs: []string{"tag"},
			},
			{KnowledgeBaseID: "other", TenantID: 7, Type: types.SearchTargetTypeKnowledgeBase},
		},
		Collaboration: &types.CollaborationConfig{
			Mode: types.CollaborationModeRequired,
			Members: []types.CollaborationMember{
				{Name: "research", Role: "private research instructions", KnowledgeBaseIDs: []string{"kb"}},
				{Name: "review", Role: "private review", KnowledgeBaseIDs: []string{}},
			},
		},
	}
	scope, err := channelCollaborationScope(f.ctx, f.capability, "parent", "message")
	require.NoError(t, err)
	f.scope = scope
	return f
}

func (f *channelTestTurn) attach(t *testing.T) *channelCollaborationTurn {
	return f.attachWithContext(f.ctx, t)
}

func (f *channelTestTurn) attachWithContext(ctx context.Context, t *testing.T) *channelCollaborationTurn {
	t.Helper()
	registry := tools.NewToolRegistry()
	registry.RegisterTool(tools.NewTodoWriteTool())
	registry.RegisterTool(tools.NewReadFileTool(nil))
	engine := &agent.AgentEngine{}
	require.NoError(t, f.service.attach(ctx, engine, registry, f.cfg, "parent", "message"))
	require.True(t, engine.HasCollaboration())
	require.Contains(t, registry.ListTools(), "spawn_agent")
	turn := f.service.channelTurn(f.scope)
	require.NotNil(t, turn)
	t.Cleanup(func() { turn.parent.End(false) })
	return turn
}

func (f *channelTestTurn) group(t *testing.T) *collaboration.Group {
	t.Helper()
	group, err := f.service.Runtime.Store.Read(f.ctx, f.scope)
	require.NoError(t, err)
	return group
}

func TestChannelCollaborationOriginAndPolicy(t *testing.T) {
	f := newChannelTestTurn(t)
	require.NotContains(t, f.scope.UserID, "sender")
	require.True(t, isChannelCollaborationScope(f.scope))
	for _, mutate := range []func(*types.ChannelCollaboration){
		func(c *types.ChannelCollaboration) { c.ScopeID = "different" },
		func(c *types.ChannelCollaboration) { c.ThreadID = "different" },
		func(c *types.ChannelCollaboration) { c.ChatID = "" },
		func(c *types.ChannelCollaboration) { c.AccountID = "different" },
	} {
		c := *f.capability
		mutate(&c)
		scope, err := channelCollaborationScope(f.ctx, &c, "parent", "message")
		require.NoError(t, err)
		require.NotEqual(t, f.scope.UserID, scope.UserID)
	}
	for _, mutate := range []func(*types.ChannelCollaboration){
		func(c *types.ChannelCollaboration) { c.SessionID = "different" },
		func(c *types.ChannelCollaboration) { c.ChannelID = "different" },
		func(c *types.ChannelCollaboration) { c.TenantID++ },
		func(c *types.ChannelCollaboration) { c.SenderID = "other" },
		func(c *types.ChannelCollaboration) { c.Platform = "other" },
		func(c *types.ChannelCollaboration) { c.Reauthorize = nil },
	} {
		c := *f.capability
		mutate(&c)
		_, err := channelCollaborationScope(f.ctx, &c, "parent", "message")
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
	for _, ctx := range []context.Context{
		types.WithPrincipal(f.ctx, types.Principal{Type: types.PrincipalWebUser, ID: "sender"}),
		types.WithPrincipalAuthSource(f.ctx, "web"),
		context.WithValue(f.ctx, types.UserIDContextKey, "administrator"),
	} {
		require.ErrorIs(t, f.service.attach(ctx, &agent.AgentEngine{}, tools.NewToolRegistry(),
			f.cfg, "parent", "message"), collaboration.ErrScope)
	}
	for _, m := range []types.CollaborationMember{
		{Name: "research", KnowledgeBaseIDs: []string{"unscoped"}},
		{Name: "research", SkillNames: []string{"parent-skill"}},
		{Name: "research", AgentID: "other"},
		{Name: "research", ModelID: "other"},
	} {
		f.cfg.Collaboration.Members[0] = m
		_, err := channelWorkerGrants(f.ctx, f.cfg, nil)
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
	engine := &agent.AgentEngine{}
	noAdapter := types.WithChannelCollaboration(f.ctx, nil)
	require.NoError(t, f.service.attach(noAdapter, engine, tools.NewToolRegistry(), f.cfg, "parent", "message"))
	require.False(t, engine.HasCollaboration())
	f.cfg.Collaboration.Mode = types.CollaborationModeOff
	require.NoError(t, f.service.attach(f.ctx, engine, tools.NewToolRegistry(), f.cfg, "parent", "message"))
	require.False(t, engine.HasCollaboration())
	require.Nil(t, f.service.channelTurn(f.scope))
	_, err := f.service.Runtime.Store.Read(f.ctx, f.scope)
	require.ErrorIs(t, err, collaboration.ErrScope)
}

func TestChannelCollaborationScopeCanonicalizesSubareaTracks(t *testing.T) {
	ctx := context.Background()
	ctx = context.WithValue(ctx, types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "system-7")
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "7:channel:octo:sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	base := types.ChannelCollaboration{
		TenantID: 7, Platform: "octo", ChannelID: "channel", AccountID: "bot",
		SenderID: "sender", ChatID: "room", ScopeID: "subarea", SessionID: "parent",
		Reauthorize: func(context.Context) error { return nil },
	}
	canonical := func(c types.ChannelCollaboration) collaboration.Scope {
		scope, err := channelCollaborationScope(ctx, &c, "parent", "message")
		require.NoError(t, err)
		return scope
	}
	extraOnly := base
	extraOnly.SubareaID, extraOnly.ThreadID = "thread", ""
	threadOnly := base
	threadOnly.SubareaID, threadOnly.ThreadID = "thread", "thread"
	dual := base
	dual.SubareaID, dual.ThreadID = "thread", "thread"
	require.Equal(t, canonical(threadOnly), canonical(extraOnly))
	require.Equal(t, canonical(threadOnly), canonical(dual))

	rawLegacy := base
	rawLegacy.ThreadID = ""
	legacy, ok, err := channelCollaborationLegacyScope(ctx, &extraOnly, "parent", "message")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, canonical(rawLegacy), legacy)
	require.NotEqual(t, canonical(extraOnly), legacy)
	threadLegacy, ok, err := channelCollaborationLegacyScope(ctx, &threadOnly, "parent", "message")
	require.NoError(t, err)
	require.True(t, ok, "thread-only must still find a legacy Extra-only checkpoint")
	require.Equal(t, canonical(rawLegacy), threadLegacy)

	sibling := extraOnly
	sibling.SubareaID = "thread-sibling"
	require.NotEqual(t, canonical(extraOnly), canonical(sibling))
	mainGroup := extraOnly
	mainGroup.SubareaID = ""
	require.NotEqual(t, canonical(extraOnly), canonical(mainGroup))
}

func TestChannelCollaborationLocalGrantsAndControl(t *testing.T) {
	f := newChannelTestTurn(t)
	turn := f.attach(t)
	group := f.group(t)
	require.True(t, f.service.Runtime.IsLocal(group))
	require.Equal(t, 4, group.Config.MaxConcurrency)
	require.Equal(t, 0, group.Config.TimeoutSeconds, "IM default follows unlimited team duration")
	require.Len(t, group.Members, 2)
	grant, ok := turn.worker("research", "")
	require.True(t, ok)
	_, ok = turn.worker("research", "another-agent")
	require.False(t, ok)
	_, ok = turn.worker("unplanned", "")
	require.False(t, ok)
	f.cfg.SearchTargets[0].KnowledgeIDs[0] = "mutated"
	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(grant.snapshot), &saved))
	require.Equal(t, []string{"document"}, saved.Inherited.SearchTargets[0].KnowledgeIDs)
	require.Equal(t, []string{"tag"}, saved.Inherited.SearchTargets[0].ScopeTagIDs)
	require.Equal(t, []string{"kb"}, saved.Inherited.Config.KnowledgeBases)
	require.Equal(t, []string{tools.ToolTodoWrite}, grant.tools)
	require.False(t, saved.Inherited.Config.SkillsEnabled)
	require.False(t, saved.Inherited.Config.WebSearchEnabled)
	require.Equal(t, "none", saved.Inherited.Config.MCPSelectionMode)
	require.Empty(t, saved.Inherited.Config.SandboxConfigID)
	require.Empty(t, saved.Inherited.WritableKBIDs)
	payload, err := json.Marshal(group)
	require.NoError(t, err)
	for _, value := range []string{"private system prompt", "parent-pin", "parent-mcp", "private delivery handle"} {
		require.NotContains(t, string(payload), value)
	}
	// A process reopening the same database cannot claim local work.
	other := collaboration.New(f.service.Runtime.Store, nil)
	other.Tick(f.ctx)
	require.Equal(t, "queued", f.group(t).Members[0].Runs[0].State)
	require.ErrorIs(t, f.service.attach(f.ctx, &agent.AgentEngine{}, tools.NewToolRegistry(),
		f.cfg, "parent", "message"), collaboration.ErrConflict)
	for range 2 {
		require.NoError(t, f.control.Supplement(f.ctx, "native:123", "consider timing"))
	}
	group = f.group(t)
	require.Len(t, group.Events, 1)
	require.Equal(t, "supplement", group.Events[0].Kind)
	require.Equal(t, "consider timing", group.Events[0].Content)
	require.Empty(t, group.Members[0].Mail)
	require.Empty(t, group.Members[1].Mail)
	require.NoError(t, f.control.Stop(f.ctx))
	require.Equal(t, "cancelled", f.group(t).Status)
	require.Error(t, f.control.Supplement(f.ctx, "native:124", "late"))
	turn.parent.End(false)
	_, retained := f.service.channelTurns.Load(f.scope)
	require.False(t, retained)
	_, handled, err := f.service.runChannel(f.ctx, collaboration.Work{Scope: f.scope})
	require.True(t, handled)
	require.ErrorIs(t, err, collaboration.ErrScope)
	require.True(t, f.service.publishChannelStatus(f.ctx, group))
	require.False(t, f.service.publishChannelStatus(f.ctx, &collaboration.Group{}))
}

type channelWorkerObservation struct {
	ctx      context.Context
	req      *types.QARequest
	registry *tools.ToolRegistry
	err      error
}

func (f *channelTestTurn) observe(ctx context.Context, req *types.QARequest) channelWorkerObservation {
	ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: req.CustomAgent, ModelID: req.SummaryModelID})
	toolsForWorker := tools.NewToolRegistry()
	toolsForWorker.RegisterTool(tools.NewTodoWriteTool())
	toolsForWorker.RegisterTool(tools.NewReadFileTool(nil))
	saved, err := inheritedConfigFromBinding(ctx)
	if err != nil || saved == nil {
		return channelWorkerObservation{err: collaboration.ErrScope}
	}
	cfg := saved.Inherited.Config
	cfg.SearchTargets = saved.Inherited.SearchTargets
	cfg.AssistantAccess = saved.Access
	err = f.service.attach(ctx, &agent.AgentEngine{}, toolsForWorker, types.RestrictIMAgentConfig(ctx, &cfg),
		req.Session.ID, req.AssistantMessageID)
	return channelWorkerObservation{ctx: ctx, req: req, registry: toolsForWorker, err: err}
}

func receiveChannelWorker(t *testing.T, workers <-chan channelWorkerObservation) channelWorkerObservation {
	t.Helper()
	select {
	case worker := <-workers:
		require.NoError(t, worker.err)
		return worker
	case <-time.After(5 * time.Second):
		t.Fatal("worker never entered the authorized session executor")
		return channelWorkerObservation{}
	}
}

func TestChannelCollaborationPrivateExecution(t *testing.T) {
	f := newChannelTestTurn(t)
	f.capability.ReportAttachments = func(name string) types.MessageAttachments {
		if name != "research" {
			return nil
		}
		return types.MessageAttachments{{
			FileName: "report.txt", Content: "inline source text", Outline: "private outline",
		}}
	}
	f.ctx = types.WithChannelCollaboration(f.ctx, f.capability)
	workers := make(chan channelWorkerObservation, 2)
	release := make(chan struct{})
	f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		observation := f.observe(ctx, req)
		workers <- observation
		if observation.err != nil {
			return observation.err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
		}
		if err := bus.Emit(ctx, event.Event{Type: event.EventAgentToolCall, Data: event.AgentToolCallData{
			ToolName: tools.ToolTodoWrite, ToolCallID: "private-call", Hint: "private argument", Iteration: 1,
		}}); err != nil {
			return err
		}
		return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
			FinalAnswer: "private child answer",
			Usage:       &types.TokenUsage{PromptTokens: 8, CompletionTokens: 5, TotalTokens: 13},
			KnowledgeRefs: []any{
				&types.SearchResult{KnowledgeBaseID: "kb", KnowledgeID: "document", ChunkIndex: 5},
				&types.SearchResult{KnowledgeBaseID: "kb", KnowledgeID: "wrong-document"},
				&types.SearchResult{KnowledgeBaseID: "other", KnowledgeID: "other-document"},
			},
		}})
	}})
	turn := f.attach(t)
	f.service.Runtime.Tick(f.ctx)
	// Both assignments must enter the executor before either returns.
	for range 2 {
		got := receiveChannelWorker(t, workers)
		p, ok := types.PrincipalFromContext(got.ctx)
		require.True(t, ok)
		require.Equal(t, types.PrincipalIMUser, p.Type)
		require.Equal(t, "7:channel:native:sender", p.ID)
		require.Equal(t, types.AuthSourceIM, types.PrincipalAuthSourceFromContext(got.ctx))
		require.Nil(t, types.ChannelCollaborationFromContext(got.ctx))
		require.Nil(t, got.ctx.Value(channelTestSecret{}))
		require.True(t, types.HasIMKnowledgeScope(got.ctx))
		require.False(t, types.IMKnowledgeScopeAllows(got.ctx, "other"))
		b := collaboration.FromContext(got.ctx)
		require.NotNil(t, b)
		require.Equal(t, b.Child.Member.Name == "research", types.IMKnowledgeScopeAllows(got.ctx, "kb"))
		if b.Child.Member.Name == "research" {
			require.Len(t, got.req.Attachments, 1)
			require.Equal(t, "inline source text", got.req.Attachments[0].Content)
			require.Empty(t, got.req.Attachments[0].Outline)
		} else {
			require.Empty(t, got.req.Attachments)
		}
		require.NotEqual(t, f.scope.SessionID, got.req.Session.ID)
		require.Equal(t, types.SessionKindAgentDelegated, got.req.Session.Kind)
		require.True(t, got.req.SharedAgentReadOnly)
		require.Equal(t, types.AssistantAccessReadOnly, got.req.AssistantAccess)
		require.Equal(t, types.RunModeUnattended, got.req.Mode)
		require.ElementsMatch(t, []string{tools.ToolTodoWrite, "send_message"}, got.registry.ListTools())
		require.Empty(t, got.req.GrantSessionID)
		require.False(t, got.req.WebSearchEnabled)
		require.False(t, got.req.Suspendable)
	}
	close(release)
	require.Eventually(t, func() bool {
		group, err := f.service.Runtime.Store.Read(f.ctx, f.scope)
		return err == nil && len(group.Events) == 2
	}, 5*time.Second, 10*time.Millisecond)
	group := f.group(t)
	row, err := json.Marshal(group)
	require.NoError(t, err)
	require.NotContains(t, string(row), "inline source text")
	for _, m := range group.Members {
		require.Equal(t, "succeeded", m.Runs[0].State)
		require.Equal(t, 13, m.Runs[0].Result.Usage.TotalTokens)
		require.Equal(t, "chat", m.Runs[0].Result.ModelID)
		if m.Name == "research" {
			require.Contains(t, m.Runs[0].Result.Evidence, "document")
			require.NotContains(t, m.Runs[0].Result.Evidence, "wrong-document")
			require.NotContains(t, m.Runs[0].Result.Evidence, "other-document")
		} else {
			require.Empty(t, m.Runs[0].Result.Evidence)
		}
	}
	events, err := turn.parent.Poll(f.ctx)
	require.NoError(t, err)
	require.Len(t, events, 2)
	for _, e := range events {
		require.Contains(t, e.Content, "private child answer")
	}
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range f.progress {
			if p.Revision == group.Revision {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	f.mu.Lock()
	updates := append([]types.ChannelCollaborationStatus(nil), f.progress...)
	f.mu.Unlock()
	require.GreaterOrEqual(t, len(updates), 3)
	for _, p := range updates {
		require.Equal(t, "message", p.GroupID)
		for _, task := range p.Tasks {
			if task.Status == "succeeded" {
				require.True(t, task.Started)
			}
		}
	}
	payload, err := json.Marshal(updates)
	require.NoError(t, err)
	require.Contains(t, string(payload), "tool_running")
	for _, text := range []string{"private", "review", "document", "TotalTokens", "chat", "ModelID"} {
		require.NotContains(t, string(payload), text)
	}
	// Last status cannot be duplicated or replaced with a late revision.
	f.service.publishChannelStatus(f.ctx, group)
	group.Revision--
	f.service.publishChannelStatus(f.ctx, group)
	f.mu.Lock()
	got := len(f.progress)
	f.mu.Unlock()
	require.Equal(t, len(updates), got)
	events, err = turn.parent.BeforeFinish(f.ctx)
	require.NoError(t, err)
	require.Empty(t, events)
	require.Equal(t, "completed", f.group(t).Status)
}

func TestChannelCollaborationObserverDisconnectKeepsRunningWork(t *testing.T) {
	f := newChannelTestTurn(t)
	observer, disconnect := context.WithCancel(f.ctx)
	f.ctx = observer
	t.Cleanup(disconnect)
	f.cfg.Collaboration.MaxConcurrency = 1
	started := make(chan channelWorkerObservation, 1)
	release := make(chan struct{})
	f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		started <- channelWorkerObservation{ctx: ctx, req: req}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
		}
		return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
			FinalAnswer: "continued after observer disconnect", Usage: &types.TokenUsage{PromptTokens: 2, CompletionTokens: 1, TotalTokens: 3},
		}})
	}})
	f.attach(t)
	f.service.Runtime.Tick(context.Background())
	worker := receiveChannelWorker(t, started)
	disconnect()
	select {
	case <-worker.ctx.Done():
		t.Fatal("observer disconnect cancelled internal worker")
	case <-time.After(40 * time.Millisecond):
	}
	group, err := f.service.Runtime.Store.Read(context.Background(), f.scope)
	require.NoError(t, err)
	require.Equal(t, "active", group.Status)
	require.Equal(t, "running", group.Members[0].Runs[0].State)
	close(release)
	require.Eventually(t, func() bool {
		group, err := f.service.Runtime.Store.Read(context.Background(), f.scope)
		return err == nil && len(group.Events) == 1 && group.Members[0].Runs[0].State == "succeeded"
	}, 5*time.Second, 10*time.Millisecond)
}

func TestChannelCollaborationRevocationAndStop(t *testing.T) {
	for _, op := range []string{"stop", "admin", "revoke"} {
		t.Run(op, func(t *testing.T) {
			f := newChannelTestTurn(t)
			f.cfg.Collaboration.MaxConcurrency = 1
			workers := make(chan channelWorkerObservation, 2)
			f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, _ *event.EventBus) error {
				workers <- f.observe(ctx, req)
				<-ctx.Done()
				return ctx.Err()
			}})
			f.attach(t)
			f.service.Runtime.Tick(f.ctx)
			w := receiveChannelWorker(t, workers)
			require.Equal(t, "queued", f.group(t).Members[1].Runs[0].State)
			switch op {
			case "admin":
				require.NoError(t, f.control.AdminStop(f.ctx))
			case "stop":
				require.NoError(t, f.control.Stop(f.ctx))
			default:
				f.revoked.Store(true)
				_, err := w.registry.ExecuteTool(w.ctx, tools.ToolTodoWrite, json.RawMessage("{}"))
				require.ErrorIs(t, err, collaboration.ErrScope)
			}
			require.Eventually(t, func() bool {
				group, err := f.service.Runtime.Store.Read(f.ctx, f.scope)
				return err == nil && group.Status == "cancelled"
			}, 5*time.Second, 10*time.Millisecond)
			group := f.group(t)
			want := map[string]string{"stop": "user_stop", "admin": "admin_stop", "revoke": "access_changed"}[op]
			require.Equal(t, want, group.StopReason)
			require.NotNil(t, group.FirstIssue)
			require.Equal(t, want, group.FirstIssue.Code)
			require.Equal(t, map[string]string{"stop": "user", "admin": "admin", "revoke": "system"}[op], group.FirstIssue.Actor)
			require.Equal(t, "cancelled", group.Members[0].Runs[0].State)
			require.Equal(t, "cancelled", group.Members[1].Runs[0].State)
			require.False(t, group.Members[0].Runs[0].ToolStarted)
			require.Zero(t, group.Members[1].Runs[0].Attempt)
			require.Empty(t, workers)
		})
	}
}

func TestChannelCollaborationGroupRevocationIsLocalAndSharedWorkersStayReadOnly(t *testing.T) {
	first, second := newChannelTestTurn(t), newChannelTestTurn(t)
	second.service = first.service
	second.capability.ChatID, second.capability.ScopeID = "room-2", "scope-2"
	second.capability.SessionID = "parent-2"
	second.ctx = types.WithChannelCollaboration(second.ctx, second.capability)
	second.ctx = context.WithValue(second.ctx, childSourceKey{}, first.ctx.Value(childSourceKey{}))
	var err error
	second.scope, err = channelCollaborationScope(second.ctx, second.capability, "parent-2", "turn-2")
	require.NoError(t, err)
	s := first.service
	observations := make(chan channelWorkerObservation, 2)
	s.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, _ *event.EventBus) error {
		ctx = context.WithValue(ctx, childSourceKey{}, childSource{Agent: req.CustomAgent, ModelID: req.SummaryModelID})
		saved, err := inheritedConfigFromBinding(ctx)
		if err != nil || saved == nil {
			return collaboration.ErrScope
		}
		registry := tools.NewToolRegistry()
		for _, name := range []string{tools.ToolReadDocument, tools.ToolWriteSandboxFile, "upload_file", "spawn_agent"} {
			registry.RegisterTool(&collaborationWriteTool{BaseTool: tools.NewBaseTool(name, name, nil)})
		}
		cfg := saved.Inherited.Config
		cfg.SearchTargets, cfg.AssistantAccess = saved.Inherited.SearchTargets, saved.Access
		err = s.attach(ctx, &agent.AgentEngine{}, registry, types.RestrictIMAgentConfig(ctx, &cfg),
			req.Session.ID, req.AssistantMessageID)
		observations <- channelWorkerObservation{ctx: ctx, req: req, registry: registry, err: err}
		<-ctx.Done()
		return ctx.Err()
	}})
	parents := map[collaboration.Scope]*tools.ToolRegistry{}
	for _, f := range []*channelTestTurn{first, second} {
		f.cfg.Collaboration.Members = f.cfg.Collaboration.Members[:1]
		registry := tools.NewToolRegistry()
		for _, name := range []string{tools.ToolReadDocument, tools.ToolWriteSandboxFile, "upload_file"} {
			registry.RegisterTool(&collaborationWriteTool{BaseTool: tools.NewBaseTool(name, name, nil)})
		}
		require.NoError(t, s.attach(f.ctx, &agent.AgentEngine{}, registry, f.cfg, f.scope.SessionID, f.scope.ID))
		turn := s.channelTurn(f.scope)
		require.NotNil(t, turn)
		t.Cleanup(func() { turn.parent.End(false) })
		parents[f.scope] = registry
	}
	s.Runtime.Tick(first.ctx)
	workers := map[collaboration.Scope]channelWorkerObservation{}
	for range 2 {
		w := receiveChannelWorker(t, observations)
		workers[collaboration.FromContext(w.ctx).Scope] = w
		require.True(t, w.req.SharedAgentReadOnly)
		require.Nil(t, w.req.CustomAgent.Config.Collaboration)
		require.ElementsMatch(t, []string{tools.ToolReadDocument, "send_message"}, w.registry.ListTools())
		require.False(t, types.IMKnowledgeScopeAllows(w.ctx, "other"))
		_, err = w.registry.ExecuteTool(w.ctx, tools.ToolReadDocument, json.RawMessage("{}"))
		require.NoError(t, err)
	}
	require.Len(t, workers, 2)
	first.revoked.Store(true)
	w := workers[first.scope]
	_, err = w.registry.ExecuteTool(w.ctx, tools.ToolReadDocument, json.RawMessage("{}"))
	require.ErrorIs(t, err, collaboration.ErrScope)
	_, err = parents[first.scope].ExecuteTool(first.ctx, "spawn_agent", json.RawMessage("{}"))
	require.Error(t, err)
	require.ErrorIs(t, first.control.Supplement(first.ctx, "new", "read again"), collaboration.ErrScope)
	require.Nil(t, s.channelTurn(first.scope))
	w = workers[second.scope]
	_, err = w.registry.ExecuteTool(w.ctx, tools.ToolReadDocument, json.RawMessage("{}"))
	require.NoError(t, err)
	require.NoError(t, second.control.Supplement(second.ctx, "new", "read again"))
	require.NoError(t, second.control.Stop(second.ctx))
	require.Eventually(t, func() bool {
		return first.group(t).Status == "cancelled" && second.group(t).Status == "cancelled"
	}, 5*time.Second, 10*time.Millisecond)
}

func TestChannelCollaborationNoCardFailureAndSourceLoss(t *testing.T) {
	f := newChannelTestTurn(t)
	f.capability.Progress = nil
	f.ctx = types.WithChannelCollaboration(f.ctx, f.capability)
	parent, cancel := context.WithCancel(f.ctx)
	f.ctx = parent
	t.Cleanup(cancel)
	f.cfg.Collaboration.MaxConcurrency = 1
	f.service.Bind(&collaborationSessions{run: func(ctx context.Context, _ *types.QARequest, bus *event.EventBus) error {
		if err := bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
			FinalAnswer: "unusable output", Usage: &types.TokenUsage{},
		}}); err != nil {
			return err
		}
		return errors.New("private upstream error")
	}})
	turn := f.attach(t)
	// The scheduler lifetime is independent of the original channel request.
	f.service.Runtime.Tick(context.Background())
	require.Eventually(t, func() bool {
		g, err := f.service.Runtime.Store.Read(parent, f.scope)
		return err == nil && len(g.Events) == 1
	}, 5*time.Second, 10*time.Millisecond)
	g := f.group(t)
	require.Equal(t, "failed", g.Members[0].Runs[0].State)
	require.Nil(t, g.Members[0].Runs[0].Result.Usage)
	require.NotContains(t, g.Events[0].Content, "unusable output")
	require.NotContains(t, g.Events[0].Content, "private upstream error")
	require.Equal(t, "queued", g.Members[1].Runs[0].State)
	cancel()
	// An observer disconnect only stops presentation. The internal work and
	// its durable ownership remain available for later observation/recovery.
	group, err := f.service.Runtime.Store.Read(context.WithoutCancel(parent), f.scope)
	require.NoError(t, err)
	require.Equal(t, "active", group.Status)
	require.NotNil(t, f.service.channelTurn(f.scope))
	require.NoError(t, f.service.authorizeChannel(context.WithoutCancel(parent), turn))
	// Actual loss of source authorization still fences queued and active work.
	f.revoked.Store(true)
	require.ErrorIs(t, f.service.authorizeChannel(context.WithoutCancel(parent), turn), collaboration.ErrScope)
	require.Eventually(t, func() bool {
		group, err := f.service.Runtime.Store.Read(context.WithoutCancel(parent), f.scope)
		return err == nil && group.Status == "cancelled" && group.StopReason == "access_changed" && f.service.channelTurn(f.scope) == nil
	}, 5*time.Second, 10*time.Millisecond)
	require.ErrorIs(t, f.control.Supplement(context.Background(), "stale", "late update"), collaboration.ErrScope)
	require.Empty(t, f.progress)
}

func TestChannelCollaborationCancellationFencesFastModel(t *testing.T) {
	for _, failWrite := range []bool{false, true} {
		name := "delayed"
		if failWrite {
			name = "unavailable"
		}
		t.Run(name, func(t *testing.T) {
			f := newChannelTestTurn(t)
			f.cfg.Collaboration.MaxConcurrency = 1
			started, modelDone, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			blocked, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			defer unblock()
			var armed atomic.Bool
			writeErr := errors.New("simulated cancellation write failure")
			require.NoError(t, f.service.db.Callback().Update().Before("gorm:begin_transaction").
				Register("test:delay_channel_cancellation", func(tx *gorm.DB) {
					values, ok := tx.Statement.Dest.(map[string]any)
					if ok && values["status"] == "cancelling" && armed.CompareAndSwap(true, false) {
						close(blocked)
						<-resume
						if failWrite {
							_ = tx.AddError(writeErr)
						}
					}
				}))
			f.service.Bind(&collaborationSessions{run: func(ctx context.Context, _ *types.QARequest, _ *event.EventBus) error {
				close(started)
				<-ctx.Done()
				close(modelDone)
				return ctx.Err()
			}})
			run := f.service.Runtime.Run
			f.service.Runtime.Run = func(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
				defer close(returned)
				return run(ctx, w)
			}
			turn := f.attach(t)
			f.service.Runtime.Tick(f.ctx)
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("model did not start")
			}
			armed.Store(true)
			stopped := make(chan error, 1)
			go func() { stopped <- f.control.Stop(f.ctx) }()
			select {
			case <-blocked:
			case <-time.After(5 * time.Second):
				t.Fatal("cancellation did not reach storage")
			}
			// No channel operation or model execution may continue while the
			// cancellation write is blocked. Only publication should wait.
			require.Nil(t, f.service.channelTurn(f.scope))
			select {
			case <-modelDone:
			case <-time.After(500 * time.Millisecond):
				t.Fatal("blocked persistence delayed model cancellation")
			}
			select {
			case <-returned:
				t.Fatal("worker returned a failure before cancellation was persisted")
			case <-time.After(20 * time.Millisecond):
			}
			unblock()
			select {
			case err := <-stopped:
				if failWrite {
					require.ErrorIs(t, err, writeErr)
				} else {
					require.NoError(t, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("stop remained blocked")
			}
			select {
			case <-returned:
			case <-time.After(2 * time.Second):
				t.Fatal("scheduler remained blocked after the cancellation write")
			}
			require.Eventually(t, func() bool {
				group, err := f.service.Runtime.Store.Read(f.ctx, f.scope)
				return err == nil && group.Members[0].Runs[0].State != "running"
			}, 5*time.Second, 10*time.Millisecond)
			if !failWrite {
				require.Equal(t, "cancelled", f.group(t).Members[0].Runs[0].State)
			}
			require.ErrorIs(t, f.service.authorizeChannel(f.ctx, turn), collaboration.ErrScope)
		})
	}
}

func TestChannelCollaborationControlAtVersion(t *testing.T) {
	f := newChannelTestTurn(t)
	f.attach(t)
	before := f.group(t).StatusView().Tasks[0]
	apply := func(action string, version int64) error {
		return f.control.Control(f.ctx, before.ID, before.RunID, action, version)
	}
	require.Error(t, apply("takeover", before.ControlVersion))
	require.Error(t, apply("retry", before.ControlVersion))
	require.NoError(t, apply("pause", before.ControlVersion))
	paused := f.group(t).StatusView().Tasks[0]
	require.Equal(t, "paused", paused.Status)
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.progress) == 0 {
			return false
		}
		for _, m := range f.progress[len(f.progress)-1].Tasks {
			if m.ID == before.ID {
				return m.ControlAction == "resume" && m.ControlVersion == paused.ControlVersion
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, apply("resume", paused.ControlVersion))
	require.Error(t, apply("pause", before.ControlVersion))
	current := f.group(t).StatusView().Tasks[0]
	require.NotEqual(t, "paused", current.Status)
	f.revoked.Store(true)
	require.ErrorIs(t, apply("pause", current.ControlVersion), collaboration.ErrScope)
}

func TestChannelCollaborationControlWithRequestID(t *testing.T) {
	f := newChannelTestTurn(t)
	f.attach(t)
	before := f.group(t).StatusView().Tasks[0]
	requestID := "native-command-1"
	require.NoError(t, f.control.ControlWithRequestID(f.ctx, requestID, before.ID, before.RunID, "pause", before.ControlVersion))
	paused := f.group(t).StatusView().Tasks[0]
	require.Equal(t, "paused", paused.Status)
	require.Equal(t, before.ControlVersion+1, paused.ControlVersion)
	revision := f.group(t).Revision

	require.NoError(t, f.control.ControlWithRequestID(f.ctx, requestID, before.ID, before.RunID, "pause", before.ControlVersion))
	require.Equal(t, revision, f.group(t).Revision)
	require.ErrorIs(t, f.control.ControlWithRequestID(f.ctx, requestID, before.ID, before.RunID, "resume", paused.ControlVersion), collaboration.ErrConflict)

	resumeID := "native-command-2"
	require.NoError(t, f.control.ControlWithRequestID(f.ctx, resumeID, before.ID, before.RunID, "resume", paused.ControlVersion))
	resumed := f.group(t).StatusView().Tasks[0]
	require.Equal(t, paused.ControlVersion+1, resumed.ControlVersion)
	revision = f.group(t).Revision
	require.NoError(t, f.control.ControlWithRequestID(f.ctx, resumeID, before.ID, before.RunID, "resume", paused.ControlVersion))
	require.Equal(t, revision, f.group(t).Revision)

	require.ErrorIs(t, f.control.ControlWithRequestID(f.ctx, "", before.ID, before.RunID, "pause", resumed.ControlVersion), collaboration.ErrInvalidControl)
	// The legacy versioned callback remains strict: one pause commits, a replay conflicts.
	require.NoError(t, f.control.Control(f.ctx, before.ID, before.RunID, "pause", resumed.ControlVersion))
	require.Error(t, f.control.Control(f.ctx, before.ID, before.RunID, "pause", resumed.ControlVersion))

	// Live authorization runs before replay lookup. A revoked turn stays closed,
	// even when the request ID was already executed.
	f.revoked.Store(true)
	require.ErrorIs(t, f.control.ControlWithRequestID(f.ctx, resumeID, before.ID, before.RunID, "resume", paused.ControlVersion), collaboration.ErrScope)
	require.ErrorIs(t, f.control.Control(f.ctx, before.ID, before.RunID, "resume", resumed.ControlVersion+1), collaboration.ErrScope)
}

func TestSameLocalMemberAcrossWebAndIM(t *testing.T) {
	f := newChannelTestTurn(t)
	s := f.service
	ctx := f.webCtx
	observed := make(chan channelWorkerObservation, 4)
	s.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		observed <- channelWorkerObservation{ctx: ctx, req: req}
		return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "verified", MessageID: req.AssistantMessageID}})
	}})
	web := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "s", ID: "m"}
	require.NoError(t, s.Runtime.Store.Ensure(ctx, web))
	snapshot, err := s.resolve(ctx, "a", types.AssistantAccessReadOnly)
	require.NoError(t, err)
	_, err = s.Runtime.Spawn(ctx, web, "spawn", "research", "a", snapshot, "compare two reports")
	require.NoError(t, err)
	f.cfg.Collaboration.Members = f.cfg.Collaboration.Members[:1]
	f.cfg.Collaboration.Members[0].AgentID = "a"
	f.attach(t)
	s.Runtime.Tick(ctx)
	s.Runtime.TickLocal(f.ctx, f.scope)
	seen := map[string]bool{}
	channels := map[bool]int{}
	for range 2 {
		got := receiveChannelWorker(t, observed)
		require.NotNil(t, got.req.CustomAgent)
		require.Equal(t, "a", got.req.CustomAgent.ID)
		require.NotNil(t, got.req.Session)
		require.False(t, seen[got.req.Session.ID])
		seen[got.req.Session.ID] = true
		p, ok := types.PrincipalFromContext(got.ctx)
		require.True(t, ok)
		channels[types.HasIMKnowledgeScope(got.ctx)]++
		if types.HasIMKnowledgeScope(got.ctx) {
			require.Equal(t, types.PrincipalIMUser, p.Type)
			require.Equal(t, types.RunModeUnattended, got.req.Mode)
			require.False(t, types.IMKnowledgeScopeAllows(got.ctx, "other"))
			require.True(t, types.IMKnowledgeScopeAllows(got.ctx, "kb"))
		} else {
			require.Equal(t, types.PrincipalWebUser, p.Type)
			require.Equal(t, types.RunModeAttended, got.req.Mode)
		}
		require.Nil(t, types.ChannelCollaborationFromContext(got.ctx))
	}
	require.Equal(t, map[bool]int{true: 1, false: 1}, channels)
	for _, scope := range []collaboration.Scope{web, f.scope} {
		require.Eventually(t, func() bool {
			g, err := s.Runtime.Store.Read(ctx, scope)
			return err == nil && len(g.Members) == 1 && len(g.Members[0].Runs) == 1 && g.Members[0].Runs[0].State == "succeeded"
		}, 5*time.Second, 20*time.Millisecond)
	}
	require.Empty(t, observed)
}

type sameMemberModel struct {
	fakeAgentChatModel
	input  string
	answer string
}

func (m *sameMemberModel) ChatStream(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	for _, msg := range msgs {
		m.input += msg.Content
	}
	out := make(chan types.StreamResponse, 1)
	out <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: m.answer, Done: true, FinishReason: "stop"}
	close(out)
	return out, nil
}

func TestMemberDirectWhileDelegated(t *testing.T) {
	f := newChannelTestTurn(t)
	f.cfg.Collaboration.Members = f.cfg.Collaboration.Members[:1]
	f.cfg.Collaboration.Members[0].AgentID = "a"
	f.capability.ReportAttachments = func(string) types.MessageAttachments {
		return types.MessageAttachments{{FileName: "im-only.txt", Content: "im-only"}}
	}
	f.ctx = types.WithChannelCollaboration(f.ctx, f.capability)
	workers := make(chan channelWorkerObservation, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		workers <- channelWorkerObservation{ctx: ctx, req: req}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
		}
		return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "im-only-result", MessageID: req.AssistantMessageID}})
	}})
	turn := f.attach(t)
	f.service.Runtime.TickLocal(f.ctx, f.scope)
	got := receiveChannelWorker(t, workers)
	require.Equal(t, "a", got.req.CustomAgent.ID)
	require.Len(t, got.req.Attachments, 1)
	require.Equal(t, "im-only.txt", got.req.Attachments[0].FileName)
	source := f.ctx.Value(childSourceKey{}).(childSource)
	require.Equal(t, source.Agent.ID, got.req.CustomAgent.ID)
	require.True(t, source.Agent.Config.EntryEnabled())
	req := &types.QARequest{CustomAgent: source.Agent, Query: "compare two reports", Session: &types.Session{ID: "web-direct", TenantID: 7, UserID: "u"}}
	require.NotEqual(t, got.req.Session.ID, req.Session.ID)
	require.Contains(t, got.req.Query, req.Query)
	svc := &sessionService{cfg: &config.Config{}, webSearchProviderRepo: &sharedAgentWebSearchRepo{}}
	cfg, err := svc.buildAgentConfig(f.webCtx, req, &types.Tenant{ID: 7}, 7)
	require.NoError(t, err)
	model := &sameMemberModel{answer: "web-only-result"}
	engine, err := (&agentService{}).CreateAgentEngine(f.webCtx, cfg, model, nil, nil, req.Session.ID, "direct")
	require.NoError(t, err)
	state, err := engine.Execute(f.webCtx, req.Session.ID, "direct", req.Query, []chat.Message{{Role: "user", Content: "web-only.txt"}, {Role: "assistant", Content: "noted"}})
	require.NoError(t, err)
	require.Contains(t, model.input, req.Query)
	require.Contains(t, model.input, "web-only.txt")
	require.NotContains(t, model.input, "im-only")
	require.Equal(t, model.answer, state.FinalAnswer)
	require.NotContains(t, got.req.Query, "web-only")
	unblock()
	require.Eventually(t, func() bool {
		g, e := f.service.Runtime.Store.Read(f.ctx, f.scope)
		return e == nil && len(g.Events) == 1
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, "succeeded", f.group(t).Members[0].Runs[0].State)
	events, err := turn.parent.Poll(f.ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Contains(t, events[0].Content, "im-only-result")
	require.NotContains(t, events[0].Content, "web-only")
}
