package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/handler/session"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestCollaborationControlRoutesRejectFullAccessAPIKeys(t *testing.T) {
	g := &rbacGuards{}
	g.ensureAPIKeyAuthorizer()
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ctx := types.WithTenantAPIKeyScope(c.Request.Context(), types.TenantAPIKeyScope{KeyID: 1, FullAccess: true})
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}, g.apiKeyAuthorizer.Middleware())
	RegisterSessionRoutes(v1, &session.Handler{}, &handler.MessageSuggestionHandler{}, g)
	g.assertAPIKeyPoliciesMatchRoutes(r)

	for _, tc := range []struct{ method, route, path string }{
		{http.MethodGet, "/:id/collaboration/:group_id", "/s/collaboration/g"},
		{http.MethodPost, "/:session_id/collaboration/:group_id/cancel", "/s/collaboration/g/cancel"},
		{http.MethodPost, "/:session_id/collaboration/:group_id/tasks/:task_id/control", "/s/collaboration/g/tasks/t/control"},
	} {
		const prefix = "/api/v1/sessions"
		_, registered := g.apiKeyAuthorizer.Lookup(tc.method, prefix+tc.route)
		require.False(t, registered)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, prefix+tc.path, nil))
		require.Equal(t, http.StatusForbidden, w.Code)
	}
}
