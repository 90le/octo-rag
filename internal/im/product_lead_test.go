package im

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestExternalDirectoryProjection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lead := &leadConsultation{ctx: ctx, cards: []ProductCapability{
		{Ref: "current", Summary: `{"name":"示例","responsibility":"指标查询","aliases":["示例助手"],"private":"secret"}`, Target: oi.RelayTarget{Enabled: true, ID: "secret-id"}},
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
			target := oi.RelayTarget{ID: "private-target", Enabled: true, Revision: 3}
			var dispatched atomic.Int32
			a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
				if in.Discover != nil {
					in.Discover([]ProductCapability{{Ref: "live-ref", Summary: "标准维度咨询", Target: target}})
					return false, nil
				}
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
						require.Equal(t, "unavailable", failure.Data["code"])
						require.Equal(t, "none", failure.Data["dispatch"])
						require.Equal(t, false, failure.Data["retryable"])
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
	target := oi.RelayTarget{ID: "private", TenantID: b.tenantID, Revision: 2, Enabled: true}
	team := &oi.TeamTemplate{FixedTeam: &oi.FixedTeam{Seats: []oi.TeamSeat{
		{Kind: oi.TeamProduct, Name: "metrics", Ref: target.ID, Revision: 2},
		{Kind: oi.TeamProduct, Name: "stale", Ref: target.ID, Revision: 1},
	}}}
	turn := &octoTeamTurn{authorize: func(context.Context) error { return nil }}
	parent := &collaboration.Binding{Scope: collaboration.Scope{TenantID: b.tenantID, SessionID: b.sessionID}}
	assigned := 0
	a.run = func(_ context.Context, in ProductRelayInput) (bool, error) {
		require.Nil(t, in.Model)
		require.NotNil(t, in.Fixed)
		if in.Discover != nil {
			require.Empty(t, in.Assignments)
			in.Discover([]ProductCapability{{Ref: "ephemeral", Summary: "指标口径", Target: target}})
			return false, nil
		}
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
				cards = append(cards, ProductCapability{Ref: ref, Summary: "成员" + ref, Target: oi.RelayTarget{ID: ref, Enabled: true, Revision: 1}})
			}
			var calls atomic.Int32
			a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
				if in.Discover != nil {
					in.Discover(cards)
					return false, nil
				}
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
		{Ref: "one", Summary: "口径", Target: oi.RelayTarget{ID: "a", Enabled: true, Revision: 1}},
		{Ref: "two", Summary: "数据", Target: oi.RelayTarget{ID: "b", Enabled: true, Revision: 1}},
	}
	var extras atomic.Int32
	a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
		if in.Discover != nil {
			in.Discover(cards)
			return false, nil
		}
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
	for _, tc := range []struct{ iterations, total, member int }{{0, 16, 16}, {types.UnlimitedMaxIterations, 16, 16}, {-5, 0, 0}, {1, 0, 0}, {2, 1, 1}, {9, 8, 8}, {1000, types.MaxCollaborationMembers, types.MaxCollaborationMembers}} {
		total, member := ExternalTurnBudget(tc.iterations)
		require.Equal(t, tc.total, total)
		require.Equal(t, tc.member, member)
	}
}

func TestLeadRefusesPartialAuthorityAndRelabeling(t *testing.T) {
	f, a := relayFixture(t)
	var count atomic.Int32
	a.run = func(_ context.Context, in ProductRelayInput) (bool, error) {
		if in.Discover != nil {
			in.Discover([]ProductCapability{{Ref: "A", Summary: "流程", Target: oi.RelayTarget{ID: "first", Enabled: true, Revision: 1}}})
			return false, nil
		}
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
	a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
		if in.Discover != nil {
			in.Discover([]ProductCapability{{Ref: "alpha", Summary: `{"name":"Alpha","responsibility":"查询状态与能力"}`, Target: oi.RelayTarget{ID: "first", Enabled: true, Revision: 1}}})
			return false, nil
		}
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
	a.run = func(_ context.Context, in ProductRelayInput) (bool, error) {
		if in.Discover != nil {
			in.Discover([]ProductCapability{{Ref: "A", Summary: "流程", Target: oi.RelayTarget{ID: "first", Enabled: true, Revision: 1}}})
			return false, nil
		}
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
				Target:  oi.RelayTarget{ID: "alpha", Enabled: true, Revision: 1},
			}
			a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
				if in.Discover != nil {
					in.Discover([]ProductCapability{card})
					return false, nil
				}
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
		{Ref: "alpha", Summary: "甲", Target: oi.RelayTarget{ID: "a", Enabled: true, Revision: 1}},
		{Ref: "beta", Summary: "乙", Target: oi.RelayTarget{ID: "b", Enabled: true, Revision: 1}},
		{Ref: "gamma", Summary: "丙", Target: oi.RelayTarget{ID: "c", Enabled: true, Revision: 1}},
	}
	attempts := 0
	lead := &leadConsultation{
		BaseTool: tools.NewBaseTool(tools.ToolConsultProduct, "", nil),
		ctx:      ctx, cancel: func() {}, iterations: 0, original: "我想准备一份跨业务报告",
		cards: cards, assignments: []ProductAssignment{{Target: oi.RelayTarget{ID: "seed", Enabled: true, Revision: 1}, Question: "种子"}},
		started: true, done: make(chan struct{}),
		appendMember: func(_ []ProductAssignment, task ProductAssignment) (string, error) {
			attempts++
			if attempts == 1 {
				return "", oi.ErrRelayNotSent
			}
			if task.Target.ID == "b" && attempts == 2 {
				return "beta reply", nil
			}
			return "", oi.ErrRelayRevoked
		},
	}
	lead.pending.Store(true)
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "owner"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = tools.WithProductConsultation(ctx, "s", lead)
	ctx = tools.WithToolExecContext(ctx, &tools.ToolExecContext{SessionID: "s"})
	ctx = context.WithValue(ctx, externalSourcesKey{}, &externalSources{})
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
	bigCtx := context.WithValue(ctx, externalSourcesKey{}, src)
	lead.ctx = bigCtx
	bigRes, err := lead.Execute(bigCtx, json.RawMessage(`{"action":"include_original","refs":["ext-1"]}`))
	require.NoError(t, err)
	require.Equal(t, "budget", bigRes.Data["code"])
	require.Equal(t, "none", bigRes.Data["dispatch"])
	require.Equal(t, false, bigRes.Data["retryable"])
	require.NotEmpty(t, bigRes.Data["next"])
	require.NotEmpty(t, bigRes.Data["reason"])
}
