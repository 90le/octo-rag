package im

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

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
					_, err := tool.Execute(ctx, json.RawMessage(bad))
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

func TestLeadRequestsOneNaturalFollowup(t *testing.T) {
	for _, follow := range []bool{true, false} {
		f, a := relayFixture(t)
		msg := f.input(t, "owner", "group", "如何核实覆盖范围？")
		target := oi.RelayTarget{ID: "private-target", Enabled: true, Revision: 3}
		var asks atomic.Int32
		a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
			if in.Discover != nil {
				in.Discover([]ProductCapability{{Ref: "seat", Summary: "覆盖口径", Target: target}})
				return false, nil
			}
			if len(in.Assignments) != 1 || in.Assignments[0].Question != "请说明支持地区的核实方法" {
				return true, ErrScopeDenied
			}
			err := in.OfferFollowup(ctx, "以当期资源表为准", func(_ context.Context, q string) error {
				if q != "资源表从哪里获得" {
					return ErrScopeDenied
				}
				asks.Add(1)
				return nil
			})
			if err != nil {
				return true, err
			}
			text, err := in.Review(ctx, "以当期资源表为准，可请项目负责人提供")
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
		first := json.RawMessage(`{"assignments":[{"ref":"seat","question":"请说明支持地区的核实方法"}]}`)
		result, err := tool.Execute(ctx, first)
		require.NoError(t, err)
		require.Contains(t, result.Output, "以当期资源表为准")
		if follow {
			for _, task := range []string{`{"ref":"another","question":"资源表从哪里获得","continue_topic":true}`, `{"ref":"seat","question":"帮我导出项目甲上周报表","continue_topic":true}`} {
				bad, e := tool.Execute(ctx, json.RawMessage(`{"assignments":[`+task+`]}`))
				require.NoError(t, e)
				require.False(t, bad.Success)
			}
			result, err = tool.Execute(ctx, json.RawMessage(`{"assignments":[{"ref":"seat","question":"资源表从哪里获得","continue_topic":true}]}`))
			require.NoError(t, err)
			require.Contains(t, result.Output, "可请项目负责人提供")
			require.EqualValues(t, 1, asks.Load())
		} else {
			require.Zero(t, asks.Load())
		}
		close(call.release)
		call.wait(t)
		require.Contains(t, f.reply(t, msg), "已汇总两份报告")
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
