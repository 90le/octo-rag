package mattermost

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

type mattermostWriteTransport func(*http.Request) (*http.Response, error)

func (f mattermostWriteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mattermostEvidenceContext(t *testing.T, revoked *atomic.Bool) context.Context {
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

func TestMattermostSendReplyRevalidatesBeforePost(t *testing.T) {
	var requests atomic.Int32
	client := &Client{
		baseURL: "https://mattermost.example/api/v4",
		token:   "token",
		httpClient: &http.Client{Transport: mattermostWriteTransport(func(req *http.Request) (*http.Response, error) {
			requests.Add(1)
			require.Equal(t, "/api/v4/posts", req.URL.Path)
			return &http.Response{
				StatusCode: http.StatusCreated,
				Body:       io.NopCloser(strings.NewReader(`{"id":"post-1"}`)),
			}, nil
		})},
	}
	a := &Adapter{client: client}
	var revoked atomic.Bool
	ctx := mattermostEvidenceContext(t, &revoked)
	incoming := &im.IncomingMessage{Platform: im.PlatformMattermost, UserID: "u1", ChatID: "c1"}

	require.NoError(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "authorized"}))
	require.EqualValues(t, 1, requests.Load())
	revoked.Store(true)
	require.ErrorIs(t, a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "must not send"}), im.ErrScopeDenied)
	require.EqualValues(t, 1, requests.Load())
}

func TestMattermostEndStreamRevokedDoesNotPatchBufferedContent(t *testing.T) {
	var requests atomic.Int32
	client := &Client{
		baseURL: "https://mattermost.example/api/v4",
		token:   "token",
		httpClient: &http.Client{Transport: mattermostWriteTransport(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		})},
	}
	a := &Adapter{client: client}
	streamID := "c1:revoked-stream"
	mmStreamsMu.Lock()
	mmStreams[streamID] = &mmStreamState{postID: "post-1", channel: "c1"}
	mmStreams[streamID].content.WriteString("private buffered answer")
	mmStreamsMu.Unlock()

	var revoked atomic.Bool
	revoked.Store(true)
	ctx := mattermostEvidenceContext(t, &revoked)
	require.ErrorIs(t, a.EndStream(ctx, &im.IncomingMessage{}, streamID), im.ErrScopeDenied)
	require.Zero(t, requests.Load())
	mmStreamsMu.Lock()
	_, present := mmStreams[streamID]
	mmStreamsMu.Unlock()
	require.False(t, present)
}
