package octointegration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func teamTemplateFixture(t *testing.T) (*Store, *gin.Engine, internalExpertDraft, teamDraft) {
	t.Helper()
	s, r, d := newInternalExpertFixture(t)
	h := NewHandler(s.db)
	r.GET("/teams", h.TeamTemplates)
	r.GET("/teams/:id", h.TeamTemplate)
	r.POST("/teams", h.SaveTeamTemplate)
	r.POST("/teams/:id/rollback", h.RollbackTeamTemplate)
	r.POST("/teams/:id/unshare", h.UnshareTeamTemplate)
	a := types.CustomAgent{ID: "lead", TenantID: 1, CreatedBy: "admin", Name: "lead", Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb-a"}, SkillsSelectionMode: "selected", SelectedSkills: []string{"draw"}, SandboxConfigID: "box",
	}}
	require.NoError(t, s.db.Create(&a).Error)
	require.NoError(t, s.db.Exec("INSERT INTO models(id,tenant_id,type,status) VALUES ('chat',1,'KnowledgeQA','active')").Error)
	require.NoError(t, s.db.Exec("INSERT INTO tenant_skills(id,tenant_id,name,status,enabled,sandbox_config_id) VALUES ('a',1,'draw','ready',TRUE,'box')").Error)
	cfg := &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 2, TimeoutSeconds: 60, Members: []types.CollaborationMember{{Name: "worker", ModelID: "chat", KnowledgeBaseIDs: []string{"kb-a"}, SkillNames: []string{"draw"}, Pricing: &types.CollaborationPricing{Currency: "CNY", InputPerMillion: 1}}}}
	return s, r, d, teamDraft{Name: "Example", LeadAgentID: "lead", Config: cfg}
}

func TestTeamTemplateIdentityAndRevisions(t *testing.T) {
	s, r, _, d := teamTemplateFixture(t)
	const list = "/teams?lead_agent_id=lead"
	internalExpertRequest(t, r, "member", "GET", list, nil, 403)
	internalExpertRequest(t, r, "editor", "POST", "/teams", d, 403)
	var h teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200), &h))
	require.EqualValues(t, 1, h.Revision)
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 409)
	path := "/teams/" + h.ID
	require.NotContains(t, string(internalExpertRequest(t, r, "editor", "GET", list, nil, 200)), h.ID)
	internalExpertRequest(t, r, "editor", "GET", path+"?revision=1", nil, 404)
	d.ID, d.Revision, d.Shared = h.ID, h.Revision, true
	d.Config.Members[0].SkillNames = []string{}
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200)
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 409)
	other := gin.New()
	other.Use(func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(1)) })
	other.GET("/teams/:id", NewHandler(s.db).TeamTemplate)
	view := string(internalExpertRequest(t, other, "editor", "GET", path+"?revision=2", nil, 200))
	require.NotContains(t, view, "pricing")
	require.Contains(t, view, `"skill_names":[]`)
	require.Contains(t, string(internalExpertRequest(t, r, "admin", "GET", path+"?revision=2", nil, 200)), "pricing")
	internalExpertRequest(t, r, "editor", "POST", path+"/unshare", gin.H{"revision": 2}, 404)
	internalExpertRequest(t, r, "admin", "POST", path+"/rollback", gin.H{"revision": 2, "from_revision": 1}, 200)
	internalExpertRequest(t, r, "editor", "GET", path+"?revision=3", nil, 404)
	require.Contains(t, string(internalExpertRequest(t, r, "admin", "GET", path+"?revision=3", nil, 200)), "draw")
	d.Revision = 3
	internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200)
	require.NoError(t, s.db.Exec("UPDATE tenant_skills SET enabled=FALSE").Error)
	internalExpertRequest(t, r, "admin", "POST", path+"/rollback", gin.H{"revision": 4, "from_revision": 1}, 403)
	require.NoError(t, s.db.Exec("UPDATE models SET status='offline'").Error)
	internalExpertRequest(t, r, "editor", "GET", path+"?revision=4", nil, 403)
	internalExpertRequest(t, r, "admin", "POST", path+"/unshare", gin.H{"revision": 4}, 200)
	internalExpertRequest(t, r, "editor", "GET", path+"?revision=5", nil, 404)
}

func TestTeamTemplateExpertAndIM(t *testing.T) {
	s, r, expert, d := teamTemplateFixture(t)
	ctx := t.Context()
	require.NoError(t, s.putConnection(ctx, 1, "source", "bf_fixture", &ConnectionIdentity{BotUID: "entry_bot"}))
	expert.IMGrants = []expertIMGrant{{AccountID: "source", UserID: "alice"}}
	v := publishInternalExpertFixture(t, r, expert)
	d.Shared = true
	d.Config.Members[0].AgentID = expert.AgentID
	d.Config.Members[0].SkillNames = []string{}
	d.IMGrants = expert.IMGrants
	var h teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200), &h))
	n, err := s.CountExpertTeams(ctx, 1, v.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	row, err := s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, v.Revision, row.Experts["worker"].Revision)
	require.Nil(t, row.Config.Members[0].Pricing)
	require.Nil(t, row.IMGrants)
	for _, tc := range []struct {
		tenant      uint64
		scope, user string
	}{{2, "", "alice"}, {1, "group", "alice"}, {1, "", "bob"}} {
		row, err = s.BoundIMTeam(ctx, tc.tenant, "source", tc.scope, tc.user, "lead")
		require.NoError(t, err)
		require.Nil(t, row)
	}
	c := types.Caller{TenantID: 1, Role: types.TenantRoleViewer, UserID: "member"}
	employee := types.WithCaller(ctx, c)
	resolved, err := s.ResolveEmployeeTeamTemplate(employee, c, h.ID, h.Revision)
	require.NoError(t, err)
	require.Nil(t, resolved.Config.Members[0].Pricing)
	c.UserID = "reader"
	_, err = s.ResolveEmployeeTeamTemplate(types.WithCaller(ctx, c), c, h.ID, h.Revision)
	require.Error(t, err)
	require.NoError(t, s.db.Exec("UPDATE octo_internal_experts SET status='paused'").Error)
	_, err = s.BoundIMTeam(ctx, 1, "source", "", "alice", "lead")
	require.Error(t, err)
	internalExpertRequest(t, r, "admin", "GET", "/teams/"+h.ID+"?revision=1", nil, 403)
}

func TestTeamTemplateRefusesUnknownResources(t *testing.T) {
	_, r, _, d := teamTemplateFixture(t)
	for _, m := range []types.CollaborationMember{
		{AgentID: "lead"}, {AgentID: "foreign"}, {ModelID: "unknown"}, {KnowledgeBaseIDs: []string{"kb-b"}}, {SkillNames: []string{"wrong"}},
	} {
		m.Name = "worker"
		d.Config.Members[0] = m
		status := 403
		if m.AgentID == "lead" {
			status = 400
		}
		internalExpertRequest(t, r, "admin", "POST", "/teams", d, status)
	}
}

func TestTeamTemplateWebCollaborationExecution(t *testing.T) {
	s, r, expert, d := teamTemplateFixture(t)
	ctx := t.Context()
	rawDB, err := s.db.DB()
	require.NoError(t, err)
	rawDB.SetMaxOpenConns(1)
	require.NoError(t, s.db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	require.NoError(t, s.db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS active_parent ON agent_collaborations(tenant_id,user_id,session_id) WHERE status IN ('active','cancelling')").Error)
	for i := range expert.Grants {
		if expert.Grants[i].UserID == "editor" {
			expert.Grants[i].Permissions = []string{"discover", "invoke", "edit"}
		}
	}
	v := publishInternalExpertFixture(t, r, expert)
	d.Shared = true
	d.Config.Members[0].AgentID = expert.AgentID
	d.Config.Members[0].SkillNames = []string{}
	var saved teamHeader
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/teams", d, 200), &saved))

	// Resolve as non-admin contributor (pricing stripped) and run via the shared collaboration engine.
	editor := types.Caller{TenantID: 1, UserID: "editor", Role: types.TenantRoleContributor}
	editorCtx := types.WithCaller(ctx, editor)
	resolved, err := s.ResolveTeamTemplate(editorCtx, editor, saved.ID, saved.Revision)
	require.NoError(t, err)
	require.Equal(t, v.Revision, resolved.Experts["worker"].Revision)
	require.Nil(t, resolved.Config.Members[0].Pricing)
	require.Nil(t, resolved.IMGrants)

	collabStore := collaboration.NewStore(s.db)
	scope := collaboration.Scope{TenantID: 1, UserID: "editor", SessionID: "web-session-1", ID: "msg-1"}
	require.NoError(t, collabStore.Ensure(ctx, scope))
	ran := make(chan string, 1)
	rt := collaboration.New(collabStore, func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		ran <- w.Member.Name + ":" + w.Member.AgentID
		return collaboration.Result{Answer: "verified from template"}, nil
	})
	binding, err := rt.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, rt.Configure(ctx, scope, binding.ParentOwner, &resolved.Config))
	ids, err := rt.SpawnBatch(binding.Context(ctx), scope, []collaboration.SpawnRequest{{
		Key: "k1", Name: resolved.Config.Members[0].Name, AgentID: resolved.Config.Members[0].AgentID, Query: "同步任务怎么配置",
	}})
	require.NoError(t, err)
	require.Len(t, ids, 1)
	rt.Tick(ctx)
	woke, err := rt.Wait(ctx, scope, 0, 5*time.Second)
	require.NoError(t, err)
	require.True(t, woke)
	g, err := collabStore.Read(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, "worker:agent-a", <-ran)
	require.Len(t, g.Members, 1)
	require.Equal(t, "succeeded", g.Members[0].Runs[0].State)
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, "verified from template")

	// Unshare immediately blocks editor reuse; pausing the expert blocks even admin reuse.
	internalExpertRequest(t, r, "admin", "POST", "/teams/"+saved.ID+"/unshare", gin.H{"revision": saved.Revision}, 200)
	_, err = s.ResolveTeamTemplate(editorCtx, editor, saved.ID, saved.Revision)
	require.Error(t, err)
	internalExpertRequest(t, r, "admin", "POST", "/experts/"+v.ID+"/pause", gin.H{"revision": v.Revision}, 200)
	_, err = s.ResolveTeamTemplate(types.WithCaller(ctx, adminCaller(1)), adminCaller(1), saved.ID, saved.Revision+1)
	require.Error(t, err)
}
