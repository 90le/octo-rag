package octo

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelayHistoryRepeatProduct(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.plainReplies.Store(true)
	f.activate(t, "Example", "expert_bot")
	for _, id := range []string{"42", "44"} {
		handled, err := f.run(t, f.question(t, id, "alice", "Example 如何配置"))
		require.NoError(t, err)
		require.True(t, handled)
	}
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 2, f.replies.Load())
}

func TestRelayHistoryInterveningChildMessage(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	handled, err := f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.True(t, handled)
	platform := f.platform(t)
	test := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/bot/messages/sync" {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var req struct {
				Start uint32 `json:"start_message_seq"`
			}
			if json.Unmarshal(raw, &req) == nil && req.Start == 4 {
				writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":504,"message_seq":4,"from_uid":"expert_bot","payload":{"type":1,"content":"迟到消息"}}]}`, testRelayChannel)
				return
			}
		}
		platform(w, r)
	})
	f.a.api.base = test.api.base
	handled, err = f.run(t, f.question(t, "44", "alice", "那下一步呢"))
	require.NoError(t, err)
	require.False(t, handled)
	require.EqualValues(t, 1, f.asks.Load())
}

func TestRelayHistoryImplicitSameSession(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	handled, err := f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.True(t, handled)
	handled, err = f.run(t, f.question(t, "44", "alice", "那下一步呢", "900"))
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 2, f.replies.Load())
}

func TestRelayHistoryLocalQuestionBreaksImplicitContext(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	handled, err := f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.True(t, handled)
	other := f.question(t, "43", "alice", "那下一步呢")
	other.SessionID = "other-session"
	handled, err = f.run(t, other)
	require.NoError(t, err)
	require.False(t, handled)
	handled, err = f.run(t, f.question(t, "45", "alice", "仅查本地文档"))
	require.NoError(t, err)
	require.False(t, handled)
	handled, err = f.run(t, f.question(t, "46", "alice", "那下一步呢"))
	require.NoError(t, err)
	require.False(t, handled)
	handled, err = f.run(t, f.question(t, "44", "alice", "还有哪些选项", "900"))
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
}

const relayQueryFailure = `{"status":400,"error":{"http_status":500,"code":"err.server.bot_api.query_failed"}}`

func TestRelayHistoryDeletedThread(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	handled, err := f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.True(t, handled)
	// An intervening short follow-up has no subject. Rebuilding must carry
	// the original verified product question, not this context-free phrase.
	handled, err = f.run(t, f.question(t, "44", "alice", "那下一步呢", "900"))
	require.NoError(t, err)
	require.True(t, handled)
	platform := f.platform(t)
	const path = "/v1/bot/groups/" + testRelayGroup + "/threads"
	var inspections atomic.Int32
	test := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == path+"/"+testRelayChild {
			inspections.Add(1)
			w.WriteHeader(400)
			writeRelayFixture(t, w, "%s", relayQueryFailure)
			return
		}
		if r.Method == "GET" && r.URL.Path == path {
			writeRelayFixture(t, w, "%s", `{"count":0,"list":[]}`)
			return
		}
		platform(w, r)
	})
	f.a.api.base = test.api.base
	f.plainReplies.Store(true)
	in := f.question(t, "46", "alice", "还有哪些选项", "901")
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 2, inspections.Load())
	require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, "补充说明")
	_, _ = f.run(t, in)
	require.EqualValues(t, 2, f.creates.Load())
	require.EqualValues(t, 3, f.asks.Load())
	require.EqualValues(t, 3, f.replies.Load())
}

func TestRelayHistoryNoGuessedDeletion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		code         int
		detail, list string
	}{
		{"missing", 404, "", `{"count":0,"list":[]}`},
		{"denied", 403, "", `{"count":0,"list":[]}`},
		{"server", 500, "", `{"count":0,"list":[]}`},
		{"missing count", 400, relayQueryFailure, `{"list":[]}`},
		{"missing list", 400, relayQueryFailure, `{"count":0}`},
		{"partial", 400, relayQueryFailure, `{"count":1,"list":[]}`},
		{"active", 400, relayQueryFailure, `{"count":1,"list":[{"group_no":"` + testRelayGroup + `","short_id":"` + testRelayChild + `","channel_type":5,"channel_id":"` + testRelayChannel + `","status":1}]}`},
		{"archived", 200, `{"group_no":"` + testRelayGroup + `","short_id":"` + testRelayChild + `","channel_type":5,"channel_id":"` + testRelayChannel + `","creator_uid":"source_bot","status":2}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("unexpected write")
				}
				if r.URL.RawQuery != "" {
					writeRelayFixture(t, w, "%s", tc.list)
					return
				}
				w.WriteHeader(tc.code)
				writeRelayFixture(t, w, "%s", tc.detail)
			})
			missing, err := a.relayThreadMissing(t.Context(), testRelayGroup, testRelayChild)
			require.Error(t, err)
			require.False(t, missing)
		})
	}
}
