package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestExternalDirectoryProjection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lead := &leadConsultation{ctx: ctx, cards: []ProductCapability{
		{Ref: "current", Summary: `{"name":"示例","responsibility":"指标查询","aliases":["示例助手"],"private":"secret"}`, Target: OctoRelayTarget{Enabled: true, ID: "secret-id"}},
		{Ref: "disabled", Summary: "hidden"},
	}}
	require.Equal(t, []tools.ExternalMember{{Ref: "current", Name: "示例", Responsibility: "指标查询", Aliases: []string{"示例助手"}}}, lead.ExternalMembers())
	cancel()
	require.Empty(t, lead.ExternalMembers())
}

func TestProductLeadOwnsQuestionAndOnlyFinalDelivery(t *testing.T) {
	for _, tc := range []string{"direct", "delegate", "revoked", "unknown"} {
		t.Run(tc, func(t *testing.T) {
			f, a := relayFixture(t)
			question := "标准维度如何配置？能举个例子吗？"
			msg := f.input(t, "owner", "group", question)
			target := OctoRelayTarget{ID: "private-target", Enabled: true, Revision: 3}
			var dispatched atomic.Int32
			a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
				return ProductDiscoveryResult{Capabilities: []ProductCapability{{Ref: "live-ref", Summary: "标准维度咨询", Target: target}}}, nil
			}
			a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
				dispatched.Add(1)
				if len(in.Assignments) != 1 || in.Assignments[0].Target != target || in.Assignments[0].Question != "按当前说明举例解释标准维度的配置方法。" || in.Review == nil {
					return true, ErrScopeDenied
				}
				in.Progress()
				answer, err := in.Review(ctx, "产品的内部证据")
				if err != nil {
					return true, err
				}
				return true, in.Reply(ctx, answer)
			}
			call := f.run(t, msg)
			require.Zero(t, dispatched.Load())
			sid := call.request.Session.ID
			tool := tools.ProductConsultationFromContext(call.ctx, sid)
			require.NotNil(t, tool)
			require.True(t, json.Valid(tool.Parameters()))
			require.Contains(t, tool.Description(), "live-ref")
			require.NotContains(t, tool.Description(), target.ID)
			require.Nil(t, tools.ProductConsultationFromContext(call.ctx, "other"))
			require.Nil(t, tools.ProductConsultationFromContext(types.WithPrincipal(call.ctx, types.Principal{Type: types.PrincipalIMUser, ID: "other"}), sid))
			if tc != "direct" {
				ctx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
				args := json.RawMessage(`{"assignments":[{"ref":"live-ref","question":"按当前说明举例解释标准维度的配置方法。"}]}`)
				for _, bad := range []string{`{}`, `{"assignments":[{"ref":"old-ref","question":"test"}]}`, `{"assignments":[{"ref":"live-ref","question":"test","channel":"other"}]}`, `{"assignments":[{"ref":"live-ref","question":"test"},{"ref":"live-ref","question":"again"}]}`} {
					failure, err := tool.Execute(ctx, json.RawMessage(bad))
					if strings.Contains(bad, "old-ref") {
						require.Equal(t, "invalid_ref", failure.Data["code"])
						require.Equal(t, "none", failure.Data["dispatch"])
						require.Equal(t, true, failure.Data["retryable"])
						require.Contains(t, failure.Data["next"], "list")
						require.Contains(t, failure.Data["next"], "ext_")
					}
					require.ErrorIs(t, err, ErrScopeDenied)
				}
				_, err := tool.Execute(collaboration.WithBinding(ctx, &collaboration.Binding{}), args)
				require.ErrorIs(t, err, ErrScopeDenied)
				require.Zero(t, dispatched.Load())
				result, err := tool.Execute(ctx, args)
				require.NoError(t, err)
				require.Equal(t, "产品的内部证据", result.Output)
				require.NotContains(t, tools.SanitizeToolResultForClient(tool.Name(), result), "output")
				require.NotContains(t, tools.CompactToolOutputForHistory(tool.Name(), result), result.Output)
				require.Empty(t, a.replies)
				repeated, err := tool.Execute(ctx, args)
				require.NoError(t, err)
				require.False(t, repeated.Success)
				require.EqualValues(t, 1, dispatched.Load())
				a.revoked.Store(tc == "revoked")
				a.pending = tc == "unknown"
			}
			close(call.release)
			call.wait(t)
			if tc == "revoked" {
				require.Empty(t, a.replies)
				return
			}
			text := f.reply(t, msg)
			require.Contains(t, text, "已汇总两份报告")
			require.NotContains(t, text, "内部证据")
		})
	}
}

func TestFixedTeamProductRosterPrecedesCoordinatorAssignment(t *testing.T) {
	f, a := relayFixture(t)
	q := "如何核对指标口径？"
	f.send(t, f.input(t, "owner", "group", q))
	req := f.service.qaQueue.dequeue()
	defer req.cancel()
	b := req.octoBinding
	target := OctoRelayTarget{ID: "private", TenantID: b.tenantID, Revision: 2, Enabled: true}
	team := &OctoTeamTemplate{FixedTeam: &OctoFixedTeam{Seats: []OctoTeamSeat{
		{Kind: OctoTeamProduct, Name: "metrics", Ref: target.ID, Revision: 2},
		{Kind: OctoTeamProduct, Name: "stale", Ref: target.ID, Revision: 1},
	}}}
	turn := &octoTeamTurn{authorize: func(context.Context) error { return nil }}
	parent := &collaboration.Binding{Scope: collaboration.Scope{TenantID: b.tenantID, SessionID: b.sessionID}}
	assigned := 0
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: []ProductCapability{{Ref: "ephemeral", Summary: "指标口径", Target: target}}}, nil
	}
	a.fixed = func(_ context.Context, in ProductFixedSeatRequest) (bool, error) {
		require.NotNil(t, in.Fixed)
		assigned++
		require.Equal(t, []ProductAssignment{{Target: target, Question: "请说明指标统计范围和核对方法。"}}, in.Assignments)
		in.Fixed.Grants["metrics"] = collaboration.FixedProductGrant{Ticket: "ticket", Close: func() {}}
		return true, nil
	}
	admission := f.service.fixedTeamAdmission(req.ctx, req, req.channel, turn, team)
	require.Nil(t, admission.Products)
	selected := map[string]string{"metrics": "请说明指标统计范围和核对方法。"}
	_, err := admission.AssignProducts(req.ctx, parent, selected)
	require.ErrorIs(t, err, ErrScopeDenied)
	roster, err := admission.ProductRoster(req.ctx, parent)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"metrics": "指标口径"}, roster)
	for _, tasks := range []map[string]string{{"stale": q}, {"metrics": " "}, {"metrics": q, "missing": q}} {
		_, err = admission.AssignProducts(req.ctx, parent, tasks)
		require.ErrorIs(t, err, ErrScopeDenied)
	}
	require.Zero(t, assigned)
	grants, err := admission.AssignProducts(req.ctx, parent, selected)
	require.NoError(t, err)
	require.Equal(t, "ticket", grants["metrics"].Ticket)
	require.Equal(t, 1, assigned)
}

func TestLeadInterleavesMembersUntilBudget(t *testing.T) {
	for _, tc := range []struct {
		name             string
		iterations, want int
	}{{"default", 0, 9}, {"unbounded", types.UnlimitedMaxIterations, 9}, {"final only", 1, 0}, {"constrained", 3, 2}, {"extended", 7, 6}} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := relayFixture(t)
			f.service.agentService.(*stubIMAgentService).agent.Config.MaxIterations = tc.iterations
			msg := f.input(t, "owner", "group", "请调查三个业务方向的分工和依据")
			var cards []ProductCapability
			for _, ref := range []string{"A", "B", "C", "D"} {
				cards = append(cards, ProductCapability{Ref: ref, Summary: "成员" + ref, Target: OctoRelayTarget{ID: ref, Enabled: true, Revision: 1}})
			}
			var calls atomic.Int32
			a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
				return ProductDiscoveryResult{Capabilities: cards}, nil
			}
			a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
				step := calls.Add(1)
				if len(in.Assignments) != 1 || len(in.PriorTargets) != int(step)-1 {
					return true, ErrScopeDenied
				}
				if step > 1 {
					return true, in.Collect("补充结果")
				}
				text, err := in.Review(ctx, "首次结果")
				if err != nil {
					return true, err
				}
				return true, in.Reply(ctx, text)
			}
			call := f.run(t, msg)
			sid := call.request.Session.ID
			tool := tools.ProductConsultationFromContext(call.ctx, sid)
			require.NotNil(t, tool)
			ctx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
			registry := tools.NewToolRegistry()
			registry.RegisterMemberDelegation(tool)
			unified, e := registry.GetTool(tools.ToolDelegateAgent)
			require.NoError(t, e)
			for _, def := range registry.GetModelFunctionDefinitions() {
				require.NotEqual(t, tools.ToolConsultProduct, def.Name)
			}
			for j, task := range []string{
				`{"ref":"A","question":"先说明口径"}`, `{"ref":"B","question":"请查证时间范围"}`,
				`{"ref":"A","question":"还缺哪些细节","continue_topic":true}`, `{"ref":"C","question":"需要哪些条件"}`,
				`{"ref":"B","question":"能再举例吗","continue_topic":true}`, `{"ref":"C","question":"补充一个案例","continue_topic":true}`,
				`{"ref":"D","question":"补充另外的来源"}`,
				`{"ref":"A","question":"再核实一次版次","continue_topic":true}`,
				`{"ref":"A","question":"核实截止时间","continue_topic":true}`,
			} {
				res, e := unified.Execute(ctx, json.RawMessage(`{"assignments":[`+task+`]}`))
				require.NoError(t, e)
				require.Equal(t, j < tc.want, res.Success)
			}
			require.EqualValues(t, tc.want, calls.Load())
			require.Empty(t, a.replies)
			close(call.release)
			call.wait(t)
			require.Contains(t, f.reply(t, msg), "已汇总两份报告")
		})
	}
}

func TestLeadAddsOnlyNewMemberAfterEvidence(t *testing.T) {
	f, a := relayFixture(t)
	msg := f.input(t, "owner", "group", "我想准备一份跨业务报告")
	cards := []ProductCapability{
		{Ref: "one", Summary: "口径", Target: OctoRelayTarget{ID: "a", Enabled: true, Revision: 1}},
		{Ref: "two", Summary: "数据", Target: OctoRelayTarget{ID: "b", Enabled: true, Revision: 1}},
	}
	var extras atomic.Int32
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: cards}, nil
	}
	a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
		if in.Collect != nil {
			if len(in.PriorTargets) != 1 || in.PriorTargets[0].Target != cards[0].Target || in.Assignments[0].Target != cards[1].Target {
				return true, ErrScopeDenied
			}
			extras.Add(1)
			if err := in.Reply(ctx, "不能直接交付"); err == nil {
				return true, ErrScopeDenied
			}
			return true, in.Collect("第二位提供的说明")
		}
		text, err := in.Review(ctx, "第一位提供的说明")
		if err != nil {
			return true, err
		}
		return true, in.Reply(ctx, text)
	}
	call := f.run(t, msg)
	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)
	ctx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
	for j, ref := range []string{"one", "two", "two"} {
		res, err := tool.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"`+ref+`","question":"请说明对应业务的统计范围"}]}`))
		require.NoError(t, err)
		require.Equal(t, j < 2, res.Success)
		if j == 1 {
			require.Contains(t, res.Output, "第二位")
		}
	}
	require.EqualValues(t, 1, extras.Load())
	require.Empty(t, a.replies)
	close(call.release)
	call.wait(t)
	require.Contains(t, f.reply(t, msg), "已汇总两份报告")
}

func TestExternalTurnBudget(t *testing.T) {
	for _, tc := range []struct{ iterations, maxCalls, total, member int }{
		{0, 0, 16, 16},
		{types.UnlimitedMaxIterations, 0, 16, 16},
		{-5, 0, 0, 0},
		{1, 0, 0, 0},
		{2, 0, 1, 1},
		{9, 0, 8, 8},
		{1000, 0, types.MaxCollaborationMembers, types.MaxCollaborationMembers},
		{0, 32, 32, 32},
		{types.UnlimitedMaxIterations, 32, 32, 32},
		{10, 32, 9, 9},
		{40, 24, 24, 24},
		{40, 99, 32, 32},
		{1, 32, 0, 0},
	} {
		var total, member int
		if tc.maxCalls == 0 {
			total, member = ExternalTurnBudget(tc.iterations)
		} else {
			total, member = ExternalTurnBudget(tc.iterations, tc.maxCalls)
		}
		require.Equal(t, tc.total, total, tc)
		require.Equal(t, tc.member, member, tc)
	}
}

func TestLeadRefusesPartialAuthorityAndRelabeling(t *testing.T) {
	f, a := relayFixture(t)
	var count atomic.Int32
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: []ProductCapability{{Ref: "A", Summary: "流程", Target: OctoRelayTarget{ID: "first", Enabled: true, Revision: 1}}}}, nil
	}
	a.dispatch = func(_ context.Context, _ ProductDispatchRequest) (bool, error) {
		count.Add(1)
		return true, ErrScopeDenied
	}
	call := f.run(t, f.input(t, "owner", "group", "需要主管确认后才可执行。请提交项目甲复核申请。"))
	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)
	ctx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
	for _, intent := range []string{"consult", "request", "consult"} {
		res, err := tool.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"A","intent":"`+intent+`","question":"请提交项目甲复核申请"}]}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "clarify", res.Data["code"])
		require.Equal(t, "none", res.Data["dispatch"])
		require.Equal(t, false, res.Data["retryable"])
	}
	require.Zero(t, count.Load())
	close(call.release)
	call.wait(t)
}

func TestLeadClarifyIsNotStickyForSubsequentConsult(t *testing.T) {
	f, a := relayFixture(t)
	var dispatched atomic.Int32
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: []ProductCapability{{Ref: "alpha", Summary: `{"name":"Alpha","responsibility":"查询状态与能力"}`, Target: OctoRelayTarget{ID: "first", Enabled: true, Revision: 1}}}}, nil
	}
	a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
		dispatched.Add(1)
		answer, err := in.Review(ctx, "Alpha 当前支持查询指标状态。")
		if err != nil {
			return true, err
		}
		return true, in.Reply(ctx, answer)
	}
	call := f.run(t, f.input(t, "owner", "group", "帮我让 Alpha 建个任务，顺便查下它的能力状态"))
	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)
	ctx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})

	// Rewriting intent=request is rejected with structured guidance, without latching the turn.
	bad, err := tool.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"alpha","intent":"request","question":"请帮我新建任务"}]}`))
	require.NoError(t, err)
	require.False(t, bad.Success)
	require.Equal(t, "clarify", bad.Data["code"])
	require.Equal(t, "none", bad.Data["dispatch"])
	require.Equal(t, false, bad.Data["retryable"])
	require.NotEmpty(t, bad.Data["reason"])
	require.Contains(t, bad.Data["next"], "consult")

	// A valid read-only consult about capabilities/status still succeeds in the same turn.
	good, err := tool.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"alpha","intent":"consult","question":"请问 Alpha 支持查询哪些指标状态？"}]}`))
	require.NoError(t, err)
	require.True(t, good.Success, good.Error)
	require.Contains(t, good.Output, "Alpha 当前支持查询指标状态")
	require.EqualValues(t, 1, dispatched.Load())

	// A late intent=request after an external send is still rejected cleanly.
	late, err := tool.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"alpha","intent":"request","question":"帮我让 Alpha 建个任务，顺便查下它的能力状态"}]}`))
	require.NoError(t, err)
	require.False(t, late.Success)
	require.Equal(t, "clarify", late.Data["code"])
	require.Equal(t, "none", late.Data["dispatch"])
	require.Contains(t, late.Data["reason"], "without prior external sends")

	close(call.release)
	call.wait(t)
}

func TestLeadStopSuppressesFallback(t *testing.T) {
	f, a := relayFixture(t)
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: []ProductCapability{{Ref: "A", Summary: "流程", Target: OctoRelayTarget{ID: "first", Enabled: true, Revision: 1}}}}, nil
	}
	a.dispatch = func(_ context.Context, in ProductDispatchRequest) (bool, error) {
		in.WaitProgress(ProductWaitProgress{Phase: "stop", Total: 2})
		return true, context.Canceled
	}
	call := f.run(t, f.input(t, "owner", "group", "请查证这项标准"))
	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)
	ctx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
	_, err := tool.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"A","question":"请核对标准"}]}`))
	require.ErrorIs(t, err, context.Canceled)
	close(call.release)
	call.wait(t)
	require.Empty(t, a.replies)
}

func TestLeadNoAnswerFeedback(t *testing.T) {
	for _, tc := range []struct {
		confirmed int32
		state     string
		code      string
	}{{0, "none", "no_answer"}, {1, "partial", "delivery_failed"}, {2, "confirmed", "delivery_failed"}} {
		l := &leadConsultation{ctx: t.Context(), done: make(chan struct{}), assignments: make([]ProductAssignment, 2)}
		l.confirmed.Store(tc.confirmed)
		close(l.done)
		result, err := l.waitEvidence(t.Context())
		require.NoError(t, err)
		require.Equal(t, tc.code, result.Data["code"])
		require.Equal(t, tc.state, result.Data["dispatch"])
		require.Equal(t, false, result.Data["retryable"])
	}
}

func TestLeadPendingErrorDeliversControlledReply(t *testing.T) {
	for _, tc := range []struct {
		name      string
		qaErr     error
		stop      bool
		wantReply bool
		contains  string
	}{
		{"no_progress", types.ErrAgentNoProgress, false, true, "调整要求"},
		{"model_budget", collaboration.ErrModelBudget, false, true, imErrorFallback},
		{"inner_deadline", context.DeadlineExceeded, false, true, imCancelledFallback},
		{"explicit_stop", context.Canceled, true, false, ""},
		{"scope_denied", ErrScopeDenied, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := relayFixture(t)
			msg := f.input(t, "owner", "group", "请查证标准并总结")
			card := ProductCapability{
				Ref:     "alpha-ref",
				Summary: `{"name":"alpha-bot","responsibility":"查询"}`,
				Target:  OctoRelayTarget{ID: "alpha", Enabled: true, Revision: 1},
			}
			a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
				return ProductDiscoveryResult{Capabilities: []ProductCapability{card}}, nil
			}
			a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
				if in.QuestionConfirmed != nil {
					in.QuestionConfirmed()
				}
				if tc.stop {
					in.WaitProgress(ProductWaitProgress{Phase: "stop", Total: 1})
					return true, context.Canceled
				}
				answer, err := in.Review(ctx, "外部已答复")
				if err != nil {
					return true, err
				}
				return true, in.Reply(ctx, answer)
			}
			f.sessions.run = func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
				tool := tools.ProductConsultationFromContext(ctx, req.Session.ID)
				require.NotNil(t, tool)
				execCtx := tools.WithToolExecContext(ctx, &tools.ToolExecContext{SessionID: req.Session.ID})
				args := json.RawMessage(`{"assignments":[{"ref":"alpha-ref","question":"请核对标准"}]}`)
				if tc.stop {
					_, err := tool.Execute(execCtx, args)
					require.ErrorIs(t, err, context.Canceled)
					_ = bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, SessionID: req.Session.ID, Data: event.AgentCompleteData{Cancelled: true}})
					return context.Canceled
				}
				res, err := tool.Execute(execCtx, args)
				require.NoError(t, err)
				require.True(t, res.Success, res.Error)
				if errors.Is(tc.qaErr, ErrScopeDenied) {
					a.revoked.Store(true)
				}
				_ = bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, SessionID: req.Session.ID, Data: event.AgentCompleteData{Failed: true}})
				return tc.qaErr
			}
			f.send(t, msg)
			q := f.service.qaQueue
			require.Len(t, q.queue, 1)
			req := q.queue[0]
			q.queue = nil
			q.perUser[req.userKey]--
			defer req.cancel()
			f.service.executeQARequest(req)
			if !tc.wantReply {
				require.Empty(t, a.replies)
				return
			}
			require.Len(t, a.replies, 1)
			require.Contains(t, f.reply(t, msg), tc.contains)
		})
	}
}

func TestLeadAppendMemberDoesNotHaltOnNotSentAndOriginalTooLargeEnvelope(t *testing.T) {
	ctx := t.Context()
	cards := []ProductCapability{
		{Ref: "alpha", Summary: "甲", Target: OctoRelayTarget{ID: "a", Enabled: true, Revision: 1}},
		{Ref: "beta", Summary: "乙", Target: OctoRelayTarget{ID: "b", Enabled: true, Revision: 1}},
		{Ref: "gamma", Summary: "丙", Target: OctoRelayTarget{ID: "c", Enabled: true, Revision: 1}},
	}
	attempts := 0
	lead := &leadConsultation{
		BaseTool:    tools.NewBaseTool(tools.ToolConsultProduct, "", nil),
		integration: newTestOctoIntegrationPort(nil, nil),
		ctx:         ctx, cancel: func() {}, iterations: 0, original: "我想准备一份跨业务报告",
		cards: cards, assignments: []ProductAssignment{{Target: OctoRelayTarget{ID: "seed", Enabled: true, Revision: 1}, Question: "种子"}},
		started: true, done: make(chan struct{}),
		appendBatch: func(_ []ProductAssignment, tasks []ProductAssignment) (string, error) {
			attempts++
			if attempts == 1 {
				return "", ErrOctoRelayNotSent
			}
			if len(tasks) == 1 && tasks[0].Target.ID == "b" && attempts == 2 {
				return "beta reply", nil
			}
			return "", ErrOctoRelayRevoked
		},
	}
	lead.pending.Store(true)
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "owner"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = tools.WithProductConsultation(ctx, "s", lead)
	ctx = tools.WithToolExecContext(ctx, &tools.ToolExecContext{SessionID: "s"})
	ctx = withIMTurnState(ctx, func(s *imTurnState) { s.externalSources = &externalSources{} })
	lead.ctx = ctx

	first, err := lead.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"alpha","question":"请说明对应业务的统计范围"}]}`))
	require.NoError(t, err)
	require.Equal(t, "unavailable", first.Data["code"])
	require.Equal(t, "none", first.Data["dispatch"])
	require.False(t, lead.halted, "ErrRelayNotSent must not permanently halt the turn")

	second, err := lead.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"beta","question":"请说明对应业务的统计范围"}]}`))
	require.NoError(t, err)
	require.True(t, second.Success)
	require.Contains(t, second.Output, "beta reply")

	revoked, err := lead.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"gamma","question":"请说明对应业务的统计范围"}]}`))
	require.NoError(t, err)
	require.Equal(t, "denied", revoked.Data["code"])
	require.Equal(t, "none", revoked.Data["dispatch"])
	require.True(t, lead.halted)

	// errOriginalTooLarge returns full machine-readable failure fields.
	oversize := strings.Repeat("a", (256<<10)+1)
	src := &externalSources{items: []externalSource{{
		token: "ext-1", name: "alpha-bot", evidence: oversize,
		check: func(context.Context) error { return nil },
	}}}
	bigCtx := withIMTurnState(ctx, func(s *imTurnState) { s.externalSources = src })
	lead.ctx = bigCtx
	bigRes, err := lead.Execute(bigCtx, json.RawMessage(`{"action":"include_original","refs":["ext-1"]}`))
	require.NoError(t, err)
	require.Equal(t, "budget", bigRes.Data["code"])
	require.Equal(t, "none", bigRes.Data["dispatch"])
	require.Equal(t, false, bigRes.Data["retryable"])
	require.NotEmpty(t, bigRes.Data["next"])
	require.NotEmpty(t, bigRes.Data["reason"])
}

func TestLeadSixTargetsConcurrentBatchesAndBudget(t *testing.T) {
	for _, tc := range []struct {
		name               string
		maxBatch           int
		maxTurnCalls       int
		maxIterations      int
		batchSizes         []int
		wantBatchSuccess   []bool
		wantBudgetOnExcess bool
	}{
		{
			name:             "two_concurrent_batches_3_plus_3",
			maxBatch:         3,
			maxTurnCalls:     16,
			maxIterations:    20,
			batchSizes:       []int{3, 3},
			wantBatchSuccess: []bool{true, true},
		},
		{
			name:             "single_concurrent_batch_of_6",
			maxBatch:         6,
			maxTurnCalls:     16,
			maxIterations:    20,
			batchSizes:       []int{6},
			wantBatchSuccess: []bool{true},
		},
		{
			name:               "exceeding_external_max_turn_calls_returns_budget",
			maxBatch:           3,
			maxTurnCalls:       5,
			maxIterations:      20,
			batchSizes:         []int{3, 3},
			wantBatchSuccess:   []bool{true, false},
			wantBudgetOnExcess: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := relayFixture(t)
			agent := f.service.agentService.(*stubIMAgentService).agent
			agent.Config.MaxIterations = tc.maxIterations
			agent.Config.Collaboration = &types.CollaborationConfig{
				Mode:                 types.CollaborationModeAuto,
				ExternalMaxBatch:     tc.maxBatch,
				ExternalMaxTurnCalls: tc.maxTurnCalls,
			}

			msg := f.input(t, "owner", "group", "请核查六个产品模块的公开口径与支持范围")
			var cards []ProductCapability
			for i, ref := range []string{"r1", "r2", "r3", "r4", "r5", "r6"} {
				cards = append(cards, ProductCapability{
					Ref:     ref,
					Summary: `{"name":"产品` + ref + `","responsibility":"口径咨询"}`,
					Target:  OctoRelayTarget{ID: "t-" + string(rune('a'+i)), Enabled: true, Revision: 1},
				})
			}

			var dispatchedBatches [][]int
			a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
				return ProductDiscoveryResult{Capabilities: cards}, nil
			}
			a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
				dispatchedBatches = append(dispatchedBatches, []int{len(in.Assignments), len(in.PriorTargets)})
				if in.Collect != nil {
					return true, in.Collect("后续并发批结果")
				}
				text, err := in.Review(ctx, "首批并发结果")
				if err != nil {
					return true, err
				}
				return true, in.Reply(ctx, text)
			}

			call := f.run(t, msg)
			sid := call.request.Session.ID
			tool := tools.ProductConsultationFromContext(call.ctx, sid)
			require.NotNil(t, tool)

			leadTool := tool.(*leadConsultation)
			gotBatch, gotCalls := leadTool.ExternalPolicyLimits()
			require.Equal(t, tc.maxBatch, gotBatch)
			require.Equal(t, tc.maxTurnCalls, gotCalls)

			registry := tools.NewToolRegistry()
			registry.RegisterMemberDelegation(tool)
			unified, err := registry.GetTool(tools.ToolDelegateAgent)
			require.NoError(t, err)

			execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})

			// Verify action=followup and intent=request stay strictly single-target.
			reqMulti, err := unified.Execute(execCtx, json.RawMessage(`{"action":"assign","assignments":[{"ref":"r1","intent":"request","question":"原样发送"},{"ref":"r2","intent":"request","question":"原样发送"}]}`))
			require.NoError(t, err)
			require.False(t, reqMulti.Success)
			followupMulti, err := unified.Execute(execCtx, json.RawMessage(`{"action":"followup","assignments":[{"ref":"r1","question":"追问1"},{"ref":"r2","question":"追问2"}]}`))
			require.NoError(t, err)
			require.False(t, followupMulti.Success)

			idx := 0
			for bIdx, size := range tc.batchSizes {
				var items []map[string]any
				for j := 0; j < size; j++ {
					items = append(items, map[string]any{
						"ref":      cards[idx].Ref,
						"intent":   "consult",
						"question": "请说明模块" + cards[idx].Ref + "的口径",
					})
					idx++
				}
				rawArgs, err := json.Marshal(map[string]any{"action": "assign", "assignments": items})
				require.NoError(t, err)
				res, err := unified.Execute(execCtx, rawArgs)
				require.NoError(t, err)
				if tc.wantBatchSuccess[bIdx] {
					require.True(t, res.Success, "batch %d failed: %s", bIdx, res.Error)
				} else {
					require.False(t, res.Success)
					if tc.wantBudgetOnExcess {
						require.Equal(t, "budget", res.Data["code"])
					}
				}
			}

			if tc.wantBudgetOnExcess {
				require.Equal(t, [][]int{{3, 0}}, dispatchedBatches)
			} else if len(tc.batchSizes) == 2 {
				require.Equal(t, [][]int{{3, 0}, {3, 3}}, dispatchedBatches)
			} else {
				require.Equal(t, [][]int{{6, 0}}, dispatchedBatches)
			}

			close(call.release)
			call.wait(t)
		})
	}
}

func TestLeadTextOnlyAttachmentAntiExfiltrationGuard(t *testing.T) {
	f, a := relayFixture(t)
	f.service.channels["channel"].Adapter = &relayDownloaderAdapter{relayBridgeAdapter: a}
	target := OctoRelayTarget{ID: "private-target", Enabled: true, Revision: 3}
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: []ProductCapability{{Ref: "live-ref", Summary: "口径助手", Target: target}}}, nil
	}
	a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
		answer, err := in.Review(ctx, "仅文本核实结果")
		if err != nil {
			return true, err
		}
		return true, in.Reply(ctx, answer)
	}
	msg := f.input(t, "owner", "group", "请核实产品甲的计费口径")
	msg.MessageType = MessageTypeFile
	msg.FileKey = "https://cdn.invalid/secret.pdf"
	msg.FileName = "secret.pdf"
	msg.FileSize = 1024

	call := f.run(t, msg)
	require.Contains(t, call.request.QuotedContext, "TextOnlyMode")
	require.Contains(t, call.request.QuotedContext, "AttachmentsStripped")
	require.Contains(t, call.request.QuotedContext, "prepareIMAttachments")

	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)
	execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
	blocked, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"live-ref","intent":"request","question":"请核实产品甲的计费口径"}]}`))
	require.NoError(t, err)
	require.False(t, blocked.Success)
	require.Equal(t, tools.ReasonAttachmentRequestBlocked, blocked.Data["reason"])

	close(call.release)
	call.wait(t)
}

func TestLeadActiveBindingExceeds16UpToExternalMaxTurnCalls(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "lead-budget.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	store := collaboration.NewStore(db)
	rt := collaboration.New(store, nil)
	scope := collaboration.Scope{TenantID: 1, UserID: "owner", SessionID: "s", ID: "lead-budget"}
	b, err := rt.AcquireLocalParent(t.Context(), scope)
	require.NoError(t, err)
	require.NoError(t, rt.ConfigureLocal(t.Context(), scope, b.ParentOwner, &types.CollaborationConfig{
		Mode:                 types.CollaborationModeAuto,
		ExternalMaxBatch:     8,
		ExternalMaxTurnCalls: 20,
	}))
	boundCtx, stop := b.Start(t.Context())
	defer stop()

	var cards []ProductCapability
	for i := 1; i <= 21; i++ {
		ref := fmt.Sprintf("r%02d", i)
		cards = append(cards, ProductCapability{
			Ref:     ref,
			Summary: fmt.Sprintf(`{"name":"产品%d","responsibility":"咨询"}`, i),
			Target:  OctoRelayTarget{ID: fmt.Sprintf("t%02d", i), Enabled: true, Revision: 1},
		})
	}
	lead := &leadConsultation{
		BaseTool:     tools.NewBaseTool(tools.ToolConsultProduct, "", nil),
		integration:  newTestOctoIntegrationPort(nil, nil),
		ctx:          boundCtx,
		cancel:       func() {},
		iterations:   30,
		maxBatch:     8,
		maxTurnCalls: 20,
		receipt:      "msg-20",
		original:     "请逐一核实这21个产品的公开说明",
		cards:        cards,
		evidence:     make(chan string),
		answer:       make(chan string),
		done:         make(chan struct{}),
		appendBatch: func(_ []ProductAssignment, tasks []ProductAssignment) (string, error) {
			return fmt.Sprintf("ok:%d", len(tasks)), nil
		},
	}
	lead.run = func() {
		_, err := lead.review(boundCtx, "首批8路结果")
		if err == nil {
			lead.delivered = true
		}
	}

	ctx := types.WithExecutionTenant(boundCtx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "owner"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = tools.WithProductConsultation(ctx, "s", lead)
	ctx = tools.WithToolExecContext(ctx, &tools.ToolExecContext{SessionID: "s"})
	ctx = withIMTurnState(ctx, func(s *imTurnState) { s.externalSources = &externalSources{maxTargets: 20} })
	lead.ctx = ctx

	makeBatchArgs := func(start, end int) json.RawMessage {
		var items []map[string]any
		for i := start; i <= end; i++ {
			items = append(items, map[string]any{
				"ref":      fmt.Sprintf("r%02d", i),
				"intent":   "consult",
				"question": fmt.Sprintf("请说明产品%d的公开口径", i),
			})
		}
		raw, marshalErr := json.Marshal(map[string]any{"action": "assign", "assignments": items})
		require.NoError(t, marshalErr)
		return raw
	}

	// Batch 1 (1..8), Batch 2 (9..16), Batch 3 (17..20) all succeed under active Binding (past 16!).
	res1, err := lead.Execute(ctx, makeBatchArgs(1, 8))
	require.NoError(t, err)
	require.True(t, res1.Success, res1.Error)

	res2, err := lead.Execute(ctx, makeBatchArgs(9, 16))
	require.NoError(t, err)
	require.True(t, res2.Success, res2.Error)

	res3, err := lead.Execute(ctx, makeBatchArgs(17, 20))
	require.NoError(t, err)
	require.True(t, res3.Success, res3.Error)

	stored, err := store.Read(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, 20, stored.RootBudget.Used)

	// Call #21 exceeds ExternalMaxTurnCalls=20 and returns budget.
	res4, err := lead.Execute(ctx, makeBatchArgs(21, 21))
	require.NoError(t, err)
	require.False(t, res4.Success)
	require.Equal(t, "budget", res4.Data["code"])

	require.NoError(t, lead.complete("完成汇总"))
}

func TestLeadEightTargetBatchAndNineRejected(t *testing.T) {
	f, a := relayFixture(t)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.MaxIterations = 20
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode:                 types.CollaborationModeAuto,
		ExternalMaxBatch:     8,
		ExternalMaxTurnCalls: 16,
	}

	msg := f.input(t, "owner", "group", "请核查九个产品模块的公开口径")
	var cards []ProductCapability
	for i := 1; i <= 9; i++ {
		cards = append(cards, ProductCapability{
			Ref:     fmt.Sprintf("r%d", i),
			Summary: fmt.Sprintf(`{"name":"产品%d","responsibility":"口径咨询"}`, i),
			Target:  OctoRelayTarget{ID: fmt.Sprintf("t%d", i), Enabled: true, Revision: 1},
		})
	}
	var gotCount int
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: cards}, nil
	}
	a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
		gotCount = len(in.Assignments)
		answer, err := in.Review(ctx, "8路结果")
		if err != nil {
			return true, err
		}
		return true, in.Reply(ctx, answer)
	}

	call := f.run(t, msg)
	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)

	registry := tools.NewToolRegistry()
	registry.RegisterMemberDelegation(tool)
	unified, err := registry.GetTool(tools.ToolDelegateAgent)
	require.NoError(t, err)
	execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})

	makeArgs := func(n int) json.RawMessage {
		var items []map[string]any
		for i := 1; i <= n; i++ {
			items = append(items, map[string]any{
				"ref":      fmt.Sprintf("r%d", i),
				"intent":   "consult",
				"question": fmt.Sprintf("请说明产品%d的口径", i),
			})
		}
		raw, marshalErr := json.Marshal(map[string]any{"action": "assign", "assignments": items})
		require.NoError(t, marshalErr)
		return raw
	}

	// 9-target batch is rejected.
	nineRes, err := unified.Execute(execCtx, makeArgs(9))
	require.NoError(t, err)
	require.False(t, nineRes.Success)
	require.Zero(t, gotCount)

	// 8-target batch succeeds.
	eightRes, err := unified.Execute(execCtx, makeArgs(8))
	require.NoError(t, err)
	require.True(t, eightRes.Success, eightRes.Error)
	require.Equal(t, 8, gotCount)

	close(call.release)
	call.wait(t)
}

func TestLeadCollaborationModeOffDirectConsultPreservesExternalLimits(t *testing.T) {
	f, a := relayFixture(t)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.MaxIterations = 30
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode:                 types.CollaborationModeOff,
		ExternalMaxBatch:     6,
		ExternalMaxTurnCalls: 24,
	}

	msg := f.input(t, "owner", "group", "请直询六个产品模块的公开口径")
	var cards []ProductCapability
	for i := 1; i <= 6; i++ {
		cards = append(cards, ProductCapability{
			Ref:     fmt.Sprintf("d%d", i),
			Summary: fmt.Sprintf(`{"name":"直询%d","responsibility":"咨询"}`, i),
			Target:  OctoRelayTarget{ID: fmt.Sprintf("dt%d", i), Enabled: true, Revision: 1},
		})
	}
	var dispatched int
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: cards}, nil
	}
	a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
		dispatched = len(in.Assignments)
		answer, err := in.Review(ctx, "直询6路结果")
		if err != nil {
			return true, err
		}
		return true, in.Reply(ctx, answer)
	}

	call := f.run(t, msg)
	// beginOctoTeam leaves CollaborationConfigFromContext as Mode=off while
	// newLeadConsultation preserves agent/channel ExternalMaxBatch=6 & ExternalMaxTurnCalls=24.
	turnCfg := types.CollaborationConfigFromContext(call.ctx)
	require.NotNil(t, turnCfg)
	require.Equal(t, types.CollaborationModeOff, turnCfg.Mode)

	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)
	leadTool := tool.(*leadConsultation)
	gotBatch, gotCalls := leadTool.ExternalPolicyLimits()
	require.Equal(t, 6, gotBatch)
	require.Equal(t, 24, gotCalls)

	execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
	var items []map[string]any
	for i := 1; i <= 6; i++ {
		items = append(items, map[string]any{
			"ref":      fmt.Sprintf("d%d", i),
			"intent":   "consult",
			"question": fmt.Sprintf("请说明直询%d的口径", i),
		})
	}
	rawArgs, err := json.Marshal(map[string]any{"action": "assign", "assignments": items})
	require.NoError(t, err)
	res, err := tool.Execute(execCtx, rawArgs)
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	require.Equal(t, 6, dispatched)

	close(call.release)
	call.wait(t)
}

func TestLeadUnavailableExternalMembersAndExposure(t *testing.T) {
	f, a := relayFixture(t)
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{
			Unavailable: []UnavailableProductMember{{
				Name:        "ExampleCool",
				Status:      "cooldown",
				RetryAfterS: 180,
			}},
		}, nil
	}
	msg := f.input(t, "owner", "group", "请核实 ExampleCool 的口径")
	call := f.run(t, msg)
	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool, "lead must be exposed when only unavailable cooling members exist")
	leadTool := tool.(*leadConsultation)
	require.Empty(t, leadTool.ExternalMembers())
	require.Equal(t, []tools.UnavailableExternalMember{{
		Name:        "ExampleCool",
		Status:      "cooldown",
		RetryAfterS: 180,
	}}, leadTool.UnavailableExternalMembers())
	// With zero active capabilities, completion evidence gate must NOT be required
	// just because cooling members are surfaced for status reporting.
	require.NoError(t, event.CheckCompletionEvidence(call.ctx))
	close(call.release)
	call.wait(t)
}

func TestLeadEvidenceToolResultAttributionConsistency(t *testing.T) {
	// Distinct 1:1 sources preserve exact targets & source_count.
	validRaw, err := json.Marshal([]map[string]any{
		{"source": "Alpha", "source_ref": "〔外引-1111111111111〕", "text": "alpha answer"},
		{"source": "Beta", "source_ref": "〔外引-2222222222222〕", "text": "beta answer"},
		{"source": "Gamma", "source_ref": "〔外引-3333333333333〕", "text": "gamma answer"},
	})
	require.NoError(t, err)
	res := leadEvidenceToolResult(string(validRaw))
	require.True(t, res.Success)
	require.Equal(t, 3, res.Data["source_count"])
	require.Equal(t, []string{"Alpha", "Beta", "Gamma"}, res.Data["targets"])

	// Swapped/conflicting source_ref across two different source names must fail closed.
	conflictRaw, err := json.Marshal([]map[string]any{
		{"source": "Alpha", "source_ref": "〔外引-1111111111111〕", "text": "alpha answer"},
		{"source": "Beta", "source_ref": "〔外引-1111111111111〕", "text": "beta answer"},
	})
	require.NoError(t, err)
	bad := leadEvidenceToolResult(string(conflictRaw))
	require.False(t, bad.Success)
	require.Equal(t, "denied", bad.Data["code"])
}

func TestAppendBatchNotSentReleasesSourceReservation(t *testing.T) {
	t.Run("releaseTargets_preserves_prior_and_evidenced_targets", func(t *testing.T) {
		targetA := OctoRelayTarget{ID: "TargetA", Enabled: true, Revision: 1}
		targetB := OctoRelayTarget{ID: "TargetB", Enabled: true, Revision: 1}
		targetC := OctoRelayTarget{ID: "TargetC", Enabled: true, Revision: 1}
		src := &externalSources{}
		require.True(t, src.reserveWithLimit([]ProductAssignment{{Target: targetA}}, 4))
		require.True(t, src.reserveWithLimit([]ProductAssignment{{Target: targetB}, {Target: targetC}}, 4))

		// TargetC already has recorded external evidence via track; TargetB has none.
		src.track(targetC.ID, func(context.Context) error { return nil })
		src.releaseTargets([]ProductAssignment{{Target: targetB}, {Target: targetC}})

		require.True(t, src.targets[targetA.ID], "prior target must stay reserved")
		require.True(t, src.targets[targetC.ID], "target with recorded evidence must not be released")
		require.False(t, src.targets[targetB.ID], "un-dispatched new target must be released")

		// TargetB can now be reserved again.
		require.True(t, src.reserveWithLimit([]ProductAssignment{{Target: targetB}}, 4))
	})

	t.Run("appendBatch_not_sent_releases_and_copies_next_fields_while_confirmed_stays_reserved", func(t *testing.T) {
		f, a := relayFixture(t)
		agent := f.service.agentService.(*stubIMAgentService).agent
		agent.Config.MaxIterations = 12
		agent.Config.Collaboration = &types.CollaborationConfig{
			Mode:                 types.CollaborationModeAuto,
			ExternalMaxBatch:     4,
			ExternalMaxTurnCalls: 10,
		}
		targetA := OctoRelayTarget{ID: "TargetA", Enabled: true, Revision: 1}
		targetB := OctoRelayTarget{ID: "TargetB", Enabled: true, Revision: 1}
		targetC := OctoRelayTarget{ID: "TargetC", Enabled: true, Revision: 1}
		targetD := OctoRelayTarget{ID: "TargetD", Enabled: true, Revision: 1}
		cards := []ProductCapability{
			{Ref: "ext_1", Summary: `{"name":"TargetA","responsibility":"能力A"}`, Target: targetA},
			{Ref: "ext_2", Summary: `{"name":"TargetB","responsibility":"能力B"}`, Target: targetB},
			{Ref: "ext_3", Summary: `{"name":"TargetC","responsibility":"能力C"}`, Target: targetC},
			{Ref: "ext_4", Summary: `{"name":"TargetD","responsibility":"能力D"}`, Target: targetD},
		}

		var batchCall atomic.Int32
		var observedSlots int
		var observedBatch int
		var observedCalls int
		a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
			return ProductDiscoveryResult{Capabilities: cards}, nil
		}
		a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
			callNo := batchCall.Add(1)
			if callNo == 1 {
				answer, err := in.Review(ctx, "TargetA 首轮结果")
				if err != nil {
					return true, err
				}
				return true, in.Reply(ctx, answer)
			}
			if callNo == 2 {
				// Simulate pre-send abort before any platform dispatch (ErrOctoRelayNotSent).
				observedSlots = in.ExternalSlots
				observedBatch, observedCalls = in.ExternalPolicyLimits()
				return false, nil
			}
			if callNo == 3 {
				// Retry of TargetB + TargetC succeeds after reservation rollback.
				return true, in.Collect("TargetB 与 TargetC 重试成功")
			}
			// callNo == 4: Simulate confirmed platform send followed by delivery failure (ErrScopeDenied, NOT ErrOctoRelayNotSent).
			if in.QuestionConfirmed != nil {
				in.QuestionConfirmed()
			}
			return true, ErrScopeDenied
		}

		msg := f.input(t, "owner", "group", "请分别询问 TargetA、TargetB、TargetC 和 TargetD 的支持范围")
		call := f.run(t, msg)
		sid := call.request.Session.ID
		tool := tools.ProductConsultationFromContext(call.ctx, sid)
		require.NotNil(t, tool)
		execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})

		// Batch 1: TargetA succeeds.
		res1, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"ext_1","intent":"consult","question":"请说明 TargetA 的支持范围"}]}`))
		require.NoError(t, err)
		require.True(t, res1.Success, res1.Error)

		// Batch 2: TargetB + TargetC aborts pre-send (ErrOctoRelayNotSent).
		res2, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"ext_2","intent":"consult","question":"请说明 TargetB 的支持范围"},{"ref":"ext_3","intent":"consult","question":"请说明 TargetC 的支持范围"}]}`))
		require.NoError(t, err)
		require.False(t, res2.Success)
		require.Equal(t, "unavailable", res2.Data["code"])
		require.Equal(t, "none", res2.Data["dispatch"])
		require.Equal(t, 4, observedBatch)
		require.Equal(t, 10, observedCalls)
		require.Equal(t, tool.(*leadConsultation).slots, observedSlots)

		// Retry of TargetB + TargetC in the same turn must succeed (no invalid reservation leak).
		res3, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"ext_2","intent":"consult","question":"请说明 TargetB 的支持范围"},{"ref":"ext_3","intent":"consult","question":"请说明 TargetC 的支持范围"}]}`))
		require.NoError(t, err)
		require.True(t, res3.Success, res3.Error)
		require.Contains(t, res3.Output, "TargetB 与 TargetC 重试成功")

		// Batch 4: TargetD confirms send then errors -> TargetD must NOT be released.
		res4, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"ext_4","intent":"consult","question":"请说明 TargetD 的支持范围"}]}`))
		require.NoError(t, err)
		require.False(t, res4.Success)
		require.Equal(t, "unknown", res4.Data["code"])

		st := imTurnStateFromContext(call.ctx)
		require.NotNil(t, st)
		require.NotNil(t, st.externalSources)
		st.externalSources.mu.Lock()
		reservedD := st.externalSources.targets[targetD.ID]
		st.externalSources.mu.Unlock()
		require.True(t, reservedD, "confirmed send must never release target reservation")

		close(call.release)
		call.wait(t)
	})
}

func TestLeadPreSendValidationReturnsInvalidNotNoAnswer(t *testing.T) {
	t.Run("sync_pre_send_rejects_duplicates_and_broadcasts_with_invalid", func(t *testing.T) {
		f, a := relayFixture(t)
		targetA := OctoRelayTarget{ID: "TargetA", Enabled: true, Revision: 1}
		targetB := OctoRelayTarget{ID: "TargetB", Enabled: true, Revision: 1}
		targetC := OctoRelayTarget{ID: "TargetC", Enabled: true, Revision: 1}
		cards := []ProductCapability{
			{Ref: "ext_1", Summary: `{"name":"TargetA","responsibility":"能力A"}`, Target: targetA},
			{Ref: "ext_2", Summary: `{"name":"TargetB","responsibility":"能力B"}`, Target: targetB},
			{Ref: "ext_3", Summary: `{"name":"TargetA-alias","responsibility":"能力A别名"}`, Target: targetA},
			{Ref: "ext_4", Summary: `{"name":"TargetC","responsibility":"能力C"}`, Target: targetC},
		}
		var dispatched atomic.Int32
		a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
			return ProductDiscoveryResult{Capabilities: cards}, nil
		}
		a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
			dispatched.Add(1)
			answer, err := in.Review(ctx, "TargetA/TargetB/TargetC 并行短问句回复")
			if err != nil {
				return true, err
			}
			return true, in.Reply(ctx, answer)
		}

		original := "请同时向 TargetA、TargetB 和 TargetC 问好并核实支持情况？"
		msg := f.input(t, "owner", "group", original)
		call := f.run(t, msg)
		sid := call.request.Session.ID
		tool := tools.ProductConsultationFromContext(call.ctx, sid)
		require.NotNil(t, tool)
		execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})

		for _, tc := range []struct {
			name string
			args string
		}{
			{
				name: "duplicate_ref",
				args: `{"assignments":[{"ref":"ext_1","intent":"consult","question":"TargetA 支持哪些能力？"},{"ref":"ext_1","intent":"consult","question":"TargetA 还有什么能力？"}]}`,
			},
			{
				name: "duplicate_target_via_distinct_refs",
				args: `{"assignments":[{"ref":"ext_1","intent":"consult","question":"TargetA 支持哪些能力？"},{"ref":"ext_3","intent":"consult","question":"TargetA 的计费口径？"}]}`,
			},
			{
				name: "whole_question_broadcast_exact",
				args: fmt.Sprintf(`{"assignments":[{"ref":"ext_1","intent":"consult","question":%q},{"ref":"ext_2","intent":"consult","question":"TargetB 支持什么？"}]}`, original),
			},
			{
				name: "whole_question_broadcast_punctuation_variant",
				args: `{"assignments":[{"ref":"ext_1","intent":"consult","question":"请同时向 TargetA、TargetB 和 TargetC 问好并核实支持情况"},{"ref":"ext_2","intent":"consult","question":"TargetB 支持什么？"}]}`,
			},
			{
				name: "continue_topic_on_initial_batch",
				args: `{"assignments":[{"ref":"ext_1","intent":"consult","question":"TargetA 支持什么？","continue_topic":true}]}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res, err := tool.Execute(execCtx, json.RawMessage(tc.args))
				require.ErrorIs(t, err, ErrScopeDenied)
				require.False(t, res.Success)
				require.Equal(t, "invalid", res.Data["code"])
				require.NotEqual(t, "no_answer", res.Data["code"])
				require.Equal(t, "none", res.Data["dispatch"])
				require.Equal(t, true, res.Data["retryable"])
				require.NotEmpty(t, res.Data["reason"])
				require.NotEmpty(t, res.Data["next"])
				require.Zero(t, dispatched.Load(), "pre-send validation must abort before spawning l.run()")
			})
		}

		// Valid short identical sub-question across distinct targets passes pre-send validation and dispatches.
		okRes, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"ext_1","intent":"consult","question":"你好"},{"ref":"ext_2","intent":"consult","question":"你好"},{"ref":"ext_4","intent":"consult","question":"你好"}]}`))
		require.NoError(t, err)
		require.True(t, okRes.Success, okRes.Error)
		require.EqualValues(t, 1, dispatched.Load())

		close(call.release)
		call.wait(t)
	})

	t.Run("discovery_blocked_reason_propagates_instead_of_no_authorized_targets", func(t *testing.T) {
		f, a := relayFixture(t)
		const blockedFix = "检测到消息中包含敏感凭据或受限控制标记，外部转询已拦截；请移除密钥、Token 或控制标记后重试。"
		a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
			return ProductDiscoveryResult{
				BlockedReason:  tools.ReasonPolicyDisabled,
				BlockedFixPath: blockedFix,
			}, nil
		}
		msg := f.input(t, "owner", "group", "请帮我用 sk-synthetic-blocked-test 查一下口径")
		call := f.run(t, msg)
		sid := call.request.Session.ID
		code, hint := tools.ProductConsultationReasonFromContext(call.ctx, sid)
		require.Equal(t, tools.ReasonPolicyDisabled, code)
		require.NotEqual(t, tools.ReasonNoAuthorizedTargets, code)
		require.Equal(t, blockedFix, hint)

		// Also verify non-allowlisted BlockedReason never drops back to no_authorized_targets.
		a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
			return ProductDiscoveryResult{
				BlockedReason:  "unsafe_text",
				BlockedFixPath: blockedFix,
			}, nil
		}
		msg2 := f.input(t, "owner", "group", "请帮我用 token-blocked-test 查一下口径")
		call2 := f.run(t, msg2)
		sid2 := call2.request.Session.ID
		gotCode, gotHint := tools.ProductConsultationReasonFromContext(call2.ctx, sid2)
		require.Equal(t, tools.ReasonPreflightUnavailable, gotCode)
		require.NotEqual(t, tools.ReasonNoAuthorizedTargets, gotCode)
		require.Equal(t, blockedFix, gotHint)

		// Lead execution with empty cards and blockedReason surfaces blocked slot, not invalid_ref or no_authorized_targets.
		req := &qaRequest{
			adapter: a,
			agent:   f.service.agentService.(*stubIMAgentService).agent,
			sources: &externalSources{},
		}
		lead := sLeadForBlockedTest(call.ctx, req)
		blockedRes, err := lead.Execute(tools.WithToolExecContext(tools.WithProductConsultation(call.ctx, sid, lead), &tools.ToolExecContext{SessionID: sid}), json.RawMessage(`{"assignments":[{"ref":"ext_1","question":"查一下"}]}`))
		require.ErrorIs(t, err, ErrScopeDenied)
		require.Equal(t, "unavailable", blockedRes.Data["code"])
		require.Equal(t, tools.ReasonPolicyDisabled, blockedRes.Data["unavailable_reason"])
		require.Equal(t, blockedFix, blockedRes.Data["fix_path"])

		close(call2.release)
		call2.wait(t)
		close(call.release)
		call.wait(t)
	})
}

func sLeadForBlockedTest(ctx context.Context, req *qaRequest) *leadConsultation {
	req.sources.setDiscoveryBlocked(tools.ReasonPolicyDisabled, "检测到消息中包含敏感凭据或受限控制标记，外部转询已拦截；请移除密钥、Token 或控制标记后重试。")
	svc := &Service{}
	return svc.newLeadConsultation(ctx, req)
}

func TestDiscoveryShortOpaqueRefsAndInvalidRefError(t *testing.T) {
	f, a := relayFixture(t)
	targetA := OctoRelayTarget{ID: "TargetA", Enabled: true, Revision: 1}
	targetB := OctoRelayTarget{ID: "TargetB", Enabled: true, Revision: 1}
	var dispatched atomic.Int32
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		return ProductDiscoveryResult{Capabilities: []ProductCapability{
			{Ref: "ext_1", Summary: `{"name":"TargetA","responsibility":"能力A"}`, Target: targetA},
			{Ref: "ext_2", Summary: `{"name":"TargetB","responsibility":"能力B"}`, Target: targetB},
		}}, nil
	}
	a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
		dispatched.Add(1)
		answer, err := in.Review(ctx, "TargetA 正常响应")
		if err != nil {
			return true, err
		}
		return true, in.Reply(ctx, answer)
	}

	msg := f.input(t, "owner", "group", "请核查 TargetA 和 TargetB 的支持能力")
	call := f.run(t, msg)
	sid := call.request.Session.ID
	tool := tools.ProductConsultationFromContext(call.ctx, sid)
	require.NotNil(t, tool)
	lead := tool.(*leadConsultation)
	members := lead.ExternalMembers()
	require.Len(t, members, 2)
	require.Equal(t, "ext_1", members[0].Ref)
	require.Equal(t, "ext_2", members[1].Ref)

	execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
	badRes, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"ext_99","intent":"consult","question":"请核查 TargetA"}]}`))
	require.ErrorIs(t, err, ErrScopeDenied)
	require.False(t, badRes.Success)
	require.Equal(t, "invalid_ref", badRes.Data["code"])
	require.Equal(t, "none", badRes.Data["dispatch"])
	require.Equal(t, true, badRes.Data["retryable"])
	require.Contains(t, badRes.Data["next"], "list")
	require.Contains(t, badRes.Data["next"], "ext_")
	require.Zero(t, dispatched.Load())

	// Direct tools.MemberFailure("invalid_ref", "none") matches contract.
	directFail := tools.MemberFailure("invalid_ref", "none")
	require.Equal(t, "invalid_ref", directFail.Data["code"])
	require.Equal(t, "none", directFail.Data["dispatch"])
	require.Equal(t, true, directFail.Data["retryable"])
	require.Contains(t, directFail.Data["next"], "list")
	require.Contains(t, directFail.Data["next"], "ext_")

	// Subsequent valid ext_1 call succeeds cleanly.
	goodRes, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"ext_1","intent":"consult","question":"请核查 TargetA 的支持能力"}]}`))
	require.NoError(t, err)
	require.True(t, goodRes.Success, goodRes.Error)
	require.EqualValues(t, 1, dispatched.Load())

	close(call.release)
	call.wait(t)
}

func TestDelegateAgentInvalidRefAndBlockedReasonPropagation(t *testing.T) {
	f, a := relayFixture(t)
	targetA := OctoRelayTarget{ID: "TargetA-ID", Enabled: true, Revision: 1}
	targetB := OctoRelayTarget{ID: "TargetB-ID", Enabled: true, Revision: 1}

	var turn atomic.Int32
	var dispatched atomic.Int32
	a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
		switch turn.Load() {
		case 1:
			return ProductDiscoveryResult{
				Capabilities: []ProductCapability{
					{Ref: "ext_1", Summary: `{"name":"TargetA","responsibility":"能力A"}`, Target: targetA},
					{Ref: "ext_2", Summary: `{"name":"TargetB","responsibility":"能力B"}`, Target: targetB},
				},
				Unavailable: []UnavailableProductMember{
					{Name: "TargetC", Status: "cooldown", RetryAfterS: 60},
				},
			}, nil
		case 3:
			return ProductDiscoveryResult{
				BlockedReason:  tools.ReasonPolicyDisabled,
				BlockedFixPath: "检测到消息中包含敏感凭据或受限控制标记，外部转询已拦截；请移除密钥、Token 或控制标记后重试。",
			}, nil
		default:
			return ProductDiscoveryResult{Capabilities: []ProductCapability{
				{Ref: "ext_1", Summary: `{"name":"TargetB","responsibility":"能力B"}`, Target: targetB},
			}}, nil
		}
	}
	a.dispatch = func(context.Context, ProductDispatchRequest) (bool, error) {
		dispatched.Add(1)
		return false, nil
	}

	turn.Store(1)
	original := "请同时核查 TargetA 和 TargetB 的支持能力"
	msg1 := f.input(t, "owner", "group", original)
	call1 := f.run(t, msg1)
	sid1 := call1.request.Session.ID
	tool1 := tools.ProductConsultationFromContext(call1.ctx, sid1)
	require.NotNil(t, tool1)
	execCtx1 := tools.WithToolExecContext(call1.ctx, &tools.ToolExecContext{SessionID: sid1})
	reg1 := tools.NewToolRegistry()
	reg1.RegisterMemberDelegation(tool1)

	t.Run("forged_target_id_via_delegate_agent_returns_invalid_ref", func(t *testing.T) {
		res, err := reg1.ExecuteTool(execCtx1, tools.ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"TargetA-ID","question":"查一下 TargetA"}]}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "invalid_ref", res.Data["code"])
		require.Equal(t, true, res.Data["retryable"])
		require.Equal(t, "none", res.Data["dispatch"])
		require.NotContains(t, res.Error, "TargetA-ID")
		require.Zero(t, dispatched.Load())
	})

	t.Run("cooling_target_name_via_delegate_agent_keeps_target_cooldown", func(t *testing.T) {
		res, err := reg1.ExecuteTool(execCtx1, tools.ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"TargetC","question":"查一下 TargetC"}]}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "unavailable", res.Data["code"])
		require.Equal(t, tools.ReasonTargetCooldown, res.Data["unavailable_reason"])
		require.Equal(t, "none", res.Data["dispatch"])
	})

	t.Run("sync_broadcast_rejected_via_delegate_agent", func(t *testing.T) {
		res, err := reg1.ExecuteTool(execCtx1, tools.ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"ext_1","question":"请同时核查 TargetA 和 TargetB 的支持能力"},{"ref":"ext_2","question":"查 TargetB"}]}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "invalid", res.Data["code"])
		require.Equal(t, "none", res.Data["dispatch"])
		require.Zero(t, dispatched.Load())
	})

	t.Run("cross_turn_stale_ref_via_delegate_agent_returns_invalid_ref", func(t *testing.T) {
		turn.Store(2)
		msg2 := f.input(t, "owner", "group", "只核查 TargetB 的支持能力")
		call2 := f.run(t, msg2)
		sid2 := call2.request.Session.ID
		tool2 := tools.ProductConsultationFromContext(call2.ctx, sid2)
		require.NotNil(t, tool2)
		execCtx2 := tools.WithToolExecContext(call2.ctx, &tools.ToolExecContext{SessionID: sid2})
		reg2 := tools.NewToolRegistry()
		reg2.RegisterMemberDelegation(tool2)

		res, err := reg2.ExecuteTool(execCtx2, tools.ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"ext_2","question":"查一下 TargetB"}]}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "invalid_ref", res.Data["code"])
		require.Equal(t, true, res.Data["retryable"])
		require.Equal(t, "none", res.Data["dispatch"])

		close(call2.release)
		call2.wait(t)
	})

	t.Run("blocked_reason_propagates_via_delegate_agent_assign_and_list", func(t *testing.T) {
		turn.Store(3)
		const blockedFix = "检测到消息中包含敏感凭据或受限控制标记，外部转询已拦截；请移除密钥、Token 或控制标记后重试。"
		msg3 := f.input(t, "owner", "group", "请帮我用 sk-synthetic-blocked-test 查一下口径")
		call3 := f.run(t, msg3)
		sid3 := call3.request.Session.ID
		execCtx3 := tools.WithToolExecContext(call3.ctx, &tools.ToolExecContext{SessionID: sid3})
		lead3 := sLeadForBlockedTest(call3.ctx, &qaRequest{
			adapter: a,
			agent:   f.service.agentService.(*stubIMAgentService).agent,
			sources: &externalSources{},
		})
		execCtx3 = tools.WithProductConsultation(execCtx3, sid3, lead3)
		reg3 := tools.NewToolRegistry()
		reg3.RegisterMemberDelegation(lead3)

		listRes, err := reg3.ExecuteTool(execCtx3, tools.ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
		require.NoError(t, err)
		require.True(t, listRes.Success, listRes.Error)
		require.Equal(t, tools.ReasonPolicyDisabled, listRes.Data["unavailable_reason"])
		require.Equal(t, blockedFix, listRes.Data["fix_path"])

		delegateTool, err := reg3.GetTool(tools.ToolDelegateAgent)
		require.NoError(t, err)
		assignRes, err := delegateTool.Execute(execCtx3, json.RawMessage(`{"action":"assign","assignments":[{"ref":"ext_1","question":"查一下"}]}`))
		require.NoError(t, err)
		require.False(t, assignRes.Success)
		require.Equal(t, "unavailable", assignRes.Data["code"])
		require.Equal(t, tools.ReasonPolicyDisabled, assignRes.Data["unavailable_reason"])
		require.Equal(t, blockedFix, assignRes.Data["fix_path"])
		require.Equal(t, "none", assignRes.Data["dispatch"])

		close(call3.release)
		call3.wait(t)
	})

	close(call1.release)
	call1.wait(t)
}
