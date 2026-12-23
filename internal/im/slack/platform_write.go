package slack

import (
	"net/http"

	"github.com/Tencent/WeKnora/internal/im"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// platformWriteTransport puts the live delivery authorization check at the
// actual HTTP transport boundary. Slack's SDK can retry a request internally;
// checking only before calling the SDK would not protect those retries.
type platformWriteTransport struct {
	next http.RoundTripper
}

func (t platformWriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := im.CheckPlatformWrite(req.Context()); err != nil {
		return nil, err
	}
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	return next.RoundTrip(req)
}

func guardedSlackHTTPClient() *http.Client {
	client := secutils.NewSSRFSafeHTTPClient(secutils.DefaultSSRFSafeHTTPClientConfig())
	if client.Transport == nil {
		client.Transport = platformWriteTransport{next: http.DefaultTransport}
	} else {
		client.Transport = platformWriteTransport{next: client.Transport}
	}
	return client
}
