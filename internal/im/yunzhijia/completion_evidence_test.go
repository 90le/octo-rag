package yunzhijia

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

type yunzhijiaWriteTransport func(*http.Request) (*http.Response, error)

func (f yunzhijiaWriteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestYunzhijiaSendReplyRevalidatesBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	a := &Adapter{
		sendMsgURL:               "https://yunzhijia.com/send",
		allowedWebhookHostSuffix: "yunzhijia.com",
		httpClient: &http.Client{Transport: yunzhijiaWriteTransport(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		})},
	}
	var revoked atomic.Bool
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
	incoming := &im.IncomingMessage{Platform: im.PlatformYunzhijia, UserID: "user"}
	require.NoError(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "authorized"}))
	require.EqualValues(t, 1, requests.Load())
	revoked.Store(true)
	require.ErrorIs(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "must not send"}), im.ErrScopeDenied)
	require.EqualValues(t, 1, requests.Load())
}
