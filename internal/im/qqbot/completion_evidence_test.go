package qqbot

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

type qqWriteTransport func(*http.Request) (*http.Response, error)

func (f qqWriteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func qqEvidenceContext(t *testing.T, revoked *atomic.Bool) context.Context {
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

func TestQQBotSendReplyRevalidatesBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	c := &Client{
		apiBaseURL: "https://api.example.invalid", accessToken: "token", expiresAt: time.Now().Add(time.Hour),
		httpClient: &http.Client{Transport: qqWriteTransport(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"1"}`))}, nil
		})},
	}
	a := &Adapter{client: c}
	var revoked atomic.Bool
	ctx := qqEvidenceContext(t, &revoked)
	incoming := &im.IncomingMessage{Platform: im.PlatformQQBot, UserID: "openid"}

	require.NoError(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "authorized"}))
	require.EqualValues(t, 1, requests.Load())
	revoked.Store(true)
	require.ErrorIs(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "must not send"}), im.ErrScopeDenied)
	require.EqualValues(t, 1, requests.Load())
}
