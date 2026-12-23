package telegram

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

type telegramWriteTransport func(*http.Request) (*http.Response, error)

func (f telegramWriteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func telegramEvidenceContext(t *testing.T, revoked *atomic.Bool) context.Context {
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

func TestTelegramSendReplyStopsBetweenChunksAfterRevocation(t *testing.T) {
	previous := httpClient
	t.Cleanup(func() { httpClient = previous })
	var requests atomic.Int32
	var revoked atomic.Bool
	httpClient = &http.Client{Transport: telegramWriteTransport(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		revoked.Store(true)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":1}}`)),
		}, nil
	})}
	a := &Adapter{botToken: "token"}
	ctx := telegramEvidenceContext(t, &revoked)
	incoming := &im.IncomingMessage{Platform: im.PlatformTelegram, UserID: "42"}
	content := strings.Repeat("a", maxMessageUnits*2+10)
	err := a.SendReply(ctx, incoming, &im.ReplyMessage{Content: content})
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.EqualValues(t, 1, requests.Load(), "chunks after revocation must not reach Telegram")
}

func TestTelegramFinalizeStreamRevokedDoesNotEditOrSend(t *testing.T) {
	previous := httpClient
	t.Cleanup(func() { httpClient = previous })
	var requests atomic.Int32
	httpClient = &http.Client{Transport: telegramWriteTransport(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}
	streamID := "42:revoked-stream"
	streamsMu.Lock()
	streams[streamID] = &streamState{msgID: "7", chatID: "42"}
	streams[streamID].content.WriteString("private content")
	streamsMu.Unlock()
	t.Cleanup(func() {
		streamsMu.Lock()
		delete(streams, streamID)
		streamsMu.Unlock()
	})

	var revoked atomic.Bool
	revoked.Store(true)
	ctx := telegramEvidenceContext(t, &revoked)
	err := (&Adapter{botToken: "token"}).FinalizeStream(
		ctx, &im.IncomingMessage{Platform: im.PlatformTelegram, UserID: "42"}, streamID, "private content",
	)
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.Zero(t, requests.Load())
}
