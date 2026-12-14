package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOctoRelayOperationsRBAC(t *testing.T) {
	for _, entry := range []struct{ method, path string }{
		{http.MethodGet, "targets/:target_id/operations"},
		{http.MethodGet, "policies/:kind/:owner_id"},
		{http.MethodPut, "policies/:kind/:owner_id"},
		{http.MethodPost, "targets/:target_id/pause"},
		{http.MethodPost, "targets/:target_id/preflight"},
		{http.MethodPost, "targets/:target_id/enable"},
		{http.MethodGet, "bots"},
		{http.MethodPost, "profile/preview"},
	} {
		for _, tc := range []struct {
			role   types.TenantRole
			tenant uint64
			status int
		}{
			{types.TenantRoleViewer, 1, http.StatusForbidden},
			{types.TenantRoleContributor, 1, http.StatusForbidden},
			{types.TenantRoleAdmin, 0, http.StatusUnauthorized},
		} {
			r := gin.New()
			g := &rbacGuards{apiKeyAuthorizer: middleware.NewAPIKeyRouteAuthorizer()}
			r.Use(func(c *gin.Context) {
				c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), types.TenantRoleContextKey, tc.role))
				c.Set(types.TenantIDContextKey.String(), tc.tenant)
			})
			RegisterOctoRoutes(r.Group("/api/v1"), &octointegration.Handler{}, g)
			const root = "/api/v1/octo/relay/"
			_, registered := g.apiKeyAuthorizer.Lookup(entry.method, root+entry.path)
			require.False(t, registered)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(entry.method, root+entry.path, nil))
			require.Equal(t, tc.status, w.Code)
		}
	}
}
