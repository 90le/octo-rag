package octo

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/executionguard"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
)

type attachmentRoundTripper func(*http.Request) (*http.Response, error)

func (f attachmentRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAttachmentDownloadChecksTaskGateBeforeTransportWrite(t *testing.T) {
	t.Parallel()
	denied := errors.New("task authority lost")
	ctx := executionguard.WithSideEffectGuard(t.Context(), func(context.Context) error {
		return denied
	})
	called := false
	client := &http.Client{Transport: attachmentRoundTripper(func(*http.Request) (*http.Response, error) {
		called = true
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, testCDNURL, nil)
	require.NoError(t, err)
	_, err = downloadAttachmentRequest(ctx, client, req)
	require.ErrorIs(t, err, denied)
	require.False(t, called, "a denied attachment refresh must not reach the transport")

	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, testCDNURL, nil)
	require.NoError(t, err)
	resp, err := downloadAttachmentRequest(t.Context(), client, req)
	require.NoError(t, err)
	require.True(t, called)
	require.NoError(t, resp.Body.Close())
}

func TestAttachmentAddressPolicy(t *testing.T) {
	t.Setenv("SSRF_DNS_WHITELIST_ONLY", "false")
	public := net.IPv4(8, 8, 4, 4)
	for _, pin := range []string{
		"bad", "host.invalid", "0.0.0.0", "localhost", "::1", "::ffff:127.0.0.1", "fe80::1", "fd00::1",
		net.IPv4(198, 18, 0, 1).String(), net.IPv4(10, 0, 0, 1).String(), net.IPv4(169, 254, 169, 254).String(), public.String() + ":443",
	} {
		_, err := attachmentClient(testCDNURL, pin)
		require.ErrorContains(t, err, "public address")
	}
	for _, raw := range []string{
		"http://" + attachmentCDN, "https://other.invalid", "https://" + attachmentCDN + ".example.org",
		"https://user@" + attachmentCDN, "https://" + attachmentCDN + ":8443", testCDNURL + "#download", testCDNURL + strings.Repeat("x", 2048),
	} {
		_, err := attachmentClient(raw, public.String())
		require.ErrorContains(t, err, "untrusted")
	}
	t.Setenv("SSRF_DNS_WHITELIST_ONLY", "true")
	t.Setenv("SSRF_WHITELIST", "")
	utils.ResetSSRFWhitelistForTest()
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	for _, pin := range []string{"", public.String()} {
		_, err := attachmentClient(testCDNURL, pin)
		require.ErrorContains(t, err, "outbound policy")
	}
}

func TestAttachmentPinOnlyChangesSocket(t *testing.T) {
	t.Setenv("SSRF_DNS_WHITELIST_ONLY", "false")
	ip := net.IPv4(8, 8, 4, 4)
	c, err := attachmentClient(testCDNURL, ip.String())
	require.NoError(t, err)
	require.Nil(t, c.Jar)
	require.ErrorIs(t, c.CheckRedirect(nil, nil), http.ErrUseLastResponse)
	tr := c.Transport.(*http.Transport)
	require.Nil(t, tr.Proxy)
	require.Nil(t, tr.TLSClientConfig)
	require.Nil(t, tr.DialTLSContext)
	var got []string
	sentinel := errors.New("test dial")
	dial := pinnedAttachmentDial(ip, func(_ context.Context, _ string, addr string) (net.Conn, error) {
		got = append(got, addr)
		return nil, sentinel
	})
	for _, addr := range []string{attachmentCDN + ":80", "other.invalid:443"} {
		_, err = dial(t.Context(), "tcp", addr)
		require.ErrorContains(t, err, "unexpected")
	}
	_, err = dial(t.Context(), "tcp", attachmentCDN+":443")
	require.ErrorIs(t, err, sentinel)
	require.Equal(t, []string{net.JoinHostPort(ip.String(), "443")}, got)
}

func TestAttachmentReadbackLimits(t *testing.T) {
	msg := &im.IncomingMessage{FileKey: testCDNURL + "?signature=private", FileSize: maxAttachmentBytes + 1}
	a := new(Adapter)
	_, _, err := a.DownloadFile(t.Context(), msg)
	require.ErrorContains(t, err, "limit")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	msg.FileSize = 1
	_, _, err = a.DownloadFile(ctx, msg)
	require.ErrorIs(t, err, context.Canceled)
	t.Setenv(attachmentPinEnv, "invalid")
	_, _, err = a.DownloadFile(t.Context(), msg)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private")
	for _, status := range []int{301, 302, 307, 403, 404, 500} {
		_, _, err = readAttachment(&http.Response{StatusCode: status, Body: http.NoBody}, "sample")
		require.Error(t, err)
	}
	_, _, err = readAttachment(&http.Response{StatusCode: 200, ContentLength: maxAttachmentBytes + 1, Body: http.NoBody}, "sample")
	require.ErrorContains(t, err, "limit")
	oversized := io.NopCloser(strings.NewReader(strings.Repeat("x", maxAttachmentBytes+1)))
	_, _, err = readAttachment(&http.Response{StatusCode: 200, ContentLength: -1, Body: oversized}, "sample")
	require.ErrorContains(t, err, "limit")
	for _, file := range []string{"sample.pdf", "sample.docx", "sample.csv"} {
		body, name, err := readAttachment(&http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(strings.NewReader(file))}, file)
		require.NoError(t, err)
		b, err := io.ReadAll(body)
		require.NoError(t, err)
		require.NoError(t, body.Close())
		require.Equal(t, file, name)
		require.Equal(t, file, string(b))
	}
}
