package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func collaborationTools(t *testing.T) (*ToolRegistry, *collaboration.Binding, context.Context) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "tools.db")), &gorm.Config{})
	require.NoError(t, err)
	sql, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sql.Close() })
	require.NoError(t, db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	scope := collaboration.Scope{TenantID: 1, UserID: "u", SessionID: "s", ID: "g"}
	store := collaboration.NewStore(db)
	require.NoError(t, store.Ensure(context.Background(), scope))
	b := &collaboration.Binding{Runtime: collaboration.New(store, nil), Scope: scope}
	registry := NewToolRegistry()
	for _, tool := range NewCollaborationTools(b,
		func(context.Context,
			string) (string,
			error,
		) {
			return `{"secret_config":"must not leak"}`,
				nil
		}) {
		registry.RegisterTool(tool)
	}
	ctx := WithToolExecContext(
		context.Background(),
		&ToolExecContext{ToolCallID: "call1", AssistantMessageID: "message1"},
	)
	return registry, b, ctx
}

func TestCollaborationExactlySixToolsAndNoAuthorityArguments(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	require.ElementsMatch(t, CollaborationToolNames, r.ListTools())
	result, err := r.ExecuteTool(
		ctx,
		"spawn_agent",
		json.RawMessage(`{"agent_id":"a","task_name":"one","message":"q","tenant_id":2}`),
	)
	require.NoError(t, err)
	require.False(t, result.Success)
	result, err = r.ExecuteTool(ctx, "spawn_agent", json.RawMessage(`{"agent_id":"a","task_name":"one","message":"q"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	result, err = r.ExecuteTool(ctx, "list_agents", json.RawMessage(`{}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.NotContains(t, result.Output, "secret_config")
	require.NotContains(t, result.Output, "owner")
	require.NotContains(t, result.Output, "query")
	var list []collaboration.MemberView
	require.NoError(t, json.Unmarshal([]byte(result.Output), &list))
	require.Len(t, list, 1)
	require.Equal(t, "queued", list[0].Status)
}

func TestCollaborationRequiresIdempotencyMetadata(t *testing.T) {
	r, b, _ := collaborationTools(t)
	result, err := r.ExecuteTool(
		context.Background(),
		"spawn_agent",
		json.RawMessage(`{"agent_id":"a","task_name":"one","message":"q"}`),
	)
	require.NoError(t, err)
	require.False(t, result.Success)
	g, err := b.Runtime.Store.Read(context.Background(), b.Scope)
	require.NoError(t, err)
	require.Empty(t, g.Members)
}

func TestChildCannotControlOthersOrStartRoot(t *testing.T) {
	_, b, ctx := collaborationTools(t)
	b.Child = &collaboration.Work{}
	tools := NewCollaborationTools(b, nil)
	require.Len(t, tools, 1)
	require.Equal(t, "send_message", tools[0].Name())
	result, err := tools[0].Execute(ctx, json.RawMessage(`{"target":"sibling","message":"q"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
}

func TestTeamCollaborationToolsPinRosterAndKeepPrivateSettingsOutOfToolCalls(t *testing.T) {
	_, parent, ctx := collaborationTools(t)
	member := types.CollaborationMember{
		Name: "review", Role: "Check the evidence", AgentID: "template",
		ModelID: "private-model", KnowledgeBaseIDs: []string{"private-kb"},
		SkillNames: []string{"private-skill"}, Pricing: &types.CollaborationPricing{Currency: "USD"},
	}
	calls := 0
	resolve := func(_ context.Context, name, id string) (string, error) {
		calls++
		require.Equal(t, member.Name, name)
		require.Equal(t, member.AgentID, id)
		return "private-snapshot", nil
	}
	spawn := NewTeamCollaborationTools(parent, resolve, member)[0]
	require.Equal(t, "spawn_agent", spawn.Name())
	require.Contains(t, spawn.Description(), member.Name)
	require.Contains(t, spawn.Description(), member.Role)
	require.NotContains(t, spawn.Description(), "private-")
	require.NotContains(t, spawn.Description(), "USD")
	for _, args := range []string{
		`{"task_name":"other","message":"work"}`,
		`{"task_name":"review","agent_id":"other","message":"work"}`,
		`{"task_name":"review","model_id":"other","message":"work"}`,
		`{"task_name":"review","skill_names":[],"message":"work"}`,
	} {
		answer, err := spawn.Execute(ctx, json.RawMessage(args))
		require.NoError(t, err)
		require.False(t, answer.Success)
	}
	require.Zero(t, calls)
	answer, err := spawn.Execute(ctx, json.RawMessage(`{"task_name":"review","message":"work"}`))
	require.NoError(t, err)
	require.True(t, answer.Success)
	require.NotContains(t, answer.Output, "private-")
	require.Equal(t, 1, calls)
	group, err := parent.Runtime.Store.Read(ctx, parent.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 1)
	require.Equal(t, member.AgentID, group.Members[0].AgentID)
	require.Equal(t, "Check the evidence\n\nwork", group.Members[0].Runs[0].Query)
	require.Empty(t, CollaborationAssignment(member, ""))
}

func TestChildSendMessageReachesParentBeforeCompletion(t *testing.T) {
	_, parent, ctx := collaborationTools(t)
	_, err := parent.Runtime.Spawn(ctx, parent.Scope, "seed", "research", "a", "{}", "work")
	require.NoError(t, err)
	var work collaboration.Work
	require.NoError(t, parent.Runtime.Store.Change(ctx, parent.Scope, func(g *collaboration.Group) error {
		m := g.Members[0]
		r := m.Runs[0]
		r.State, r.Owner, r.Lease = "running", "worker", time.Now().Add(time.Minute)
		work = collaboration.Work{Scope: parent.Scope, Member: *m, Run: *r}
		return nil
	}))
	child := &collaboration.Binding{Runtime: parent.Runtime, Scope: parent.Scope, Child: &work}
	childTools := NewCollaborationTools(child, nil)
	require.Len(t, childTools, 1)
	tool := childTools[0]
	var schema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(tool.Parameters(), &schema))
	require.Len(t, schema.Properties, 2)
	require.Equal(t, []string{"/root"}, schema.Properties["target"].Enum)
	require.Contains(t, tool.Description(), "parent assistant")
	require.NotContains(t, tool.Description(), "Use followup_task")
	args := json.RawMessage(`{"target":"/root","message":"Sources checked; one article is unavailable."}`)
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 1, Digest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	ctx = WithToolExecContext(ctx, &ToolExecContext{
		ToolCallID: "call1", AssistantMessageID: "message1",
		SourceProof: func() *types.ResultSourceProof {
			return &types.ResultSourceProof{
				Version: types.ResultSourceProofVersion, Complete: true,
				Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
			}
		},
	})
	for range 2 { // Replaying the same tool call must not duplicate the mailbox event.
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		require.True(t, result.Success)
	}
	updated, err := parent.Wait(ctx, 0, time.Second)
	require.NoError(t, err)
	require.True(t, updated)
	// A fresh binding after restart observes the durable message too.
	recovered := &collaboration.Binding{Runtime: parent.Runtime, Scope: parent.Scope}
	events, err := recovered.Poll(ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "message", events[0].Kind)
	require.Equal(t, "research", events[0].From)
	require.Equal(t, "Sources checked; one article is unavailable.", events[0].Content)
	proofSources, required, proofErr := collaboration.ValidateCollaborationEventProof(events[0])
	require.NoError(t, proofErr)
	require.True(t, required)
	require.Equal(t, []types.ResumeSource{source}, proofSources)
	views, err := parent.List(ctx, "")
	require.NoError(t, err)
	require.Equal(t, "running", views[0].Status)
	require.NoError(t, parent.Runtime.Cancel(ctx, parent.Scope))
	lateCtx := WithToolExecContext(ctx, &ToolExecContext{ToolCallID: "late", AssistantMessageID: "message1"})
	result, err := tool.Execute(lateCtx, args)
	require.NoError(t, err)
	require.False(t, result.Success)
	g, err := parent.Runtime.Store.Read(ctx, parent.Scope)
	require.NoError(t, err)
	for _, event := range g.Events {
		if event.Kind == "message" {
			require.Equal(t, events[0].Sequence, event.Sequence)
		}
	}
}

func TestCollaborationSendAndFollowupPersistSourceProof(t *testing.T) {
	r, parent, ctx := collaborationTools(t)
	_, err := parent.Runtime.Spawn(ctx, parent.Scope, "seed", "research", "a", "{}", "work")
	require.NoError(t, err)
	var runID string
	require.NoError(t, parent.Runtime.Store.Change(ctx, parent.Scope, func(g *collaboration.Group) error {
		r := g.Members[0].Runs[0]
		r.State, r.Owner, r.Lease = "running", "worker", time.Now().Add(time.Minute)
		runID = r.ID
		return nil
	}))
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 3, Digest: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	ctx = WithToolExecContext(ctx, &ToolExecContext{
		ToolCallID: "call1", AssistantMessageID: "message1",
		SourceProof: func() *types.ResultSourceProof {
			return &types.ResultSourceProof{
				Version: types.ResultSourceProofVersion, Complete: true,
				Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
			}
		},
	})
	for _, tc := range []struct {
		tool, target, message string
		kind                  string
	}{
		{"send_message", "research", "guidance", "message"},
		{"followup_task", "research", "more evidence", "followup"},
	} {
		result, err := r.ExecuteTool(ctx, tc.tool, json.RawMessage(
			`{"target":"`+tc.target+`","message":"`+tc.message+`","expected_run_id":"`+runID+`"}`,
		))
		require.NoError(t, err)
		require.True(t, result.Success, result.Output)
		g, err := parent.Runtime.Store.Read(ctx, parent.Scope)
		require.NoError(t, err)
		var event *collaboration.Event
		for i := range g.Members[0].Mail {
			if g.Members[0].Mail[i].Kind == tc.kind {
				event = &g.Members[0].Mail[i]
			}
		}
		require.NotNil(t, event)
		sources, required, proofErr := collaboration.ValidateCollaborationEventProof(*event)
		require.NoError(t, proofErr)
		require.True(t, required)
		require.Equal(t, []types.ResumeSource{source}, sources)
	}
}

func TestRuntimeGuardCoversRegistryExecution(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	r.SetExecutionGuard(func(context.Context, types.Tool) error { return collaboration.ErrConflict })
	result, err := r.ExecuteTool(
		ctx,
		"spawn_agent",
		json.RawMessage(`{"agent_id":"a","task_name":"one","message":"q"}`),
	)
	require.ErrorIs(t, err, collaboration.ErrConflict)
	require.False(t, result.Success)
}

func TestWaitOnlyReturnsNotificationAndRuntimeStillDeliversBody(t *testing.T) {
	r, b, ctx := collaborationTools(t)
	_, err := b.Runtime.Spawn(ctx, b.Scope, "seed", "one", "a", "{}", "q")
	require.NoError(t, err)
	require.NoError(t, b.Runtime.Interrupt(ctx, b.Scope, "one", ""))
	result, err := r.ExecuteTool(ctx, "wait_agent", json.RawMessage(`{"timeout_ms":1000}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, `"updated":true`)
	require.Contains(t, result.Output, `"interrupted":false`)
	require.Zero(t, b.Seen)
	events, err := b.Poll(ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "interrupted", events[0].Kind)
}

func TestWaitAgentRequiresOutstandingWork(t *testing.T) {
	registry, b, ctx := collaborationTools(t)
	wait := func() bool {
		result, err := registry.ExecuteTool(ctx, "wait_agent", json.RawMessage(`{"timeout_ms":1000}`))
		require.NoError(t, err)
		require.True(t, result.Success)
		return result.RuntimeWait
	}
	require.False(t, wait(), "empty poll")
	_, err := b.Runtime.Spawn(ctx, b.Scope, "spawn", "worker", "", "", "task")
	require.NoError(t, err)
	require.True(t, wait(), "queued worker")
	require.NoError(t, b.Runtime.Interrupt(ctx, b.Scope, "worker", ""))
	require.False(t, wait(), "terminal event")
	require.False(t, wait(), "same terminal state")
}

func TestWaitReportsSteerAsInterruptionNotTimeout(t *testing.T) {
	registry, b, ctx := collaborationTools(t)
	b.HasInput = func(context.Context) (bool, error) { return true, nil }
	result, err := registry.ExecuteTool(ctx, "wait_agent", json.RawMessage(`{"timeout_ms":60000}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, `"interrupted":true`)
	require.Contains(t, result.Output, `"timed_out":false`)
}

func TestMemberDelegateUsesGrantedRegistry(t *testing.T) {
	r, b, ctx := collaborationTools(t)
	r.RegisterMemberDelegation(nil)
	for _, args := range []string{`{"action":"assign","assignments":[{"ref":"foreign","question":"no"}]}`, `{"action":"team"}`, `{"action":"assign","assignments":[{"ref":"internal:test","question":"q","tenant":2}]}`} {
		result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(args))
		require.NoError(t, err)
		require.False(t, result.Success)
	}
	for range 2 {
		result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"internal:test","question":"请核对报告"}]}`))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
	}
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Len(t, g.Members, 1)
	result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, "test")
	require.NotContains(t, result.Output, "secret_config")
}
