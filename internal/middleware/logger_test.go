package middleware

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/logger"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
)

func TestLoggerKeepsHTTPBodiesAndOmitsTheirContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var captured bytes.Buffer
	logger.SetOutput(&captured)
	t.Cleanup(logger.ConfigureFromEnv)

	const query = "QA-QUESTION-SENTINEL-8472"
	const quote = "QUOTED-MESSAGE-SENTINEL-8472"
	const attachment = "ATTACHMENT-SENTINEL-8472"
	const answer = "GENERATED-ANSWER-SENTINEL-8472"
	const urlQuery = "URL-QUERY-SENTINEL-8472"
	const requestID = "CLIENT-ID-SENTINEL-8472"
	const credential = "BEARER-TOKEN-SENTINEL-8472"
	body := `{"query":"` + query + `","quote":"` + quote + `","attachment":"` + attachment + `"}`
	var received string
	r := gin.New()
	r.Use(RequestID(), Logger())
	r.POST("/api/v1/agent-chat/:session_id", func(c *gin.Context) {
		payload, err := io.ReadAll(c.Request.Body)
		if err != nil {
			t.Errorf("handler could not read request: %v", err)
		}
		received = string(payload)
		c.JSON(http.StatusCreated, gin.H{"answer": answer})
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-chat/session-1?query="+urlQuery, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", requestID)
	req.Header.Set("Authorization", "Bearer "+credential)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if received != body || w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), answer) {
		t.Fatalf("middleware changed request/response behavior: body_ok=%t status=%d answer_ok=%t",
			received == body, w.Code, strings.Contains(w.Body.String(), answer))
	}
	if got := w.Header().Get("X-Request-ID"); got != requestID {
		t.Fatalf("middleware changed X-Request-ID: %q", got)
	}
	logOutput := captured.String()
	for _, secret := range []string{query, quote, attachment, answer, urlQuery, requestID, credential} {
		if strings.Contains(logOutput, secret) {
			t.Fatalf("routine access log leaked request or response content")
		}
	}
	for _, field := range []string{"request_body", "response_body", " method=", " status_code=", " latency=", "request_id_sha256="} {
		if field == "request_body" || field == "response_body" {
			if strings.Contains(logOutput, field) {
				t.Fatalf("access log still records body field %s", field)
			}
		} else if !strings.Contains(logOutput, field) {
			t.Fatalf("access log omitted diagnostic field %s", field)
		}
	}
	if !strings.Contains(logOutput, "/api/v1/agent-chat/:session_id") {
		t.Fatal("access log omitted registered route template")
	}
	if !strings.Contains(logOutput, secutils.HashRequestIDForLog(requestID)) {
		t.Fatal("access log omitted stable request ID digest")
	}
}

func TestLoggerOmitsUnmatchedPathAndErrorText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var captured bytes.Buffer
	logger.SetOutput(&captured)
	t.Cleanup(logger.ConfigureFromEnv)

	const pathSentinel = "UNMATCHED-PATH-SENTINEL-7342"
	const errorSentinel = "PROVIDER-ERROR-SENTINEL-7342"
	r := gin.New()
	r.Use(RequestID(), Logger())
	r.POST("/fail", func(c *gin.Context) {
		_ = c.Error(errors.New(errorSentinel))
		c.Status(http.StatusBadGateway)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/fail", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/missing/"+pathSentinel, nil))
	logOutput := captured.String()
	if strings.Contains(logOutput, pathSentinel) || strings.Contains(logOutput, errorSentinel) {
		t.Fatal("access log leaked unmatched path or error text")
	}
	if !strings.Contains(logOutput, "[unmatched route]") || !strings.Contains(logOutput, "error_count=") {
		t.Fatal("access log omitted safe diagnostic metadata")
	}
}

func TestSanitizeBody(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "browser device credentials",
			in: `{"pairing_link":"wss://example.com/#secret",` +
				`"next_token":"new-secret","deviceToken":"device-secret"}`,
			want: `{"pairing_link":"***","next_token":"***","deviceToken":"***"}`,
		},
		{
			name: "camelCase apiKey",
			in:   `{"modelName":"gpt-5.2","apiKey":"sk-secret-123","provider":"azure_openai"}`,
			want: `{"modelName":"gpt-5.2","apiKey":"***","provider":"azure_openai"}`,
		},
		{
			name: "snake_case api_key",
			in:   `{"api_key":"sk-secret-123"}`,
			want: `{"api_key":"***"}`,
		},
		{
			name: "PascalCase APIKey",
			in:   `{"APIKey":"sk-secret-123"}`,
			want: `{"APIKey":"***"}`,
		},
		{
			name: "secretKey camelCase",
			in:   `{"secretKey":"abc","accessKeyId":"id"}`,
			want: `{"secretKey":"***","accessKeyId":"id"}`,
		},
		{
			name: "refreshToken / accessToken camelCase",
			in:   `{"refreshToken":"rt","accessToken":"at"}`,
			want: `{"refreshToken":"***","accessToken":"***"}`,
		},
		{
			name: "password and token preserved as masked",
			in:   `{"password":"p","token":"t"}`,
			want: `{"password":"***","token":"***"}`,
		},
		{
			name: "sandbox terminal handshake ticket in JSON body",
			in:   `{"success":true,"data":{"ticket":"eyJhbGciOiJIUzI1NiJ9.payload.signature","expires_in":120}}`,
			want: `{"success":true,"data":{"ticket":"***","expires_in":120}}`,
		},
		{
			name: "snake_case new_password and old_password",
			in:   `{"email":"alice@example.com","new_password":"FreshPass9","old_password":"OldPass9"}`,
			want: `{"email":"alice@example.com","new_password":"***","old_password":"***"}`,
		},
		{
			name: "extra whitespace around colon",
			in:   `{"apiKey"  :   "leak"}`,
			want: `{"apiKey":"***"}`,
		},
		{
			name: "MCP OAuth JWT bearer assertion",
			in:   `{"assertion":"eyJhbGciOiJFUzI1NiJ9.payload.signature","redirect_uri":"https://example.com/cb"}`,
			want: `{"assertion":"***","redirect_uri":"https://example.com/cb"}`,
		},
		{
			name: "non sensitive fields untouched",
			in:   `{"baseUrl":"https://example.com","modelName":"gpt"}`,
			want: `{"baseUrl":"https://example.com","modelName":"gpt"}`,
		},
		{
			name: "OAuth authorization response fields",
			in: `{"authorization_url":"https://idp.example/authorize?state=secret",` +
				`"authorization_attempt":"secret-state"}`,
			want: `{"authorization_url":"***","authorization_attempt":"***"}`,
		},
		{
			name: "inline image data URI",
			in:   `{"query":"see chart","image":"data:image/png;base64,` + strings.Repeat("A", 80) + `"}`,
			want: `{"query":"see chart","image":"data:image/png;base64,[redacted 80 chars]"}`,
		},
		{
			name: "data URI inside a secret field is still masked",
			in:   `{"apiKey":"data:image/png;base64,AAAA"}`,
			want: `{"apiKey":"***"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeBody(tc.in)
			if got != tc.want {
				t.Errorf("sanitizeBody(%q)\n got: %s\nwant: %s", tc.in, got, tc.want)
			}
		})
	}
}

// The logging middleware is registered ahead of Auth and of every route
// handler, so whatever it buffers is buffered before a route's own body cap can
// refuse the request. These tests pin both halves of that: the middleware stays
// inside its own log budget, and the handler still reads every byte.

// countingBody records how many bytes a reader actually pulled, so a test can
// tell "the middleware peeked" from "the middleware slurped the request".
type countingBody struct {
	io.Reader
	read int
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read += n
	return n, err
}

func (b *countingBody) Close() error { return nil }

// newJSONContext returns a context whose body is a countingBody, plus that
// counter, so a test can observe how much the middleware consumed.
func newJSONContext(t *testing.T, path, body string) (*gin.Context, *countingBody) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, nil)
	counter := &countingBody{Reader: strings.NewReader(body)}
	c.Request.Body = counter
	c.Request.ContentLength = int64(len(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, counter
}

func TestReadRequestBodyKeepsShortBodyIntact(t *testing.T) {
	payload := `{"query":"refund policy","apiKey":"sk-secret"}`

	c, _ := newJSONContext(t, "/api/v1/knowledge-search", payload)
	got := readRequestBody(c)

	want := `{"query":"refund policy","apiKey":"***"}`
	if got != want {
		t.Fatalf("readRequestBody() = %q, want %q", got, want)
	}
	rest, err := io.ReadAll(c.Request.Body)
	if err != nil {
		t.Fatalf("handler read: %v", err)
	}
	if string(rest) != payload {
		t.Fatalf("handler saw %q, want the untouched body %q", rest, payload)
	}
}

// A request larger than the log budget must cost the middleware no more than the
// log budget (plus one byte, to tell "exactly at the limit" from "over it").
func TestReadRequestBodyStaysInsideItsLogBudget(t *testing.T) {
	payload := strings.Repeat("a", maxBodySize*8)

	c, counter := newJSONContext(t, "/api/v1/knowledge-search", payload)
	got := readRequestBody(c)

	if budget := maxBodySize + 1; counter.read > budget {
		t.Fatalf("middleware read %d bytes of a %d byte request, want at most %d",
			counter.read, len(payload), budget)
	}
	if want := maxBodySize + len(bodyTruncatedMarker); len(got) != want {
		t.Fatalf("logged body is %d bytes, want %d (%d logged + %q)",
			len(got), want, maxBodySize, bodyTruncatedMarker)
	}
	if !strings.HasSuffix(got, bodyTruncatedMarker) {
		t.Fatalf("logged body %q does not end with the truncation marker", got)
	}
	rest, err := io.ReadAll(c.Request.Body)
	if err != nil {
		t.Fatalf("handler read: %v", err)
	}
	if len(rest) != len(payload) {
		t.Fatalf("handler saw %d bytes, want all %d of the request", len(rest), len(payload))
	}
}

// The peek must not become a cap the handler inherits: the route's own
// http.MaxBytesReader still sees the whole request and still decides.
func TestReadRequestBodyLeavesRouteBodyCapDeciding(t *testing.T) {
	const routeCap = 64 << 10
	payload := strings.Repeat("x", routeCap*2)

	c, _ := newJSONContext(t, "/api/v1/skills/catalog", payload)
	readRequestBody(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, routeCap)

	_, err := io.ReadAll(c.Request.Body)
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("MaxBytesReader error = %v, want *http.MaxBytesError", err)
	}
}

func TestReadRequestBodyRedactsDataURI(t *testing.T) {
	payload := `{"image":"data:image/png;base64,` + strings.Repeat("A", maxBodySize) + `"}`

	c, _ := newJSONContext(t, "/api/v1/knowledge-search", payload)
	got := readRequestBody(c)

	if strings.Contains(got, strings.Repeat("A", 32)) {
		t.Fatalf("logged body still contains the base64 payload")
	}
	if !strings.Contains(got, "data:image/png;base64,[redacted ") {
		t.Fatalf("readRequestBody() = %q, want a redacted data URI", got)
	}
	rest, err := io.ReadAll(c.Request.Body)
	if err != nil {
		t.Fatalf("handler read: %v", err)
	}
	if string(rest) != payload {
		t.Fatalf("handler saw a redacted body; the request itself must stay intact")
	}
}

func TestReadRequestBodySkipsNonTextBodies(t *testing.T) {
	payload := "--x\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nbody\r\n--x--\r\n"

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/knowledge/file", strings.NewReader(payload))
	c.Request.Header.Set("Content-Type", "multipart/form-data; boundary=x")

	if got := readRequestBody(c); got != "[非文本类型，已跳过]" {
		t.Fatalf("readRequestBody() = %q, want the non-text marker", got)
	}
	rest, err := io.ReadAll(c.Request.Body)
	if err != nil || string(rest) != payload {
		t.Fatalf("non-text body was disturbed: %q (%v)", rest, err)
	}
}

func TestSanitizeQuery(t *testing.T) {
	got := sanitizeQuery("code=secret-code&state=secret-state&next=%2Fsettings&state=second")
	want := "code=%2A%2A%2A&next=%2Fsettings&state=%2A%2A%2A"
	if got != want {
		t.Fatalf("sanitizeQuery() = %q, want %q", got, want)
	}
}

// The sandbox terminal presents its handshake credential as a query parameter
// because a browser WebSocket upgrade cannot carry Authorization. Holding that
// value for its TTL is enough to open a shell in the session's sandbox, so the
// redaction is a security boundary, not cosmetics.
func TestSanitizeQueryRedactsTerminalTicket(t *testing.T) {
	got := sanitizeQuery("ticket=eyJhbGciOiJIUzI1NiJ9.payload.signature&provision=1&cols=120")
	want := "cols=120&provision=1&ticket=%2A%2A%2A"
	if got != want {
		t.Fatalf("sanitizeQuery() = %q, want %q", got, want)
	}
	if strings.Contains(got, "signature") {
		t.Fatalf("sanitizeQuery() leaked the ticket: %q", got)
	}
}

// A truncated request body must not end in half a multi-byte character: the
// log line is a string, and an invalid tail reaches the log as U+FFFD.
func TestReadRequestBodyTruncatesOnARuneBoundary(t *testing.T) {
	// Three bytes per character, so a budget that is not a multiple of three
	// lands inside one of them.
	payload := strings.Repeat("知", maxBodySize)

	c, _ := newJSONContext(t, "/api/v1/knowledge-search", payload)
	got := readRequestBody(c)

	body := strings.TrimSuffix(got, bodyTruncatedMarker)
	if !strings.HasSuffix(got, bodyTruncatedMarker) {
		t.Fatalf("logged body does not end with the truncation marker")
	}
	if !utf8.ValidString(body) {
		t.Fatalf("logged body is not valid UTF-8: %q", body)
	}
	if len(body) > maxBodySize {
		t.Fatalf("logged body is %d bytes, want at most %d", len(body), maxBodySize)
	}
	// Backing off must only drop the character that was cut, not more.
	if want := maxBodySize - maxBodySize%3; len(body) != want {
		t.Fatalf("logged body is %d bytes, want %d (the full characters inside the budget)", len(body), want)
	}
}

func TestBrowserSkillExtensionLogNoiseAndUpgradeGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var captured bytes.Buffer
	logger.SetOutput(&captured)
	t.Cleanup(logger.ConfigureFromEnv)

	r := gin.New()
	r.Use(RequestID(), Logger())
	r.GET("/api/v1/local-browser/extension", func(c *gin.Context) {
		if c.GetHeader("X-Test-Force-Error") == "1" {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		if c.GetHeader("Connection") == "Upgrade" && c.GetHeader("Upgrade") == "websocket" {
			c.Status(http.StatusOK)
			return
		}
		c.Header("Upgrade", "websocket")
		c.Header("Connection", "Upgrade")
		c.Header("Retry-After", "60")
		c.String(http.StatusUpgradeRequired, "websocket upgrade required")
	})
	r.POST("/api/v1/local-browser/extension/authorize", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	r.GET("/api/v1/health", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// High-frequency repeated non-5xx requests (both 426 and 200) must not flood the access log.
	const burst = 120
	for i := range burst {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/local-browser/extension", nil)
		if i%2 == 1 {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if i%2 == 0 && w.Code != http.StatusUpgradeRequired {
			t.Fatalf("probe %d got status %d, want 426", i, w.Code)
		}
	}

	extLines := 0
	for _, line := range strings.Split(strings.TrimSpace(captured.String()), "\n") {
		if line != "" && strings.Contains(line, "/api/v1/local-browser/extension") {
			extLines++
		}
	}
	if extLines != 1 {
		t.Fatalf("expected 1 sampled access log line for %d burst extension requests, got %d:\n%s", burst, extLines, captured.String())
	}

	// >= 500 errors on /api/v1/local-browser/extension must NEVER be suppressed.
	captured.Reset()
	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/local-browser/extension", nil)
		req.Header.Set("X-Test-Force-Error", "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("error request %d got status %d, want 503", i, w.Code)
		}
	}
	errLines := 0
	for _, line := range strings.Split(strings.TrimSpace(captured.String()), "\n") {
		if line != "" && strings.Contains(line, "status_code=503") {
			errLines++
		}
	}
	if errLines != 3 {
		t.Fatalf("expected all 3 5xx extension error logs to be emitted, got %d:\n%s", errLines, captured.String())
	}

	// Other routes (including /authorize and ordinary API routes) must continue logging every request.
	captured.Reset()
	for range 3 {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/local-browser/extension/authorize", nil))
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	}
	otherLines := 0
	for _, line := range strings.Split(strings.TrimSpace(captured.String()), "\n") {
		if line != "" {
			otherLines++
		}
	}
	if otherLines != 6 {
		t.Fatalf("expected 6 normal access log lines for non-extension routes, got %d:\n%s", otherLines, captured.String())
	}

	// Verify limiter emits summary count once the sample interval elapses.
	limiter := &extensionAccessLogLimiter{}
	base := time.Now()
	if allowed, suppressed := limiter.allow(base); !allowed || suppressed != 0 {
		t.Fatalf("first allow() = (%v, %d), want (true, 0)", allowed, suppressed)
	}
	for i := 1; i <= 50; i++ {
		if allowed, _ := limiter.allow(base.Add(time.Duration(i) * 10 * time.Millisecond)); allowed {
			t.Fatalf("request %d within sample window should be suppressed", i)
		}
	}
	if allowed, suppressed := limiter.allow(base.Add(extensionAccessLogSampleInterval)); !allowed || suppressed != 50 {
		t.Fatalf("post-window allow() = (%v, %d), want (true, 50)", allowed, suppressed)
	}
}
