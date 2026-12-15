package im

import (
	"testing"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoExpertSupplementAndSkillAuthority(t *testing.T) {
	f := newBridgeFixture(t)
	const q = "分别汇总渠道投放与客户反馈，生成一份报告。"
	f.send(t, f.input(t, "owner", "group", q))
	req := f.service.qaQueue.dequeue()
	defer req.cancel()
	b := req.octoBinding
	catalog := testIMExperts{grants: map[string][]oi.InternalExpert{}, team: &oi.TeamTemplate{
		ID: "report", Revision: 1, LeadAgentID: "agent", Config: types.CollaborationConfig{Mode: "auto", Members: []types.CollaborationMember{{Name: "media", AgentID: "worker-media"}}}, Experts: map[string]oi.TeamExpertRef{"media": {ID: "media", Revision: 1}},
	}}
	for name, topic := range map[string]string{"media": "渠道投放", "feedback": "客户反馈"} {
		e := oi.InternalExpert{ID: name, AgentID: "worker-" + name, Revision: 1, AgentVersion: "v1", SandboxConfigID: "box", Name: "助手" + name, Responsibility: topic, KnowledgeBaseIDs: []string{"kb", "other"}, Skills: []string{"guide"}, AllowDelegation: true}
		catalog.grants["scope:group"] = append(catalog.grants["scope:group"], e)
	}
	resolve := func() (*octoExpertSelection, error) {
		return b.selectExperts(req.ctx, catalog, req.channel, req.agent, q, []string{"kb"}, nil)
	}
	catalog.team.Policy.CoordinatorAgentID = "worker-media"
	_, err := resolve()
	require.ErrorIs(t, err, ErrScopeDenied)
	catalog.team.Policy.CoordinatorAgentID = b.agentID
	fixed, err := resolve()
	require.NoError(t, err)
	require.Nil(t, fixed.plan)
	catalog.team.Policy = oi.TeamPolicy{Roster: oi.TeamFlexible, Supplements: []oi.TeamExpertRef{{ID: "feedback", Revision: 1}}}
	sel, err := resolve()
	require.NoError(t, err)
	require.Len(t, sel.plan.Members, 2)
	require.Len(t, catalog.team.Config.Members, 1)
	require.Equal(t, []string{"kb"}, sel.plan.Members[1].KnowledgeBaseIDs)
	catalog.team.Policy.Supplements[0].Revision++
	_, err = resolve()
	require.ErrorIs(t, err, ErrScopeDenied)
	catalog.team.Policy.Supplements[0].Revision--
	catalog.team.Config.Members[0].SkillNames = []string{"guide"}
	_, err = resolve()
	require.ErrorIs(t, err, ErrScopeDenied)
	catalog.team.Policy.AllowMemberSkills = true
	catalog.team.SkillDigests = map[string]string{"media": "digest"}
	sel, err = resolve()
	require.NoError(t, err)
	_, err = sel.withMemberSkills(req.ctx, req.scope, b)
	require.ErrorIs(t, err, ErrScopeDenied)
	scope := *req.scope
	scope.AllowSandboxSkills = true
	b.scopeDigest = scopeFingerprint(&scope)
	ctx, err := sel.withMemberSkills(req.ctx, &scope, b)
	require.NoError(t, err)
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{TenantID: b.tenantID, SessionID: b.sessionID})
	ctx = types.WithIMSandboxRequests(ctx, false, true)
	grant, ok := types.IMMemberSkillGrantFor(ctx, b.agentID, sel.plan.Members[0])
	require.True(t, ok)
	require.Equal(t, "media", grant.ExpertID)
	_, ok = types.IMMemberSkillGrantFor(ctx, b.agentID, sel.plan.Members[1])
	require.False(t, ok)
	catalog.team.Config.Members[0].SkillNames = []string{"other"}
	_, err = resolve()
	require.ErrorIs(t, err, ErrScopeDenied)
}
