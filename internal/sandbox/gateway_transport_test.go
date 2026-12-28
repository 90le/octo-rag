package sandbox

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// countingRoundTripper records how many requests rode the control transport.
type countingRoundTripper struct {
	next  http.RoundTripper
	mu    sync.Mutex
	hosts []string
}

func (c *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.hosts = append(c.hosts, req.URL.Host)
	c.mu.Unlock()
	return c.next.RoundTrip(req)
}

func (c *countingRoundTripper) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.hosts...)
}

// The data plane addresses sandboxes as "49983-{id}.{domain}" but must dial
// the configured proxy. Sharing one transport across both planes drops that
// rewrite, which is exactly the regression this guards: the proxy has to see
// the request, and it has to see the sandbox authority in the Host header.
func TestSandboxGatewayTransportPoolRoutesDataPlaneThroughProxy(t *testing.T) {
	api := newCubeMockServer(t)

	var mu sync.Mutex
	var proxyHosts []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxyHosts = append(proxyHosts, r.Host)
		mu.Unlock()
		api.handle(w, r)
	}))
	t.Cleanup(proxy.Close)

	cfg := testConfig(t, api)
	cfg.AllowPrivateEndpoints = true
	cfg.CubeProxyURL = proxy.URL

	policy := OutboundURLPolicy{AllowPrivate: true}
	control := &countingRoundTripper{next: NewGuardedTransportWithPolicy(policy)}
	client, err := NewCubeRemoteClientWithPool(cfg, NewSandboxGatewayTransportPoolWithPolicy(control, policy))
	require.NoError(t, err)

	ctx := context.Background()
	handle, err := client.Create(ctx, RemoteCreateRequest{
		TemplateID: "template-a",
		Timeout: RemoteTimeoutPolicy{
			Mode:   RemoteTimeoutExplicit,
			Value:  time.Minute,
			Action: RemoteOnTimeoutKill,
		},
	})
	require.NoError(t, err)

	api.SetExecutor(func(string, string, []string) (string, string, int) {
		return "ok", "", 0
	})
	result, err := client.Exec(ctx, handle, RemoteExecRequest{Command: "echo", Args: []string{"ok"}})
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode)

	mu.Lock()
	gotProxyHosts := append([]string(nil), proxyHosts...)
	mu.Unlock()
	require.NotEmpty(t, gotProxyHosts, "data plane never reached the proxy")
	require.Contains(t, gotProxyHosts[0], "49983-"+handle.ID()+".cube.app")

	// Control-plane calls ride the shared transport; data-plane calls do not.
	for _, host := range control.seen() {
		require.NotContains(t, host, "cube.app")
	}
	require.NotEmpty(t, control.seen())
}

// Configs pointing at the same proxy must share one pool - otherwise building
// a client per request pools nothing.
func TestSandboxGatewayTransportPoolReusesTransportPerProxyEndpoint(t *testing.T) {
	pool := NewSandboxGatewayTransportPoolWithPolicy(
		NewGuardedTransportWithPolicy(OutboundURLPolicy{AllowPrivate: true}),
		OutboundURLPolicy{AllowPrivate: true},
	)

	first := pool.RoundTripperFor(&Config{
		CubeProxyURL:      "http://127.0.0.1:8080",
		CubeSandboxDomain: "cube.app",
	}).(*gatewaySplitTransport)
	second := pool.RoundTripperFor(&Config{
		CubeProxyURL:      "http://127.0.0.1:8080",
		CubeSandboxDomain: "cube.app",
	}).(*gatewaySplitTransport)
	other := pool.RoundTripperFor(&Config{
		CubeProxyURL:      "http://127.0.0.1:9090",
		CubeSandboxDomain: "cube.app",
	}).(*gatewaySplitTransport)

	require.Same(t, first.data, second.data)
	require.NotSame(t, first.data, other.data)
	require.Same(t, first.control, other.control)
}

// Without a usable proxy URL the SDK dials the sandbox authority directly, so
// the split transport must not invent a data plane.
func TestSandboxGatewayTransportPoolWithoutProxyKeepsEverythingOnControl(t *testing.T) {
	pool := NewSandboxGatewayTransportPool(NewGuardedTransport())

	split := pool.RoundTripperFor(&Config{CubeSandboxDomain: "cube.app"}).(*gatewaySplitTransport)

	// A nil data transport is what sends sandbox authorities back to control.
	require.Nil(t, split.data)
}

// A self-hosted E2B-compatible control plane fronts every sandbox with one
// gateway, so the E2B provider must read its own gateway fields - and a plain
// HTTP gateway has to survive the SDK pinning the data-plane scheme to https.
func TestSandboxGatewayTransportPoolRoutesE2BDataPlane(t *testing.T) {
	pool := NewSandboxGatewayTransportPoolWithPolicy(
		NewGuardedTransportWithPolicy(OutboundURLPolicy{AllowPrivate: true}),
		OutboundURLPolicy{AllowPrivate: true},
	)

	split := pool.RoundTripperFor(&Config{
		Type:             SandboxTypeE2B,
		E2BProxyURL:      "http://127.0.0.1:18080",
		E2BSandboxDomain: "localhost",
		// Cube fields must be ignored for an E2B config.
		CubeProxyURL:      "http://127.0.0.1:9999",
		CubeSandboxDomain: "cube.app",
	}).(*gatewaySplitTransport)

	require.NotNil(t, split.data)
	require.Equal(t, "http", split.dataScheme)
	require.True(t, split.isDataPlane("49983-sbx.localhost"))

	// The Cube fields must not have been read. Asserting on the address the
	// transport dials pins that directly; the previous version asserted that a
	// cube.app authority was not data-plane traffic, which tested the domain
	// matching that has since been removed rather than the field selection.
	require.Same(t, split.data, pool.dataTransport("127.0.0.1:18080"))
	require.NotSame(t, split.data, pool.dataTransport("127.0.0.1:9999"))
}

// The configured sandbox domain is not a reliable way to recognise data-plane
// traffic. sandbox_domain is optional for E2B (MissingRequiredFields does not
// demand it) and, more fundamentally, go-e2b's envdBaseURL prefers the domain
// the control plane reported over the client-wide one — so the authority the
// SDK actually dials can differ from anything in the config. Matching on it
// meant a configured gateway was silently never used.
func TestGatewaySplitTransportRoutesDataPlaneWithoutConfiguredDomain(t *testing.T) {
	pool := NewSandboxGatewayTransportPoolWithPolicy(
		NewGuardedTransportWithPolicy(OutboundURLPolicy{AllowPrivate: true}),
		OutboundURLPolicy{AllowPrivate: true},
	)

	split := pool.RoundTripperFor(&Config{
		Type:        SandboxTypeE2B,
		E2BProxyURL: "http://127.0.0.1:18080",
	}).(*gatewaySplitTransport)

	require.NotNil(t, split.data)
	require.True(t, split.isDataPlane("49983-sbx-1.e2b.app"),
		"an empty sandbox_domain must not disable the gateway")
}

// Same root cause, reachable even with the domain filled in: the control plane
// may report a domain the config never mentioned.
func TestGatewaySplitTransportRoutesDataPlaneOnServerReportedDomain(t *testing.T) {
	split := &gatewaySplitTransport{
		control: NewGuardedTransport(),
		data:    NewGuardedTransport(),
	}

	require.True(t, split.isDataPlane("49983-sbx-1.reported-by-server.example"))
}

// E2B's own defaults are api.e2b.app plus sandbox domain e2b.app, so suffix
// matching classified every control-plane call as data-plane traffic and dialled
// it at the gateway — sending X-API-Key to the wrong endpoint, and downgrading
// it to plaintext when the gateway is http://.
func TestGatewaySplitTransportKeepsControlHostOnControlTransport(t *testing.T) {
	pool := NewSandboxGatewayTransportPoolWithPolicy(
		NewGuardedTransportWithPolicy(OutboundURLPolicy{AllowPrivate: true}),
		OutboundURLPolicy{AllowPrivate: true},
	)

	split := pool.RoundTripperFor(&Config{
		Type:             SandboxTypeE2B,
		E2BAPIURL:        "https://api.mydomain.com",
		E2BSandboxDomain: "mydomain.com",
		E2BProxyURL:      "http://127.0.0.1:18080",
	}).(*gatewaySplitTransport)

	require.False(t, split.isDataPlane("api.mydomain.com"))
	require.True(t, split.isDataPlane("49983-sbx-1.mydomain.com"))
}

// An API host that happens to wear the data-plane shape is why the control host
// is excluded explicitly rather than left to the shape test.
func TestGatewaySplitTransportExcludesControlHostShapedLikeSandbox(t *testing.T) {
	pool := NewSandboxGatewayTransportPoolWithPolicy(
		NewGuardedTransportWithPolicy(OutboundURLPolicy{AllowPrivate: true}),
		OutboundURLPolicy{AllowPrivate: true},
	)

	split := pool.RoundTripperFor(&Config{
		Type:             SandboxTypeE2B,
		E2BAPIURL:        "https://8080-api.mydomain.com",
		E2BSandboxDomain: "mydomain.com",
		E2BProxyURL:      "http://127.0.0.1:18080",
	}).(*gatewaySplitTransport)

	require.False(t, split.isDataPlane("8080-api.mydomain.com"))
}

func TestGatewaySplitTransportAppliesGatewayScheme(t *testing.T) {
	recorder := &recordingRoundTripper{}
	split := &gatewaySplitTransport{
		control:    &recordingRoundTripper{},
		data:       recorder,
		dataScheme: "http",
	}

	request := httptest.NewRequest(http.MethodGet, "https://49983-sbx.localhost/files", nil)
	_, err := split.RoundTrip(request)
	require.NoError(t, err)

	require.Equal(t, "http", recorder.request.URL.Scheme)
	// The sandbox authority is what the gateway routes on; it must survive.
	require.Equal(t, "49983-sbx.localhost", recorder.request.URL.Host)
	require.Equal(t, "https", request.URL.Scheme, "the caller's request must not be mutated")
}

func TestGatewaySplitTransportClassifiesAuthorities(t *testing.T) {
	split := &gatewaySplitTransport{
		control:     NewGuardedTransport(),
		data:        NewGuardedTransport(),
		controlHost: "api.cube.app",
	}

	require.True(t, split.isDataPlane("49983-abc.cube.app"))
	require.True(t, split.isDataPlane("49983-ABC.Cube.App"))
	require.True(t, split.isDataPlane("49983-abc.cube.app:443"),
		"an explicit port must not change the classification")
	require.False(t, split.isDataPlane("api.cube.app"))
	require.False(t, split.isDataPlane("api.example.com"))
	// Nothing that lacks the "<port>-<id>" first label is data-plane traffic.
	require.False(t, split.isDataPlane("evilcube.app"))
	require.False(t, split.isDataPlane("cube.app"))
	require.False(t, split.isDataPlane("no-digits.cube.app"))
	require.False(t, split.isDataPlane(""))
}

func TestSessionAddressTracksDestroyUnbindAndRebind(t *testing.T) {
	a := userAssignmentFor(userSessionA)
	h := newUserManagerHarness(t, a)
	ctx := ownerCtx()
	got, ok, err := h.mgr.addressFor(ctx, userSessionA)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, a, got)
	require.ErrorIs(t, h.mgr.DestroySession(ctx, userSessionA), ErrSharedSandbox)
	// Simulate a different replica changing the directory.
	a.Machine.OwnerID = "replacement"
	h.allocs.byID[userSessionA] = a
	got, ok, err = h.mgr.addressFor(ctx, userSessionA)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, a, got)
	delete(h.allocs.byID, userSessionA)
	_, ok, err = h.mgr.addressFor(ctx, userSessionA)
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, h.mgr.DestroySession(ctx, userSessionA))
}

func TestGatewayTransportBoundedEviction(t *testing.T) {
	pool := NewSandboxGatewayTransportPool(nil)
	first := pool.dataTransport("first:80")
	second := pool.dataTransport("second:80")
	for i := 2; i < gatewayTransportLimit; i++ {
		pool.dataTransport(fmt.Sprintf("example-%d:80", i))
	}
	pool.data["first:80"].lastUsed = time.Now().Add(-2 * time.Minute)
	pool.data["second:80"].lastUsed = time.Now().Add(-time.Minute)
	require.Same(t, first, pool.dataTransport("first:80"))
	pool.dataTransport("next:80")
	require.Len(t, pool.data, gatewayTransportLimit)
	require.NotContains(t, pool.data, "second:80")
	require.Same(t, first, pool.dataTransport("first:80"))
	pool.data["first:80"].lastUsed = time.Now().Add(-gatewayTransportTTL)
	require.NotSame(t, second, pool.dataTransport("second:80"))
	require.NotContains(t, pool.data, "first:80")
}

func TestGatewayTransportEvictionPreservesInFlightResponse(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "complete")
	}))
	defer server.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	pool := NewSandboxGatewayTransportPoolWithPolicy(nil, OutboundURLPolicy{AllowPrivate: true})
	target := server.Listener.Addr().String()
	tr := pool.dataTransport(target)
	client := http.Client{Transport: tr, Timeout: 5 * time.Second}
	resp, err := client.Get(server.URL)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	pool.CloseIdleConnections()
	pool.data[target].lastUsed = time.Now().Add(-gatewayTransportTTL)
	require.NotSame(t, tr, pool.dataTransport(target))
	unblock()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "complete", string(body))
}
