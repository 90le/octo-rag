package octointegration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestKnowledgeLifecycle(t *testing.T) {
	s := testStore(t)
	db := s.db
	require.NoError(t, db.AutoMigrate(&types.TenantMember{}))
	require.NoError(t, db.Exec(`CREATE TABLE knowledges (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,enable_status TEXT,parse_status TEXT,updated_at DATETIME,deleted_at DATETIME);
 CREATE TABLE chunks(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_id TEXT,knowledge_base_id TEXT,content TEXT,content_revision INTEGER,is_enabled BOOLEAN,deleted_at DATETIME);
 INSERT INTO chunks VALUES ('c',1,'a','kb','old',0,true,NULL);`).Error)
	for _, id := range []string{"a", "b", "other"} {
		kb := "kb"
		if id == "other" {
			kb = "other"
		}
		require.NoError(t, db.Exec("INSERT INTO knowledges VALUES(?,1,?,'enabled','completed',CURRENT_TIMESTAMP,NULL)", id, kb).Error)
	}
	migration, err := os.ReadFile("../../migrations/sqlite/000086_octo_knowledge_lifecycle.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)
	for _, id := range []string{"author", "reviewer", "owner"} {
		require.NoError(t, db.Create(&types.TenantMember{TenantID: 1, UserID: id, Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive}).Error)
	}
	actor := func(user string) context.Context {
		return types.WithCaller(t.Context(), types.Caller{TenantID: 1, UserID: user, Role: types.TenantRoleAdmin})
	}
	api := func(ctx context.Context, method, body string) int {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(ctx, method, "/", strings.NewReader(body))
		c.Params = gin.Params{{Key: "id", Value: "kb"}, {Key: "knowledge_id", Value: "a"}}
		c.Set(types.TenantIDContextKey.String(), uint64(1))
		NewHandler(db).KnowledgeLifecycle(c)
		return rec.Code
	}
	require.Equal(t, http.StatusOK, api(actor("author"), http.MethodGet, ""))
	require.Equal(t, http.StatusForbidden, api(t.Context(), http.MethodGet, ""))
	require.Equal(t, http.StatusBadRequest, api(actor("author"), http.MethodPut, `{"action":"approve","reviewed_by":"self"}`))
	require.Equal(t, http.StatusConflict, api(actor("author"), http.MethodPut, `{"action":"approve","fingerprint":"old"}`))
	view := func(id string) lifecycleView {
		v, e := s.lifecycle(actor("author"), 1, "kb", id, nil)
		require.NoError(t, e)
		return v
	}
	load := func(id string) *types.Knowledge {
		var k types.Knowledge
		require.NoError(t, db.Where("id = ?", id).First(&k).Error)
		return &k
	}
	change := func(id, user, action, other string) (lifecycleView, error) {
		v := view(id)
		req := lifecycleCommand{Revision: v.Review.Revision, Fingerprint: v.Fingerprint, Action: action, RelatedID: other}
		if action == "submit" {
			req.Product = "product"
			req.Version = "v1"
			req.SourceRef = "source"
			req.Owner = "owner"
			req.ValidFrom = time.Now().UTC().Add(-time.Hour)
			req.ValidUntil = time.Now().UTC().Add(time.Hour)
		}
		if other != "" && other != "other" {
			req.RelatedRevision = view(other).Review.Revision
		}
		return s.lifecycle(actor(user), 1, "kb", id, &req)
	}
	accept := func(id string) lifecycleView {
		v, e := change(id, "author", "submit", "")
		require.NoError(t, e)
		require.False(t, v.Current)
		_, e = change(id, "author", "approve", "")
		require.Error(t, e)
		v, e = change(id, "reviewer", "approve", "")
		require.NoError(t, e)
		require.True(t, v.Current)
		return v
	}
	require.True(t, types.IsPublishedKnowledgeForAnswer(load("a")))
	_, err = s.lifecycle(actor("owner"), 2, "kb", "a", nil)
	require.Error(t, err)
	_, err = s.lifecycle(actor("outsider"), 1, "kb", "a", nil)
	require.Error(t, err)
	_, err = s.lifecycle(actor("owner"), 1, "kb", "other", nil)
	require.Error(t, err)
	first := accept("a")
	k := load("a")
	require.True(t, types.IsPublishedKnowledgeForAnswer(k))
	require.False(t, types.KnowledgeLifecycleAllows(k, first.Review.ValidFrom.Add(-time.Second)))
	require.False(t, types.KnowledgeLifecycleAllows(k, first.Review.ValidUntil))
	require.True(t, types.KnowledgeLifecycleAllows(k, first.Review.ValidUntil.Add(-time.Nanosecond)))
	_, err = s.lifecycle(actor("author"), 1, "kb", "a", &lifecycleCommand{Revision: 0, Fingerprint: first.Fingerprint, Action: "withdraw"})
	require.ErrorIs(t, err, errStalePreview)
	require.NoError(t, db.Exec("UPDATE chunks SET content='new' WHERE id='c'").Error)
	require.False(t, types.IsPublishedKnowledgeForAnswer(load("a")))
	require.True(t, types.IsPublishedKnowledgeForAnswer(load("b")))
	_, err = change("a", "author", "submit", "")
	require.NoError(t, err)
	require.NoError(t, db.Exec("UPDATE chunks SET content='old' WHERE id='c'").Error)
	_, err = change("a", "reviewer", "approve", "")
	require.Error(t, err)
	accept("a")
	accept("b")
	_, err = change("a", "reviewer", "conflict", "b")
	require.NoError(t, err)
	require.False(t, view("a").Current)
	require.False(t, view("b").Current)
	_, err = change("a", "reviewer", "replace", "b")
	require.Error(t, err)
	accept("b")
	_, err = change("a", "reviewer", "replace", "other")
	require.Error(t, err)
	_, err = change("a", "reviewer", "replace", "b")
	require.NoError(t, err)
	require.Equal(t, "replaced", view("a").Review.State)
	_, err = change("a", "author", "submit", "")
	require.Error(t, err)
	_, err = change("b", "reviewer", "replace", "a")
	require.Error(t, err)
	_, err = change("b", "reviewer", "withdraw", "")
	require.NoError(t, err)
	require.False(t, view("b").Current)
	require.False(t, view("a").Current)
	var count int64
	require.NoError(t, db.Model(&types.AuditLog{}).Where("scope_type = ?", "knowledge").Count(&count).Error)
	require.Equal(t, view("a").Review.Revision+view("b").Review.Revision, count)
	require.NoError(t, db.Exec("UPDATE knowledges SET octo_lifecycle='invalid' WHERE id='b'").Error)
	require.False(t, types.IsPublishedKnowledgeForAnswer(load("b")))
}
