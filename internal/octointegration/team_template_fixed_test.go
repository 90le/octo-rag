package octointegration

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestFixedTeamRevisionCannotLosePinnedMember(t *testing.T) {
	s, r, expert, d := teamTemplateFixture(t)
	ctx := t.Context()
	require.NoError(t, s.putConnection(ctx, 1, "source", "bf_fixture", &ConnectionIdentity{BotUID: "entry_bot"}))
	expert.IMGrants = []expertIMGrant{{AccountID: "source", UserID: "alice"}}
	published := publishInternalExpertFixture(t, r, expert)
	d.Shared = true
	d.Config.Members[0].AgentID = expert.AgentID
	d.Config.Members[0].SkillNames = []string{}
	d.IMGrants = expert.IMGrants
	d.FixedTeam = &FixedTeam{Seats: []TeamSeat{{Name: "worker", Kind: TeamLocal, Ref: expert.AgentID, Role: "review"}}}
	var h teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200), &h))
	bound, err := s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
	require.NoError(t, err)
	require.NotNil(t, bound)
	require.NotNil(t, bound.FixedTeam)
	require.Equal(t, published.Revision, bound.FixedTeam.Seats[0].Revision)
	n, err := s.CountMemberTeams(ctx, 1, TeamLocal, expert.AgentID)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	d.ID, d.Revision = h.ID, h.Revision
	d.FixedTeam.Seats[0].Revision = published.Revision + 1
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 403)
	d.FixedTeam = nil
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 400)
}

func TestFixedTeamMixedDependencies(t *testing.T) {
	cfg := &types.CollaborationConfig{Members: []types.CollaborationMember{{Name: "report", AgentID: "analyst"}}}
	for _, lead := range []string{"", "entry", "planner"} {
		team := &FixedTeam{CoordinatorAgentID: lead, Seats: []TeamSeat{
			{Name: "report", Kind: TeamLocal, Ref: "analyst", Role: "review", DependsOn: []string{"first"}, ReviewOf: "second"},
			{Name: "first", Kind: TeamProduct, Ref: "a", Role: "product", Revision: 1},
			{Name: "second", Kind: TeamProduct, Ref: "b", Role: "product", Revision: 2},
		}}
		require.NoError(t, team.validate("entry", cfg))
		require.Equal(t, []string{"first", "second"}, team.Seats[0].Dependencies())
		team.Seats[1].ReviewOf = "report"
		require.ErrorIs(t, team.validate("entry", cfg), ErrInvalid)
		team.Seats[1].ReviewOf = ""
		team.Seats[0].ReviewOf = "report"
		require.ErrorIs(t, team.validate("entry", cfg), ErrInvalid)
		team.Seats[0].ReviewOf = "absent"
		require.ErrorIs(t, team.validate("entry", cfg), ErrInvalid)
		team.Seats[0].ReviewOf = "second"
		team.Seats[1].Revision = 0
		require.ErrorIs(t, team.validate("entry", cfg), ErrInvalid)
	}
}
