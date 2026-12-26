package octointegration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

var fixtureExpertRoles = map[string]types.TenantRole{
	"admin": types.TenantRoleAdmin, "editor": types.TenantRoleContributor, "publisher": types.TenantRoleContributor,
	"member": types.TenantRoleViewer, "reader": types.TenantRoleViewer, "other": types.TenantRoleViewer,
}

func newInternalExpertFixture(t *testing.T) (*Store, *gin.Engine, internalExpertDraft) {
	t.Helper()
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	s := testStore(t)
	db := s.db
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}, &types.TenantMember{}, &types.Model{}, &types.TenantSkillEntity{}))
	for _, script := range []string{"000091_octo_internal_experts", "000092_octo_team_templates"} {
		raw, err := os.ReadFile("../../migrations/sqlite/" + script + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(raw)).Error)
	}
	require.NoError(t, db.Exec(`
        CREATE TABLE users(id TEXT PRIMARY KEY,is_active BOOLEAN,deleted_at DATETIME);
        CREATE TABLE organizations(id TEXT PRIMARY KEY,deleted_at DATETIME);
        CREATE TABLE organization_tenant_members(organization_id TEXT,tenant_id INTEGER,role TEXT);
        INSERT INTO organizations(id) VALUES ('dept');
        INSERT INTO organization_tenant_members VALUES ('dept',1,'viewer');
        CREATE TABLE im_channels(id TEXT,agent_id TEXT,tenant_id INTEGER,deleted_at DATETIME);
        INSERT INTO im_channels VALUES('channel','agent-a',1,NULL),('other','agent-a',2,NULL);
    `).Error)
	for user, role := range fixtureExpertRoles {
		require.NoError(t, db.Exec("INSERT INTO users(id,is_active) VALUES (?,true)", user).Error)
		require.NoError(t, db.Create(&types.TenantMember{UserID: user, TenantID: 1, Role: role, Status: types.TenantMemberStatusActive}).Error)
	}
	agent := types.CustomAgent{ID: "agent-a", TenantID: 1, Name: "Example", CreatedBy: "admin", Config: types.CustomAgentConfig{
		AgentMode: "smart-reasoning", KBSelectionMode: "selected", KnowledgeBases: []string{"kb-a"},
	}}
	require.NoError(t, db.Create(&agent).Error)
	h := NewHandler(db)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(1)) })
	r.GET("/experts", h.ListInternalExperts)
	r.POST("/experts", h.CreateInternalExpert)
	r.PUT("/experts/:id", h.UpdateInternalExpert)
	r.POST("/experts/:id/simulate", h.SimulateInternalExpert)
	r.POST("/experts/:id/publish", h.PublishInternalExpert)
	r.POST("/experts/:id/pause", h.PauseInternalExpert)
	r.GET("/experts/:id/dependencies", h.InternalExpertDependencies)
	d := internalExpertDraft{
		AgentID: "agent-a", Name: "Example", Responsibility: "配置同步任务", AllowDelegation: true,
		PositiveExamples: []string{"同步任务怎么配置"}, NegativeExamples: []string{"Example 如何采购"}, KnowledgeBaseIDs: []string{"kb-a"},
		Grants: []expertGrant{{"dept", "member", []string{"discover", "invoke"}}, {"dept", "reader", []string{"discover"}}, {"dept", "publisher", []string{"publish"}}, {"dept", "editor", []string{"edit"}}},
	}
	return s, r, d
}

func internalExpertRequest(t *testing.T, r *gin.Engine, user, method, path string, body any, status int) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	ctx := types.WithCaller(context.WithValue(t.Context(), types.UserIDContextKey, user), types.Caller{TenantID: 1, UserID: user, Role: fixtureExpertRoles[user]})
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(raw))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, status, w.Code, w.Body.String())
	var resp struct {
		Data json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp.Data
}

func publishInternalExpertFixture(t *testing.T, r *gin.Engine, d internalExpertDraft) internalExpertView {
	t.Helper()
	var v internalExpertView
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/experts", gin.H{"draft": d}, 200), &v))
	path := "/experts/" + v.ID
	var preview struct {
		Token string `json:"simulation_token"`
	}
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", path+"/simulate", gin.H{"revision": 1, "question": d.PositiveExamples[0]}, 200), &preview))
	require.NotEmpty(t, preview.Token)
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", path+"/publish", gin.H{"revision": 1, "simulation_token": preview.Token}, 200), &v))
	require.Equal(t, "published", v.Status)
	return v
}

func TestInternalExpertInputOnlyRequiresExplicitPublishedScope(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	d.KnowledgeBaseIDs = nil
	require.False(t, d.valid(true))
	d.KnowledgeBaseIDs = []string{}
	internalExpertRequest(t, r, "admin", "POST", "/experts", gin.H{"draft": d}, 403)
	yes := true
	cfg := types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "none", AllowAsSubagent: &yes}
	require.NoError(t, s.db.Model(&types.CustomAgent{}).Where("tenant_id=? AND id=?", 1, d.AgentID).Update("config", cfg).Error)
	v := publishInternalExpertFixture(t, r, d)
	caller := types.Caller{TenantID: 1, UserID: "admin", Role: types.TenantRoleAdmin}
	e, err := s.ResolveInternalExpert(t.Context(), caller, v.ID, v.Revision)
	require.NoError(t, err)
	require.Equal(t, []string{}, e.KnowledgeBaseIDs)
	yes = false
	require.NoError(t, s.db.Model(&types.CustomAgent{}).Where("tenant_id=? AND id=?", 1, d.AgentID).Update("config", cfg).Error)
	_, err = s.ResolveInternalExpert(t.Context(), caller, v.ID, v.Revision)
	require.Error(t, err)
}

func TestInternalExpertLifecycle(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	ctx := t.Context()
	member := types.Caller{TenantID: 1, UserID: "member", Role: types.TenantRoleViewer}
	invalid := d
	invalid.NegativeExamples = []string{"同步任务怎么配置"}
	internalExpertRequest(t, r, "admin", "POST", "/experts", gin.H{"draft": invalid}, 400)
	invalid.KnowledgeBaseIDs = []string{"kb-b"}
	invalid.NegativeExamples = d.NegativeExamples
	internalExpertRequest(t, r, "admin", "POST", "/experts", gin.H{"draft": invalid}, 403)
	var v internalExpertView
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "admin", "POST", "/experts", gin.H{"draft": d}, 200), &v))
	path := "/experts/" + v.ID
	require.JSONEq(t, "[]", string(internalExpertRequest(t, r, "member", "GET", "/experts", nil, 200)))
	_, err := s.ResolveInternalExpert(ctx, member, v.ID, 1)
	require.Error(t, err)
	internalExpertRequest(t, r, "member", "GET", path+"/dependencies", nil, 403)
	internalExpertRequest(t, r, "editor", "POST", path+"/publish", gin.H{"revision": 1}, 403)
	internalExpertRequest(t, r, "publisher", "PUT", path, gin.H{"revision": 1, "draft": d}, 403)
	internalExpertRequest(t, r, "editor", "PUT", path, gin.H{"revision": 1, "draft": d}, 403)
	require.Contains(t, string(internalExpertRequest(t, r, "publisher", "GET", path+"/dependencies", nil, 200)), `"channels":1`)
	negative := internalExpertRequest(t, r, "publisher", "POST", path+"/simulate", gin.H{"revision": 1, "question": d.NegativeExamples[0]}, 200)
	require.Contains(t, string(negative), `"matched":false`)
	require.Contains(t, string(negative), `"simulation_token":""`)
	var simulation struct {
		Token string `json:"simulation_token"`
	}
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "publisher", "POST", path+"/simulate", gin.H{"revision": 1, "question": d.PositiveExamples[0]}, 200), &simulation))
	require.NotEmpty(t, simulation.Token)
	publish := gin.H{"revision": 1, "simulation_token": simulation.Token}
	internalExpertRequest(t, r, "admin", "POST", path+"/publish", publish, 409)
	internalExpertRequest(t, r, "publisher", "POST", path+"/publish", publish, 200)
	internalExpertRequest(t, r, "publisher", "POST", path+"/publish", publish, 409)
	list := string(internalExpertRequest(t, r, "reader", "GET", "/experts", nil, 200))
	require.Contains(t, list, v.ID)
	require.NotContains(t, list, "kb-a")
	require.NotContains(t, list, "publisher")
	require.JSONEq(t, "[]", string(internalExpertRequest(t, r, "other", "GET", "/experts", nil, 200)))
	e, err := s.ResolveInternalExpert(ctx, member, v.ID, 2)
	require.NoError(t, err)
	require.True(t, e.Excludes(d.NegativeExamples[0]))
	require.True(t, e.Matches(d.PositiveExamples[0]))
	_, err = s.ResolveInternalExpert(ctx, types.Caller{TenantID: 1, UserID: "reader", Role: types.TenantRoleViewer}, v.ID, 2)
	require.Error(t, err)
	_, err = s.ResolveInternalExpert(ctx, adminCaller(2), v.ID, 2)
	require.Error(t, err)
	require.NoError(t, s.db.Exec("DELETE FROM organization_tenant_members").Error)
	_, err = s.ResolveInternalExpert(ctx, member, v.ID, 2)
	require.Error(t, err)
	internalExpertRequest(t, r, "admin", "POST", path+"/pause", gin.H{"revision": 2}, 200)
	_, err = s.ResolveInternalExpert(ctx, adminCaller(1), v.ID, 3)
	require.Error(t, err)
}

func TestInternalExpertIMGrants(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	ctx := t.Context()
	require.NoError(t, s.putConnection(ctx, 1, "source", "bf_fixture", &ConnectionIdentity{BotUID: "entry_bot"}))
	createScope(t, s, 1, "source", "group", "", false)
	scope := createScope(t, s, 1, "source", "group", "child", false)
	require.NoError(t, s.db.Model(scope).Updates(map[string]any{"name_source": "octo", "sync_status": "verified", "verified_at": time.Now(), "member_questions_enabled": true}).Error)
	d.IMGrants = []expertIMGrant{{"source", scope.ID, "alice"}, {"source", "", "bob"}}
	v := publishInternalExpertFixture(t, r, d)
	for _, tc := range []struct {
		account, scope, user string
		allowed              bool
	}{
		{"source", scope.ID, "alice", true},
		{"source", "", "alice", false},
		{"source", "group", "alice", false},
		{"source", scope.ID, "bob", false},
		{"source", "", "bob", true},
		{"other", scope.ID, "alice", false},
	} {
		_, err := s.ResolveIMExpert(ctx, 1, tc.account, tc.scope, tc.user, v.ID, v.Revision)
		require.Equal(t, tc.allowed, err == nil)
	}
	require.NoError(t, s.db.Model(&types.CustomAgent{}).Where("id=?", "agent-a").Update("name", "changed").Error)
	_, err := s.ResolveIMExpert(ctx, 1, "source", scope.ID, "alice", v.ID, v.Revision)
	require.Error(t, err)
	require.Contains(t, string(internalExpertRequest(t, r, "admin", "GET", "/experts", nil, 200)), `"status":"stale"`)
}

func TestInternalExpertEditInvalidatesPublishedRevision(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	v := publishInternalExpertFixture(t, r, d)
	path := "/experts/" + v.ID
	d.Grants = nil
	d.Responsibility = "同步任务配置与说明"
	payload := gin.H{"revision": v.Revision, "draft": d}
	saved := internalExpertRequest(t, r, "editor", "PUT", path, payload, 200)
	require.Contains(t, string(saved), `"status":"draft"`)
	require.NotContains(t, string(saved), "publisher")
	internalExpertRequest(t, r, "editor", "PUT", path, payload, 409)
	payload["revision"] = -1
	internalExpertRequest(t, r, "editor", "PUT", path, payload, 400)
	_, err := s.ResolveInternalExpert(t.Context(), adminCaller(1), v.ID, v.Revision)
	require.Error(t, err)
	internalExpertRequest(t, r, "publisher", "GET", path+"/dependencies", nil, 200)
	require.NoError(t, s.db.Exec("UPDATE tenant_members SET status='suspended' WHERE user_id='publisher'").Error)
	internalExpertRequest(t, r, "publisher", "GET", path+"/dependencies", nil, 403)
}

func TestInternalExpertCreatorCannotSelfPublishOrGrant(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	internalExpertRequest(t, r, "editor", "POST", "/experts", gin.H{"draft": d}, 403)
	require.NoError(t, s.db.Model(&types.CustomAgent{}).Where("id=?", d.AgentID).Update("created_by", "editor").Error)
	internalExpertRequest(t, r, "editor", "POST", "/experts", gin.H{"draft": d}, 403)
	d.Grants = nil
	d.PositiveExamples = nil
	d.NegativeExamples = nil
	var v internalExpertView
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "editor", "POST", "/experts", gin.H{"draft": d}, 200), &v))
	require.Equal(t, []string{"discover", "edit"}, v.Permissions)
	path := "/experts/" + v.ID
	internalExpertRequest(t, r, "editor", "POST", path+"/simulate", gin.H{"revision": 1, "question": "同步任务怎么配置"}, 400)
	internalExpertRequest(t, r, "editor", "POST", path+"/publish", gin.H{"revision": 1}, 403)
	ctx := types.WithCaller(context.WithValue(t.Context(), types.UserIDContextKey, "admin"), adminCaller(1))
	ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/experts", nil))
	require.Equal(t, 403, w.Code)
}

func TestInternalExpertDynamicDepartmentShareAndRealHTTPFlow(t *testing.T) {
	s, _, d := newInternalExpertFixture(t)
	ctx := t.Context()
	h := NewHandler(s.db)
	actor := "admin"
	r := gin.New()
	r.Use(func(c *gin.Context) {
		user := c.GetHeader("X-Test-User")
		if user == "" {
			user = actor
		}
		role := fixtureExpertRoles[user]
		if role == "" {
			role = types.TenantRoleViewer
		}
		reqCtx := types.WithCaller(context.WithValue(c.Request.Context(), types.UserIDContextKey, user), types.Caller{TenantID: 1, UserID: user, Role: role})
		c.Request = c.Request.WithContext(reqCtx)
		c.Set(types.TenantIDContextKey.String(), uint64(1))
		c.Next()
	})
	r.GET("/experts", h.ListInternalExperts)
	r.POST("/experts", h.CreateInternalExpert)
	r.POST("/experts/:id/simulate", h.SimulateInternalExpert)
	r.POST("/experts/:id/publish", h.PublishInternalExpert)
	r.POST("/experts/:id/pause", h.PauseInternalExpert)
	r.GET("/experts/:id/dependencies", h.InternalExpertDependencies)
	srv := httptest.NewServer(r)
	defer srv.Close()

	doHTTP := func(user, method, path string, body any, wantStatus int) json.RawMessage {
		t.Helper()
		var bodyReader *bytes.Reader
		if body == nil {
			bodyReader = bytes.NewReader(nil)
		} else {
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			bodyReader = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bodyReader)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-User", user)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&env)
		require.Equal(t, wantStatus, resp.StatusCode, string(env.Data))
		return env.Data
	}

	// Department-wide blank-member grant cannot carry edit or publish rights.
	invalid := d
	invalid.Grants = []expertGrant{{"dept", "", []string{"discover", "edit"}}}
	doHTTP("admin", http.MethodPost, "/experts", gin.H{"draft": invalid}, http.StatusBadRequest)

	// Publish expert with a dynamic department-wide discover+invoke grant.
	d.Grants = []expertGrant{{"dept", "", []string{"discover", "invoke"}}}
	var created internalExpertView
	require.NoError(t, json.Unmarshal(doHTTP("admin", http.MethodPost, "/experts", gin.H{"draft": d}, http.StatusOK), &created))
	var sim struct {
		Token string `json:"simulation_token"`
	}
	require.NoError(t, json.Unmarshal(doHTTP("admin", http.MethodPost, "/experts/"+created.ID+"/simulate", gin.H{"revision": created.Revision, "question": d.PositiveExamples[0]}, http.StatusOK), &sim))
	require.NotEmpty(t, sim.Token)
	var published internalExpertView
	require.NoError(t, json.Unmarshal(doHTTP("admin", http.MethodPost, "/experts/"+created.ID+"/publish", gin.H{"revision": created.Revision, "simulation_token": sim.Token}, http.StatusOK), &published))
	require.Equal(t, "published", published.Status)

	// A new active member added after publish inherits department discover/invoke without republishing.
	require.NoError(t, s.db.Exec("INSERT INTO users(id,is_active) VALUES ('newcomer',true)").Error)
	require.NoError(t, s.db.Create(&types.TenantMember{UserID: "newcomer", TenantID: 1, Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive}).Error)
	newcomerCaller := types.Caller{TenantID: 1, UserID: "newcomer", Role: types.TenantRoleViewer}
	listed := string(doHTTP("newcomer", http.MethodGet, "/experts", nil, http.StatusOK))
	require.Contains(t, listed, published.ID)
	require.NotContains(t, listed, "kb-a")
	_, err := s.ResolveInternalExpert(ctx, newcomerCaller, published.ID, published.Revision)
	require.NoError(t, err)

	// Suspending the user immediately revokes directory visibility and invocation.
	require.NoError(t, s.db.Exec("UPDATE tenant_members SET status='suspended' WHERE user_id='newcomer'").Error)
	doHTTP("newcomer", http.MethodGet, "/experts", nil, http.StatusForbidden)
	_, err = s.ResolveInternalExpert(ctx, newcomerCaller, published.ID, published.Revision)
	require.Error(t, err)
	require.NoError(t, s.db.Exec("UPDATE tenant_members SET status='active' WHERE user_id='newcomer'").Error)

	// Soft-deleting the organization or removing org membership revokes department-wide access immediately.
	require.NoError(t, s.db.Exec("UPDATE organizations SET deleted_at=CURRENT_TIMESTAMP WHERE id='dept'").Error)
	require.JSONEq(t, "[]", string(doHTTP("newcomer", http.MethodGet, "/experts", nil, http.StatusOK)))
	_, err = s.ResolveInternalExpert(ctx, newcomerCaller, published.ID, published.Revision)
	require.Error(t, err)
	require.NoError(t, s.db.Exec("UPDATE organizations SET deleted_at=NULL WHERE id='dept'").Error)
	_, err = s.ResolveInternalExpert(ctx, newcomerCaller, published.ID, published.Revision)
	require.NoError(t, err)
	require.NoError(t, s.db.Exec("DELETE FROM organization_tenant_members WHERE organization_id='dept'").Error)
	require.JSONEq(t, "[]", string(doHTTP("newcomer", http.MethodGet, "/experts", nil, http.StatusOK)))

	// Dependency check + pause via real HTTP fence all callers.
	require.Contains(t, string(doHTTP("admin", http.MethodGet, "/experts/"+published.ID+"/dependencies", nil, http.StatusOK)), `"channels":1`)
	doHTTP("admin", http.MethodPost, "/experts/"+published.ID+"/pause", gin.H{"revision": published.Revision}, http.StatusOK)
	_, err = s.ResolveInternalExpert(ctx, adminCaller(1), published.ID, published.Revision+1)
	require.Error(t, err)
}
