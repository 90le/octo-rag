package router

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/dig"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/handler/session"
	"github.com/Tencent/WeKnora/internal/mcpserver"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestOctoWorkspaceRoutesKeepAllEndpoints(t *testing.T) {
	c := dig.New()
	for _, provider := range []any{
		func() *octointegration.Handler { return &octointegration.Handler{} },
		func() *octobusiness.Handler { return &octobusiness.Handler{} },
	} {
		if err := c.Provide(provider); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Provide(NewOctoWorkspaceRoutes, dig.Group("workspaceRoutes")); err != nil {
		t.Fatal(err)
	}
	type routes struct {
		dig.In
		Entries []WorkspaceRoutes `group:"workspaceRoutes"`
	}
	r := gin.New()
	guards := &rbacGuards{apiKeyAuthorizer: middleware.NewAPIKeyRouteAuthorizer()}
	if err := c.Invoke(func(in routes) {
		for _, register := range in.Entries {
			register(r.Group("/api/v1"), guards)
		}
	}); err != nil {
		t.Fatal(err)
	}
	expected := gin.New()
	v1 := expected.Group("/api/v1")
	RegisterOctoRoutes(v1, &octointegration.Handler{}, &rbacGuards{})
	RegisterOctoBusinessRoutes(v1, &octobusiness.Handler{}, &rbacGuards{})
	got := map[string]string{}
	for _, route := range r.Routes() {
		got[route.Method+" "+route.Path] = route.Handler
		if strings.HasPrefix(route.Path, "/api/v1/employee/") {
			policy, ok := guards.apiKeyAuthorizer.Lookup(route.Method, route.Path)
			require.True(t, ok && policy.RequireFullAccess)
			require.Equal(t, []types.APIKeyCapability{types.APIKeyCapabilityRetrieve}, policy.Capabilities)
			continue
		}
		if _, ok := guards.apiKeyAuthorizer.Lookup(route.Method, route.Path); ok {
			t.Fatalf("unexpected API-key permission for %s", route.Path)
		}
	}
	if len(got) != len(expected.Routes()) {
		t.Fatalf("unexpected route count %d", len(got))
	}
	for _, route := range expected.Routes() {
		if got[route.Method+" "+route.Path] != route.Handler {
			t.Fatalf("changed handler for %s %s", route.Method, route.Path)
		}
	}
}

func octoRouteExtensions(t *testing.T) []WorkspaceRoutes {
	t.Helper()
	channels, err := NewOctoChannelRoutes(&handler.IMHandler{})
	require.NoError(t, err)
	sessions, err := NewOctoSessionRoutes(&session.Handler{})
	require.NoError(t, err)
	sources, err := NewOctoDataSourceRoutes(&handler.DataSourceHandler{}, &handler.LocalRootHandler{})
	require.NoError(t, err)
	return []WorkspaceRoutes{channels, sessions, sources}
}

func TestOctoWorkspaceRoutesRejectNilHandlers(t *testing.T) {
	check := func(register WorkspaceRoutes, err error) {
		t.Helper()
		require.Error(t, err)
		require.Nil(t, register)
	}
	check(NewOctoWorkspaceRoutes(nil, &octobusiness.Handler{}))
	check(NewOctoWorkspaceRoutes(&octointegration.Handler{}, nil))
	check(NewOctoChannelRoutes(nil))
	check(NewOctoSessionRoutes(nil))
	check(NewOctoDataSourceRoutes(nil, &handler.LocalRootHandler{}))
	check(NewOctoDataSourceRoutes(&handler.DataSourceHandler{}, nil))
}

func TestOctoExtensionsMountOnlyInAuthenticatedWorkspace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("WEKNORA_WEB_DIR", "")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", t.TempDir())
	build := func(extensions []WorkspaceRoutes) *gin.Engine {
		return NewRouter(RouterParams{
			Config:             &config.Config{},
			SystemHandler:      &handler.SystemHandler{},
			MCPServer:          &mcpserver.Server{},
			MCPEndpointService: &stubMCPEndpointServiceForRoutes{},
			WorkspaceRoutes:    extensions,
		})
	}
	base := map[string]string{}
	for _, route := range build(nil).Routes() {
		base[route.Method+" "+route.Path] = route.Handler
	}
	extensions := octoRouteExtensions(t)
	// Dig can supply the group in any order. Both orders must preserve each
	// built-in route and add each extension handler exactly once.
	for range 2 {
		r := build(extensions)
		installed := map[string]string{}
		for _, route := range r.Routes() {
			installed[route.Method+" "+route.Path] = route.Handler
		}
		require.Subset(t, installed, base)
		extra := gin.New()
		for _, register := range extensions {
			register(extra.Group("/api/v1"), &rbacGuards{})
		}
		require.Len(t, installed, len(base)+len(extra.Routes()))
		for _, route := range extra.Routes() {
			key := route.Method + " " + route.Path
			require.NotContains(t, base, key)
			require.Equal(t, route.Handler, installed[key], key)
		}
		for _, path := range []string{"/im-channels/test/runtime-events", "/artifacts/usage", "/datasource/local-roots"} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil))
			require.Equal(t, http.StatusUnauthorized, rec.Code, path)
		}
		slices.Reverse(extensions)
	}
}

func TestOctoWorkspaceExtensionsRetainRoutePolicies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enforce := true
	g := &rbacGuards{cfg: &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &enforce}}}
	r := gin.New()
	v1 := r.Group("/api/v1", g.ensureAPIKeyAuthorizer().Middleware())
	for _, register := range octoRouteExtensions(t) {
		register(v1, g)
	}
	g.assertAPIKeyPoliciesMatchRoutes(r)
	want := map[types.APIKeyCapability][]string{
		types.APIKeyCapabilityManageChannels: {
			"POST /im-channels/octo-private-preview",
			"GET /im-channels/:id/events",
			"GET /im-channels/:id/runtime-events",
		},
		types.APIKeyCapabilityChat: {
			"POST /sessions/:session_id/octo-reply",
			"POST /sessions/:session_id/messages/:message_id/relay-octo",
			"GET /artifacts/usage",
			"GET /artifacts/channels/:id/chat",
			"GET /artifacts/channels/:id/messages/:message_id/:index/download",
			"GET /artifacts/channels/:id/messages/:message_id/:index/conversation",
			"DELETE /artifacts/channels/:id/messages/:message_id/:index",
		},
		types.APIKeyCapabilityRetrieve: {
			"GET /knowledge-bases/:id/sources",
			"GET /knowledge-bases/:id/sources/:source_id/tree",
			"GET /knowledge-bases/:id/sources/:source_id/read",
			"GET /knowledge-bases/:id/sources/:source_id/search",
		},
		types.APIKeyCapabilityManageDataSources: {
			"POST /knowledge-bases/:id/github-document-scope-preview",
			"GET /datasource/local-roots",
			"GET /datasource/local-roots/:root_id/directories",
			"POST /datasource/github/discover",
			"POST /datasource/github/batch/scope-preview",
			"POST /datasource/github/batch",
			"POST /datasource/github/schedule-migration/preview",
			"POST /datasource/github/schedule-migration/apply",
			"POST /datasource/:id/delete-preview",
			"POST /datasource/:id/delete",
			"POST /datasource/:id/restart-recovery/preview",
			"POST /datasource/:id/restart-recovery",
			"GET /datasource/restart-recovery/:run_id",
			"GET /datasource/:id/local-deletion-review",
			"POST /datasource/:id/local-deletion-review/confirm",
			"GET /datasource/:id/local-files",
			"POST /datasource/:id/local-files/unquarantine",
		},
	}
	got := make(map[types.APIKeyCapability][]string)
	// Original pickup is bound to a logged-in recipient, never to an API key.
	var recipientOnly []string
	for _, route := range r.Routes() {
		path := strings.TrimPrefix(route.Path, "/api/v1")
		policy, declared := g.apiKeyAuthorizer.Lookup(route.Method, route.Path)
		if strings.HasPrefix(path, "/octo/original-pickups/") {
			require.False(t, declared, path)
			recipientOnly = append(recipientOnly, route.Method+" "+path)
			continue
		}
		if strings.HasPrefix(path, "/system/admin/") || strings.HasSuffix(path, "/web-owner") ||
			path == "/im-channels/:id/octo-permissions" || path == "/artifacts/favorite" {
			require.False(t, declared, path)
			continue
		}
		require.True(t, declared, path)
		require.True(t, policy.RequireFullAccess, path)
		require.False(t, policy.PlatformOnly, path)
		require.Len(t, policy.Capabilities, 1, path)
		capability := policy.Capabilities[0]
		got[capability] = append(got[capability], route.Method+" "+path)
	}
	require.ElementsMatch(t, []string{
		"GET /octo/original-pickups/:id",
		"GET /octo/original-pickups/:id/status",
		"POST /octo/original-pickups/:id/confirm",
	}, recipientOnly)
	require.Len(t, got, len(want))
	for capability, routes := range want {
		require.ElementsMatch(t, routes, got[capability], "capability %s", capability)
	}

	// A viewer cannot reach the administrative handlers, even on paths
	// containing a static segment next to the native /:id routes.
	for _, path := range []string{
		"/im-channels/octo-private-preview", "/im-channels/id/octo-permissions", "/datasource/github/discover",
		"/datasource/id/delete", "/datasource/id/restart-recovery", "/datasource/id/local-files/unquarantine",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1"+path, nil)
		ctx := types.WithCaller(req.Context(), types.Caller{TenantID: 1, UserID: "viewer", Role: types.TenantRoleViewer})
		r.ServeHTTP(rec, req.WithContext(ctx))
		require.Equal(t, http.StatusForbidden, rec.Code, path)
	}
}
