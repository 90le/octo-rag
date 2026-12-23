package dingtalk

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

type writeCheckTransport func(*http.Request) (*http.Response, error)

func (f writeCheckTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func completionEvidenceContext(t *testing.T, check func() error) context.Context {
	t.Helper()
	ctx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence:  func(context.Context) error { return check() },
	})
	return ctx
}

func TestDingTalkRechecksAfterTokenBeforeMessageWrite(t *testing.T) {
	previous := httpClient
	t.Cleanup(func() { httpClient = previous })
	var requests atomic.Int32
	httpClient = &http.Client{Transport: writeCheckTransport(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}

	a := &Adapter{
		clientID: "id", clientSecret: "secret",
		token: "cached-token", tokenExpAt: time.Now().Add(time.Hour),
	}
	var checks atomic.Int32
	ctx := completionEvidenceContext(t, func() error {
		if checks.Add(1) > 2 {
			return errors.New("revoked after token")
		}
		return nil
	})
	err := a.SendReply(ctx,
		&im.IncomingMessage{Platform: im.PlatformDingtalk, ChatType: im.ChatTypeDirect, UserID: "user"},
		&im.ReplyMessage{Content: "private"})
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.Zero(t, requests.Load(), "revocation after token acquisition must block the send request")
}

func TestDingTalkEndStreamRevokedDoesNotSendBufferedContent(t *testing.T) {
	previous := httpClient
	t.Cleanup(func() { httpClient = previous })
	var requests atomic.Int32
	httpClient = &http.Client{Transport: writeCheckTransport(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}

	var revoked atomic.Bool
	ctx := completionEvidenceContext(t, func() error {
		if revoked.Load() {
			return errors.New("revoked")
		}
		return nil
	})
	a := &Adapter{clientID: "id", clientSecret: "secret"}
	incoming := &im.IncomingMessage{Platform: im.PlatformDingtalk, UserID: "user", MessageID: "m1"}
	streamID, err := a.StartStream(ctx, incoming)
	require.NoError(t, err)
	t.Cleanup(func() {
		streamsMu.Lock()
		delete(dStreams, streamID)
		streamsMu.Unlock()
	})
	require.NoError(t, a.UpdateStreamContent(ctx, incoming, streamID, "authorized text"))
	revoked.Store(true)
	require.ErrorIs(t, a.EndStream(ctx, incoming, streamID), im.ErrScopeDenied)
	require.Zero(t, requests.Load())
}
