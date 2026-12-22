package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
)

type fakeSkillCenter struct {
	fakeSkillCatalog
	versions      []service.SkillVersionView
	grants        []service.SkillGrantView
	collections   []service.SkillCollection
	savedCol      *service.SkillCollection
	lastBatch     service.SkillGrantBatch
	lastApply     service.SkillCollectionApplyInput
	lastDeleteCol string
	err           error
}

func (f *fakeSkillCenter) SkillSuites(_ context.Context, _ uint64, _ service.SkillSuiteRequest, apply bool) (*service.SkillSuitePlan, error) {
	if apply {
		return &service.SkillSuitePlan{Expected: "applied"}, f.err
	}
	return &service.SkillSuitePlan{Expected: "preview"}, f.err
}

func (f *fakeSkillCenter) SkillVersions(context.Context, uint64, string) ([]service.SkillVersionView, error) {
	return f.versions, f.err
}

func (f *fakeSkillCenter) RollbackSkill(context.Context, uint64, string, string, string) error {
	return f.err
}

func (f *fakeSkillCenter) SkillGrants(context.Context, uint64, string, string) ([]service.SkillGrantView, error) {
	return f.grants, f.err
}

func (f *fakeSkillCenter) ChangeSkillGrants(_ context.Context, _ uint64, b service.SkillGrantBatch) error {
	f.lastBatch = b
	return f.err
}

func (f *fakeSkillCenter) SkillCollections(context.Context, uint64) ([]service.SkillCollection, error) {
	return f.collections, f.err
}

func (f *fakeSkillCenter) SaveSkillCollection(
	_ context.Context, _ uint64, in service.SkillCollectionInput,
) (*service.SkillCollection, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.savedCol != nil {
		return f.savedCol, nil
	}
	return &service.SkillCollection{
		ID:        "col-1",
		Name:      in.Name,
		Items:     in.Items,
		Revision:  1,
		UpdatedAt: time.Unix(1700000000, 0).UTC(),
	}, nil
}

func (f *fakeSkillCenter) DeleteSkillCollection(_ context.Context, _ uint64, id string) error {
	f.lastDeleteCol = id
	return f.err
}

func (f *fakeSkillCenter) ApplySkillCollection(
	_ context.Context, _ uint64, id string, in service.SkillCollectionApplyInput,
) error {
	f.lastDeleteCol = id
	f.lastApply = in
	return f.err
}

func newSkillCenterRouter(h *SkillHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.Use(func(c *gin.Context) {
		c.Set(types.TenantIDContextKey.String(), testSkillTenantID)
		c.Next()
	})
	r.GET("/skills/catalog/:id/versions", h.SkillVersions)
	r.POST("/skills/catalog/:id/rollback", h.RollbackSkill)
	r.GET("/skills/catalog/:id/grants", h.SkillGrants)
	r.GET("/skills/catalog/grants", h.SkillGrants)
	r.POST("/skills/catalog/grants", h.ChangeSkillGrants)
	r.POST("/skills/catalog/suites/preview", h.PreviewSkillSuites)
	r.POST("/skills/catalog/suites/apply", h.ApplySkillSuites)
	r.GET("/skills/catalog/collections", h.SkillCollections)
	r.POST("/skills/catalog/collections", h.SaveSkillCollection)
	r.DELETE("/skills/catalog/collections/:id", h.DeleteSkillCollection)
	r.POST("/skills/catalog/collections/:id/apply", h.ApplySkillCollection)
	return r
}

func TestSkillSuiteHandlers(t *testing.T) {
	r := newSkillCenterRouter(NewSkillHandler(nil, &fakeSkillCenter{}, nil))
	for operation, expected := range map[string]string{"preview": "preview", "apply": "applied"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/skills/catalog/suites/"+operation, strings.NewReader("{}"))
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), expected)
		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/skills/catalog/suites/"+operation, strings.NewReader("{")))
		require.Equal(t, http.StatusBadRequest, rec.Code)
	}
}

func TestSkillCenterHandlersDispatchAndValidate(t *testing.T) {
	digest := strings.Repeat("a", 64)
	center := &fakeSkillCenter{
		versions: []service.SkillVersionView{{Version: "1.0", BundleSHA256: digest, Current: true, Execution: "prompt"}},
		grants:   []service.SkillGrantView{{Name: "brief", AgentID: "a1", CatalogID: "c1", BundleSHA256: digest, Execution: "prompt"}},
		collections: []service.SkillCollection{{
			ID:       "col-1",
			Name:     "Ops Pack",
			Items:    []service.SkillGrantItem{{ID: "c1", BundleSHA256: digest}},
			Revision: 1,
		}},
	}
	r := newSkillCenterRouter(NewSkillHandler(nil, center, nil))

	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/skills/catalog/c1/versions", "", http.StatusOK},
		{http.MethodPost, "/skills/catalog/c1/rollback", `{"bundle_sha256":"` + digest + `","expected_sha256":"` + digest + `"}`, http.StatusOK},
		{http.MethodPost, "/skills/catalog/c1/rollback", `{`, http.StatusBadRequest},
		{http.MethodGet, "/skills/catalog/c1/grants", "", http.StatusOK},
		{http.MethodGet, "/skills/catalog/grants?agent_id=a1", "", http.StatusOK},
		{http.MethodPost, "/skills/catalog/grants", `{"action":"grant","agent_ids":["a1"],"skills":[{"id":"c1","bundle_sha256":"` + digest + `"}]}`, http.StatusOK},
		{http.MethodPost, "/skills/catalog/grants", `{`, http.StatusBadRequest},
		{http.MethodGet, "/skills/catalog/collections", "", http.StatusOK},
		{http.MethodPost, "/skills/catalog/collections", `{"name":"Ops Pack","items":[{"id":"c1","bundle_sha256":"` + digest + `"}]}`, http.StatusOK},
		{http.MethodPost, "/skills/catalog/collections", `{`, http.StatusBadRequest},
		{http.MethodPost, "/skills/catalog/collections/col-1/apply", `{"agent_ids":["a1"],"expected_revision":1}`, http.StatusOK},
		{http.MethodPost, "/skills/catalog/collections/col-1/apply", `{`, http.StatusBadRequest},
		{http.MethodDelete, "/skills/catalog/collections/col-1", "", http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		r.ServeHTTP(rec, req)
		require.Equal(t, tc.want, rec.Code, "%s %s: %s", tc.method, tc.path, rec.Body.String())
	}
	require.Equal(t, "col-1", center.lastDeleteCol)
	require.Equal(t, int64(1), center.lastApply.ExpectedRevision)
	require.Equal(t, []string{"a1"}, center.lastBatch.AgentIDs)

	center.err = apperrors.NewConflictError("stale revision")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/skills/catalog/collections/col-1/apply",
		strings.NewReader(`{"agent_ids":["a1"],"expected_revision":1}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusConflict, rec.Code)

	unavailable := newSkillCenterRouter(NewSkillHandler(nil, &fakeSkillCatalog{}, nil))
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/skills/catalog/collections", ""},
		{http.MethodPost, "/skills/catalog/collections", `{"name":"x","items":[]}`},
		{http.MethodDelete, "/skills/catalog/collections/col-1", ""},
		{http.MethodPost, "/skills/catalog/collections/col-1/apply", `{"agent_ids":["a1"],"expected_revision":1}`},
	} {
		w := httptest.NewRecorder()
		unavailable.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		require.Equal(t, http.StatusInternalServerError, w.Code)
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	}
}
