package octo

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestTurnAuthCacheCrossAccountIsolation(t *testing.T) {
	t.Parallel()
	const group = "1234567890abcdef1234567890abcdef"
	const path = "/v1/bot/groups/" + group + "/members"
	const tokAlpha = "bf_synthetic_alpha_token"
	const tokBeta = "bf_synthetic_beta_token"

	var alphaCalls, betaCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer " + tokAlpha:
			alphaCalls.Add(1)
			_, _ = w.Write([]byte(`[{"uid":"alpha_bot","robot":1,"role":0}]`))
		case "Bearer " + tokBeta:
			betaCalls.Add(1)
			_, _ = w.Write([]byte(`[{"uid":"beta_bot","robot":1,"role":2}]`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	clientAlpha, err := newAPI(tokAlpha)
	require.NoError(t, err)
	clientAlpha.base = srv.URL
	clientBeta, err := newAPI(tokBeta)
	require.NoError(t, err)
	clientBeta.base = srv.URL

	cache := newTurnAuthCache()
	ctx := withTurnAuthCache(t.Context(), cache, false)

	var outA1, outA2, outB []map[string]any
	require.NoError(t, clientAlpha.request(ctx, http.MethodGet, path, nil, &outA1))
	require.Equal(t, "alpha_bot", outA1[0]["uid"])
	// Second read by Bot A reuses Bot A's cached entry.
	require.NoError(t, clientAlpha.request(ctx, http.MethodGet, path, nil, &outA2))
	require.Equal(t, "alpha_bot", outA2[0]["uid"])
	// Bot B MUST issue its own HTTP call and NEVER read Bot A's cached response.
	require.NoError(t, clientBeta.request(ctx, http.MethodGet, path, nil, &outB))
	require.Equal(t, "beta_bot", outB[0]["uid"])

	require.EqualValues(t, 1, alphaCalls.Load())
	require.EqualValues(t, 1, betaCalls.Load())

	// Raw tokens must never appear as cache map keys.
	cache.mu.RLock()
	for k := range cache.responses {
		require.NotContains(t, k, tokAlpha)
		require.NotContains(t, k, tokBeta)
	}
	cache.mu.RUnlock()
}

func TestTurnAuthCacheReplaysPaginationHeaders(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		headers map[string]string
		wantErr string
	}{
		{"x_next_page", map[string]string{"X-Next-Page": "2"}, "incomplete member response"},
		{"link_header", map[string]string{"Link": `<https://example.invalid/members?page=2>; rel="next"`}, "incomplete member response"},
		{"content_range", map[string]string{"Content-Range": "items 0-0/5"}, "incomplete member response"},
		{"x_total_count_mismatch", map[string]string{"X-Total-Count": "5"}, "incomplete member count"},
		{"complete_ok", map[string]string{"X-Total-Count": "1"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				_, _ = w.Write([]byte(`[{"uid":"alpha_bot","robot":1,"role":0}]`))
			}))
			defer srv.Close()

			client, err := newAPI("bf_synthetic_headers_token")
			require.NoError(t, err)
			client.base = srv.URL

			cache := newTurnAuthCache()
			ctx := withTurnAuthCache(t.Context(), cache, false)
			const path = "/v1/bot/groups/1234567890abcdef1234567890abcdef/members"

			// Populate cache through a non-strict read first.
			var nonStrict []map[string]any
			require.NoError(t, client.request(ctx, http.MethodGet, path, nil, &nonStrict))
			require.Len(t, nonStrict, 1)

			// Strict completeMembers read hits cache and MUST still enforce headers.
			var strict completeMembers
			err = client.request(ctx, http.MethodGet, path, nil, &strict)
			require.EqualValues(t, 1, calls.Load(), "strict read should hit cache and replay headers")
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.Len(t, strict, 1)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestTurnAuthCacheTTLExpiryAndForceFreshEviction(t *testing.T) {
	t.Parallel()
	const group = "1234567890abcdef1234567890abcdef"
	const path = "/v1/bot/groups/" + group + "/members"

	var calls atomic.Int32
	var mode atomic.Int32 // 0=200 ok, 1=403 forbidden, 2=drop connection
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusForbidden)
		case 2:
			hj, ok := w.(http.Hijacker)
			if ok {
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"uid":"alpha_bot","robot":1,"role":0}]`))
		}
	}))
	defer srv.Close()

	client, err := newAPI("bf_synthetic_ttl_token")
	require.NoError(t, err)
	client.base = srv.URL

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	cache := newTurnAuthCache()
	cache.now = func() time.Time { return now }

	readCtx := withTurnAuthCache(t.Context(), cache, false)
	freshCtx := withTurnAuthCache(t.Context(), cache, true)

	var out []map[string]any
	require.NoError(t, client.request(readCtx, http.MethodGet, path, nil, &out))
	require.EqualValues(t, 1, calls.Load())

	// At +14s cache is still valid.
	now = now.Add(14 * time.Second)
	require.NoError(t, client.request(readCtx, http.MethodGet, path, nil, &out))
	require.EqualValues(t, 1, calls.Load())

	// At +15s TTL expires and forces a live fetch.
	now = now.Add(1 * time.Second)
	require.NoError(t, client.request(readCtx, http.MethodGet, path, nil, &out))
	require.EqualValues(t, 2, calls.Load())

	// Seed preflight/grant/inspect/recheck slots and verify forceFresh 403 evicts them immediately.
	preflightKey := client.cacheIdentity() + "\x00t1\x00" + group + "\x00beta_bot"
	cache.setPreflight(preflightKey, RelayPreflight{MemberCount: 2}, nil)
	cache.setGrant(preflightKey+"\x00digest", nil)
	mode.Store(1)
	err = client.request(freshCtx, http.MethodGet, path, nil, &out)
	require.Error(t, err)
	require.EqualValues(t, 3, calls.Load())
	_, ok, _ := cache.getPreflight(preflightKey)
	require.False(t, ok, "forceFresh 403 must evict target preflight cache")
	ok, _ = cache.getGrant(preflightKey + "\x00digest")
	require.False(t, ok, "forceFresh 403 must evict target grant cache")
	// Subsequent non-fresh read MUST hit live and observe 403 rather than stale 200.
	err = client.request(readCtx, http.MethodGet, path, nil, &out)
	require.Error(t, err)
	require.EqualValues(t, 4, calls.Load())

	// Recover, populate cache, then fail forceFresh with network error -> immediate eviction.
	mode.Store(0)
	require.NoError(t, client.request(readCtx, http.MethodGet, path, nil, &out))
	require.EqualValues(t, 5, calls.Load())
	mode.Store(2)
	client.readBackoffs = []time.Duration{time.Millisecond}
	err = client.request(freshCtx, http.MethodGet, path, nil, &out)
	require.Error(t, err)
	mode.Store(0)
	// Next non-fresh read MUST hit live after network error eviction.
	before := calls.Load()
	require.NoError(t, client.request(readCtx, http.MethodGet, path, nil, &out))
	require.Equal(t, before+1, calls.Load())
}

func TestRelayReconcileCreatedThreadPaginated(t *testing.T) {
	t.Parallel()
	const group = "1234567890abcdef1234567890abcdef"
	const key = "paginated-create-key"
	const child = "1234567890123499"
	digest := sha256.Sum256([]byte(key))
	title := fmt.Sprintf("知识转询-%x", digest[:8])

	makeItems := func(start, n int, matchAt int) []map[string]any {
		out := make([]map[string]any, 0, n)
		for i := range n {
			idx := start + i
			id := fmt.Sprintf("123456789012%04d", idx)
			name := fmt.Sprintf("thread-%d", idx)
			if idx == matchAt {
				id = child
				name = title
			}
			out = append(out, map[string]any{
				"group_no":     group,
				"short_id":     id,
				"name":         name,
				"channel_type": 5,
				"channel_id":   group + "____" + id,
				"creator_uid":  "alpha_bot",
				"status":       1,
			})
		}
		return out
	}

	t.Run("finds thread on page 2 of count=150", func(t *testing.T) {
		var posts, gets atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost {
				posts.Add(1)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			gets.Add(1)
			pageIdx, _ := strconv.Atoi(r.URL.Query().Get("page_index"))
			switch pageIdx {
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{"count": 150, "list": makeItems(0, 100, -1)})
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{"count": 150, "list": makeItems(100, 50, 140)})
			default:
				t.Errorf("unexpected page_index=%d", pageIdx)
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		a, err := NewAdapter("bf_synthetic_page_token", "alpha_bot")
		require.NoError(t, err)
		a.api.base = srv.URL

		info, err := a.CreateRelayThread(t.Context(), group, key)
		require.NoError(t, err)
		require.Equal(t, child, info.SubareaID)
		require.EqualValues(t, 1, posts.Load())
		require.EqualValues(t, 2, gets.Load())
	})

	t.Run("fails closed on duplicate title across pages", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			pageIdx, _ := strconv.Atoi(r.URL.Query().Get("page_index"))
			switch pageIdx {
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{"count": 150, "list": makeItems(0, 100, 10)})
			case 2:
				list := makeItems(100, 50, -1)
				list[5]["name"] = title
				_ = json.NewEncoder(w).Encode(map[string]any{"count": 150, "list": list})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		a, err := NewAdapter("bf_synthetic_dup_token", "alpha_bot")
		require.NoError(t, err)
		a.api.base = srv.URL

		_, err = a.CreateRelayThread(t.Context(), group, key)
		require.ErrorIs(t, err, ErrRelayWriteUnknown)
	})
}

func TestReadRelayPageGapRetryAndFailClosed(t *testing.T) {
	t.Parallel()
	msgJSON := func(seq int, id, text string) string {
		return fmt.Sprintf(`{"channel_id":"%s","channel_type":5,"message_id":"%s","message_seq":%d,"from_uid":"beta_bot","payload":{"type":1,"content":"%s"}}`, testRelayChannel, id, seq, text)
	}

	t.Run("transient out-of-order gap recovers on retry", func(t *testing.T) {
		var syncs atomic.Int32
		a := newRelayTransportTest(t, func(w http.ResponseWriter, _ *http.Request) {
			if syncs.Add(1) == 1 {
				writeRelayFixture(t, w, `{"messages":[%s,%s]}`, msgJSON(1, "101", "one"), msgJSON(3, "103", "three"))
				return
			}
			writeRelayFixture(t, w, `{"messages":[%s,%s,%s]}`, msgJSON(1, "101", "one"), msgJSON(2, "102", "two"), msgJSON(3, "103", "three"))
		})
		a.setRelayGapBackoffsForTest([]time.Duration{5 * time.Millisecond, 10 * time.Millisecond})
		page, err := a.ReadRelayPage(t.Context(), testRelayGroup, testRelayChild, 0)
		require.NoError(t, err)
		require.Len(t, page, 3)
		require.Equal(t, uint32(2), page[1].Seq)
		require.EqualValues(t, 2, syncs.Load())
	})

	t.Run("persistent gap returns error and never marks Complete=true", func(t *testing.T) {
		var syncs atomic.Int32
		a := newRelayTransportTest(t, func(w http.ResponseWriter, _ *http.Request) {
			syncs.Add(1)
			writeRelayFixture(t, w, `{"messages":[%s,%s]}`, msgJSON(1, "101", "one"), msgJSON(3, "103", "three"))
		})
		a.setRelayGapBackoffsForTest([]time.Duration{5 * time.Millisecond, 10 * time.Millisecond})
		_, err := a.ReadRelayPage(t.Context(), testRelayGroup, testRelayChild, 0)
		require.ErrorIs(t, err, errRelaySequenceGap)
		require.EqualValues(t, 3, syncs.Load())

		n := RelayNative{Adapter: a, Claims: relayClaims{}, Check: func(context.Context, oi.RelayTarget) error { return nil }, dedicated: true}
		target := oi.RelayTarget{TenantID: 1, ID: "t", Revision: 1, Enabled: true, GroupID: testRelayGroup, BotUID: "beta_bot"}
		span, err := n.readReplies(t.Context(), target, testRelayChild, "q1", 0, 0, 0)
		require.ErrorIs(t, err, errRelaySequenceGap)
		require.False(t, span.Complete)
	})
}

func TestRelayNativeNonDoneReplySkipsThirdSync(t *testing.T) {
	t.Parallel()
	var syncs atomic.Int32
	n, target, _ := nativeFixture(t)
	n.dedicated = true
	n.settled = newSettledSyncCache()
	_, err := n.ResolveRelayThread(t.Context(), target, "k1", "")
	require.NoError(t, err)
	id, err := n.AskRelayProduct(t.Context(), target, testRelayChild, "q1", "query")
	require.NoError(t, err)

	n.Adapter = newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/groups/" + testRelayGroup + "/threads/" + testRelayChild:
			writeRelayFixture(t, w, delegationThread, testRelayGroup, testRelayChild, testRelayChannel, 1)
		case "/v1/bot/messages/sync":
			syncs.Add(1)
			var req struct {
				Start uint32 `json:"start_message_seq"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Start > 51 {
				writeRelayFixture(t, w, "%s", `{"messages":[]}`)
				return
			}
			writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"501","message_seq":51,"from_uid":"expert_bot","payload":{"type":1,"content":"plain answer","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	n.Adapter.setRelaySettleWaitForTest(time.Millisecond)

	page, err := n.SyncReplies(t.Context(), target, testRelayChild, id, 0)
	require.NoError(t, err)
	require.Len(t, page.Messages, 1)
	require.True(t, page.Messages[0].Final)
	require.EqualValues(t, 2, syncs.Load(), "SyncReplies performs initial + post-settle reads")

	replay, err := n.ReplayReplies(t.Context(), target, testRelayChild, id, 51)
	require.NoError(t, err)
	require.Equal(t, page, replay)
	require.EqualValues(t, 2, syncs.Load(), "ReplayReplies must reuse settled span instead of doing a 3rd full sync")
}

// HTTP ratchet fixture: counts every single mock Octo HTTP request.
type countingRelayServer struct {
	mu     sync.Mutex
	total  int
	byPath map[string]int
}

func (c *countingRelayServer) wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.total++
		c.byPath[r.Method+" "+r.URL.Path]++
		c.mu.Unlock()
		next(w, r)
	}
}

func (c *countingRelayServer) reset() {
	c.mu.Lock()
	c.total = 0
	clear(c.byPath)
	c.mu.Unlock()
}

func (c *countingRelayServer) snapshot() (int, map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make(map[string]int, len(c.byPath))
	for k, v := range c.byPath {
		cp[k] = v
	}
	return c.total, cp
}

func newRatchetSubareaFlow(t *testing.T, subarea bool) (*relayFlow, *countingRelayServer) {
	t.Helper()
	f := newRelayFlow(t)
	counter := &countingRelayServer{byPath: make(map[string]int)}
	basePlatform := f.platform(t)
	subID := "9988776655443322"
	originMembers := "/v1/bot/groups/" + flowOrigin + "/members"
	originSubMembers := "/v1/bot/groups/" + flowOrigin + "/threads/" + subID + "/members"
	const dest = "/v1/bot/groups/" + testRelayGroup
	const altChild = "1234567890123457"
	const thirdChild = "1234567890123458"
	srv := newRelayTransportTest(t, counter.wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == originSubMembers {
			writeRelayFixture(t, w, "%s", `[{"uid":"alice"},{"uid":"source_bot"}]`)
			return
		}
		if r.URL.Path == dest+"/members" {
			writeRelayFixture(t, w, `[%s,%s,{"uid":"second_bot","role":0,"owner_uid":"three","robot":1},{"uid":"third_bot","role":0,"owner_uid":"four","robot":1},{"uid":"fourth_bot","role":0,"owner_uid":"five","robot":1},{"uid":"fifth_bot","role":0,"owner_uid":"six","robot":1}]`, relaySender, relayExpert)
			return
		}
		if r.URL.Path == originMembers {
			writeRelayFixture(t, w, "%s", `[{"uid":"alice","robot":0,"role":0},{"uid":"bob","robot":0,"role":2}]`)
			return
		}
		if r.URL.Path == "/v1/bot/sendMessage" && r.Header.Get("Authorization") == "Bearer bf_fixture_origin" {
			var req struct {
				Channel string `json:"channel_id"`
			}
			if json.NewDecoder(r.Body).Decode(&req) == nil && strings.HasPrefix(req.Channel, flowOrigin) {
				f.replies.Add(1)
				writeRelayFixture(t, w, "%s", `{"message_id":900}`)
				return
			}
		}
		if f.additionalFlow && r.URL.Path == dest+"/threads" && r.Method == http.MethodPost {
			child := testRelayChild
			switch f.creates.Add(1) {
			case 2:
				child = altChild
			case 3:
				child = thirdChild
			}
			writeRelayFixture(t, w, `{"group_no":"%s","short_id":"%s","channel_id":"%s","channel_type":5,"creator_uid":"sender_bot","status":1}`, testRelayGroup, child, testRelayGroup+"____"+child)
			return
		}
		if f.additionalFlow && r.URL.Path == "/v1/bot/sendMessage" && r.Header.Get("Authorization") == "Bearer bf_fixture_outgoing" {
			var req struct {
				Channel string `json:"channel_id"`
				Payload struct {
					Content string `json:"content"`
					Mention struct {
						UIDs []string `json:"uids"`
					} `json:"mention"`
				} `json:"payload"`
			}
			if json.NewDecoder(r.Body).Decode(&req) == nil && len(req.Payload.Mention.UIDs) == 1 {
				f.recipients.Store(req.Channel, req.Payload.Mention.UIDs[0])
				f.sentQuestions.Store(req.Channel, req.Payload.Content)
				f.asks.Add(1)
				writeRelayFixture(t, w, "%s", `{"message_id":500,"message_seq":1}`)
				return
			}
		}
		basePlatform(w, r)
	}))
	f.a.api.base = srv.api.base
	if subarea {
		require.NoError(t, f.a.db.Model(&oi.Scope{}).Where("id = ?", "scope").UpdateColumn("subarea_id", subID).Error)
	}
	return f, counter
}

func subareaQuestion(t *testing.T, f *relayFlow, id, user, question string, subarea bool) relayInput {
	t.Helper()
	if !subarea {
		return f.question(t, id, user, question)
	}
	const subID = "9988776655443322"
	payload := map[string]any{"type": 1, "content": "@Help " + question, "mention": map[string]any{"uids": []string{"source_bot"}, "entities": []map[string]any{{"uid": "source_bot", "offset": 0, "length": 5}}}}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	msg, err := f.a.Normalize(&wire.Message{ID: id, Sender: user, Channel: flowOrigin + "____" + subID, ChannelType: 5, Payload: raw})
	require.NoError(t, err)
	require.NotNil(t, msg)
	scope, err := f.a.AuthorizeExecution(t.Context(), &f.channel, msg)
	require.NoError(t, err)
	data, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, f.a.db.Create(&Inbox{TenantID: 1, ChannelID: "channel", MessageID: msg.MessageID, State: "processing", Input: string(data), Authority: encodeAuthority(scope)}).Error)
	return relayInput{
		ProductRelayTurnBase: im.ProductRelayTurnBase{
			TenantID: 1, ChannelID: "channel", AgentID: "agent", SessionID: "session-" + user, AccountID: "origin", ScopeID: "scope",
			Channel: &f.channel, Scope: scope, Message: msg,
			Recheck:  func(ctx context.Context) error { _, err := f.a.AuthorizeExecution(ctx, &f.channel, msg); return err },
			Progress: func() {},
		},
		Model: func(context.Context) (chat.Chat, error) { return fixtureEvidenceModel{}, nil },
		Local: func(context.Context) (string, error) { return "本地参考", nil },
		Reply: func(ctx context.Context, text string) error {
			return f.a.SendReply(ctx, msg, &im.ReplyMessage{Content: text, IsFinal: true})
		},
	}
}

func TestRelayHTTPRatchetDiscovery(t *testing.T) {
	t.Parallel()
	for _, subarea := range []bool{false, true} {
		mode := "group"
		limit := 8
		if subarea {
			mode = "subarea"
			limit = 10
		}
		t.Run(mode, func(t *testing.T) {
			f, counter := newRatchetSubareaFlow(t, subarea)
			f.activate(t, "Alpha", "expert_bot")
			f.activate(t, "Beta", "second_bot")
			f.activate(t, "Gamma", "third_bot")
			f.activate(t, "Delta", "fourth_bot")
			f.activate(t, "Epsilon", "fifth_bot")
			in := subareaQuestion(t, f, "42", "alice", "Alpha 和 Beta 对比", subarea)
			in.Model = nil
			var cards []im.ProductCapability
			in.Discover = func(list []im.ProductCapability) { cards = list }
			counter.reset()
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.False(t, handled)
			require.Len(t, cards, 5)
			total, breakdown := counter.snapshot()
			t.Logf("Discovery N=5 (%s): %d HTTP %v", mode, total, breakdown)
			require.LessOrEqual(t, total, limit, "Discovery N=5 (%s) exceeded HTTP ratchet: %d > %d %v", mode, total, limit, breakdown)
		})
	}
}

func TestRelayHTTPRatchetSingleAndThreeWayBatch(t *testing.T) {
	t.Parallel()
	t.Run("single_group", func(t *testing.T) {
		f, counter := newRatchetSubareaFlow(t, false)
		f.activate(t, "Example", "expert_bot")
		in := subareaQuestion(t, f, "42", "alice", "Example 如何配置", false)
		counter.reset()
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		require.EqualValues(t, 1, f.creates.Load())
		require.EqualValues(t, 1, f.asks.Load())
		require.EqualValues(t, 1, f.replies.Load())
		require.Equal(t, "delivered", inboxRow(t, f.a, in.Message.MessageID).State)
		total, breakdown := counter.snapshot()
		t.Logf("Single (group): %d HTTP %v", total, breakdown)
		require.LessOrEqual(t, total, 14, "Single (group) exceeded HTTP ratchet: %d %v", total, breakdown)
	})

	t.Run("single_subarea", func(t *testing.T) {
		f, counter := newRatchetSubareaFlow(t, true)
		f.activate(t, "Example", "expert_bot")
		in := subareaQuestion(t, f, "42", "alice", "Example 如何配置", true)
		counter.reset()
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		require.EqualValues(t, 1, f.creates.Load())
		require.EqualValues(t, 1, f.asks.Load())
		require.EqualValues(t, 1, f.replies.Load())
		require.Equal(t, "delivered", inboxRow(t, f.a, in.Message.MessageID).State)
		total, breakdown := counter.snapshot()
		t.Logf("Single (subarea): %d HTTP %v", total, breakdown)
		require.LessOrEqual(t, total, 20, "Single (subarea) exceeded HTTP ratchet: %d %v", total, breakdown)
	})

	runThreeWay := func(t *testing.T, subarea bool, limit int) {
		t.Helper()
		mode := "group"
		if subarea {
			mode = "subarea"
		}
		f, counter := newRatchetSubareaFlow(t, subarea)
		f.additionalFlow = true
		f.activate(t, "Example", "expert_bot")
		f.activate(t, "Sample", "second_bot")
		f.activate(t, "Gamma", "third_bot")
		f.firstAnswer = "参考设置说明"
		f.secondAnswer = "第二份资料"
		f.wantReply = "三方汇总结果"
		query := "Example 如何配置；Sample 如何使用；Gamma 怎么排查"
		in := subareaQuestion(t, f, "42", "alice", query, subarea)
		in.Model = nil
		var cards []im.ProductCapability
		in.Discover = func(list []im.ProductCapability) { cards = list }
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.False(t, handled)
		require.Len(t, cards, 3)
		byBot := map[string]im.OctoRelayTarget{}
		for _, c := range cards {
			byBot[c.Target.BotUID] = c.Target
		}
		in.Discover = nil
		in.Assignments = []im.ProductAssignment{
			{Target: byBot["expert_bot"], Question: "Example 如何配置"},
			{Target: byBot["second_bot"], Question: "Sample 如何使用"},
			{Target: byBot["third_bot"], Question: "Gamma 怎么排查"},
		}
		in.Review = func(context.Context, string) (string, error) { return "三方汇总结果", nil }
		counter.reset()
		handled, err = f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		require.EqualValues(t, 3, f.creates.Load(), "must create 3 threads")
		require.EqualValues(t, 3, f.asks.Load(), "must send 3 external questions")
		require.EqualValues(t, 1, f.replies.Load(), "must deliver 1 origin reply")
		require.Equal(t, "delivered", inboxRow(t, f.a, in.Message.MessageID).State)
		total, breakdown := counter.snapshot()
		t.Logf("3-way batch (%s): %d HTTP %v", mode, total, breakdown)
		require.LessOrEqual(t, total, limit, "3-way batch (%s) exceeded HTTP ratchet: %d %v", mode, total, breakdown)
	}

	t.Run("three_way_batch_group", func(t *testing.T) {
		runThreeWay(t, false, 30)
	})

	t.Run("three_way_batch_subarea", func(t *testing.T) {
		runThreeWay(t, true, 40)
	})
}

func TestRelaySourceFreshInspectReusesAuthorizeMembers(t *testing.T) {
	t.Parallel()
	var memberCalls atomic.Int32
	s, _ := newRelaySourceFixture(t, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/groups/group/members") {
			memberCalls.Add(1)
			_, _ = w.Write([]byte(`[{"uid":"human","role":0,"robot":0}]`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/threads/123/members") {
			_, _ = w.Write([]byte(`[{"uid":"human"}]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	s.source.api.base = srv.URL
	s.authCache = newTurnAuthCache()

	freshCtx := withTurnAuthCache(t.Context(), s.authCache, true)
	_, role, err := s.inspect(freshCtx)
	require.NoError(t, err)
	require.Equal(t, "member", role)
	require.EqualValues(t, 1, memberCalls.Load(), "forceFresh inspectLive must reuse AuthorizeExecution's fresh /members response")
}
