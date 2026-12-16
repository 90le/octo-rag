package im

import (
	"testing"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoCollaborationSameLeadIndependentGroupGrants(t *testing.T) {
	f := newBridgeFixture(t)
	const question = "如何配置同步任务"
	member := oi.InternalExpert{
		ID: "expert", Revision: 1, AgentID: "worker", AllowDelegation: true,
		Responsibility: "仅核实文档", PositiveExamples: []string{question},
		KnowledgeBaseIDs: []string{"kb", "outside"},
	}
	catalog := testIMExperts{grants: map[string][]oi.InternalExpert{
		"scope:group": {member}, "scope:foreign": {member},
	}}
	admit := func(room string) func() error {
		f.send(t, f.input(t, "owner", room, question))
		req := f.service.qaQueue.dequeue()
		require.NotNil(t, req)
		t.Cleanup(req.cancel)
		require.Equal(t, "agent", req.agent.ID)
		no := false
		denied := *req.agent
		denied.Config.AllowAsEntry = &no
		_, err := scopeAgent(&denied, req.scope)
		require.ErrorIs(t, err, ErrScopeDenied)
		denied.Config.AllowAsEntry = nil
		denied.Config.AllowAsTeamLead = &no
		_, err = req.octoBinding.selectExperts(req.ctx, catalog, req.channel, &denied, question, req.scope.KnowledgeBaseIDs, nil)
		require.ErrorIs(t, err, ErrScopeDenied)
		resolve := func() (*octoExpertSelection, error) {
			return req.octoBinding.selectExperts(req.ctx, catalog, req.channel, req.agent,
				question, req.scope.KnowledgeBaseIDs, nil)
		}
		selection, err := resolve()
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.Len(t, selection.plan.Members, 1)
		m := selection.plan.Members[0]
		require.Equal(t, []string{"kb"}, m.KnowledgeBaseIDs)
		require.Equal(t, []string{}, m.SkillNames)
		require.Empty(t, m.AgentID)
		return func() error { return selection.current(resolve()) }
	}
	first, second := admit("group"), admit("foreign")
	require.NoError(t, first())
	require.NoError(t, second())
	delete(catalog.grants, "scope:group")
	require.ErrorIs(t, first(), ErrScopeDenied)
	require.NoError(t, second())
	member.Revision++
	catalog.grants["scope:group"] = []oi.InternalExpert{member}
	require.ErrorIs(t, first(), ErrScopeDenied, "a new revision cannot resume the old assignment")
	require.NoError(t, second())
}

func TestOctoCollaborationPinsOnlyExplicitMemberPrompt(t *testing.T) {
	f := newBridgeFixture(t)
	const question = "如何配置同步任务"
	f.send(t, f.input(t, "owner", "group", question))
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	t.Cleanup(req.cancel)
	catalog := testIMExperts{grants: map[string][]oi.InternalExpert{"scope:group": {{
		ID: "expert", Revision: 1, AgentID: "worker", AllowDelegation: true, KnowledgeBaseIDs: []string{"kb"},
		Responsibility: "核对", Skills: []string{"guide", "other"}, PositiveExamples: []string{question},
	}}}, team: &oi.TeamTemplate{
		ID: "team", Revision: 1, LeadAgentID: "agent", Config: types.CollaborationConfig{Mode: "required", Members: []types.CollaborationMember{
			{Name: "review", AgentID: "worker", KnowledgeBaseIDs: []string{"kb"}, SkillNames: []string{"guide"}},
		}},
		Experts: map[string]oi.TeamExpertRef{"review": {ID: "expert", Revision: 1}},
	}}
	resolve := func() (*octoExpertSelection, error) {
		return req.octoBinding.selectExperts(req.ctx, catalog, req.channel, req.agent, question, req.scope.KnowledgeBaseIDs, nil)
	}
	chosen, err := resolve()
	require.NoError(t, err)
	require.NotNil(t, chosen)
	require.Equal(t, []string{"guide"}, chosen.prompts["review"].SkillNames)
	require.Empty(t, chosen.plan.Members[0].SkillNames)
	require.Empty(t, chosen.plan.Members[0].AgentID)
	catalog.team.Config.Members[0].SkillNames = []string{}
	narrowed, err := resolve()
	require.NoError(t, err)
	require.Empty(t, narrowed.prompts)
	require.ErrorIs(t, chosen.current(narrowed, nil), ErrScopeDenied)
	catalog.grants["scope:group"][0].KnowledgeBaseIDs = []string{}
	_, err = resolve()
	require.ErrorIs(t, err, ErrScopeDenied, "a requested library must not be silently dropped")
	catalog.team.Config.Members[0].KnowledgeBaseIDs = []string{}
	layout, err := resolve()
	require.NoError(t, err)
	require.Equal(t, []string{}, layout.localScope())
	require.Equal(t, []string{}, layout.plan.Members[0].KnowledgeBaseIDs)
	catalog.grants["scope:group"][0].KnowledgeBaseIDs = nil
	_, err = resolve()
	require.ErrorIs(t, err, ErrScopeDenied)
}
