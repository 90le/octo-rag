package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

func TestOctoRejectsNonAdminEvenWithLegacyRBACDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, role := range []types.TenantRole{types.TenantRoleViewer, types.TenantRoleContributor} {
		t.Run(string(role), func(t *testing.T) {
			off := false
			g := &rbacGuards{cfg: &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &off}}}
			r := gin.New()
			r.Use(func(c *gin.Context) {
				ctx := context.WithValue(c.Request.Context(), types.TenantRoleContextKey, role)
				c.Request = c.Request.WithContext(ctx)
				c.Set(types.TenantIDContextKey.String(), uint64(1))
			})
			RegisterOctoRoutes(r.Group("/api/v1"), &octointegration.Handler{}, g)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/octo/scopes", nil))
			if w.Code != http.StatusForbidden {
				t.Fatalf("status = %d", w.Code)
			}
			w = httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/octo/knowledge-bases/kb/effective-scopes", nil))
			if w.Code != http.StatusForbidden {
				t.Fatalf("effective scopes status = %d", w.Code)
			}
			for _, endpoint := range []struct{ method, path string }{
				{http.MethodGet, "/api/v1/octo/knowledge-bases/kb/documents/doc/lifecycle"},
				{http.MethodPut, "/api/v1/octo/knowledge-bases/kb/documents/doc/lifecycle"},
				{http.MethodGet, "/api/v1/octo/relay/targets"},
				{http.MethodGet, "/api/v1/octo/relay/availability"},
				{http.MethodPost, "/api/v1/octo/relay/targets"},
				{http.MethodGet, "/api/v1/octo/relay/targets/id/rule"},
				{http.MethodPut, "/api/v1/octo/relay/targets/id/rule"},
				{http.MethodPost, "/api/v1/octo/relay/targets/id/preview"},
				{http.MethodPost, "/api/v1/octo/relay/targets/id/reset-cooldown"},
				{http.MethodGet, "/api/v1/octo/directory/groups"},
				{http.MethodGet, "/api/v1/octo/open-knowledge"},
				{http.MethodPost, "/api/v1/octo/open-knowledge/preview"},
				{http.MethodPut, "/api/v1/octo/open-knowledge"},
				{http.MethodPost, "/api/v1/octo/scopes/attach-preview"},
				{http.MethodPost, "/api/v1/octo/scopes/test/configuration/preview"},
				{http.MethodPut, "/api/v1/octo/scopes/test/configuration"},
				{http.MethodDelete, "/api/v1/octo/scopes/test"},
			} {
				w = httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(endpoint.method, endpoint.path, nil))
				if w.Code != http.StatusForbidden {
					t.Fatalf("%s %s status = %d", endpoint.method, endpoint.path, w.Code)
				}
			}
			if *g.cfg.Tenant.EnableRBAC {
				t.Fatal("registration mutated global RBAC config")
			}
		})
	}
}

func TestOctoRequiresWorkspace(t *testing.T) {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), types.TenantRoleContextKey, types.TenantRoleAdmin))
	})
	RegisterOctoRoutes(r.Group("/api/v1"), &octointegration.Handler{}, &rbacGuards{})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/octo/scopes", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", w.Code)
	}
}

func TestOctoAdminRoutesAreNotEnabledForAPIKeys(t *testing.T) {
	r := gin.New()
	g := &rbacGuards{apiKeyAuthorizer: middleware.NewAPIKeyRouteAuthorizer()}
	RegisterOctoRoutes(r.Group("/api/v1"), &octointegration.Handler{}, g)
	for _, route := range r.Routes() {
		switch route.Method + " " + route.Path {
		case "POST /api/v1/employee/experts/ask", "POST /api/v1/employee/teams/delegate",
			"GET /api/v1/employee/tasks/:id", "GET /api/v1/employee/tasks/:id/artifacts/:artifact_id":
			policy, ok := g.apiKeyAuthorizer.Lookup(route.Method, route.Path)
			if !ok || !policy.RequireFullAccess || len(policy.Capabilities) != 1 || policy.Capabilities[0] != types.APIKeyCapabilityRetrieve {
				t.Fatalf("unexpected employee policy: %v", policy)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route.Method, route.Path, nil))
			if w.Code != http.StatusForbidden {
				t.Fatal("unsigned request admitted")
			}
			continue
		}
		if _, ok := g.apiKeyAuthorizer.Lookup(route.Method, route.Path); ok {
			t.Fatalf("unexpected API key access: %s %s", route.Method, route.Path)
		}
	}

	// Verify API-key gate denies even full-access tenant API keys on admin cooldown reset.
	gated := gin.New()
	gatedGuards := &rbacGuards{apiKeyAuthorizer: middleware.NewAPIKeyRouteAuthorizer()}
	v1 := gated.Group("/api/v1",
		func(c *gin.Context) {
			ctx := types.WithTenantAPIKeyScope(c.Request.Context(), types.TenantAPIKeyScope{FullAccess: true})
			c.Request = c.Request.WithContext(ctx)
			c.Set(types.TenantIDContextKey.String(), uint64(1))
		},
		gatedGuards.apiKeyAuthorizer.Middleware(),
	)
	RegisterOctoRoutes(v1, &octointegration.Handler{}, gatedGuards)
	w := httptest.NewRecorder()
	gated.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/octo/relay/targets/id/reset-cooldown", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected API key denial (403), got %d: %s", w.Code, w.Body.String())
	}
}
