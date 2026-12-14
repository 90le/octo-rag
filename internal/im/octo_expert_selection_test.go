package im

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type testIMExperts struct {
	grants map[string][]oi.InternalExpert
	team   *oi.TeamTemplate
}

func (d testIMExperts) BoundIMTeam(_ context.Context, tenant uint64, account, scope, user, lead string) (*oi.TeamTemplate, error) {
	if tenant != 7 || account != "account" || user != "owner" || lead != "agent" || scope != "scope:group" || d.team == nil {
		return nil, nil
	}
	v := *d.team
	return &v, nil
}

func (d testIMExperts) CallableIMExperts(_ context.Context, tenant uint64, account, scope, user string) ([]oi.InternalExpert, error) {
	if tenant != 7 || account != "account" || user != "owner" {
		return nil, nil
	}
	return d.grants[scope], nil
}

func (d testIMExperts) ResolveIMExpert(ctx context.Context, tenant uint64, account, scope, user, id string, version int64) (oi.InternalExpert, error) {
	list, _ := d.CallableIMExperts(ctx, tenant, account, scope, user)
	for _, e := range list {
		if e.ID == id && e.Revision == version {
			return e, nil
		}
	}
	return oi.InternalExpert{}, ErrScopeDenied
}

func TestOctoExpertScopedSelection(t *testing.T) {
	f := newBridgeFixture(t)
	catalog := testIMExperts{grants: map[string][]oi.InternalExpert{}}
	const question = "如何配置同步任务"
	for _, scope := range []string{"scope:group", "scope:subarea", ""} {
		catalog.grants[scope] = []oi.InternalExpert{{
			ID: "expert-" + scope, AgentID: "worker", Name: "助手", Revision: 1,
			Responsibility: "仅核实文档", PositiveExamples: []string{question}, NegativeExamples: []string{"删除同步任务"},
			KnowledgeBaseIDs: []string{"other", "kb"}, AllowDelegation: true,
		}}
	}
	admit := func(user, room string) *qaRequest {
		msg := f.input(t, user, room, question)
		msg.Extra["scope_id"] = "scope:foreign"
		f.send(t, msg)
		req := f.service.qaQueue.dequeue()
		require.NotNil(t, req)
		t.Cleanup(req.cancel)
		return req
	}
	for _, room := range []string{"group", "subarea", "", "foreign"} {
		req := admit("owner", room)
		b := req.octoBinding
		sel, err := b.selectExperts(req.ctx, catalog, req.channel, req.agent, question, req.scope.KnowledgeBaseIDs, nil)
		require.NoError(t, err)
		if room == "foreign" {
			require.Nil(t, sel)
			continue
		}
		expected := "scope:" + room
		if room == "" {
			expected = ""
		}
		require.NotNil(t, sel)
		require.Equal(t, "expert-"+expected, sel.experts[0].ID)
		require.Len(t, sel.plan.Members, 1)
		member := sel.plan.Members[0]
		require.Equal(t, []string{"kb"}, member.KnowledgeBaseIDs)
		require.Empty(t, member.AgentID)
		require.Equal(t, []string{}, member.SkillNames)
		for _, q := range []string{"删除同步任务", "不要使用多智能体，" + question, "简单提问"} {
			got, err := b.selectExperts(req.ctx, catalog, req.channel, req.agent, q, req.scope.KnowledgeBaseIDs, nil)
			require.NoError(t, err)
			require.Nil(t, got)
		}
	}
	other := admit("other", "group")
	denied, err := other.octoBinding.selectExperts(other.ctx, catalog, other.channel, other.agent, question, []string{"kb"}, nil)
	require.NoError(t, err)
	require.Nil(t, denied)
	req := admit("owner", "group")
	b := req.octoBinding
	catalog.team = &oi.TeamTemplate{
		ID: "template", Revision: 2, LeadAgentID: "agent", Config: types.CollaborationConfig{
			Mode: "required", MaxConcurrency: 2, TimeoutSeconds: 40,
			Members: []types.CollaborationMember{{Name: "review", AgentID: "worker", KnowledgeBaseIDs: []string{"kb"}}},
		},
		Experts: map[string]oi.TeamExpertRef{"review": {ID: "expert-scope:group", Revision: 1}},
	}
	req.agent.Config.Collaboration = &types.CollaborationConfig{Mode: "auto", MaxConcurrency: 1, TimeoutSeconds: 60}
	resolve := func(ctx context.Context) (*octoExpertSelection, error) {
		return b.selectExperts(ctx, catalog, req.channel, req.agent, question, []string{"kb"}, nil)
	}
	selected, err := resolve(req.ctx)
	require.NoError(t, err)
	require.NotNil(t, selected)
	require.NotNil(t, selected.plan)
	require.Equal(t, 1, selected.plan.MaxConcurrency)
	require.Equal(t, 40, selected.plan.TimeoutSeconds)
	require.Equal(t, "review", selected.plan.Members[0].Name)
	require.Equal(t, []string{"kb"}, selected.localScope())
	require.NoError(t, selected.current(resolve(req.ctx)))
	catalog.team.Config.Members[0].KnowledgeBaseIDs = []string{}
	_, err = resolve(req.ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	catalog.team.Config.Members[0].KnowledgeBaseIDs = []string{"kb"}
	catalog.team.Config.Members[0].SkillNames = []string{"unapproved"}
	_, err = resolve(req.ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	catalog.team.Config.Members[0].SkillNames = nil
	catalog.team.Config.Mode = types.CollaborationModeOff
	off, err := resolve(req.ctx)
	require.NoError(t, err)
	require.NotNil(t, off)
	require.Nil(t, off.plan)
	catalog.team.Config.Mode = types.CollaborationModeRequired
	catalog.team.Revision++
	require.ErrorIs(t, selected.current(resolve(req.ctx)), ErrScopeDenied)
	catalog.team.Revision--
	expired, cancel := context.WithDeadline(req.ctx, time.Now().Add(-time.Second))
	defer cancel()
	require.ErrorIs(t, selected.current(resolve(expired)), ErrScopeDenied)
	catalog.grants["scope:group"][0].AgentID = "agent"
	catalog.team.Config.Members[0].AgentID = "agent"
	_, err = resolve(req.ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	delete(catalog.grants, "scope:group")
	require.ErrorIs(t, selected.current(resolve(req.ctx)), ErrScopeDenied)
}

func TestOctoExpertParentPolicy(t *testing.T) {
	f, a := relayFixture(t)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: "auto", MaxConcurrency: 1, TimeoutSeconds: 30}
	a.run = func(ctx context.Context, in ProductRelayInput) (bool, error) {
		p := in.JointPolicy()
		require.Equal(t, 1, p.MaxConcurrency)
		require.Equal(t, 30, p.TimeoutSeconds)
		in.Progress()
		callback := types.ChannelCollaborationFromContext(ctx)
		callback.Progress(types.ChannelCollaborationStatus{Tasks: []types.ChannelCollaborationTask{{Name: "expert", Status: "running"}}})
		callback.Progress(types.ChannelCollaborationStatus{Tasks: []types.ChannelCollaborationTask{{Name: "expert", Status: "succeeded"}}})
		require.NoError(t, in.Reply(ctx, "按来源汇总"))
		require.ErrorIs(t, in.Reply(ctx, "迟到的答复"), ErrScopeDenied)
		return true, nil
	}
	msg := f.input(t, "owner", "group", "比较两套产品")
	relayDispatch(t, f, msg)
	require.Equal(t, 1, a.cards)
	require.Equal(t, "按来源汇总", f.reply(t, msg))
	require.Equal(t, []string{"source", "source", "answer"}, a.status)
	next := f.input(t, "owner", "group", "用两个智能体调查")
	f.send(t, next)
	req := f.service.qaQueue.dequeue()
	defer req.cancel()
	recursive := collaboration.WithBinding(req.ctx, &collaboration.Binding{Child: &collaboration.Work{}})
	_, _, err := f.service.beginOctoTeam(recursive, req, req.scope.KnowledgeBaseIDs)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.True(t, f.service.handleProductRelay(recursive, req))
	require.Equal(t, 1, a.cards)
}

func TestOctoExpertSkillKeepsLeadOnly(t *testing.T) {
	f := newBridgeFixture(t)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.SkillsSelectionMode = "selected"
	agent.Config.SelectedSkills = []string{"guide"}
	msg := f.input(t, "owner", "group", "请用操作指南技能说明如何导出报表")
	call := f.run(t, msg)
	close(call.release)
	call.wait(t)
	require.Nil(t, types.ChannelCollaborationFromContext(call.ctx))
	require.Equal(t, types.CollaborationModeOff, types.CollaborationConfigFromContext(call.ctx).Mode)
	require.Empty(t, call.request.SkillNames)
	require.Equal(t, []string{"kb"}, call.request.KnowledgeBaseIDs)
	require.NotEmpty(t, f.reply(t, msg))
}

func TestOctoExpertReportDestinationDoesNotLimitSubjects(t *testing.T) {
	f := newBridgeFixture(t)
	const q = "分别汇总渠道投放与客户反馈的适用条件，生成一份报告。"
	f.send(t, f.input(t, "owner", "group", q))
	req := f.service.qaQueue.dequeue()
	defer req.cancel()
	catalog := testIMExperts{grants: map[string][]oi.InternalExpert{}, team: &oi.TeamTemplate{
		ID: "review", Revision: 1, LeadAgentID: "agent", Config: types.CollaborationConfig{Mode: "auto"}, Experts: map[string]oi.TeamExpertRef{},
	}}
	for name, topic := range map[string]string{"media": "渠道投放", "feedback": "客户反馈", "unrelated": "商品目录"} {
		e := oi.InternalExpert{ID: name, AgentID: "worker-" + name, Revision: 1, Responsibility: topic, Name: "助手" + name, KnowledgeBaseIDs: []string{"other", "kb"}, AllowDelegation: true}
		catalog.grants["scope:group"] = append(catalog.grants["scope:group"], e)
		catalog.team.Experts[name] = oi.TeamExpertRef{ID: name, Revision: 1}
		catalog.team.Config.Members = append(catalog.team.Config.Members, types.CollaborationMember{Name: name, AgentID: e.AgentID})
	}
	resolve := func(text string) *octoExpertSelection {
		got, err := req.octoBinding.selectExperts(req.ctx, catalog, req.channel, req.agent, text, req.scope.KnowledgeBaseIDs, nil)
		require.NoError(t, err)
		require.NotNil(t, got)
		return got
	}
	got := resolve(q)
	require.NotNil(t, got.plan)
	require.Len(t, got.plan.Members, 2)
	for _, member := range got.plan.Members {
		require.NotEqual(t, "unrelated", member.Name)
		require.Equal(t, []string{"kb"}, member.KnowledgeBaseIDs)
	}
	for _, text := range []string{
		"总结一份报告里的渠道投放与客户反馈。", "分别汇总这篇文档的渠道投放与客户反馈，生成一份报告。",
		"分别汇总渠道投放与未知产品，生成一份报告。", "分别汇总渠道投放与渠道投放，生成一份报告。",
	} {
		require.Nil(t, resolve(text).plan, text)
	}
	for i, e := range catalog.grants["scope:group"] {
		if e.ID == "unrelated" {
			catalog.grants["scope:group"][i].Responsibility = "客户反馈"
		}
	}
	require.Nil(t, resolve(q).plan)
}
