package wecom

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

type wecomWriteGuardTransport func(*http.Request) (*http.Response, error)

func (f wecomWriteGuardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func wecomEvidenceContext(t *testing.T, revoked *atomic.Bool) context.Context {
	t.Helper()
	ctx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence: func(context.Context) error {
			if revoked.Load() {
				return errors.New("revoked")
			}
			return nil
		},
	})
	return ctx
}

func TestWeComWebhookSendReplyStopsBetweenChunksAfterRevocation(t *testing.T) {
	previous := httpClient
	t.Cleanup(func() { httpClient = previous })
	var requests atomic.Int32
	var revoked atomic.Bool
	var mu sync.Mutex
	httpClient = &http.Client{Transport: wecomWriteGuardTransport(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		mu.Lock()
		revoked.Store(true)
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"errcode":0,"errmsg":"ok"}`)),
		}, nil
	})}
	a := &WebhookAdapter{
		apiBaseURL: "https://qyapi.weixin.qq.com", corpAgentID: 1,
		tokenCache: "token", tokenExpAt: time.Now().Add(time.Hour),
	}
	ctx := wecomEvidenceContext(t, &revoked)
	incoming := &im.IncomingMessage{Platform: im.PlatformWeCom, UserID: "user"}
	content := strings.Repeat("a", maxMarkdownBytes*2+1)
	err := a.SendReply(ctx, incoming, &im.ReplyMessage{Content: content})
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.EqualValues(t, 1, requests.Load(), "parts after revocation must not reach WeCom")
}

func TestWeComStreamEndRevokedDoesNotWriteOrRetry(t *testing.T) {
	streamID := "revoked-stream"
	c := &LongConnClient{streamBufs: map[string]*strings.Builder{streamID: {}}}
	c.streamBufs[streamID].WriteString("private buffered answer")

	var revoked atomic.Bool
	revoked.Store(true)
	ctx := wecomEvidenceContext(t, &revoked)
	err := c.EndStream(
		ctx, &im.IncomingMessage{Platform: im.PlatformWeCom, Extra: map[string]string{"req_id": "req-1"}}, streamID,
	)
	require.ErrorIs(t, err, im.ErrScopeDenied)
	c.streamBufsMu.Lock()
	_, present := c.streamBufs[streamID]
	c.streamBufsMu.Unlock()
	require.False(t, present, "revoked EndStream must discard cached content")
}
