package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/stretchr/testify/require"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

func progressCall(id int, name string, args string) mockResponse {
	return mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls",
		ToolCalls: []types.LLMToolCall{{ID: fmt.Sprintf("p-%d", id), Type: "function", Function: types.FunctionCall{Name: name, Arguments: args}}},
	}}}
}

func TestProgressGuardEngineBlocksBeforeInvocation(t *testing.T) {
	model := &mockChat{}
	for i := 0; i < 8; i++ {
		model.responses = append(model.responses, progressCall(i, "repeat", `{"key":"a"}`))
	}
	engine := newTestEngine(t, model)
	tool := newCountingTool("repeat")
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(tool)
	state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "collect the same evidence", emptyMessages(), emptyTools(), "session", "message")
	require.ErrorIs(t, err, types.ErrAgentNoProgress)
	require.False(t, state.IsComplete)
	require.Equal(t, 6, tool.calls)
	require.Len(t, model.calls, 8) // 7 tool calls + 1 failed tool-less wrap-up attempt
	require.Contains(t, model.opts[4].RuntimeNotice, progressNudge)
	require.Contains(t, model.opts[6].RuntimeNotice, progressBlock)
	require.Contains(t, model.opts[7].RuntimeNotice, progressWrapUpNotice)
	require.Empty(t, model.opts[7].Tools)
	require.Equal(t, progressDenied, state.RoundSteps[6].ToolCalls[0].Result.Error)
}

func TestProgressGuardDelegateAgent13StepReplay(t *testing.T) {
	var g progressGuard
	g.reset("对比两个助手的口径并核对原文与进度")
	listResult := &types.ToolResult{
		Success: true,
		Output:  `{"internal":true,"external":true,"members":[],"external_members":[{"ref":"alpha-ref","name":"alpha-bot"}]}`,
		Data:    map[string]any{"display_type": "product_consultation", "action": "list", "source_count": 1},
	}
	steps := []types.ToolCall{
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "list"}, Result: listResult},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "assign", "assignments": []any{map[string]any{"ref": "internal:worker", "question": "查本地"}}}, Result: &types.ToolResult{Success: true, Output: `{"run_id":"r1"}`}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "assign", "assignments": []any{map[string]any{"ref": "alpha-ref", "step_id": "bad"}}}, Result: &types.ToolResult{Success: false, Error: `{"code":"invalid","dispatch":"none"}`}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "assign", "assignments": []any{map[string]any{"ref": "alpha-ref", "question": "请说明口径", "intent": "consult"}}}, Result: &types.ToolResult{Success: true, Output: "【来源1】alpha-bot 答复口径 A", Data: map[string]any{"display_type": "product_consultation", "source_count": 1, "status": "ok"}}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "wait", "timeout_ms": 5000}, Result: &types.ToolResult{Success: true, RuntimeWait: true, Output: `{"updated":false,"timed_out":true}`}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "list"}, Result: listResult},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "followup", "assignments": []any{map[string]any{"ref": "alpha-ref", "question": "补充时间范围"}}}, Result: &types.ToolResult{Success: true, Output: "【来源2】alpha-bot 补充时间范围", Data: map[string]any{"display_type": "product_consultation", "source_count": 1, "status": "ok"}}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "wait", "timeout_ms": 5000}, Result: &types.ToolResult{Success: true, Output: `{"updated":true,"timed_out":false}`}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "cite", "refs": []any{"ref-1"}}, Result: &types.ToolResult{Success: true, Output: "已登记本轮采用的来源。", Data: map[string]any{"display_type": "product_consultation"}}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "read_original", "refs": []any{"ref-1"}, "offset": 0}, Result: &types.ToolResult{Success: true, Output: "原文第 1 段内容", Data: map[string]any{"display_type": "product_consultation"}}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "send_message", "target": "internal:worker", "message": "请结合口径 A"}, Result: &types.ToolResult{Success: true, Output: `{"run_id":"r2"}`}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "interrupt", "target": "internal:worker"}, Result: &types.ToolResult{Success: true, Output: `{"cancellation_requested":true}`}},
		{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "list"}, Result: listResult},
	}
	for i, call := range steps {
		_, hold := g.observe([]types.ToolCall{call})
		require.False(t, hold, "step %d (%s) falsely triggered hold", i+1, call.Args["action"])
		require.Empty(t, g.blocked, "step %d (%s) falsely blocked path", i+1, call.Args["action"])
	}
	// Repeated identical list calls alone still trigger the loop guard.
	var loop progressGuard
	loop.reset("list loop")
	var blockedNotice string
	for range 6 {
		notice, _ := loop.observe([]types.ToolCall{{Name: agenttools.ToolDelegateAgent, Args: map[string]any{"action": "list"}, Result: listResult}})
		if notice == progressBlock {
			blockedNotice = notice
		}
	}
	require.Equal(t, progressBlock, blockedNotice)
	require.NotEmpty(t, loop.blocked)
}

func TestProgressGuardDelegateEvidenceActionsAdvanceAndLoopGuard(t *testing.T) {
	var g progressGuard
	g.reset("核对原文与附件")
	calls := []types.ToolCall{
		{Name: agenttools.ToolDelegateEvidence, Args: map[string]any{"action": "cite", "refs": []any{"ext-1"}}, Result: &types.ToolResult{Success: true, Output: "已登记本轮采用的来源。"}},
		{Name: agenttools.ToolDelegateEvidence, Args: map[string]any{"action": "read_original", "refs": []any{"ext-1"}, "offset": 0}, Result: &types.ToolResult{Success: true, Output: "第 1 页原文", Data: map[string]any{"next_offset": 6000}}},
		{Name: agenttools.ToolDelegateEvidence, Args: map[string]any{"action": "read_original", "refs": []any{"ext-1"}, "offset": 6000}, Result: &types.ToolResult{Success: true, Output: "第 2 页原文"}},
		{Name: agenttools.ToolDelegateEvidence, Args: map[string]any{"action": "read_file", "refs": []any{"file-1"}}, Result: &types.ToolResult{Success: true, Output: "附件预览内容"}},
		{Name: agenttools.ToolDelegateEvidence, Args: map[string]any{"action": "include_original", "refs": []any{"ext-1"}}, Result: &types.ToolResult{Success: true, Output: "已选择本轮原文"}},
		{Name: agenttools.ToolDelegateEvidence, Args: map[string]any{"action": "deliver_files", "refs": []any{"file-1"}}, Result: &types.ToolResult{Success: true, Output: "已登记交付文件"}},
	}
	for i, call := range calls {
		_, hold := g.observe([]types.ToolCall{call})
		require.False(t, hold, "evidence step %d failed", i+1)
		require.Empty(t, g.blocked)
	}
	// Repeating identical cite call triggers block.
	var loop progressGuard
	loop.reset("cite loop")
	var notice string
	for range 6 {
		n, _ := loop.observe([]types.ToolCall{calls[0]})
		if n == progressBlock {
			notice = n
		}
	}
	require.Equal(t, progressBlock, notice)
}

func TestProgressGuardWrapUpRound(t *testing.T) {
	t.Run("succeeds_without_tools", func(t *testing.T) {
		model := &mockChat{}
		for i := range 7 {
			model.responses = append(model.responses, progressCall(i, "repeat", `{"key":"a"}`))
		}
		model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer, Content: "已完成 1 次查询，后续重复调用已停止。", Done: true, FinishReason: "stop",
		}}})
		engine := newTestEngine(t, model)
		tool := newCountingTool("repeat")
		engine.toolRegistry = agenttools.NewToolRegistry()
		engine.toolRegistry.RegisterTool(tool)
		state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "collect", emptyMessages(), emptyTools(), "session", "message")
		require.NoError(t, err)
		require.True(t, state.IsComplete)
		require.Contains(t, state.FinalAnswer, "后续重复调用已停止")
		require.Equal(t, 6, tool.calls)
		require.Len(t, model.calls, 8)
		require.Empty(t, model.opts[7].Tools)
		require.Contains(t, model.opts[7].RuntimeNotice, progressWrapUpNotice)
	})
	t.Run("falls_back_when_wrap_up_calls_tool", func(t *testing.T) {
		model := &mockChat{}
		for i := range 8 {
			model.responses = append(model.responses, progressCall(i, "repeat", `{"key":"a"}`))
		}
		engine := newTestEngine(t, model)
		tool := newCountingTool("repeat")
		engine.toolRegistry = agenttools.NewToolRegistry()
		engine.toolRegistry.RegisterTool(tool)
		state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "collect", emptyMessages(), emptyTools(), "session", "message")
		require.ErrorIs(t, err, types.ErrAgentNoProgress)
		require.False(t, state.IsComplete)
		require.Equal(t, 6, tool.calls)
	})
}

func TestProgressGuardOscillationCanFinishWithEvidence(t *testing.T) {
	model := &mockChat{}
	engine := newTestEngine(t, model)
	engine.toolRegistry = agenttools.NewToolRegistry()
	for _, name := range []string{"first", "second"} {
		engine.toolRegistry.RegisterTool(newCountingTool(name))
	}
	for i := 0; i < 6; i++ {
		model.responses = append(model.responses, progressCall(i, []string{"first", "second"}[i%2], "{}"))
	}
	model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: "reviewed", Done: true, FinishReason: "stop",
	}}})
	state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "review", emptyMessages(), emptyTools(), "session", "message")
	require.NoError(t, err)
	require.Equal(t, "reviewed", state.FinalAnswer)
	require.Contains(t, model.opts[6].RuntimeNotice, progressBlock)
}

type progressEvidenceTool struct {
	*countingTool
	relevant bool
}

func (t *progressEvidenceTool) Execute(_ context.Context, _ json.RawMessage) (*types.ToolResult, error) {
	t.calls++
	content := fmt.Sprintf("矿物编号 %d", t.calls)
	if t.relevant {
		content = fmt.Sprintf("Automotive conversions %d", 3100+t.calls)
	}
	position, title := 0, "汽车转化率"
	if t.relevant {
		position = t.calls - 1
		title = "Report"
	}
	return &types.ToolResult{Success: true, Output: content, Data: map[string]any{"results": []map[string]any{{
		"knowledge_id": "manual", "chunk_id": fmt.Sprintf("chunk-%d", t.calls), "knowledge_title": title, "chunk_index": position, "content": content,
	}}}}, nil
}

func TestProgressGuardRewordingAndIrrelevantHits(t *testing.T) {
	for _, relevant := range []bool{true, false} {
		model := &mockChat{}
		engine := newTestEngine(t, model)
		engine.config.MaxIterations = 15
		tool := &progressEvidenceTool{countingTool: newCountingTool(agenttools.ToolSearchKnowledge), relevant: relevant}
		engine.toolRegistry = agenttools.NewToolRegistry()
		engine.toolRegistry.RegisterTool(tool)
		for i := 0; i < 11; i++ {
			model.responses = append(model.responses, progressCall(i, tool.Name(), fmt.Sprintf(`{"query":"汽车检索 %d"}`, i)))
		}
		model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer, Content: "reviewed", Done: true, FinishReason: "stop",
		}}})
		state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "汽车转化率", emptyMessages(), emptyTools(), "session", "message")
		if relevant {
			require.NoError(t, err)
			require.Equal(t, "reviewed", state.FinalAnswer)
			require.Equal(t, 11, tool.calls)
		} else {
			require.ErrorIs(t, err, types.ErrAgentNoProgress)
			require.Equal(t, maxConsecutiveDocSearchRounds, tool.calls)
			require.Contains(t, model.opts[3].RuntimeNotice, progressNudge)
			require.Contains(t, model.opts[5].RuntimeNotice, progressBlock)
			require.Contains(t, model.opts[8].RuntimeNotice, progressWrapUpNotice)
			require.Empty(t, model.opts[8].Tools)
		}
	}
}

func TestProgressGuardEmptyOrFinishedWaitCannotReset(t *testing.T) {
	for _, name := range []string{"wait_agent", agenttools.ToolWorkWait} {
		for _, body := range []string{"", `{"updated":false,"timed_out":true}`, `{"items":[{"state":"completed"}]}`} {
			g := progressGuard{}
			g.reset("work")
			wait := types.ToolCall{Name: name, Result: &types.ToolResult{Success: true, Output: body}}
			for range 6 {
				g.observe([]types.ToolCall{wait})
			}
			require.NotEmpty(t, g.blocked)
			_, hold := g.observe([]types.ToolCall{wait, {Name: "wait_agent", Result: &types.ToolResult{Success: true}}})
			require.True(t, hold)
		}
	}
}

func TestProgressGuardRerankingDoesNotCreateEvidence(t *testing.T) {
	var g progressGuard
	g.reset("汽车转化率")
	rows := []map[string]any{
		{"knowledge_id": "a", "content": "汽车同比 12%", "rank": 1},
		{"knowledge_id": "b", "content": "汽车同比 15%", "rank": 2},
	}
	data := map[string]any{"results": rows}
	require.True(t, g.searchProgress(data))
	rows[1], rows[0] = rows[0], rows[1]
	rows[0]["rank"], rows[0]["score"] = 1, 0.99
	require.False(t, g.searchProgress(data))
}

func TestProgressGuardSnapshotKeepsOnlyRuntimeVerifiedWaits(t *testing.T) {
	snap := RunSnapshot{Version: RunSnapshotVersion}
	for i := 0; i < 6; i++ {
		snap.CompletedSteps = append(snap.CompletedSteps, types.AgentStep{ToolCalls: []types.ToolCall{{Name: "wait_agent", Result: &types.ToolResult{Success: true, RuntimeWait: true}}}})
	}
	snap.PendingRound.Step.ToolCalls = []types.ToolCall{
		{Name: "work_wait", Result: &types.ToolResult{Success: true, RuntimeWait: true}},
		{Name: "work_wait", Result: &types.ToolResult{Success: true, Output: `{"runtime_wait":true}`, Data: map[string]any{"runtime_wait": true}}},
	}
	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	recovered, err := DecodeRunSnapshot(raw)
	require.NoError(t, err)
	var guard progressGuard
	guard.reset("wait")
	for _, step := range recovered.CompletedSteps {
		require.True(t, step.ToolCalls[0].Result.RuntimeWait)
		guard.observe(step.ToolCalls)
	}
	require.Zero(t, guard.misses)
	require.Empty(t, guard.blocked)
	require.True(t, recovered.PendingRound.Step.ToolCalls[0].Result.RuntimeWait)
	require.False(t, recovered.PendingRound.Step.ToolCalls[1].Result.RuntimeWait)
}

func TestProgressGuardOldEvidenceCannotCloseRevisedGoal(t *testing.T) {
	ctx := answerevidence.WithContract(t.Context(), "这个函数在源码哪里实现？")
	answerevidence.RecordDocumentEvidence(ctx)
	g := &loopGuards{}
	g.progress.verified = true
	require.True(t, g.progress.reviewed(ctx, false))
	g.observeChildResults(&collaboration.Binding{Seen: 1}, []collaboration.Event{{Sequence: 1, From: "user", Kind: "supplement", Content: "改为研究客户转化率"}})
	require.True(t, answerevidence.VerifiedEvidenceObserved(ctx))
	require.False(t, g.progress.reviewed(ctx, true))
	g.progress.observe([]types.ToolCall{{Name: agenttools.ToolSearchKnowledge, Result: &types.ToolResult{
		Success: true, Output: "<content>客户转化率 20%</content>", Data: map[string]any{"count": 1, "results": []map[string]any{{"content": "客户转化率 20%"}}},
	}}})
	require.True(t, g.progress.reviewed(ctx, true))
}

func TestProgressGuardSupplementFencesOldEvidenceAcrossRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, fresh := range []bool{false, true} {
			t.Run(fmt.Sprintf("restart=%v/fresh=%v", restart, fresh), func(t *testing.T) {
				ctx := answerevidence.WithContract(t.Context(), "这个函数在源码哪里实现？")
				answerevidence.RecordDocumentEvidence(ctx)
				require.True(t, answerevidence.VerifiedEvidenceObserved(ctx))
				r, _ := engineCollaboration(t)
				scope := collaboration.Scope{TenantID: 1, UserID: "imc:employee", SessionID: "session", ID: "message"}
				origin := strings.Repeat("a", 64)
				b, err := r.AcquireRecoverableParent(ctx, scope, origin)
				require.NoError(t, err)
				require.NoError(t, r.ConfigureLocal(ctx, scope, b.ParentOwner, nil))
				require.NoError(t, r.Store.Change(b.Context(ctx), scope, func(g *collaboration.Group) error {
					g.Members = []*collaboration.Member{{ID: "research", Name: "research", Runs: []*collaboration.Run{{ID: "run", State: "needs_attention", Failure: "no_progress"}}}}
					return nil
				}))
				fact := func(content string) types.ToolCall {
					return types.ToolCall{Name: agenttools.ToolSearchKnowledge, Result: &types.ToolResult{
						Success: true, Output: "<content>" + content + "</content>", Data: map[string]any{"count": 1, "results": []map[string]any{{"content": content}}},
					}}
				}
				old := &types.AgentState{RoundSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{fact("产品手册 v4")}}}}
				e := newTestEngine(t, nil)
				e.SetCollaboration(b)
				guards := e.restoreProgressGuard("产品手册", old)
				require.True(t, guards.progress.verified)
				require.NoError(t, r.Supplement(b.Context(ctx), scope, "revision", "改为研究客户转化率"))
				events, err := b.Poll(ctx)
				require.NoError(t, err)
				require.Len(t, events, 1)
				guards.observeChildResults(b, events)
				if restart {
					require.NoError(t, b.SaveWait(ctx, []byte("saved"), time.Now().Add(time.Minute)))
					require.NoError(t, r.Store.Change(ctx, scope, func(g *collaboration.Group) error {
						g.ParentLease = time.Now().Add(-time.Second)
						return nil
					}))
					r = collaboration.New(r.Store, nil)
					b, err = r.ResumeLocalParent(ctx, scope, origin, func(context.Context) error { return nil })
					require.NoError(t, err)
					require.NoError(t, r.Store.Change(b.Context(ctx), scope, func(g *collaboration.Group) error {
						g.Rebinding = false // synthetic local channel reauthorized
						return nil
					}))
					require.NoError(t, b.RestorePlan(ctx))
					e.SetCollaboration(b)
					guards = e.restoreProgressGuard("产品手册", old)
					events, err = b.Poll(ctx)
					require.NoError(t, err)
					for _, ev := range events {
						require.NotEqual(t, "supplement", ev.Kind)
					}
					guards.observeChildResults(b, events)
				}
				require.False(t, b.HasRevisedPlan())
				require.False(t, guards.progress.reviewed(ctx, false))
				if fresh {
					guards.progress.observe([]types.ToolCall{fact("客户转化率 20%")})
				}
				reviewed := guards.progress.reviewed(ctx, b.HasRevisedPlan())
				require.Equal(t, fresh, reviewed)
				_, err = b.BeforeReviewedFinish(ctx, reviewed)
				if fresh {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, types.ErrAgentNoProgress)
				}
				group, err := r.Store.Read(ctx, scope)
				require.NoError(t, err)
				require.Zero(t, group.PlanRevision)
				require.Equal(t, fresh, group.Status == "completed")
			})
		}
	}
}

func TestProgressGuardWaitsAndUsefulPages(t *testing.T) {
	g := progressGuard{}
	g.reset("evidence")
	for i := 0; i < 30; i++ {
		for _, name := range []string{agenttools.ToolAskUser, "wait_agent", agenttools.ToolWorkWait, agenttools.ToolReadDocument} {
			msg, hold := g.observe([]types.ToolCall{{
				Name: name, Args: map[string]any{"page": i}, Result: &types.ToolResult{Success: true, RuntimeWait: name == "wait_agent" || name == agenttools.ToolWorkWait, Output: fmt.Sprintf("page %d", i)},
				Duration: time.Hour.Milliseconds(),
			}})
			require.Empty(t, msg)
			require.False(t, hold)
		}
	}
	require.Zero(t, g.misses)
	suspended := types.ToolCall{Name: "pending", Result: &types.ToolResult{Suspend: &types.PromptSuspension{PromptID: "ask"}}}
	for range 8 {
		g.observe([]types.ToolCall{suspended})
	}
	require.Zero(t, g.misses)
	for i := 0; i < 5; i++ {
		notice, hold := g.observe([]types.ToolCall{{Name: "spawn_agent", Args: map[string]any{"name": strings.Repeat("a", i+1)}, Result: &types.ToolResult{Success: true, Output: fmt.Sprint(i)}}})
		require.False(t, hold)
		if i == 4 {
			require.Equal(t, progressBlock, notice)
		}
	}
}

func TestProgressGuardGQ23SearchWeKnoraDocsAntiSpin(t *testing.T) {
	t.Run("micro_tweaked_overlapping_and_empty_hits_trigger_wrap_up", func(t *testing.T) {
		var g progressGuard
		g.reset("Octo relay 超时配置")

		// First hit on (product/configuration, relay) advances once.
		first := types.ToolCall{
			Name: agenttools.ToolSearchWeKnoraDocs,
			Args: map[string]any{"query": "octo relay config"},
			Result: &types.ToolResult{
				Success: true,
				Output:  `{"results":[{"path":"product/configuration","anchor":"relay","section":"Config > Relay","url":"/docs/product/configuration#relay","snippet":"relay config snippet A"}]}`,
			},
		}
		notice, hold := g.observe([]types.ToolCall{first})
		require.Empty(t, notice)
		require.False(t, hold)
		require.Zero(t, g.misses)
		require.Zero(t, g.consecutiveDocSearches)
		require.Zero(t, g.unproductiveSearchCalls)

		// Subsequent micro-tweaked / token-subset / empty queries returning either
		// overlapping snippets on the already-seen section or empty results must
		// not reset misses and must hit wrap-up within maxConsecutiveDocSearchRounds.
		unproductive := []types.ToolCall{
			{
				Name: agenttools.ToolSearchWeKnoraDocs,
				Args: map[string]any{"query": "relay config"},
				Result: &types.ToolResult{
					Success: true,
					Output:  `{"results":[{"path":"product/configuration","anchor":"relay","section":"Config > Relay","url":"/docs/product/configuration#relay","snippet":"relay config snippet B (overlapping)"}]}`,
				},
			},
			{
				Name: agenttools.ToolSearchWeKnoraDocs,
				Args: map[string]any{"query": "config octo"},
				Result: &types.ToolResult{
					Success: true,
					Output:  `{"results":[],"hint":"Nothing matched."}`,
				},
			},
			{
				Name: agenttools.ToolSearchWeKnoraDocs,
				Args: map[string]any{"query": "  OCTO   relay   timeout "},
				Result: &types.ToolResult{
					Success: true,
					Output:  `{"results":[{"path":"product/configuration","anchor":"relay","section":"Config > Relay","url":"/docs/product/configuration#relay","snippet":"timeout snippet C"}]}`,
				},
			},
			{
				Name:   agenttools.ToolSearchWeKnoraDocs,
				Args:   map[string]any{"query": "relay timeout"},
				Result: &types.ToolResult{Success: true, Output: `{"results":[]}`},
			},
			{
				Name:   agenttools.ToolSearchWeKnoraDocs,
				Args:   map[string]any{"query": "timeout octo"},
				Result: &types.ToolResult{Success: true, Output: `{"results":[]}`},
			},
			{
				Name:   agenttools.ToolSearchWeKnoraDocs,
				Args:   map[string]any{"query": "octo relay backoff"},
				Result: &types.ToolResult{Success: true, Output: `{"results":[]}`},
			},
			{
				Name:   agenttools.ToolSearchWeKnoraDocs,
				Args:   map[string]any{"query": "backoff relay"},
				Result: &types.ToolResult{Success: true, Output: `{"results":[]}`},
			},
			{
				Name:   agenttools.ToolSearchWeKnoraDocs,
				Args:   map[string]any{"query": "relay"},
				Result: &types.ToolResult{Success: true, Output: `{"results":[]}`},
			},
		}

		var finalNotice string
		var finalHold bool
		var rounds int
		for i, call := range unproductive {
			rounds = i + 1
			n, h := g.observe([]types.ToolCall{call})
			if h {
				finalNotice, finalHold = n, h
				break
			}
		}
		require.True(t, finalHold)
		require.Equal(t, progressWrapUpNotice, finalNotice)
		require.Equal(t, maxConsecutiveDocSearchRounds, rounds)
		require.Equal(t, maxConsecutiveDocSearchRounds, g.consecutiveDocSearches)
		require.Equal(t, maxConsecutiveDocSearchRounds, g.unproductiveSearchCalls)
		require.Equal(t, 9, g.docSearchCalls[agenttools.ToolSearchWeKnoraDocs])
		require.True(t, g.seenSearchQueries["octo relay timeout"])
	})

	t.Run("engine_forces_tool_free_wrap_up_with_honest_summary", func(t *testing.T) {
		model := &mockChat{}
		for i := range maxConsecutiveDocSearchRounds {
			model.responses = append(model.responses, progressCall(
				i,
				agenttools.ToolSearchWeKnoraDocs,
				fmt.Sprintf(`{"query":"不存在的配置项 %d"}`, i),
			))
		}
		model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer,
			Content:      "已检查产品文档，未找到该配置项的说明。",
			Done:         true,
			FinishReason: "stop",
		}}})

		engine := newTestEngine(t, model)
		engine.config.MaxIterations = 20
		tool := newScriptedPreflightTool(agenttools.ToolSearchWeKnoraDocs, func(map[string]any) *types.ToolResult {
			return &types.ToolResult{
				Success: true,
				Output:  `{"results":[],"hint":"Nothing matched."}`,
			}
		})
		engine.toolRegistry = agenttools.NewToolRegistry()
		engine.toolRegistry.RegisterTool(tool)

		state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "查询不存在的配置项", emptyMessages(), emptyTools(), "session", "message")
		require.NoError(t, err)
		require.True(t, state.IsComplete)
		require.NotEmpty(t, strings.TrimSpace(state.FinalAnswer))
		require.Contains(t, state.FinalAnswer, "未找到")
		require.Len(t, tool.calls, maxConsecutiveDocSearchRounds)
		require.Len(t, model.calls, maxConsecutiveDocSearchRounds+1)
		require.Empty(t, model.opts[maxConsecutiveDocSearchRounds].Tools)
		require.Contains(t, model.opts[maxConsecutiveDocSearchRounds].RuntimeNotice, progressWrapUpNotice)

		// Replay via restoreProgressGuard must reconstruct the exact search counters deterministically.
		replayed := engine.restoreProgressGuard("查询不存在的配置项", state)
		require.Equal(t, maxConsecutiveDocSearchRounds, replayed.progress.consecutiveDocSearches)
		require.Equal(t, maxConsecutiveDocSearchRounds, replayed.progress.unproductiveSearchCalls)
		require.Equal(t, maxConsecutiveDocSearchRounds, replayed.progress.docSearchCalls[agenttools.ToolSearchWeKnoraDocs])
	})
}

func TestProgressGuardGQ23SearchKnowledgeTokenSubsetAndUnproductiveCap(t *testing.T) {
	var g progressGuard
	g.reset("octo relay config")

	seenChunk := map[string]any{
		"knowledge_id": "kb-doc-1",
		"chunk_id":     "c1",
		"chunk_index":  0,
		"content":      "octo relay config uses stepped backoff",
	}
	hitResult := func() *types.ToolResult {
		return &types.ToolResult{
			Success: true,
			Output:  "<content>octo relay config uses stepped backoff</content>",
			Data:    map[string]any{"count": 1, "results": []map[string]any{seenChunk}},
		}
	}

	// First search finds an unseen relevant chunk -> advances.
	_, hold := g.observe([]types.ToolCall{{
		Name:   agenttools.ToolSearchKnowledge,
		Args:   map[string]any{"query": "octo relay config"},
		Result: hitResult(),
	}})
	require.False(t, hold)
	require.Zero(t, g.misses)
	require.Zero(t, g.unproductiveSearchCalls)

	// Interleave non-search advancement every few unproductive searches so consecutiveDocSearches
	// stays below maxConsecutiveDocSearchRounds (8), exercising maxUnproductiveSearchCalls (10).
	subsetQueries := []string{
		"relay config",
		"config octo",
		"octo relay",
		"relay",
		"config",
		"octo",
		"relay config",
		"config octo",
		"octo relay",
		"relay",
	}
	for i, q := range subsetQueries {
		if i > 0 && i%4 == 0 {
			n, h := g.observe([]types.ToolCall{{
				Name:   agenttools.ToolTodoWrite,
				Args:   map[string]any{"step": i},
				Result: &types.ToolResult{Success: true, Output: fmt.Sprintf("plan step %d", i)},
			}})
			require.Empty(t, n)
			require.False(t, h)
			require.Zero(t, g.consecutiveDocSearches)
		}
		notice, hold := g.observe([]types.ToolCall{{
			Name:   agenttools.ToolSearchKnowledge,
			Args:   map[string]any{"query": q},
			Result: hitResult(),
		}})
		require.Equal(t, i+1, g.unproductiveSearchCalls)
		if i < maxUnproductiveSearchCalls-1 {
			require.False(t, hold, "call %d prematurely held", i+1)
			require.NotZero(t, g.misses+len(g.blocked), "unproductive subset query must not reset misses to 0 without advancing")
		} else {
			require.True(t, hold)
			require.Equal(t, progressWrapUpNotice, notice)
		}
	}
}

func TestProgressGuardGQ23ForwardPaginationAndDistinctDocsDoNotTrip(t *testing.T) {
	t.Run("search_knowledge_chunk_index_advancing", func(t *testing.T) {
		var g progressGuard
		g.reset("long manual review")
		for i := range 15 {
			_, hold := g.observe([]types.ToolCall{{
				Name: agenttools.ToolSearchKnowledge,
				Args: map[string]any{"query": fmt.Sprintf("manual section %d", i)},
				Result: &types.ToolResult{
					Success: true,
					Output:  fmt.Sprintf("<content>manual chunk %d</content>", i),
					Data: map[string]any{
						"count": 1,
						"results": []map[string]any{{
							"knowledge_id": "manual-1",
							"chunk_id":     fmt.Sprintf("chunk-%d", i),
							"chunk_index":  i,
							"content":      fmt.Sprintf("manual chunk %d", i),
						}},
					},
				},
			}})
			require.False(t, hold, "forward chunk_index=%d falsely triggered hold", i)
		}
		require.Zero(t, g.consecutiveDocSearches)
	})

	t.Run("search_weknora_docs_distinct_unseen_sections", func(t *testing.T) {
		var g progressGuard
		g.reset("product features")
		for i := range 12 {
			_, hold := g.observe([]types.ToolCall{{
				Name: agenttools.ToolSearchWeKnoraDocs,
				Args: map[string]any{"query": fmt.Sprintf("feature %d", i)},
				Result: &types.ToolResult{
					Success: true,
					Output:  fmt.Sprintf(`{"results":[{"path":"product/doc-%d","anchor":"sec-%d","section":"Sec %d","url":"/docs/product/doc-%d#sec-%d","snippet":"detail %d"}]}`, i, i, i, i, i, i),
				},
			}})
			require.False(t, hold, "distinct doc hit %d falsely triggered hold", i)
		}
		require.Zero(t, g.consecutiveDocSearches)
	})

	t.Run("read_weknora_doc_offset_pagination_vs_repeated_read", func(t *testing.T) {
		var g progressGuard
		g.reset("read configuration")
		for i := range 10 {
			offset := i * 8000
			_, hold := g.observe([]types.ToolCall{{
				Name: agenttools.ToolReadWeKnoraDoc,
				Args: map[string]any{"path": "product/configuration", "anchor": "env", "offset": offset},
				Result: &types.ToolResult{
					Success: true,
					Output:  fmt.Sprintf(`{"path":"product/configuration","anchor":"env","offset":%d,"next_offset":%d,"content":"page %d content"}`, offset, offset+8000, i),
				},
			}})
			require.False(t, hold, "forward offset=%d falsely triggered hold", offset)
		}
		require.Zero(t, g.consecutiveDocSearches)

		// Repeating the exact same offset/content without progress must trigger wrap-up at 8 rounds.
		var tripped bool
		var gotNotice string
		for range maxConsecutiveDocSearchRounds {
			n, h := g.observe([]types.ToolCall{{
				Name: agenttools.ToolReadWeKnoraDoc,
				Args: map[string]any{"path": "product/configuration", "anchor": "env", "offset": 0},
				Result: &types.ToolResult{
					Success: true,
					Output:  `{"path":"product/configuration","anchor":"env","offset":0,"next_offset":8000,"content":"page 0 content"}`,
				},
			}})
			if h {
				tripped = true
				gotNotice = n
				break
			}
		}
		require.True(t, tripped)
		require.Equal(t, progressWrapUpNotice, gotNotice)
	})

	t.Run("wiki_search_empty_and_seen_slugs_trip_wrap_up", func(t *testing.T) {
		var g progressGuard
		g.reset("wiki lookup")
		_, hold := g.observe([]types.ToolCall{{
			Name: agenttools.ToolWikiSearch,
			Args: map[string]any{"query": "alpha"},
			Result: &types.ToolResult{
				Success: true,
				Output:  "<search_results count=\"1\" query=\"alpha\">\n<page>\n<knowledge_base_id>kb-1</knowledge_base_id>\n<link>[[concept/alpha|Alpha]]</link>\n<summary>First summary</summary>\n</page>\n</search_results>",
				Data:    map[string]any{"found_kbs": map[string][]string{"concept/alpha": {"kb-1"}}},
			},
		}})
		require.False(t, hold)

		// Repeated hits on already-seen slug (even when summary text changes) or empty hits must trip wrap-up.
		var notice string
		for i := range maxConsecutiveDocSearchRounds {
			out := fmt.Sprintf("<search_results count=\"0\" query=\"alpha %d\" />", i)
			found := map[string][]string{}
			if i%2 == 0 {
				out = fmt.Sprintf("<search_results count=\"1\" query=\"alpha %d\">\n<page>\n<knowledge_base_id>kb-1</knowledge_base_id>\n<link>[[concept/alpha|Alpha]]</link>\n<summary>(summary omitted, already seen in previous search)</summary>\n</page>\n</search_results>", i)
				found = map[string][]string{"concept/alpha": {"kb-1"}}
			}
			n, h := g.observe([]types.ToolCall{{
				Name:   agenttools.ToolWikiSearch,
				Args:   map[string]any{"query": fmt.Sprintf("alpha %d", i)},
				Result: &types.ToolResult{Success: true, Output: out, Data: map[string]any{"found_kbs": found}},
			}})
			if h {
				notice, hold = n, h
				break
			}
		}
		require.True(t, hold)
		require.Equal(t, progressWrapUpNotice, notice)
	})
}

func TestProgressGuardParallelToolFailuresDoNotAbortRound(t *testing.T) {
	var g progressGuard
	g.reset("compare five modules")

	// Five parallel failed tool calls in a single round must count as only one
	// unproductive round, never instantly exhausting the 5-miss streak or the
	// 10-call unproductive search cap.
	var batch []types.ToolCall
	for i := range 5 {
		batch = append(batch, types.ToolCall{
			Name:   agenttools.ToolSearchKnowledge,
			Args:   map[string]any{"query": fmt.Sprintf("module-%d", i)},
			Result: &types.ToolResult{Success: false, Error: "transient backend error"},
		})
	}
	notice, hold := g.observe(batch)
	require.Empty(t, notice)
	require.False(t, hold)
	require.Empty(t, g.blocked)
	require.Equal(t, 1, g.misses)
	require.Zero(t, g.unproductiveSearchCalls)

	// A parallel batch where one sibling succeeds and four siblings fail must
	// reset misses to 0 and keep the conversation moving forward.
	mixed := []types.ToolCall{
		{
			Name:   agenttools.ToolWikiSearch,
			Args:   map[string]any{"query": "ok"},
			Result: &types.ToolResult{Success: true, Output: "<search_results count=\"1\"><page><link>[[mod/a|A]]</link></page></search_results>"},
		},
		{
			Name:   agenttools.ToolSearchKnowledge,
			Args:   map[string]any{"query": "fail-after-ok"},
			Result: &types.ToolResult{Success: false, Error: "backend error"},
		},
	}
	notice, hold = g.observe(mixed)
	require.Empty(t, notice)
	require.False(t, hold)
	require.Zero(t, g.misses)
}

func TestProgressGuardChildWorkerGetsWrapUpInsteadOfImmediateAbort(t *testing.T) {
	r, parent := engineCollaboration(t)
	defer parent.End(false)
	ctx := agenttools.WithToolExecContext(t.Context(), &agenttools.ToolExecContext{
		AssistantMessageID: "answer", ToolCallID: "spawn-1",
	})
	_, err := r.Spawn(ctx, parent.Scope, "seed", "mod_1", "", "{}", "summarize module 1")
	require.NoError(t, err)
	var work collaboration.Work
	require.NoError(t, r.Store.Change(ctx, parent.Scope, func(g *collaboration.Group) error {
		m := g.Members[0]
		run := m.Runs[0]
		run.State, run.Owner, run.Lease = "running", "worker", time.Now().Add(time.Minute)
		work = collaboration.Work{Scope: parent.Scope, Member: *m, Run: *run}
		return nil
	}))

	model := &mockChat{}
	for i := range 7 {
		model.responses = append(model.responses, progressCall(i, "repeat", `{"key":"a"}`))
	}
	model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer,
		Content:      "已核实部分线索，剩余检索未返回新结果。",
		Done:         true,
		FinishReason: "stop",
	}}})
	engine := newTestEngine(t, model)
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(newCountingTool("repeat"))
	engine.SetCollaboration(&collaboration.Binding{
		Runtime: r,
		Scope:   work.Scope,
		Child:   &work,
	})

	state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "summarize module 1", emptyMessages(), emptyTools(), work.Member.SessionID, work.Run.ID)
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Contains(t, state.FinalAnswer, "已核实部分线索")
	require.Len(t, model.calls, 8)
	require.Contains(t, model.opts[7].RuntimeNotice, progressWrapUpNotice)
	require.Empty(t, model.opts[7].Tools)
}

func TestSoftConvergenceNoticeThresholdsAndSteerReset(t *testing.T) {
	stage := 0
	for r := 1; r < sandboxConvergenceStage1Rounds; r++ {
		require.Empty(t, softConvergenceNotice(r, &stage))
	}
	require.Equal(t, sandboxConvergenceNotice1, softConvergenceNotice(sandboxConvergenceStage1Rounds, &stage))
	require.Equal(t, 1, stage)
	// Repeated calls at the same stage must not spam every round.
	require.Empty(t, softConvergenceNotice(sandboxConvergenceStage1Rounds+1, &stage))

	require.Equal(t, sandboxConvergenceNotice2, softConvergenceNotice(sandboxConvergenceStage2Rounds, &stage))
	require.Equal(t, 2, stage)
	require.Empty(t, softConvergenceNotice(sandboxConvergenceStage2Rounds+1, &stage))

	require.Equal(t, sandboxConvergenceNotice3, softConvergenceNotice(sandboxConvergenceStage3Rounds, &stage))
	require.Equal(t, 3, stage)
	require.Empty(t, softConvergenceNotice(sandboxConvergenceStage3Rounds+5, &stage))

	require.True(t, isSandboxMutationRound([]types.ToolCall{{Name: agenttools.ToolShellExec}}))
	require.True(t, isSandboxMutationRound([]types.ToolCall{{Name: agenttools.ToolEditSandboxFile}}))
	require.False(t, isSandboxMutationRound([]types.ToolCall{{Name: agenttools.ToolReadFile}}))
	for path, want := range map[string]bool{
		"/workspace/qa/page-01.png": true,
		"res://0012":                false,
		"doc-0012":                  false,
		"qa/page-01.png":            false,
		"/workspace-other/page.png": false,
	} {
		call := types.ToolCall{Name: agenttools.ToolReadFile, Args: map[string]any{"path": path}}
		require.Equal(t, want, isSandboxMutationRound([]types.ToolCall{call}), path)
	}
}
