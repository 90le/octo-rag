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
				if len(in.Assignments) != 1 || in.Assignments[0].Target != target || in.Assignments[0].Question != question || in.Review == nil || in.Assess == nil {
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
				args := json.RawMessage(`{"assignments":[{"ref":"live-ref","question":"标准维度如何配置？能举个例子吗？"}]}`)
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
	a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
		require.Nil(t, in.Model)
		require.NotNil(t, in.Fixed)
		if in.Discover != nil {
			require.Empty(t, in.Assignments)
			in.Discover([]ProductCapability{{Ref: "ephemeral", Summary: "指标口径", Target: target}})
			return false, nil
		}
		assigned++
		require.Equal(t, []ProductAssignment{{Target: target, Question: q}}, in.Assignments)
		in.Fixed.Grants["metrics"] = collaboration.FixedProductGrant{Ticket: "ticket", Close: func() {}}
		return true, nil
	}
	admission := f.service.fixedTeamAdmission(req.ctx, req, req.channel, turn, team)
	require.Nil(t, admission.Products)
	selected := map[string]string{"metrics": q}
	_, err := admission.AssignProducts(req.ctx, parent, selected)
	require.ErrorIs(t, err, ErrScopeDenied)
	roster, err := admission.ProductRoster(req.ctx, parent)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"metrics": "指标口径"}, roster)
	for _, tasks := range []map[string]string{{"stale": q}, {"metrics": "无关数据"}, {"metrics": q, "missing": q}} {
		_, err = admission.AssignProducts(req.ctx, parent, tasks)
		require.ErrorIs(t, err, ErrScopeDenied)
	}
	require.Zero(t, assigned)
	grants, err := admission.AssignProducts(req.ctx, parent, selected)
	require.NoError(t, err)
	require.Equal(t, "ticket", grants["metrics"].Ticket)
	require.Equal(t, 1, assigned)
}
