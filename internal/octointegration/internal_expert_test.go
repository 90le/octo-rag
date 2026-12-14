package octointegration

import (
	"bytes"
	"context"
	"encoding/json"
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

func TestInternalExpertLifecycle(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	ctx := t.Context()
	member := types.Caller{TenantID: 1, UserID: "member", Role: types.TenantRoleViewer}
	invalid := d
	invalid.NegativeExamples = []string{"如何设置同步任务"}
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
	require.NoError(t, json.Unmarshal(internalExpertRequest(t, r, "publisher", "POST", path+"/simulate", gin.H{"revision": 1, "question": "如何设置同步任务"}, 200), &simulation))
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
