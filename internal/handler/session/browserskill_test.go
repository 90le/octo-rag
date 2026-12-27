package session

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/browserskill"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBrowserSkillConnectionChecksWebSandboxBeforeStatusOrControl(t *testing.T) {
	t.Setenv("BROWSERSKILL_BINARY", "/configured/bsk")
	t.Setenv("BROWSERSKILL_PUBLIC_URL", "")
	session := &types.Session{ID: "s", UserID: "alice", TenantID: 7}
	h := &Handler{sessionService: &stubSessionService{session: session}, browserSkill: browserskill.NewManager()}
	r := gin.New()
	r.GET("/sessions/:id/local-browser", h.BrowserSkillConnection)
	r.POST("/sessions/:session_id/local-browser", h.BrowserSkillConnection)
	request := func(method, action string) *httptest.ResponseRecorder {
		body := strings.NewReader(`{"action":"` + action + `"}`)
		req := httptest.NewRequest(method, "/sessions/s/local-browser", body)
		ctx := context.WithValue(req.Context(), types.TenantIDContextKey, session.TenantID)
		ctx = context.WithValue(ctx, types.UserIDContextKey, session.UserID)
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: session.UserID})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(ctx))
		return w
	}
	w := request(http.MethodGet, "")
	require.Equal(t, http.StatusOK, w.Code)
	var payload struct {
		Data browserskill.Status `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	require.True(t, payload.Data.Enabled)

	session.IMOrigin = &types.SessionIMOrigin{Platform: "octo", CanReplyOcto: true}
	w = request(http.MethodGet, "")
	require.Equal(t, http.StatusNotFound, w.Code)
	require.NotContains(t, w.Body.String(), "connected")
	for _, action := range []string{"preview", "focus", "select", "start", "resume", "pause", "stop"} {
		require.Equal(t, http.StatusNotFound, request(http.MethodPost, action).Code, action)
	}
}

func TestQALocalBrowserSnapshotRequiresOwnedWebSession(t *testing.T) {
	base := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	base = context.WithValue(base, types.UserIDContextKey, "alice")
	signed := types.WithPrincipal(base, types.Principal{Type: types.PrincipalWebUser, ID: "alice"})
	blocked := false
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		origin  *types.SessionIMOrigin
		allowed *bool
		want    bool
	}{
		{name: "web", ctx: signed, want: true},
		{name: "replyable IM history", ctx: signed, origin: &types.SessionIMOrigin{Platform: "octo", CanReplyOcto: true}},
		{name: "unresolved origin", ctx: signed, allowed: &blocked},
		{name: "channel scope", ctx: types.WithIMKnowledgeScope(signed, nil)},
		{name: "owner without principal", ctx: base},
		{name: "different principal", ctx: types.WithPrincipal(base, types.Principal{Type: types.PrincipalWebUser, ID: "bob"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := &types.Session{
				ID: "s", TenantID: 7, UserID: "alice", IMOrigin: tc.origin, WebSandboxAllowed: tc.allowed,
			}
			h := &Handler{
				sessionService: &stubSessionService{session: session},
				customAgentService: &resolveOwnAgentStub{agent: &types.CustomAgent{
					ID: "agent", TenantID: 7, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
				}},
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Params = gin.Params{{Key: "session_id", Value: session.ID}}
			c.Set(types.TenantIDContextKey.String(), session.TenantID)
			c.Set(types.UserIDContextKey.String(), session.UserID)
			body := strings.NewReader(`{"query":"follow up","channel":"web","agent_id":"agent","local_browser_enabled":true}`)
			c.Request = httptest.NewRequestWithContext(tc.ctx, http.MethodPost, "/", body)
			turn, req, err := h.parseQARequest(c, "browser")
			require.NoError(t, err)
			require.Equal(t, "follow up", turn.query)
			require.Equal(t, tc.want, req.LocalBrowserEnabled)
			require.Equal(t, tc.want, turn.assistantMessage.ExecutionContext.LocalBrowserEnabled)
			require.Equal(t, tc.want, turn.buildQARequest().LocalBrowserEnabled)
		})
	}
}

func TestQALocalBrowserDoesNotFollowAdminIMTextAccess(t *testing.T) {
	session := &types.Session{ID: "history", TenantID: 7, UserID: "owner", IMPlatform: "octo"}
	h := &Handler{sessionService: &continueSessionStub{session: session, owned: false}}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, session.TenantID)
	ctx = context.WithValue(ctx, types.UserIDContextKey, "reader")
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "reader"})
	parse := func(ctx context.Context) (*qaRequestContext, error) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Params = gin.Params{{Key: "session_id", Value: session.ID}}
		body := strings.NewReader(`{"query":"follow up","channel":"web","local_browser_enabled":true}`)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/", body)
		turn, _, err := h.parseQARequest(c, "browser")
		return turn, err
	}
	_, err := parse(ctx)
	require.Error(t, err, "requesting browser access cannot grant text access")
	turn, err := parse(context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin))
	require.NoError(t, err)
	require.Equal(t, "follow up", turn.query)
	require.False(t, turn.assistantMessage.ExecutionContext.LocalBrowserEnabled)
	require.False(t, turn.buildQARequest().LocalBrowserEnabled)
}

func TestBrowserAccountStatusDoesNotRequireConversation(t *testing.T) {
	t.Setenv("BROWSERSKILL_BINARY", "/configured/bsk")
	t.Setenv("BROWSERSKILL_PUBLIC_URL", "")
	h := &Handler{browserSkill: browserskill.NewManager()}
	// No session service or conversation ID is supplied: pairing is a personal setting.
	request := httptest.NewRequest("GET", "/api/v1/me/browser", nil)
	ctx := context.WithValue(request.Context(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "alice")
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = request.WithContext(ctx)
	h.BrowserSkillAccount(c)
	require.Equal(t, 200, response.Code)
	var payload struct {
		Data browserskill.Status `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.True(t, payload.Data.Enabled)
	require.False(t, payload.Data.Connected)
}

func TestPairingOriginUsesLoopbackListenerForWailsPage(t *testing.T) {
	req := httptest.NewRequest("POST", "http://127.0.0.1:53124/api/v1/me/browser", nil)
	req.Host = "127.0.0.1:53124"
	require.Equal(t, "http://127.0.0.1:53124", pairingOrigin(req, "wails://wails.localhost"))

	req.Host = "[::1]:8080"
	require.Equal(t, "http://[::1]:8080", pairingOrigin(req, "wails://wails.localhost"))

	req.Host = "weknora.example"
	require.Equal(t, "wails://wails.localhost", pairingOrigin(req, "wails://wails.localhost"))
	require.Equal(t, "https://weknora.example", pairingOrigin(req, "https://weknora.example"))
	require.Equal(t, "https://weknora.example:8443", pairingOrigin(req, "https://weknora.example:8443"))
}

func TestPairingOriginIgnoresForeignHostOnLoopback(t *testing.T) {
	req := httptest.NewRequest("POST", "http://127.0.0.1:53124/api/v1/me/browser", nil)
	req.Host = "127.0.0.1:53124"
	require.Equal(t, "http://127.0.0.1:53124", pairingOrigin(req, "https://evil.example"))
	require.Equal(t, "http://127.0.0.1:53124", pairingOrigin(req, "http://127.0.0.1:9"))

	req.Host = "weknora.example"
	require.NotEqual(t, "https://evil.example", pairingOrigin(req, "https://evil.example"))
	require.Equal(t, "http://weknora.example", pairingOrigin(req, "https://evil.example"))
}

func TestBrowserAccountRequiresUser(t *testing.T) {
	h := &Handler{browserSkill: browserskill.NewManager()}
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest("GET", "/api/v1/me/browser", nil)
	h.BrowserSkillAccount(c)
	require.Equal(t, 401, response.Code)
}

func TestBrowserSkillExtensionLogNoiseAndUpgradeGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var captured bytes.Buffer
	logger.SetOutput(&captured)
	t.Cleanup(logger.ConfigureFromEnv)

	t.Setenv("BROWSERSKILL_BINARY", "/configured/bsk")
	t.Setenv("BROWSERSKILL_PUBLIC_URL", "")

	nilHandler := &Handler{}
	mgrHandler := &Handler{browserSkill: browserskill.NewManager()}

	for _, tc := range []struct {
		name    string
		handler *Handler
		method  string
		headers map[string]string
		want    int
	}{
		{name: "nil manager GET non-WS returns 426", handler: nilHandler, method: http.MethodGet, want: http.StatusUpgradeRequired},
		{name: "nil manager HEAD non-WS returns 426", handler: nilHandler, method: http.MethodHead, want: http.StatusUpgradeRequired},
		{
			name:    "nil manager WS upgrade returns 503",
			handler: nilHandler,
			method:  http.MethodGet,
			headers: map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"},
			want:    http.StatusServiceUnavailable,
		},
		{name: "configured manager GET non-WS returns 426", handler: mgrHandler, method: http.MethodGet, want: http.StatusUpgradeRequired},
		{name: "configured manager HEAD non-WS returns 426", handler: mgrHandler, method: http.MethodHead, want: http.StatusUpgradeRequired},
		{
			name:    "configured manager WS bad origin returns 403",
			handler: mgrHandler,
			method:  http.MethodGet,
			headers: map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Origin": "https://evil.example"},
			want:    http.StatusForbidden,
		},
		{
			name:    "configured manager WS missing auth returns 401",
			handler: mgrHandler,
			method:  http.MethodGet,
			headers: map[string]string{
				"Connection": "Upgrade",
				"Upgrade":    "websocket",
				"Origin":     "chrome-extension://" + strings.Repeat("a", 32),
			},
			want: http.StatusUnauthorized,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/api/v1/local-browser/extension", tc.handler.BrowserSkillExtension)
			r.HEAD("/api/v1/local-browser/extension", tc.handler.BrowserSkillExtension)
			req := httptest.NewRequest(tc.method, "/api/v1/local-browser/extension", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, tc.want, w.Code)
			if tc.want == http.StatusUpgradeRequired {
				require.Equal(t, "websocket", w.Header().Get("Upgrade"))
				require.Equal(t, "Upgrade", w.Header().Get("Connection"))
				require.NotEmpty(t, w.Header().Get("Retry-After"))
			}
		})
	}

	// Verify middleware.Logger() suppresses high-frequency 426/401/403 floods on /api/v1/local-browser/extension
	// while still logging >= 500 errors and normal routes.
	captured.Reset()
	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Logger())
	r.GET("/api/v1/local-browser/extension", mgrHandler.BrowserSkillExtension)
	r.HEAD("/api/v1/local-browser/extension", mgrHandler.BrowserSkillExtension)
	r.POST("/api/v1/local-browser/extension/authorize", mgrHandler.BrowserSkillAuthorize)
	r.GET("/api/v1/other", func(c *gin.Context) { c.Status(http.StatusOK) })

	for range 80 {
		wGet := httptest.NewRecorder()
		r.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, "/api/v1/local-browser/extension", nil))
		require.Equal(t, http.StatusUpgradeRequired, wGet.Code)

		wHead := httptest.NewRecorder()
		r.ServeHTTP(wHead, httptest.NewRequest(http.MethodHead, "/api/v1/local-browser/extension", nil))
		require.Equal(t, http.StatusUpgradeRequired, wHead.Code)
	}
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/local-browser/extension/authorize", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/other", nil))

	var extCount, authCount, otherCount int
	for _, line := range strings.Split(strings.TrimSpace(captured.String()), "\n") {
		if line == "" {
			continue
		}
		switch {
		case strings.Contains(line, "path=/api/v1/local-browser/extension "):
			extCount++
		case strings.Contains(line, "path=/api/v1/local-browser/extension/authorize "):
			authCount++
		case strings.Contains(line, "path=/api/v1/other "):
			otherCount++
		}
	}
	require.Equal(t, 1, extCount, "expected 1 sampled access log line across 160 extension probes:\n%s", captured.String())
	require.Equal(t, 1, authCount, "expected /authorize to log normally")
	require.Equal(t, 1, otherCount, "expected other API routes to log normally")

	// Confirm 503 on nil browserSkill WebSocket upgrade still emits a >= 500 error log on /api/v1/local-browser/extension.
	captured.Reset()
	rErr := gin.New()
	rErr.Use(middleware.RequestID(), middleware.Logger())
	rErr.GET("/api/v1/local-browser/extension", nilHandler.BrowserSkillExtension)
	for range 2 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/local-browser/extension", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		w := httptest.NewRecorder()
		rErr.ServeHTTP(w, req)
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
	}
	var errCount int
	for _, line := range strings.Split(strings.TrimSpace(captured.String()), "\n") {
		if line != "" && strings.Contains(line, "status_code=503") {
			errCount++
		}
	}
	require.Equal(t, 2, errCount, "expected every >= 500 response to log without suppression:\n%s", captured.String())
}
