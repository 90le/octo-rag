package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type lifecycleReadStub struct {
	interfaces.KnowledgeService
	doc *types.Knowledge
}

func (s *lifecycleReadStub) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	return s.doc, nil
}

func (s *lifecycleReadStub) GetKnowledgeByID(context.Context, string) (*types.Knowledge, error) {
	return s.doc, nil
}

func (s *lifecycleReadStub) GetOwningKBCreatorID(context.Context, string) (string, error) {
	return "maintainer", nil
}

func TestManagedKnowledgeReadRoutes(t *testing.T) {
	pending := `{"state":"pending"}`
	docs := &lifecycleReadStub{doc: &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 7, Title: "private-source", EnableStatus: "enabled", OctoLifecycle: &pending}}
	router := gin.New()
	router.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), types.Caller{UserID: "viewer", TenantID: 7, Role: types.TenantRoleContributor})
		ctx = types.WithExecutionTenant(ctx, 7)
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "viewer"})
		ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
		c.Request = c.Request.WithContext(ctx)
		c.Set(types.TenantIDContextKey.String(), uint64(7))
		c.Next()
	})
	h := &KnowledgeHandler{kgService: docs}
	ch := &ChunkHandler{kgService: docs}
	router.GET("/docs/:id", h.GetKnowledge)
	router.GET("/preview/:id", h.PreviewKnowledgeFile)
	router.GET("/download/:id", h.DownloadKnowledgeFile)
	router.GET("/chunks/:knowledge_id", ch.ListKnowledgeChunks)
	for _, path := range []string{"/docs/doc", "/preview/doc", "/download/doc", "/chunks/doc"} {
		out := httptest.NewRecorder()
		router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusNotFound, out.Code, path)
		require.NotContains(t, out.Body.String(), "private-source")
	}
}

func TestManagedKnowledgeReviewBoundary(t *testing.T) {
	invalid := "broken"
	doc := &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 7, EnableStatus: "enabled", OctoLifecycle: &invalid}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx := types.WithCaller(context.Background(), types.Caller{TenantID: 7, UserID: "maintainer", Role: types.TenantRoleContributor})
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "maintainer"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodGet, "/docs/doc", nil)
	svc := &lifecycleReadStub{doc: doc}
	require.True(t, canReadManagedKnowledge(c, doc, svc))
	c.Request = c.Request.WithContext(types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{FullAccess: true}))
	require.False(t, canReadManagedKnowledge(c, doc, svc))
	legacy := &types.Knowledge{ID: "old"}
	require.Equal(t, []*types.Knowledge{legacy}, filterManagedKnowledge(c, []*types.Knowledge{doc, legacy}, svc))
}
