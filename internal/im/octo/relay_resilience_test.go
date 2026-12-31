package octo

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRelayAPIPureReadRetryAndZeroAuthRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("pure read GET retries 502/503/429 and succeeds", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			switch n {
			case 1:
				w.WriteHeader(http.StatusBadGateway)
			case 2:
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
			}
		}))
		defer srv.Close()
		client, err := newAPI("bf_test_token_123")
		require.NoError(t, err)
		client.base = srv.URL
		client.readBackoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
		var out map[string]bool
		require.NoError(t, client.request(ctx, http.MethodGet, "/v1/bot/test", nil, &out))
		require.True(t, out["ok"])
		require.EqualValues(t, 3, calls.Load())
	})

	t.Run("pure read POST messages/sync retries 504 and succeeds", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"messages":[]}`))
		}))
		defer srv.Close()
		client, err := newAPI("bf_test_token_123")
		require.NoError(t, err)
		client.base = srv.URL
		client.readBackoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
		var out map[string]any
		require.NoError(t, client.request(ctx, http.MethodPost, "/v1/bot/messages/sync", map[string]any{}, &out))
		require.EqualValues(t, 2, calls.Load())
	})

	t.Run("zero retry on 401 and 403", func(t *testing.T) {
		for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(code)
			}))
			client, err := newAPI("bf_test_token_123")
			require.NoError(t, err)
			client.base = srv.URL
			err = client.request(ctx, http.MethodGet, "/v1/bot/groups/g/members", nil, nil)
			srv.Close()
			require.Error(t, err)
			require.EqualValues(t, 1, calls.Load())
		}
	})

	t.Run("zero retry on non-idempotent POST sendMessage", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()
		client, err := newAPI("bf_test_token_123")
		require.NoError(t, err)
		client.base = srv.URL
		err = client.post(ctx, "/v1/bot/sendMessage", map[string]any{}, nil)
		require.Error(t, err)
		require.EqualValues(t, 1, calls.Load())
	})
}

func TestRelayCreateThreadReconciliation(t *testing.T) {
	t.Parallel()
	const group = "1234567890abcdef1234567890abcdef"
	const key = "create-key-1"
	const child = "1234567890123456"
	digest := sha256.Sum256([]byte(key))
	title := fmt.Sprintf("知识转询-%x", digest[:8])

	var posts, gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/bot/groups/"+group+"/threads" {
			posts.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/bot/groups/"+group+"/threads" {
			gets.Add(1)
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"group_no":     group,
				"short_id":     child,
				"name":         title,
				"channel_type": 5,
				"channel_id":   group + "____" + child,
				"creator_uid":  "alpha_bot",
				"status":       1,
			}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	a, err := NewAdapter("bf_test_token_123", "alpha_bot")
	require.NoError(t, err)
	a.api.base = srv.URL

	info, err := a.CreateRelayThread(t.Context(), group, key)
	require.NoError(t, err)
	require.Equal(t, child, info.SubareaID)
	require.True(t, info.Writable)
	require.EqualValues(t, 1, posts.Load(), "must never retry POST /threads")
	require.EqualValues(t, 1, gets.Load())
}

func TestRelaySendQuestionMissingSeqBackoff(t *testing.T) {
	t.Parallel()
	const group = "1234567890abcdef1234567890abcdef"
	const child = "1234567890123456"
	const botUID = "beta_bot"
	const msgID = "9001"
	const text = "alpha question"
	label := "@" + botUID

	var sends, syncs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/bot/sendMessage" {
			sends.Add(1)
			_, _ = w.Write([]byte(`{"message_id":"` + msgID + `","message_seq":0}`))
			return
		}
		if r.URL.Path == "/v1/bot/messages/sync" {
			if syncs.Add(1) == 1 {
				// Simulate delayed indexing on the first sync.
				_, _ = w.Write([]byte(`{"messages":[]}`))
				return
			}
			payload, _ := json.Marshal(map[string]any{
				"type":    1,
				"content": label + " " + text,
				"mention": map[string]any{
					"uids":     []string{botUID},
					"entities": []map[string]any{{"uid": botUID, "length": len(label)}},
				},
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"messages": []map[string]any{{
					"channel_id":   group + "____" + child,
					"channel_type": 5,
					"message_id":   msgID,
					"message_seq":  6,
					"from_uid":     "alpha_bot",
					"payload":      json.RawMessage(payload),
				}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	a, err := NewAdapter("bf_test_token_123", "alpha_bot")
	require.NoError(t, err)
	a.api.base = srv.URL
	a.setRelaySeqBackoffsForTest([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})

	receipt, err := a.sendRelayQuestionFrom(context.Background(), group, child, botUID, text, 5)
	require.NoError(t, err)
	require.Equal(t, msgID, receipt.ID)
	require.Equal(t, uint32(6), receipt.Seq)
	require.EqualValues(t, 1, sends.Load(), "must never retry sendMessage")
	require.EqualValues(t, 2, syncs.Load())
}

func TestRelayAdaptiveCardUnknownPresentationFields(t *testing.T) {
	t.Parallel()
	validCard := `{
		"profile": "octo/v2",
		"card_version": "1.5",
		"card": {
			"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
			"type": "AdaptiveCard",
			"version": "1.5",
			"body": [
				{"type": "TextBlock", "text": "hello world", "wrap": true, "spacing": "Medium", "size": "Default", "color": "Dark", "isSubtle": false},
				{"type": "TextBlock", "text": "[RELAY_DONE]", "id": "done-marker"}
			]
		}
	}`
	require.Equal(t, "hello world\n[RELAY_DONE]", relayFinalCardText([]byte(validCard)))

	noDone := `{
		"profile": "octo/v2",
		"card_version": "1.5",
		"card": {
			"type": "AdaptiveCard",
			"version": "1.5",
			"body": [{"type": "TextBlock", "text": "hello world", "spacing": "Small"}]
		}
	}`
	require.Empty(t, relayFinalCardText([]byte(noDone)))

	badBlock := `{
		"profile": "octo/v2",
		"card_version": "1.5",
		"card": {
			"type": "AdaptiveCard",
			"version": "1.5",
			"body": [
				{"type": "Image", "text": "bad"},
				{"type": "TextBlock", "text": "[RELAY_DONE]"}
			]
		}
	}`
	require.Empty(t, relayFinalCardText([]byte(badBlock)))
}
