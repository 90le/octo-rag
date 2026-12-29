package im

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type testIMExperts struct {
	grants map[string][]OctoInternalExpert
	team   *OctoTeamTemplate
}

func (d testIMExperts) BoundIMTeam(_ context.Context, tenant uint64, account, scope, user, lead string) (*OctoTeamTemplate, error) {
	if tenant != 7 || account != "account" || user != "owner" || lead != "agent" || scope != "scope:group" || d.team == nil {
		return nil, nil
	}
	v := *d.team
	return &v, nil
}

func (d testIMExperts) CallableIMExperts(_ context.Context, tenant uint64, account, scope, user string) ([]OctoInternalExpert, error) {
	if tenant != 7 || account != "account" || user != "owner" {
		return nil, nil
	}
	return d.grants[scope], nil
}

func (d testIMExperts) ResolveIMExpert(ctx context.Context, tenant uint64, account, scope, user, id string, version int64) (OctoInternalExpert, error) {
	list, _ := d.CallableIMExperts(ctx, tenant, account, scope, user)
	for _, e := range list {
		if e.ID == id && e.Revision == version {
			return e, nil
		}
	}
	return OctoInternalExpert{}, ErrScopeDenied
}

func TestOctoExpertScopedSelection(t *testing.T) {
	f := newBridgeFixture(t)
	catalog := testIMExperts{grants: map[string][]OctoInternalExpert{}}
	const question = "如何配置同步任务"
	for _, scope := range []string{"scope:group", "scope:subarea", ""} {
		catalog.grants[scope] = []OctoInternalExpert{{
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
		require.Len(t, sel.candidates, 1)
		member := sel.candidates[0]
		require.Equal(t, []string{"kb"}, member.KnowledgeBaseIDs)
		require.Empty(t, member.AgentID)
		require.Equal(t, []string{}, member.SkillNames)
		for _, q := range []string{"删除同步任务", "同步如何配置？删除同步任务？"} {
			got, err := b.selectExperts(req.ctx, catalog, req.channel, req.agent, q, req.scope.KnowledgeBaseIDs, nil)
			require.NoError(t, err)
			require.Equal(t, sel, got)
		}
		{
			q := "/no-internal " + question
			got, err := b.selectExperts(req.ctx, catalog, req.channel, req.agent, q, req.scope.KnowledgeBaseIDs, nil)
			require.NoError(t, err)
			require.Nil(t, got)
		}
		{
			q := "不要使用多智能体，" + question
			got, err := b.selectExperts(req.ctx, catalog, req.channel, req.agent, q, req.scope.KnowledgeBaseIDs, nil)
			require.NoError(t, err)
			require.NotNil(t, got)
		}
	}
	other := admit("other", "group")
	denied, err := other.octoBinding.selectExperts(other.ctx, catalog, other.channel, other.agent, question, []string{"kb"}, nil)
	require.NoError(t, err)
	require.Nil(t, denied)
	req := admit("owner", "group")
	b := req.octoBinding
	catalog.team = &OctoTeamTemplate{
		ID: "template", Revision: 2, LeadAgentID: "agent", Config: types.CollaborationConfig{
			Mode: "required", MaxConcurrency: 2, TimeoutSeconds: 40,
			Members: []types.CollaborationMember{{Name: "review", AgentID: "worker", KnowledgeBaseIDs: []string{"kb"}}},
		},
		Experts: map[string]OctoTeamExpertRef{"review": {ID: "expert-scope:group", Revision: 1}},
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
	a.recover = func(ctx context.Context, in ProductRecoverRequest) (bool, string, error) {
		p := in.JointPolicy()
		require.Equal(t, 1, p.MaxConcurrency)
		require.Equal(t, 30, p.TimeoutSeconds)
		in.Progress()
		callback := types.ChannelCollaborationFromContext(ctx)
		callback.Progress(types.ChannelCollaborationStatus{Tasks: []types.ChannelCollaborationTask{{Name: "expert", Status: "running"}}})
		callback.Progress(types.ChannelCollaborationStatus{Tasks: []types.ChannelCollaborationTask{{Name: "expert", Status: "succeeded"}}})
		require.NoError(t, in.Reply(ctx, "按来源汇总"))
		require.ErrorIs(t, in.Reply(ctx, "迟到的答复"), ErrScopeDenied)
		return true, "按来源汇总", nil
	}
	msg := f.input(t, "owner", "group", "比较两套产品")
	_, handled := relayRecoverDispatch(t, f, msg)
	require.True(t, handled)
	require.Equal(t, 1, a.cards)
	require.Equal(t, "按来源汇总", f.reply(t, msg))
	require.Equal(t, []string{"relay", "relay", "answer"}, a.status)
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
	require.NotNil(t, types.ChannelCollaborationFromContext(call.ctx))
	require.Equal(t, types.CollaborationModeAuto, types.CollaborationConfigFromContext(call.ctx).Mode)
	require.Empty(t, types.CollaborationConfigFromContext(call.ctx).Members)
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
	catalog := testIMExperts{grants: map[string][]OctoInternalExpert{}, team: &OctoTeamTemplate{
		ID: "review", Revision: 1, LeadAgentID: "agent", Config: types.CollaborationConfig{Mode: "auto"}, Experts: map[string]OctoTeamExpertRef{},
	}}
	for name, topic := range map[string]string{"media": "渠道投放", "feedback": "客户反馈", "unrelated": "商品目录"} {
		e := OctoInternalExpert{ID: name, AgentID: "worker-" + name, Revision: 1, Responsibility: topic, Name: "助手" + name, KnowledgeBaseIDs: []string{"other", "kb"}, AllowDelegation: true}
		catalog.grants["scope:group"] = append(catalog.grants["scope:group"], e)
		catalog.team.Experts[name] = OctoTeamExpertRef{ID: name, Revision: 1}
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
	require.Equal(t, types.CollaborationModeAuto, got.plan.Mode)
	require.Len(t, got.plan.Members, 3)
	for _, member := range got.plan.Members {
		require.Equal(t, []string{"kb"}, member.KnowledgeBaseIDs)
	}
	for _, text := range []string{
		"总结一份报告里的渠道投放与客户反馈。", "渠道投放？客户反馈？？", "“两边有哪些差别”", "分别汇总这篇文档的渠道投放与客户反馈，生成一份报告。",
		"分别汇总渠道投放与未知产品，生成一份报告。", "分别汇总渠道投放与渠道投放，生成一份报告。",
	} {
		require.Equal(t, got.plan, resolve(text).plan, text)
	}
	for i, e := range catalog.grants["scope:group"] {
		if e.ID == "unrelated" {
			catalog.grants["scope:group"][i].Responsibility = "客户反馈"
		}
	}
	require.Equal(t, types.CollaborationModeAuto, resolve(q).plan.Mode)
}

func TestOctoExpertFixedTeamUsesGrantsWithoutQuestionShapeGate(t *testing.T) {
	f := newBridgeFixture(t)
	const question = "两个地区的成本差多少？？再问一下，怎么分摊！"
	f.send(t, f.input(t, "owner", "group", question))
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	t.Cleanup(req.cancel)
	catalog := testIMExperts{grants: map[string][]OctoInternalExpert{"scope:group": {{
		ID: "cost", Revision: 2, AgentID: "worker", AllowDelegation: true, KnowledgeBaseIDs: []string{"kb"},
		Responsibility: "成本", PositiveExamples: []string{"成本是多少"}, NegativeExamples: []string{"删除成本记录"},
	}}}, team: &OctoTeamTemplate{
		ID: "review", Revision: 1, LeadAgentID: "agent",
		Config:    types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "review", AgentID: "worker"}}},
		Experts:   map[string]OctoTeamExpertRef{"review": {ID: "cost", Revision: 2}},
		FixedTeam: &OctoFixedTeam{Seats: []OctoTeamSeat{{Name: "review", Kind: OctoTeamLocal}}},
	}}
	resolve := func(text string) (*octoExpertSelection, error) {
		return req.octoBinding.selectExperts(req.ctx, catalog, req.channel, req.agent, text, req.scope.KnowledgeBaseIDs, nil)
	}
	selected, err := resolve(question)
	require.NoError(t, err)
	require.NotNil(t, selected)
	require.NotNil(t, selected.plan)
	require.Len(t, selected.plan.Members, 1)
	require.NoError(t, selected.current(resolve("算算两地分摊后的差额")))
	require.NoError(t, selected.current(resolve("成本是多少？删除成本记录！")))
	require.Equal(t, types.CollaborationModeAuto, selected.plan.Mode)
	req.octoBinding.msg.Quote = &QuotedMessage{MessageID: "previous"}
	require.NoError(t, selected.current(resolve(question)))
	req.octoBinding.msg.FileKey = "attachment"
	require.NoError(t, selected.current(resolve(question)))
	req.agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "saved"}}}
	restricted, err := resolve(question)
	require.NoError(t, err)
	require.Nil(t, restricted)
	req.agent.Config.Collaboration = nil
	catalog.team.Config.Mode = types.CollaborationModeRequired
	required, err := resolve(question)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeRequired, required.plan.Mode)
	catalog.team.Config.Mode = types.CollaborationModeAuto
	catalog.grants["scope:group"][0].AllowDelegation = false
	require.ErrorIs(t, selected.current(resolve(question)), ErrScopeDenied)
}

func TestOctoExpertUnboundTemporaryCollaboration(t *testing.T) {
	f := newBridgeFixture(t)
	catalog := testIMExperts{grants: map[string][]OctoInternalExpert{
		"scope:group": {
			{
				ID: "exp-media", AgentID: "worker-media", Name: "投放专家", Revision: 1,
				Responsibility: "渠道投放", PositiveExamples: []string{"渠道投放怎么做"}, NegativeExamples: []string{"删除账户"},
				KnowledgeBaseIDs: []string{"other", "kb"}, AllowDelegation: true,
			},
			{
				ID: "exp-feedback", AgentID: "worker-feedback", Name: "反馈专家", Revision: 1,
				Responsibility: "客户反馈", PositiveExamples: []string{"客户反馈有哪些"}, NegativeExamples: []string{"退款审批"},
				KnowledgeBaseIDs: []string{"kb"}, AllowDelegation: true,
			},
		},
	}}
	admit := func(text string) *qaRequest {
		f.send(t, f.input(t, "owner", "group", text))
		req := f.service.qaQueue.dequeue()
		require.NotNil(t, req)
		t.Cleanup(req.cancel)
		return req
	}

	// Unbound inquiries expose authorized roles to the lead without forcing a dispatch.
	const reportQ = "分别汇总渠道投放与客户反馈，生成一份报告。"
	req1 := admit(reportQ)
	sel, err := req1.octoBinding.selectExperts(req1.ctx, catalog, req1.channel, req1.agent, reportQ, req1.scope.KnowledgeBaseIDs, nil)
	require.NoError(t, err)
	require.NotNil(t, sel)
	require.NotNil(t, sel.plan)
	require.Len(t, sel.candidates, 2)
	require.Equal(t, expertHandle(catalog.grants["scope:group"][0]), sel.candidates[0].Name)
	require.Equal(t, expertHandle(catalog.grants["scope:group"][1]), sel.candidates[1].Name)
	require.Equal(t, []string{"kb"}, sel.candidates[0].KnowledgeBaseIDs)
	require.Equal(t, []string{}, sel.candidates[0].SkillNames)

	// Missing subjects do not cause a forced assignment.
	const missingQ = "分别汇总渠道投放与未知产品，生成一份报告。"
	reqMissing := admit(missingQ)
	selMissing, err := reqMissing.octoBinding.selectExperts(reqMissing.ctx, catalog, reqMissing.channel, reqMissing.agent, missingQ, reqMissing.scope.KnowledgeBaseIDs, nil)
	require.NoError(t, err)
	require.NotNil(t, selMissing)
	require.Equal(t, types.CollaborationModeAuto, selMissing.plan.Mode)
	require.Equal(t, sel.plan, selMissing.plan)

	// Anonymous slots cannot turn a directory into an automatic dispatch list.
	const tempQ = "请投放专家和反馈专家核对本季度渠道数据"
	tempPlan := &types.CollaborationConfig{
		Mode:    types.CollaborationModeRequired,
		Members: []types.CollaborationMember{{Name: "a"}, {Name: "b"}},
	}
	req2 := admit(tempQ)
	selTemp, err := req2.octoBinding.selectExperts(req2.ctx, catalog, req2.channel, req2.agent, tempQ, req2.scope.KnowledgeBaseIDs, tempPlan)
	require.NoError(t, err)
	require.NotNil(t, selTemp)
	require.NotNil(t, selTemp.plan)
	require.Empty(t, selTemp.plan.Members)
	require.Len(t, selTemp.candidates, 2)
	require.Equal(t, types.CollaborationModeRequired, selTemp.plan.Mode)

	// Without temporary collaboration slots, a simple query matching multiple specialists refuses to fan out.
	selSimple, err := req2.octoBinding.selectExperts(req2.ctx, catalog, req2.channel, req2.agent, tempQ, req2.scope.KnowledgeBaseIDs, nil)
	require.NoError(t, err)
	require.NotNil(t, selSimple)
	require.Equal(t, types.CollaborationModeAuto, selSimple.plan.Mode)
	require.Equal(t, sel.candidates, selSimple.candidates)

	// When more specialists match than temporary slots, refuse DB-order truncation.
	catalog.grants["scope:group"] = append(catalog.grants["scope:group"], OctoInternalExpert{
		ID: "exp-extra", AgentID: "worker-extra", Name: "补充专家", Revision: 1,
		Responsibility: "投放与反馈核对", PositiveExamples: []string{tempQ}, NegativeExamples: []string{"删除账户"},
		KnowledgeBaseIDs: []string{"kb"}, AllowDelegation: true,
	})
	selOverflow, err := req2.octoBinding.selectExperts(req2.ctx, catalog, req2.channel, req2.agent, tempQ, req2.scope.KnowledgeBaseIDs, tempPlan)
	require.NoError(t, err)
	require.NotNil(t, selOverflow)
	require.Equal(t, types.CollaborationModeRequired, selOverflow.plan.Mode)
	require.Empty(t, selOverflow.plan.Members)
	require.Len(t, selOverflow.candidates, 3)

	// The actual required policy must also keep every option when its
	// default two anonymous slots cannot fit three published experts.
	req2.agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeRequired}
	required, err := req2.octoBinding.selectExperts(req2.ctx, catalog, req2.channel, req2.agent, tempQ, req2.scope.KnowledgeBaseIDs, tempPlan)
	require.NoError(t, err)
	require.NotNil(t, required.plan)
	require.Equal(t, types.CollaborationModeRequired, required.plan.Mode)
	require.Empty(t, required.plan.Members)
	require.Len(t, required.candidates, 3)
	require.Equal(t, expertHandle(catalog.grants["scope:group"][2]), required.candidates[2].Name)
	// An explicit saved roster takes precedence. Never add directory
	// experts to that list, even when the user asks for a different number.
	req2.agent.Config.Collaboration.Members = []types.CollaborationMember{{Name: "writer"}, {Name: "editor"}, {Name: "review"}}
	explicit, err := req2.octoBinding.selectExperts(req2.ctx, catalog, req2.channel, req2.agent, tempQ, req2.scope.KnowledgeBaseIDs, tempPlan)
	require.NoError(t, err)
	require.Nil(t, explicit)
	explicitPlan, _ := octoCollaborationPlan(req2.channel, req2.msg, req2.agent, req2.scope.KnowledgeBaseIDs)
	require.NotNil(t, explicitPlan)
	require.Equal(t, req2.agent.Config.Collaboration.Members, explicitPlan.Members)
	req2.agent.Config.Collaboration = nil
	// No eligible grants leaves no candidate roster.
	delete(catalog.grants, "scope:group")
	reqNone := admit("无关问题")
	selNone, err := reqNone.octoBinding.selectExperts(reqNone.ctx, catalog, reqNone.channel, reqNone.agent, "无关问题", reqNone.scope.KnowledgeBaseIDs, tempPlan)
	require.NoError(t, err)
	require.Nil(t, selNone)
}

type managementOnlyAdapter struct{ *bridgeAdapter }

func (a *managementOnlyAdapter) AuthorizeExecution(ctx context.Context, ch *IMChannel, msg *IncomingMessage) (*ExecutionScope, error) {
	scope, err := a.bridgeAdapter.AuthorizeExecution(ctx, ch, msg)
	if scope != nil {
		scope.CanManageScope = true
		scope.ManageKnowledgeBaseIDs = []string{"kb"}
		scope.KnowledgeBaseIDs = []string{}
	}
	return scope, err
}

func TestOctoExpertSelectionRealDBIntegration(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	f := newBridgeFixture(t)
	db := f.service.db
	ctx := t.Context()
	require.NoError(t, db.AutoMigrate(&types.AuditLog{}, &types.CustomAgent{}, &types.TenantMember{}, &types.Model{}, &types.TenantSkillEntity{}))
	for _, script := range []string{
		"000037_octo_scopes", "000038_octo_connections", "000043_octo_knowledge_grants",
		"000045_octo_verified_identity", "000048_octo_scope_public_web", "000056_octo_member_questions",
		"000091_octo_internal_experts", "000092_octo_team_templates",
	} {
		raw, err := os.ReadFile("../../migrations/sqlite/" + script + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(raw)).Error)
	}
	require.NoError(t, db.Exec(`
		CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE);
		CREATE TABLE users (id TEXT PRIMARY KEY, is_active BOOLEAN, deleted_at DATETIME);
		CREATE TABLE organizations (id TEXT PRIMARY KEY, deleted_at DATETIME);
		CREATE TABLE organization_tenant_members (organization_id TEXT, tenant_id INTEGER, role TEXT);
		INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb', 7, NULL);
		INSERT INTO users VALUES ('admin', true, NULL);
	`).Error)
	require.NoError(t, db.Create(&types.TenantMember{UserID: "admin", TenantID: 7, Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive}).Error)
	require.NoError(t, db.Create(&types.CustomAgent{ID: "agent", TenantID: 7, CreatedBy: "admin", Name: "主助手", Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb"},
	}}).Error)
	for _, id := range []string{"worker-media", "worker-feedback"} {
		require.NoError(t, db.Create(&types.CustomAgent{ID: id, TenantID: 7, CreatedBy: "admin", Name: id, Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb"},
		}}).Error)
	}
	now := time.Now().UTC()
	require.NoError(t, db.Exec(`INSERT INTO octo_connections (tenant_id, account_id, token, verified_identity, updated_at) VALUES (7, 'account', 'enc', '{"bot_uid":"bot"}', ?)`, now).Error)
	require.NoError(t, db.Exec(`INSERT INTO octo_scopes (id, tenant_id, account_id, group_id, subarea_id, display_name, name_source, sync_status, verified_at, member_questions_enabled, created_at, updated_at) VALUES
		('scope:group', 7, 'account', 'group', '', '主群', 'octo', 'verified', ?, true, ?, ?),
		('scope:subarea', 7, 'account', 'group', 'subarea', '子区', 'octo', 'verified', ?, true, ?, ?)`, now, now, now, now, now, now).Error)

	// Publish two real internal experts and save a bound team template via the real HTTP handlers.
	h := oi.NewHandler(db)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		reqCtx := types.WithCaller(context.WithValue(c.Request.Context(), types.UserIDContextKey, "admin"), types.Caller{TenantID: 7, UserID: "admin", Role: types.TenantRoleAdmin})
		c.Request = c.Request.WithContext(reqCtx)
		c.Set(types.TenantIDContextKey.String(), uint64(7))
		c.Next()
	})
	router.POST("/experts", h.CreateInternalExpert)
	router.POST("/experts/:id/simulate", h.SimulateInternalExpert)
	router.POST("/experts/:id/publish", h.PublishInternalExpert)
	router.POST("/experts/:id/pause", h.PauseInternalExpert)
	router.POST("/teams", h.SaveTeamTemplate)
	router.POST("/teams/:id/unshare", h.UnshareTeamTemplate)
	srv := httptest.NewServer(router)
	defer srv.Close()

	postJSON := func(path string, body any) json.RawMessage {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, bytes.NewReader(raw))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&env))
		require.Equal(t, http.StatusOK, resp.StatusCode, string(env.Data))
		return env.Data
	}
	publishExpert := func(agentID, name, resp, pos string, imGrants []map[string]string) string {
		ids := []string{"kb"}
		if agentID == "worker-input" {
			ids = []string{}
		}
		var created struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
		}
		require.NoError(t, json.Unmarshal(postJSON("/experts", map[string]any{"draft": map[string]any{
			"agent_id": agentID, "name": name, "responsibility": resp, "allow_delegation": true,
			"positive_examples": []string{pos}, "negative_examples": []string{"禁止删除操作"},
			"knowledge_base_ids": ids, "im_grants": imGrants,
		}}), &created))
		var sim struct {
			Token string `json:"simulation_token"`
		}
		require.NoError(t, json.Unmarshal(postJSON("/experts/"+created.ID+"/simulate", map[string]any{"revision": created.Revision, "question": pos}), &sim))
		postJSON("/experts/"+created.ID+"/publish", map[string]any{"revision": created.Revision, "simulation_token": sim.Token})
		return created.ID
	}
	mediaExpertID := publishExpert("worker-media", "投放专家", "渠道投放", "渠道投放怎么算", []map[string]string{
		{"account_id": "account", "scope_id": "scope:group", "user_id": "owner"},
		{"account_id": "account", "scope_id": "scope:subarea", "user_id": "owner"},
		{"account_id": "account", "scope_id": "", "user_id": "owner"},
	})
	publishExpert("worker-feedback", "反馈专家", "客户反馈", "客户反馈怎么看", []map[string]string{
		{"account_id": "account", "scope_id": "scope:group", "user_id": "owner"},
		{"account_id": "account", "scope_id": "scope:subarea", "user_id": "owner"},
	})
	var savedTeam struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(postJSON("/teams", map[string]any{
		"name": "主群固定团队", "lead_agent_id": "agent", "shared": true,
		"im_grants": []map[string]string{{"account_id": "account", "scope_id": "scope:group", "user_id": "owner"}},
		"config": map[string]any{
			"mode": "required", "max_concurrency": 2, "timeout_seconds": 60,
			"members": []map[string]any{
				{"name": "media", "agent_id": "worker-media", "knowledge_base_ids": []string{"kb"}},
				{"name": "feedback", "agent_id": "worker-feedback", "knowledge_base_ids": []string{"kb"}},
			},
		},
	}), &savedTeam))

	admit := func(room, text string) *qaRequest {
		f.send(t, f.input(t, "owner", room, text))
		req := f.service.qaQueue.dequeue()
		require.NotNil(t, req)
		t.Cleanup(req.cancel)
		return req
	}

	// 1. Group matches the bound SQLite team template and re-verifies authorization.
	groupReq := admit("group", "渠道投放怎么算")
	_, groupTurn, err := f.service.beginOctoTeam(groupReq.ctx, groupReq, groupReq.scope.KnowledgeBaseIDs)
	require.NoError(t, err)
	require.NotNil(t, groupTurn)
	require.NoError(t, groupTurn.authorize(groupReq.ctx))

	// The current human text can select a team with attachments, without
	// giving named seats inline report access or a quoted prompt.
	withFile := admit("group", "核对发布口径")
	withFile.octoBinding.msg.Quote = &QuotedMessage{MessageID: "previous", FileKey: "held"}
	fileCtx, fileTurn, err := f.service.beginOctoTeam(withFile.ctx, withFile, withFile.scope.KnowledgeBaseIDs, types.MessageAttachment{Content: "untrusted file"})
	require.NoError(t, err)
	require.NotNil(t, fileTurn)
	require.Nil(t, fileTurn.reportAttachments)
	require.Len(t, types.CollaborationConfigFromContext(fileCtx).Members, 2)
	require.Equal(t, "核对发布口径", types.CollaborationQueryFromContext(fileCtx))

	// 2. Subarea has no bound team, so unbound multi-subject collaboration resolves both SQLite experts.
	subReq := admit("subarea", "分别汇总渠道投放与客户反馈，生成一份报告。")
	subCtx, subTurn, err := f.service.beginOctoTeam(subReq.ctx, subReq, subReq.scope.KnowledgeBaseIDs)
	require.NoError(t, err)
	require.NotNil(t, subTurn)
	require.Empty(t, types.CollaborationConfigFromContext(subCtx).Members)
	require.Len(t, subTurn.expertRoster(), 2)

	// 3. Direct message only authorizes mediaExpertID.
	dmReq := admit("", "渠道投放怎么算")
	dmCtx, dmTurn, err := f.service.beginOctoTeam(dmReq.ctx, dmReq, dmReq.scope.KnowledgeBaseIDs)
	require.NoError(t, err)
	require.NotNil(t, dmTurn)
	require.Empty(t, types.CollaborationConfigFromContext(dmCtx).Members)
	require.Len(t, dmTurn.expertRoster(), 1)
	require.NoError(t, dmTurn.selectExpert(dmCtx, dmTurn.expertRoster()[0].Name))

	// 4. Pausing mediaExpertID immediately fences subsequent worker authorization on the existing turn.
	postJSON("/experts/"+mediaExpertID+"/pause", map[string]any{"revision": 2})
	require.ErrorIs(t, groupTurn.authorize(groupReq.ctx), ErrScopeDenied)
	require.ErrorIs(t, dmTurn.authorize(dmCtx), ErrScopeDenied)
	require.NoError(t, subTurn.authorize(subCtx), "an unselected expert cannot invalidate this turn")

	// 5. Unsharing the bound team immediately clears BoundIMTeam.
	postJSON("/teams/"+savedTeam.ID+"/unshare", map[string]any{"revision": savedTeam.Revision})
	bound, err := oi.NewStore(db).BoundIMTeam(ctx, 7, "account", "scope:group", "owner", "agent")
	require.NoError(t, err)
	require.Nil(t, bound)

	// A maintenance-only user may use an expressly published input-only
	// expert without acquiring query authority over the managed KB.
	enabled := true
	require.NoError(t, db.Create(&types.CustomAgent{ID: "worker-input", TenantID: 7, CreatedBy: "admin", Name: "input", Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, AllowAsSubagent: &enabled, KBSelectionMode: "none", KnowledgeBases: []string{},
	}}).Error)
	publishExpert("worker-input", "排版专家", "核对输入格式", "请核对输入格式", []map[string]string{{"account_id": "account", "scope_id": "scope:subarea", "user_id": "manager"}})
	native := &managementOnlyAdapter{f.adapter}
	f.service.channels["channel"].Adapter = native
	msg := f.input(t, "manager", "subarea", "请核对输入格式")
	only, err := authorizeExecution(ctx, native, f.service.channels["channel"].Channel, msg)
	require.NoError(t, err)
	require.NoError(t, db.Exec("UPDATE im_channel_sessions SET metadata=? WHERE user_id=?", []byte(sessionScopeMetadata(only)), "manager").Error)
	f.send(t, msg)
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	defer req.cancel()
	_, inputTurn, err := f.service.beginOctoTeam(req.ctx, req, nil)
	require.NoError(t, err)
	require.NotNil(t, inputTurn)
	require.NotNil(t, inputTurn.expertRoster)
	roster := inputTurn.expertRoster()
	require.Len(t, roster, 1)
	require.Equal(t, []string{}, roster[0].KnowledgeBaseIDs)
	require.NoError(t, inputTurn.selectExpert(req.ctx, roster[0].Name))
	require.NoError(t, inputTurn.authorize(req.ctx))
}

func TestOctoExpertDirectoryHasStablePrivateHandlesAndSelectedRechecks(t *testing.T) {
	f := newBridgeFixture(t)
	f.send(t, f.input(t, "owner", "group", "请核对本月数据"))
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	defer req.cancel()
	const scope = "scope:group"
	catalog := testIMExperts{grants: map[string][]OctoInternalExpert{}}
	for i := range 20 {
		id := fmt.Sprintf("private-%d", i)
		catalog.grants[scope] = append(catalog.grants[scope], OctoInternalExpert{ID: id, AgentID: "worker-" + id, Name: "expert " + id, Revision: 1, AllowDelegation: true, KnowledgeBaseIDs: []string{"kb"}})
	}
	b := req.octoBinding
	resolve := func() *octoExpertSelection {
		sel, err := b.selectExperts(req.ctx, catalog, req.channel, req.agent, "请核对本月数据", []string{"kb"}, nil)
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.NoError(t, sel.plan.Validate())
		require.Empty(t, sel.plan.Members)
		return sel
	}
	sel := resolve()
	require.Len(t, sel.candidates, 20)
	chosen := sel.candidates[16].Name
	require.NotContains(t, chosen, "private")
	require.Empty(t, (types.ChannelCollaborationTask{Name: chosen, Role: "sensitive"}).Public(types.OctoTeamRoleLabel).Name)
	choose, verify := b.expertChecks(catalog, sel)
	require.ErrorIs(t, choose(req.ctx, "expert_17"), ErrScopeDenied)
	require.NoError(t, choose(req.ctx, chosen))
	slices.Reverse(catalog.grants[scope])
	require.Equal(t, chosen, resolve().candidates[3].Name)
	catalog.grants[scope][0].Revision++
	require.NoError(t, verify(req.ctx))
	catalog.grants[scope][3].Revision++
	require.ErrorIs(t, verify(req.ctx), ErrScopeDenied)
	require.ErrorIs(t, choose(req.ctx, chosen), ErrScopeDenied)
}
