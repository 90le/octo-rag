package octointegration

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Close the actual pool before reopening. An in-memory cache or a second
// connection to the same pool must not be able to satisfy this check.
func reopenCompatibilityStore(t *testing.T, s *Store) *Store {
	t.Helper()
	var file struct{ File string }
	require.NoError(t, s.db.Raw("PRAGMA database_list").Scan(&file).Error)
	require.NotEmpty(t, file.File)
	prev, err := s.db.DB()
	require.NoError(t, err)
	require.NoError(t, prev.Close())
	db, err := gorm.Open(sqlite.Open(file.File+"?_foreign_keys=on"), &gorm.Config{TranslateError: true})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	return NewStore(db)
}

func TestCompatibilityRehearsalTeamRollback(t *testing.T) {
	s, r, expert, team := teamTemplateFixture(t)
	ctx := t.Context()
	require.NoError(t, s.putConnection(ctx, 1, "source", "bf_fixture", &ConnectionIdentity{BotUID: "entry_bot"}))
	expert.IMGrants = []expertIMGrant{{AccountID: "source", UserID: "alice"}}
	v := publishInternalExpertFixture(t, r, expert)
	team.Shared = true
	team.IMGrants = expert.IMGrants
	team.Config.Members[0].AgentID = expert.AgentID
	team.Config.Members[0].SkillNames = []string{}
	var saved teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", team, 200), &saved))
	path := "/teams/" + saved.ID
	// Pre-policy snapshots carry no roster mode or additional permissions.
	update := s.db.Exec("UPDATE octo_team_templates SET definition=json_remove(definition, '$.policy') WHERE tenant_id=1 AND id=? AND revision=1", saved.ID)
	require.NoError(t, update.Error)
	require.EqualValues(t, 1, update.RowsAffected)
	member := types.Caller{TenantID: 1, UserID: "member", Role: types.TenantRoleViewer}
	employee := types.WithCaller(ctx, member)
	check := func() {
		t.Helper()
		web, err := s.ResolveEmployeeTeamTemplate(employee, member, saved.ID, saved.Revision)
		require.NoError(t, err)
		im, err := s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
		require.NoError(t, err)
		require.NotNil(t, im)
		require.Equal(t, TeamFixed, im.Policy.Roster)
		require.False(t, im.Policy.AllowMemberSkills)
		require.Empty(t, im.Policy.CoordinatorAgentID)
		require.Equal(t, web.Experts["worker"], im.Experts["worker"])
		require.Equal(t, v.ID, im.Experts["worker"].ID)
		require.Equal(t, v.Revision, im.Experts["worker"].Revision)
		require.Equal(t, []string{}, im.Config.Members[0].SkillNames)
		reader := member
		reader.UserID = "reader"
		_, err = s.ResolveEmployeeTeamTemplate(types.WithCaller(ctx, reader), reader, saved.ID, saved.Revision)
		require.Error(t, err)
	}
	check()
	s = reopenCompatibilityStore(t, s)
	check()
	// Department access and an explicit IM binding are independent.
	require.NoError(t, s.db.Exec("DELETE FROM organization_tenant_members WHERE organization_id='dept'").Error)
	_, err := s.ResolveEmployeeTeamTemplate(employee, member, saved.ID, saved.Revision)
	require.Error(t, err)
	im, err := s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
	require.NoError(t, err)
	require.NotNil(t, im)
	require.Equal(t, TeamFixed, im.Policy.Roster)
	require.False(t, im.Policy.AllowMemberSkills)
	require.Empty(t, im.Policy.CoordinatorAgentID)
	h := NewHandler(s.db)
	live := gin.New()
	live.Use(func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(1)) })
	live.POST("/teams/:id/unshare", h.UnshareTeamTemplate)
	live.POST("/teams/:id/rollback", h.RollbackTeamTemplate)
	internalExpertRequest(t, live, "admin", "POST", path+"/unshare", gin.H{"revision": 1}, 200)
	rollback := gin.H{"revision": 2, "from_revision": 1}
	internalExpertRequest(t, live, "admin", "POST", path+"/rollback", rollback, 200)
	internalExpertRequest(t, live, "admin", "POST", path+"/rollback", rollback, 409)
	s = reopenCompatibilityStore(t, s)
	im, err = s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
	require.NoError(t, err)
	require.Nil(t, im)
	_, err = s.ResolveInternalExpert(employee, member, v.ID, v.Revision)
	require.Error(t, err)
	for _, rev := range []int64{1, 2, 3} {
		_, err = s.ResolveEmployeeTeamTemplate(employee, member, saved.ID, rev)
		require.Error(t, err)
	}
	var versions []TeamTemplateRecord
	require.NoError(t, s.db.Where("id=?", saved.ID).Order("revision").Find(&versions).Error)
	require.Len(t, versions, 3)
	require.False(t, versions[0].IsCurrent)
	require.False(t, versions[1].IsCurrent)
	require.True(t, versions[2].IsCurrent)
	require.False(t, versions[2].Shared)
	prior, err := versions[0].decode()
	require.NoError(t, err)
	restored, err := versions[2].decode()
	require.NoError(t, err)
	require.NotEmpty(t, prior.IMGrants)
	require.Empty(t, restored.IMGrants)
	require.Equal(t, prior.Experts, restored.Experts)
	require.Equal(t, prior.Config.Members, restored.Config.Members)
}

func TestCompatibilityRehearsalRelayReceipt(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	input := f.inputs["original"]
	input.Question = "Demo 如何同步"
	f.inputs["original"] = input
	// A read-only comparison is allowed on either side of a handoff.
	for range 2 {
		d, err := s.Route(ctx, 1, input)
		require.NoError(t, err)
		require.NotEmpty(t, d.TargetID)
	}
	require.Empty(t, f.questions)
	require.Empty(t, f.deliveries)
	started, err := s.StartSingleRelay(ctx, 1, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, "waiting", started.Status)
	f.finish("配置同步任务")
	s = reopenCompatibilityStore(t, NewStore(s.db)).Relay(f)
	done, err := s.ResumeSingleRelay(ctx, 1, o, started.TurnID)
	require.NoError(t, err)
	require.Equal(t, "delivered", done.Status)
	before, _, err := s.lookup(ctx, 1, o, started.TurnID)
	require.NoError(t, err)
	require.NotEmpty(t, before.ReceiptID)
	s = reopenCompatibilityStore(t, NewStore(s.db)).Relay(f)
	_, err = s.ResumeSingleRelay(ctx, 1, o, started.TurnID)
	require.NoError(t, err)
	after, _, err := s.lookup(ctx, 1, o, started.TurnID)
	require.NoError(t, err)
	require.Equal(t, before.ReceiptID, after.ReceiptID)
	require.Len(t, f.questions, 1)
	require.Len(t, f.deliveries, 1)
}

func TestCompatibilityRehearsalHistoricalProfile(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	target := RelayTarget{ID: "target", AccountID: "entry", TenantID: 1, GroupID: "room", BotUID: "expert", Revision: 7}
	old := sampleRelayRule("old")
	old.Name = "First"
	current := sampleRelayRule("new")
	current.Name = "Second"
	current.Strategy = "local_only"
	current.Roles = []string{"admin"}
	stored := storedRelayRule{RelayRule: current}
	require.NoError(t, stored.remember(target, 3, old))
	require.NoError(t, stored.remember(target, 5, current))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx := types.WithCaller(context.WithValue(t.Context(), types.UserIDContextKey, "admin"), types.Caller{TenantID: 1, Role: types.TenantRoleAdmin, UserID: "admin"})
	c.Request = httptest.NewRequestWithContext(ctx, "GET", "/history?history_revision=3", nil)
	get := func() (relayRuleView, error) {
		data, err := json.Marshal(stored)
		require.NoError(t, err)
		encoded := string(data)
		return (relayRuleRow{RelayTarget: target, RuleJSON: &encoded}).adminView(c)
	}
	view, err := get()
	require.NoError(t, err)
	require.NotNil(t, view.HistoricalRule)
	require.Equal(t, old.Name, view.HistoricalRule.Name)
	require.Equal(t, current.ScopeIDs, view.HistoricalRule.ScopeIDs)
	require.Equal(t, current.Roles, view.HistoricalRule.Roles)
	require.Equal(t, current.Strategy, view.HistoricalRule.Strategy)
	require.False(t, view.Enabled)
	target.TenantID = 2
	_, err = get()
	require.Error(t, err)
	target.TenantID = 1
	target.GroupID = "changed"
	_, err = get()
	require.Error(t, err)
	target.GroupID = "room"
	stored.History[3] = stored.History[5]
	_, err = get()
	require.Error(t, err)
}

// Before policy_v1, the decoder only knew config, versions, experts and IM
// grants. It must reject rather than silently ignore the new permissions.
func TestCompatibilityRehearsalLegacyReaderFailsClosed(t *testing.T) {
	s, r, _, team := teamTemplateFixture(t)
	team.Config.Members[0].SkillNames = []string{}
	team.Policy = &TeamPolicy{Roster: TeamFlexible, AllowMemberSkills: true}
	var saved teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", team, 200), &saved))
	var row TeamTemplateRecord
	require.NoError(t, s.db.Where("id=? AND is_current=true", saved.ID).Take(&row).Error)
	current, err := row.decode()
	require.NoError(t, err)
	require.Equal(t, team.Config.Mode, current.Config.Mode)
	require.True(t, current.Policy.AllowMemberSkills)
	var legacy struct {
		Config types.CollaborationConfig `json:"config"`
	}
	require.NoError(t, json.Unmarshal([]byte(row.Definition), &legacy))
	require.Error(t, legacy.Config.Validate())
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(row.Definition), &fields))
	delete(fields, "policy")
	data, err := json.Marshal(fields)
	require.NoError(t, err)
	row.Definition = string(data)
	_, err = row.decode()
	require.ErrorIs(t, err, ErrInvalid)
}
