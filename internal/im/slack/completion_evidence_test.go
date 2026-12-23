package slack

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
	slacklib "github.com/slack-go/slack"
	"github.com/stretchr/testify/require"
)

type slackWriteTransport func(*http.Request) (*http.Response, error)

func (f slackWriteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func slackEvidenceContext(t *testing.T, revoked *atomic.Bool) context.Context {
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

func TestSlackSendReplyRevalidatesBeforeSDKWrite(t *testing.T) {
	var requests atomic.Int32
	client := &http.Client{Transport: slackWriteTransport(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		require.Equal(t, "/api/chat.postMessage", req.URL.Path)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true,"channel":"C1","ts":"123.456"}`)),
		}, nil
	})}
	a := &Adapter{api: slacklib.New("token", slacklib.OptionHTTPClient(client))}
	var revoked atomic.Bool
	ctx := slackEvidenceContext(t, &revoked)
	incoming := &im.IncomingMessage{Platform: im.PlatformSlack, UserID: "U1", ChatID: "C1", MessageID: "123.456"}

	require.NoError(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "authorized"}))
	require.EqualValues(t, 1, requests.Load())
	revoked.Store(true)
	require.ErrorIs(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "must not send"}), im.ErrScopeDenied)
	require.EqualValues(t, 1, requests.Load())
}

func TestSlackEndStreamRevokedDoesNotPatchBufferedContent(t *testing.T) {
	var requests atomic.Int32
	client := &http.Client{Transport: slackWriteTransport(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true,"channel":"C1","ts":"123.456"}`)),
		}, nil
	})}
	a := &Adapter{api: slacklib.New("token", slacklib.OptionHTTPClient(client))}
	streamID := "C1:revoked-stream"
	slackStreamsMu.Lock()
	slackStreams[streamID] = &slackStreamState{channel: "C1", ts: "123.456"}
	slackStreams[streamID].content.WriteString("private buffered answer")
	slackStreamsMu.Unlock()

	var revoked atomic.Bool
	revoked.Store(true)
	ctx := slackEvidenceContext(t, &revoked)
	require.ErrorIs(t, a.EndStream(ctx, &im.IncomingMessage{}, streamID), im.ErrScopeDenied)
	require.Zero(t, requests.Load())
	slackStreamsMu.Lock()
	_, present := slackStreams[streamID]
	slackStreamsMu.Unlock()
	require.False(t, present, "denied end must discard in-memory stream content")
}

func TestSlackTransportRevalidatesBeforeEveryRoundTrip(t *testing.T) {
	var requests atomic.Int32
	transport := platformWriteTransport{next: slackWriteTransport(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})}
	var revoked atomic.Bool
	ctx := slackEvidenceContext(t, &revoked)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://slack.com/api/chat.postMessage", nil)
	require.NoError(t, err)
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.EqualValues(t, 1, requests.Load())

	revoked.Store(true)
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, "https://slack.com/api/chat.postMessage", nil)
	require.NoError(t, err)
	_, err = transport.RoundTrip(req)
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.EqualValues(t, 1, requests.Load())
}
