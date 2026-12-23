package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func TestFeishuSendReplyRevokedBeforeChunkStopsTransport(t *testing.T) {
	useTestHTTPClient(t)
	var revoked atomic.Bool
	var mu sync.Mutex
	var writes int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/im/v1/messages/om_revoke/reply" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		writes++
		mu.Unlock()
		revoked.Store(true)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
	}))
	defer srv.Close()

	a, err := NewAdapter(testRegion(srv.URL), "app", "secret", "", "", "")
	require.NoError(t, err)
	a.tokenCache, a.tokenExpAt = "token", time.Now().Add(time.Hour)
	ctx := event.WithCompletionEvidence(t.Context())
	bindRevocableEvidence(ctx, &revoked)
	incoming := &im.IncomingMessage{
		Platform: im.PlatformLark, UserID: "ou_user", ChatType: im.ChatTypeDirect, MessageID: "om_revoke",
	}
	content := strings.Repeat("a", textReplyChunkBytes*2+1)
	err = a.SendReply(ctx, incoming, &im.ReplyMessage{Content: content})
	require.ErrorIs(t, err, im.ErrScopeDenied)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, writes, "only the chunk sent before revocation may reach the platform")
}

func TestFeishuSendReplyRevokedBeforeFirstRequestStopsTransport(t *testing.T) {
	useTestHTTPClient(t)
	var revoked atomic.Bool
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected platform write", http.StatusInternalServerError)
	}))
	defer srv.Close()

	a, err := NewAdapter(testRegion(srv.URL), "app", "secret", "", "", "")
	require.NoError(t, err)
	ctx := event.WithCompletionEvidence(t.Context())
	bindRevocableEvidence(ctx, &revoked)
	revoked.Store(true)
	incoming := &im.IncomingMessage{
		Platform: im.PlatformLark, UserID: "ou_user", ChatType: im.ChatTypeDirect, MessageID: "om_revoke",
	}
	err = a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "must not leave"})
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.Zero(t, requests.Load(), "revoked replies must perform zero platform requests")
}

func TestFeishuFallbackAfterRevocationDoesNotSendSecondRequest(t *testing.T) {
	useTestHTTPClient(t)
	var revoked atomic.Bool
	var replyCalls, fallbackCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/im/v1/messages/om_fallback/reply":
			replyCalls.Add(1)
			revoked.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 230071, "msg": "reply unsupported"})
		case "/open-apis/im/v1/messages":
			fallbackCalls.Add(1)
			http.Error(w, "unexpected fallback write", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, err := NewAdapter(testRegion(srv.URL), "app", "secret", "", "", "")
	require.NoError(t, err)
	a.tokenCache, a.tokenExpAt = "token", time.Now().Add(time.Hour)
	ctx := event.WithCompletionEvidence(t.Context())
	bindRevocableEvidence(ctx, &revoked)
	incoming := &im.IncomingMessage{
		Platform: im.PlatformLark, UserID: "ou_user", ChatType: im.ChatTypeDirect, MessageID: "om_fallback",
	}
	err = a.SendReply(ctx, incoming, &im.ReplyMessage{Content: "private"})
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.EqualValues(t, 1, replyCalls.Load())
	require.Zero(t, fallbackCalls.Load(), "a blocked fallback must not write a second request")
}

func TestFeishuEndStreamRevokedAfterContentDoesNotRewriteSummary(t *testing.T) {
	useTestHTTPClient(t)
	var revoked atomic.Bool
	var mu sync.Mutex
	var settingsWrites int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/cardkit/v1/cards":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"card_id": "card-revoked"}})
		case r.URL.Path == "/open-apis/im/v1/messages/om_card/reply":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		case strings.HasPrefix(r.URL.Path, "/open-apis/cardkit/v1/cards/card-revoked/elements/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		case r.URL.Path == "/open-apis/cardkit/v1/cards/card-revoked/settings":
			mu.Lock()
			settingsWrites++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, err := NewAdapter(testRegion(srv.URL), "app", "secret", "", "", "")
	require.NoError(t, err)
	a.tokenCache, a.tokenExpAt = "token", time.Now().Add(time.Hour)
	ctx := event.WithCompletionEvidence(t.Context())
	bindRevocableEvidence(ctx, &revoked)
	incoming := &im.IncomingMessage{
		Platform: im.PlatformLark, UserID: "ou_user", ChatType: im.ChatTypeDirect, MessageID: "om_card",
	}
	streamID, err := a.StartStream(ctx, incoming)
	require.NoError(t, err)
	t.Cleanup(func() {
		feishuStreamsMu.Lock()
		delete(feishuStreams, streamID)
		feishuStreamsMu.Unlock()
	})
	require.NoError(t, a.UpdateStreamContent(ctx, incoming, streamID, "authorized visible content"))

	revoked.Store(true)
	err = a.EndStream(ctx, incoming, streamID)
	require.ErrorIs(t, err, im.ErrScopeDenied)
	mu.Lock()
	defer mu.Unlock()
	require.Zero(t, settingsWrites, "revoked EndStream must not rewrite a platform summary")
}

func bindRevocableEvidence(ctx context.Context, revoked *atomic.Bool) {
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence: func(context.Context) error {
			if revoked.Load() {
				return errors.New("source revoked")
			}
			return nil
		},
	})
}
