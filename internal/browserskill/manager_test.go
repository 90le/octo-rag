package browserskill

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func TestDownloadExtensionUsesOctoFilename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-package.zip")
	require.NoError(t, os.WriteFile(path, []byte("test archive"), 0o600))
	t.Setenv("BROWSERSKILL_EXTENSION_PATH", path)
	response := httptest.NewRecorder()
	m := &Manager{binary: "bsk"}
	m.DownloadExtension(response, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, `attachment; filename="browser-skill-octo.zip"`, response.Header().Get("Content-Disposition"))
	require.Equal(t, "test archive", response.Body.String())
}

func TestPairInfersGatewayFromPageOrigin(t *testing.T) {
	m := NewManager(testStore(t))
	m.binary = "bsk"
	m.publicURL = ""
	require.True(t, m.Enabled())
	require.NoError(t, m.ValidateConfiguration())
	ctx := context.Background()
	scope := Scope{1, "alice"}
	for _, tt := range []struct{ origin, endpoint string }{
		{"https://weknora.example", "wss://weknora.example/api/v1/local-browser/extension"},
		{"https://weknora.example:8443", "wss://weknora.example:8443/api/v1/local-browser/extension"},
		{"http://localhost:8080", "ws://localhost:8080/api/v1/local-browser/extension"},
		{"http://127.0.0.1:5173", "ws://127.0.0.1:5173/api/v1/local-browser/extension"},
		{"http://[::1]:8080", "ws://[::1]:8080/api/v1/local-browser/extension"},
	} {
		t.Run(tt.origin, func(t *testing.T) {
			link, err := m.Pair(ctx, scope, tt.origin)
			require.NoError(t, err)
			parts := strings.Split(link, "#")
			require.Len(t, parts, 2)
			require.Equal(t, tt.endpoint, parts[0])
			require.NotEmpty(t, parts[1])
			// The automatically generated link still carries a redeemable pair token.
			require.NotEmpty(t, redeemTestPair(ctx, t, m, link))
		})
	}
	m.publicURL = "wss://gateway.example/custom/extension"
	link, err := m.Pair(ctx, scope, "http://intranet.example")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(link, m.publicURL+"#"))
	m.binary = ""
	require.False(t, m.Enabled(), "an empty binary path must still disable the integration")
}

func TestPairRejectsInvalidPageOrigin(t *testing.T) {
	m := &Manager{}
	for _, origin := range []string{
		"", "null", "https://", "https://example.com:invalid", "https://user:pass@example.com",
		"https://example.com/path", "https://example.com?token=x", "https://example.com?",
		"https://example.com#token", "wss://example.com", "file:///tmp/page.html",
		"http://public.example", "http://192.168.1.10:8080", "http://localhost.evil.example",
	} {
		t.Run(origin, func(t *testing.T) {
			_, err := m.pairingURL(origin)
			require.Error(t, err)
		})
	}
	m.publicURL = "http://invalid-gateway.example"
	_, err := m.pairingURL("https://weknora.example")
	require.Error(t, err, "an invalid explicit override must not silently fall back")
}

func TestPairingURL(t *testing.T) {
	for _, raw := range []string{
		"ws://public.example/path", "https://example.com", "wss://user:pass@example.com",
		"wss://example.com/?token=x", "wss://example.com/#secret",
	} {
		if _, err := pairingEndpoint(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, raw := range []string{
		"wss://example.com/api/v1/local-browser/extension", "ws://127.0.0.1:8080/api/v1/local-browser/extension",
	} {
		if _, err := pairingEndpoint(raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRejectUnauthenticatedExtension(t *testing.T) {
	m := NewManager(testStore(t))
	m.binary = "bsk"
	m.publicURL = "wss://example.com"
	for _, origin := range []string{"https://evil.example", "chrome-extension://" + strings.Repeat("a", 32)} {
		r := httptest.NewRequest("GET", "http://localhost/extension", nil)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != 401 && w.Code != 403 {
			t.Fatalf("unexpected status %d", w.Code)
		}
	}
	if (*Manager)(nil).Status(Scope{1, "a"}, "chat").Enabled {
		t.Fatal("nil manager enabled")
	}
}

func TestBrowserSkillExtensionLogNoiseAndUpgradeGuard(t *testing.T) {
	store := testStore(t)
	m := NewManager(store)
	m.binary = "bsk"
	m.clusterSecret = strings.Repeat("cluster-secret-", 3)

	// 1. Non-WebSocket GET/HEAD probes to /api/v1/local-browser/extension must return 426 Upgrade Required
	// with upgrade/backoff headers, even before origin/auth checks or when manager is disabled/nil.
	for _, tc := range []struct {
		name    string
		mgr     *Manager
		method  string
		headers map[string]string
	}{
		{name: "plain GET", mgr: m, method: http.MethodGet},
		{name: "GET with Connection upgrade only", mgr: m, method: http.MethodGet, headers: map[string]string{"Connection": "upgrade"}},
		{name: "HEAD without upgrade", mgr: m, method: http.MethodHead},
		{name: "HEAD with spoofed upgrade", mgr: m, method: http.MethodHead, headers: map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}},
		{name: "GET with valid origin but no upgrade", mgr: m, method: http.MethodGet, headers: map[string]string{"Origin": "chrome-extension://" + strings.Repeat("a", 32)}},
		{name: "disabled manager GET probe", mgr: &Manager{}, method: http.MethodGet},
		{name: "nil manager GET probe", mgr: nil, method: http.MethodGet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "http://localhost/api/v1/local-browser/extension", nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			tc.mgr.ServeHTTP(w, r)
			require.Equal(t, http.StatusUpgradeRequired, w.Code)
			require.Equal(t, "websocket", w.Header().Get("Upgrade"))
			require.Equal(t, "Upgrade", w.Header().Get("Connection"))
			require.NotEmpty(t, w.Header().Get("Retry-After"))
		})
	}

	// 2. Existing guards remain intact for WebSocket upgrade requests and /authorize, /internal routes.
	wsReq := func(origin, protocol string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/local-browser/extension", nil)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if protocol != "" {
			r.Header.Set("Sec-WebSocket-Protocol", protocol)
		}
		return r
	}
	extOrigin := "chrome-extension://" + strings.Repeat("a", 32)

	wBadOrigin := httptest.NewRecorder()
	m.ServeHTTP(wBadOrigin, wsReq("https://evil.example", ""))
	require.Equal(t, http.StatusForbidden, wBadOrigin.Code)

	wMissingAuth := httptest.NewRecorder()
	m.ServeHTTP(wMissingAuth, wsReq(extOrigin, ""))
	require.Equal(t, http.StatusUnauthorized, wMissingAuth.Code)

	wDisabled := httptest.NewRecorder()
	(&Manager{}).ServeHTTP(wDisabled, wsReq(extOrigin, ""))
	require.Equal(t, http.StatusServiceUnavailable, wDisabled.Code)

	// /authorize and /internal must not be blocked by the WebSocket upgrade guard.
	wAuth := httptest.NewRecorder()
	m.ServeHTTP(wAuth, httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/local-browser/extension/authorize", nil))
	require.Equal(t, http.StatusForbidden, wAuth.Code)

	wInternal := httptest.NewRecorder()
	m.ServeHTTP(wInternal, httptest.NewRequest(http.MethodPost, "http://localhost"+internalPath, nil))
	require.Equal(t, http.StatusUnauthorized, wInternal.Code)

	// 3. Valid WebSocket handshake still upgrades cleanly and reaches Ready state.
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		var req struct {
			ID string `json:"id"`
		}
		if conn.ReadJSON(&req) != nil {
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"protocol_version": "1.1"},
		})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	parsedUpstream, err := url.Parse(upstream.URL)
	require.NoError(t, err)
	_, portStr, err := net.SplitHostPort(parsedUpstream.Host)
	require.NoError(t, err)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)

	m.daemon = &daemon{port: port, done: make(chan struct{})}
	defer func() {
		m.mu.Lock()
		m.daemon = nil
		m.mu.Unlock()
	}()

	server := httptest.NewServer(m)
	defer server.Close()
	m.publicURL = "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/local-browser/extension"

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	scope := Scope{1, "ws-upgrade-guard"}
	link, err := m.Pair(ctx, scope, "")
	require.NoError(t, err)
	link = redeemTestPair(ctx, t, m, link)
	parts := strings.Split(link, "#")

	dialer := websocket.Dialer{Subprotocols: []string{AuthProtocol + parts[1]}}
	ws, resp, err := dialer.Dial(parts[0], http.Header{"Origin": []string{extOrigin}})
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = ws.Close() }()

	require.NoError(t, ws.WriteJSON(map[string]any{
		"id":     "hs-1",
		"method": "system.handshake",
		"params": map[string]any{
			"client":           "browser-skill-extension",
			"version":          "0.4.1",
			"protocol_version": "1.1",
		},
	}))
	var reply map[string]any
	require.NoError(t, ws.ReadJSON(&reply))
	require.Equal(t, "hs-1", reply["id"])
	require.True(t, m.Status(scope, "").Connected)
}

// Uses the released native daemon with a protocol fixture, not a real Chrome.
// Run with BROWSERSKILL_TEST_BINARY=/absolute/path/bsk.
func TestNativeDaemonRelay(t *testing.T) {
	binary := os.Getenv("BROWSERSKILL_TEST_BINARY")
	if binary == "" {
		t.Skip("set BROWSERSKILL_TEST_BINARY to run native protocol integration")
	}
	m := NewManager(testStore(t))
	m.binary = binary
	server := httptest.NewServer(m)
	defer server.Close()
	m.publicURL = ""
	t.Cleanup(m.Close)
	scope := Scope{1, "alice"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := m.Control(ctx, scope, "chat-a", "select"); err != nil {
		t.Fatal(err)
	}
	if status := m.Status(scope, "chat-a"); !status.Selected || status.SessionID != "" {
		t.Fatal("selection should be saved before pairing without starting a window")
	}
	link, err := m.Pair(ctx, scope, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	link = redeemTestPair(ctx, t, m, link)
	parts := strings.Split(link, "#")
	dialer := websocket.Dialer{Subprotocols: []string{AuthProtocol + parts[1]}}
	ws, _, err := dialer.Dial(
		parts[0],
		http.Header{"Origin": []string{"chrome-extension://" + strings.Repeat("a", 32)}},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	err = ws.WriteJSON(
		map[string]any{
			"id":     "hs-test",
			"method": "system.handshake",
			"params": map[string]any{
				"client":                  "browser-skill-extension",
				"version":                 "0.2.1",
				"protocol_version":        "1.1",
				"instance_id":             "aabbccdd",
				"browser":                 map[string]any{"name": "chrome", "version": "125"},
				"label":                   "Protocol fixture",
				"min_compatible_protocol": "1.0",
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	var handshake map[string]any
	if err = ws.ReadJSON(&handshake); err != nil {
		t.Fatal(err)
	}
	if handshake["error"] != nil {
		t.Fatalf("handshake: %v", handshake)
	}
	if version := m.Status(scope, "").ExtensionVersion; version != "0.2.1" {
		t.Fatalf("extension version = %q, want 0.2.1", version)
	}
	calls := make(chan map[string]any, 20)
	var starts atomic.Int32
	go func() {
		for {
			var req struct {
				ID     string         `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if ws.ReadJSON(&req) != nil {
				return
			}
			if req.Method == "" {
				continue
			}
			result := map[string]any{}
			switch req.Method {
			case "tool.session_start":
				starts.Add(1)
				result = map[string]any{"session_id": req.Params["session_id"], "agent_window_id": 100}
			case "tool.session_stop":
				result = map[string]any{
					"session_id":       req.Params["session_id"],
					"returned_tab_ids": []int{},
					"return_failures":  []any{},
				}
			case "tool.snapshot":
				result = map[string]any{"text": "fixture snapshot", "ref_count": 0, "tab_id": 1}
			case "tool.navigate":
				calls <- req.Params
				if req.Params["url"] == "https://slow.example" {
					continue
				}
				result = map[string]any{"tab_id": 1, "url": req.Params["url"], "reached": "domcontentloaded"}
			case "cancel":
				_ = ws.WriteJSON(
					map[string]any{
						"id":    req.Params["rpc_id"],
						"error": map[string]any{"code": "cancelled", "message": "fixture cancelled"},
					},
				)
				result = map[string]any{"cancelled": true}
			case "system.ping":
				result = map[string]any{"pong": true}
			}
			if ws.WriteJSON(map[string]any{"id": req.ID, "result": result}) != nil {
				return
			}
		}
	}()
	if err = m.Control(ctx, scope, "chat-a", "select"); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Call(ctx, scope, "chat-a", "snapshot", nil); err != nil {
		t.Fatal(err)
	}
	if err = m.Control(ctx, scope, "chat-b", "start"); err != nil {
		t.Fatal(err)
	}
	a, b := m.Status(scope, "chat-a"), m.Status(scope, "chat-b")
	if a.SessionID == "" || a.SessionID == b.SessionID {
		t.Fatalf("tasks not isolated: %+v %+v", a, b)
	}
	if _, err = m.Call(ctx, scope, "chat-a", "snapshot", nil); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 2 {
		t.Fatal("repeated browser calls created another task window")
	}
	if err = m.Control(ctx, scope, "not-started", "select"); err != nil {
		t.Fatal(err)
	}
	if err = m.Control(ctx, scope, "not-started", "pause"); err != nil {
		t.Fatal(err)
	}
	if err = m.Control(ctx, scope, "not-started", "select"); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Call(ctx, scope, "not-started", "snapshot", nil); err == nil || starts.Load() != 2 {
		t.Fatal("re-selecting a paused pending task allowed automatic startup")
	}
	if m.Status(Scope{1, "bob"}, "chat-a").Selected {
		t.Fatal("scope leaked")
	}
	if _, err = m.Call(ctx, Scope{2, "alice"}, "chat-a", "navigate", nil); err == nil {
		t.Fatal("cross tenant call accepted")
	}
	_, err = m.Call(
		ctx,
		scope,
		"chat-a",
		"navigate",
		map[string]any{"session_id": b.SessionID, "url": "https://example.com"},
	)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case params := <-calls:
		if params["session_id"] != a.SessionID {
			t.Fatal("caller replaced task ownership")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	pending := make(chan error, 1)
	go func() {
		_, err := m.Call(ctx, scope, "chat-a", "navigate", map[string]any{"url": "https://slow.example"})
		pending <- err
	}()
	select {
	case <-calls:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = m.Control(ctx, scope, "chat-a", "pause"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-pending:
		if err == nil {
			t.Fatal("in-flight mutation was not cancelled")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pause did not cancel pending RPC")
	}
	if _, err = m.Call(ctx, scope, "chat-a", "navigate", nil); err == nil {
		t.Fatal("paused mutation accepted")
	}
	if err = m.Control(ctx, scope, "chat-a", "resume"); err != nil {
		t.Fatal(err)
	}
	if err = m.Control(ctx, scope, "chat-a", "stop"); err != nil {
		t.Fatal(err)
	}
	if m.Status(scope, "chat-a").Selected {
		t.Fatal("ended task selected")
	}
	statusJSON, _ := json.Marshal(m.Status(scope, "chat-b"))
	if strings.Contains(string(statusJSON), parts[1]) {
		t.Fatal("credential leaked in status")
	}
	m.Forget(scope, []string{"chat-b"})
	if m.Status(scope, "chat-b").Selected {
		t.Fatal("deleted conversation remained selected")
	}
	if _, err = m.Call(ctx, scope, "chat-b", "navigate", nil); err == nil {
		t.Fatal("deleted conversation accepted browser action")
	}
	for m.Status(scope, "chat-b").SessionID != "" {
		select {
		case <-ctx.Done():
			t.Fatal("deleted conversation did not clean up its native session")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err = m.Control(ctx, scope, "chat-c", "start"); err != nil {
		t.Fatal(err)
	}
	_ = ws.Close()
	for m.Status(scope, "chat-c").Connected {
		select {
		case <-ctx.Done():
			t.Fatal("connection did not close")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err = m.Control(ctx, scope, "chat-c", "select"); err != nil {
		t.Fatal(err)
	}
	if !m.Status(scope, "chat-c").Paused {
		t.Fatal("source selection cleared the disconnected task interruption")
	}
	if _, err = m.Call(ctx, scope, "chat-c", "snapshot", nil); err == nil {
		t.Fatal("disconnected task resumed automatically")
	}
	if err = m.Control(ctx, scope, "chat-c", "stop"); err != nil {
		t.Fatalf("disconnected task could not be ended: %v", err)
	}
	if err := m.Revoke(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if _, _, err = dialer.Dial(parts[0], http.Header{
		"Origin": []string{"chrome-extension://" + strings.Repeat("a", 32)},
	}); err == nil {
		t.Fatal("revoked credential accepted")
	}
}
