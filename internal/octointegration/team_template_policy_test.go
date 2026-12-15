package octointegration

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestTeamTemplatePolicyRollout(t *testing.T) {
	_, r, _, d := teamTemplateFixture(t)
	var h teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200), &h))
	var current TeamTemplate
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "GET", "/teams/"+h.ID+"?revision=1", nil, 200), &current))
	require.Equal(t, TeamFlexible, current.Policy.Roster)
	d.ID, d.Revision = h.ID, 1
	d.Policy = &TeamPolicy{Roster: TeamFixed, CoordinatorAgentID: d.LeadAgentID}
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200)
	d.Revision = 2
	d.Policy = nil
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200)
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "GET", "/teams/"+h.ID+"?revision=3", nil, 200), &current))
	require.Equal(t, TeamFixed, current.Policy.Roster)
	require.Equal(t, d.LeadAgentID, current.Policy.CoordinatorAgentID)
	d.Revision = 3
	d.Policy = &TeamPolicy{Roster: TeamFixed, Supplements: []TeamExpertRef{{ID: "not-in-team", Revision: 1}}}
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 400)
	d.Policy = &TeamPolicy{Roster: TeamFlexible, CoordinatorAgentID: "outside"}
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 400)
	d.Policy = nil
	d.Shared = true
	d.Config.Members = nil
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 400)
	legacy, err := (TeamTemplateRecord{Definition: `{"config":{"mode":"auto"},"experts":{},"agent_versions":{}}`}).decode()
	require.NoError(t, err)
	require.Equal(t, TeamFixed, legacy.Policy.Roster)
	require.False(t, legacy.Policy.AllowMemberSkills)
}

func TestTeamTemplateCoordinatorAuthorization(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		s, r, expert, d := teamTemplateFixture(t)
		expert.AllowLeadership = allowed
		publishInternalExpertFixture(t, r, expert)
		d.Config.Members[0].AgentID = expert.AgentID
		d.Config.Members[0].SkillNames = []string{}
		d.Policy = &TeamPolicy{Roster: TeamFixed, CoordinatorAgentID: expert.AgentID}
		code := 403
		if allowed {
			code = 200
		}
		raw := internalExpertRequest(t, r, "admin", "POST", "/teams", d, code)
		if allowed {
			var header teamHeader
			require.NoError(t, json.Unmarshal(raw, &header))
			var row TeamTemplateRecord
			require.NoError(t, s.db.Where("id=?", header.ID).Take(&row).Error)
			var old struct {
				Config types.CollaborationConfig `json:"config"`
			}
			require.NoError(t, json.Unmarshal([]byte(row.Definition), &old))
			require.Error(t, old.Config.Validate())
			decoded, err := row.decode()
			require.NoError(t, err)
			require.Equal(t, d.Config.Mode, decoded.Config.Mode)
			require.Equal(t, expert.AgentID, decoded.Policy.CoordinatorAgentID)
			d.Shared = true
			internalExpertRequest(t, r, "admin", "POST", "/teams", d, 409)
			d.Shared = false
		}
		d.Config.Members = append(d.Config.Members, types.CollaborationMember{Name: "another", AgentID: expert.AgentID})
		internalExpertRequest(t, r, "admin", "POST", "/teams", d, 400)
	}
}

func TestInternalExpertLeadershipRequiresCurrentAdmin(t *testing.T) {
	s, r, expert, draft := teamTemplateFixture(t)
	expert.AllowLeadership = true
	editor := expert
	editor.Grants = nil
	internalExpertRequest(t, r, "editor", "POST", "/experts", map[string]any{"draft": editor}, 403)
	published := publishInternalExpertFixture(t, r, expert)
	path := "/experts/" + published.ID
	for _, value := range []bool{true, false} {
		editor.AllowLeadership = value
		internalExpertRequest(t, r, "editor", "PUT", path, map[string]any{"draft": editor, "revision": published.Revision}, 403)
	}
	internalExpertRequest(t, r, "publisher", "POST", path+"/publish", map[string]any{"revision": published.Revision}, 403)
	draft.Config.Members[0].AgentID = expert.AgentID
	draft.Config.Members[0].SkillNames = []string{}
	draft.Policy = &TeamPolicy{Roster: TeamFixed, CoordinatorAgentID: expert.AgentID}
	var header teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", draft, 200), &header))
	team := "/teams/" + header.ID + "?revision=1"
	internalExpertRequest(t, r, "admin", "GET", team, nil, 409)
	team += "&purpose=manage"
	internalExpertRequest(t, r, "admin", "GET", team, nil, 200)
	require.NoError(t, s.db.Model(&types.CustomAgent{}).Where("id = ?", expert.AgentID).UpdateColumn("created_by", "other").Error)
	internalExpertRequest(t, r, "admin", "GET", team, nil, 403)
	require.NoError(t, s.db.Model(&types.CustomAgent{}).Where("id = ?", expert.AgentID).UpdateColumn("created_by", "admin").Error)
	internalExpertRequest(t, r, "admin", "GET", team, nil, 200)
	expert.AllowLeadership = false
	internalExpertRequest(t, r, "admin", "PUT", path, map[string]any{"draft": expert, "revision": published.Revision}, 200)
	internalExpertRequest(t, r, "admin", "GET", team, nil, 403)
}

func TestTeamTemplateBoundMemberSkillOptIn(t *testing.T) {
	s, r, expert, d := teamTemplateFixture(t)
	ctx := t.Context()
	require.NoError(t, s.putConnection(ctx, 1, "source", "bf_fixture", &ConnectionIdentity{BotUID: "entry_bot"}))
	var agent types.CustomAgent
	require.NoError(t, s.db.Where("id=?", expert.AgentID).Take(&agent).Error)
	agent.Config.SandboxConfigID = "member-box"
	agent.Config.SkillsSelectionMode = "selected"
	agent.Config.SelectedSkills = []string{"guide"}
	require.NoError(t, s.db.Save(&agent).Error)
	require.NoError(t, s.db.Exec("INSERT INTO tenant_skills(id,tenant_id,name,status,enabled,sandbox_config_id,instructions) VALUES ('g',1,'guide','ready',TRUE,'member-box','guide text')").Error)
	expert.IMGrants = []expertIMGrant{{AccountID: "source", UserID: "alice"}}
	publishInternalExpertFixture(t, r, expert)
	d.Config.Members[0].ModelID = ""
	d.Config.Members[0].SkillNames = []string{"guide"}
	d.Config.Members[0].AgentID = expert.AgentID
	d.Shared = true
	d.IMGrants = expert.IMGrants
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 403)
	d.Policy = &TeamPolicy{Roster: TeamFixed, AllowMemberSkills: true}
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200)
	team, err := s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
	require.NoError(t, err)
	require.NotNil(t, team)
	require.True(t, team.Policy.AllowMemberSkills)
	require.NotEmpty(t, team.SkillDigests["worker"])
	for _, column := range []string{"id", "version", "bundle_sha256", "installed_snapshot_id", "instructions"} {
		tx := s.db.Begin()
		require.NoError(t, tx.Model(&types.TenantSkillEntity{}).Where("id=?", "g").UpdateColumn(column, "changed").Error)
		_, err = NewStore(tx).BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
		require.Error(t, err, column)
		require.NoError(t, tx.Rollback().Error)
	}
	other, err := s.BoundIMTeam(ctx, 1, "source", "", "bob", "lead")
	require.NoError(t, err)
	require.Nil(t, other)
	require.NoError(t, s.db.Exec("UPDATE tenant_skills SET enabled=FALSE WHERE id='g'").Error)
	_, err = s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
	require.Error(t, err)
}
