package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRetiredInfraRoutes(t *testing.T) {
	g := &rbacGuards{}
	engine := gin.New()
	v1 := engine.Group("/api/v1")
	RegisterInitializationRoutes(v1, &handler.InitializationHandler{}, g)
	RegisterVectorStoreRoutes(v1, &handler.VectorStoreHandler{}, g)
	g.assertAPIKeyPoliciesMatchRoutes(engine)

	for _, path := range []string{
		"/api/v1/initialization/multimodal/test",
		"/api/v1/vector-stores",
		"/api/v1/vector-stores/test",
		"/api/v1/vector-stores/store-id/test",
	} {
		t.Run("POST "+path, func(t *testing.T) {
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
			require.Equal(t, http.StatusNotFound, w.Code)
		})
	}

	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/vector-stores/types"},
		{http.MethodGet, "/api/v1/vector-stores"},
		{http.MethodGet, "/api/v1/vector-stores/:id"},
		{http.MethodPut, "/api/v1/vector-stores/:id"},
		{http.MethodDelete, "/api/v1/vector-stores/:id"},
	} {
		mustLookupAPIKeyPolicy(t, g, route.method, route.path)
	}
}
