package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestP1EventDrivenDeliveryRetryFastAndZeroIdleDBQueries proves verification
// requirement (e): transient delivery failures retry in ~1-3s instead of waiting
// for a 30s ticker + 25s quiet window, with 0 idle DB queries when no pending
// retries are scheduled.
func TestP1EventDrivenDeliveryRetryFastAndZeroIdleDBQueries(t *testing.T) {
	a, msg := durableAdapter(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		attempts atomic.Int32
		queries  atomic.Int64
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			http.Error(w, "temporary 503", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"message_id":"2098355867442221099"}`))
	}))
	defer server.Close()
	a.api.base = server.URL

	require.NoError(t, a.accept(ctx, msg, func(context.Context, *im.IncomingMessage) error { return nil }))

	require.NoError(t, a.db.Callback().Query().Before("gorm:query").Register("count_idle_retry_queries", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "octo_message_inbox" {
			queries.Add(1)
		}
	}))

	retryDone := make(chan struct{})
	go func() {
		defer close(retryDone)
		a.retryDeliveries(ctx)
	}()

	// Idle window: 0 DB queries must be executed when no retries are scheduled.
	time.Sleep(150 * time.Millisecond)
	require.Zero(t, queries.Load(), "event-driven retryDeliveries must issue 0 idle DB queries")

	// First send fails transiently -> recordReplyFailure wakes the single-timer scheduler (~1s backoff).
	failStart := time.Now()
	require.Error(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "Transient retry answer", IsFinal: true}))
	require.Equal(t, "reply_pending", inboxRow(t, a, msg.MessageID).State)

	require.Eventually(t, func() bool {
		return inboxRow(t, a, msg.MessageID).State == "delivered"
	}, 3500*time.Millisecond, 50*time.Millisecond, "transient failure must retry and deliver in ~1-3s")

	elapsed := time.Since(failStart)
	require.Less(t, elapsed, 3*time.Second, "retry should complete in ~1-3s, took %v", elapsed)
	require.EqualValues(t, 2, attempts.Load())

	// After delivery settles, verify 0 idle DB queries again.
	beforeIdle := queries.Load()
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, beforeIdle, queries.Load(), "no idle DB polling after delivery settles")

	cancel()
	<-retryDone
}

// TestP1AsyncStartupRecoverInboxNonBlockingAndNoLiveCollision verifies that
// startup recoverInbox runs asynchronously without blocking WS open, while
// preventing duplicate dispatch of recovered rows or collision with concurrent
// live WS messages.
func TestP1AsyncStartupRecoverInboxNonBlockingAndNoLiveCollision(t *testing.T) {
	a, oldMsg := durableAdapter(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Seed a pre-restart queued inbox row directly in DB.
	oldMsg.MessageID = "octo:bot:90001"
	oldData, err := json.Marshal(oldMsg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: oldMsg.MessageID,
		Input: string(oldData), State: "queued",
	}).Error)

	recoveryStarted := make(chan struct{})
	releaseRecovery := make(chan struct{})
	var (
		mu         sync.Mutex
		dispatched = map[string]int{}
	)
	handler := func(_ context.Context, m *im.IncomingMessage) error {
		mu.Lock()
		dispatched[m.MessageID]++
		mu.Unlock()
		if m.MessageID == oldMsg.MessageID {
			close(recoveryStarted)
			<-releaseRecovery
		}
		return nil
	}

	// 1. startAsyncInboxRecovery must return immediately (non-blocking WS open).
	start := time.Now()
	a.startAsyncInboxRecovery(ctx, handler)
	require.Less(t, time.Since(start), 50*time.Millisecond, "startup inbox recovery must be non-blocking")

	select {
	case <-recoveryStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("async recovery did not start dispatching pre-restart row")
	}

	// 2. While recovery is still in-flight, accept a brand-new live WS message
	//    AND a WS redelivery of the pre-restart row.
	liveMsg := *oldMsg
	liveMsg.MessageID = "octo:bot:90002"
	liveMsg.Extra = map[string]string{
		"octo_message_id": "90002", "octo_channel_id": oldMsg.Extra["octo_channel_id"],
		"octo_channel_type": oldMsg.Extra["octo_channel_type"], "octo_group_id": oldMsg.Extra["octo_group_id"],
		"octo_subarea_id": oldMsg.Extra["octo_subarea_id"], "octo_addressed": "true",
	}
	require.NoError(t, a.accept(ctx, &liveMsg, handler))
	require.NoError(t, a.accept(ctx, oldMsg, handler)) // redelivery of pre-restart row

	// 3. Finish recovery and verify both rows dispatched exactly once.
	close(releaseRecovery)
	require.Eventually(t, func() bool {
		return !a.asyncRecoveryActive.Load()
	}, 2*time.Second, 10*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, dispatched[oldMsg.MessageID], "pre-restart row must dispatch exactly once")
	require.Equal(t, 1, dispatched[liveMsg.MessageID], "concurrent live WS row must dispatch exactly once")
}

// TestP1RelayAdaptiveSettleAndIncrementalScan verifies P1-5:
//   - Dedicated non-[RELAY_DONE] replies settle in the adaptive window (~400ms)
//     instead of a mandatory 2s blind sleep and use delta start_message_seq.
//   - A WS wakeup carrying [RELAY_DONE] interrupts adaptive settle immediately.
//   - Out-of-band foreign messages and sequence gaps still fail closed.
func TestP1RelayAdaptiveSettleAndIncrementalScan(t *testing.T) {
	t.Run("adaptive settle avoids 2s blind sleep and scans delta only", func(t *testing.T) {
		n, target, _ := nativeFixture(t)
		n.dedicated = true
		n.settled = newSettledSyncCache()
		_, err := n.ResolveRelayThread(t.Context(), target, "k-adapt", "")
		require.NoError(t, err)
		id, err := n.AskRelayProduct(t.Context(), target, testRelayChild, "q-adapt", "query")
		require.NoError(t, err)

		var (
			mu     sync.Mutex
			starts []uint32
		)
		n.Adapter = newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/bot/groups/" + testRelayGroup + "/threads/" + testRelayChild:
				writeRelayFixture(t, w, delegationThread, testRelayGroup, testRelayChild, testRelayChannel, 1)
			case "/v1/bot/messages/sync":
				var req struct {
					Start uint32 `json:"start_message_seq"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				starts = append(starts, req.Start)
				mu.Unlock()
				if req.Start <= 51 {
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"501","message_seq":51,"from_uid":"expert_bot","payload":{"type":1,"content":"plain answer","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
					return
				}
				writeRelayFixture(t, w, "%s", `{"messages":[]}`)
			default:
				t.Errorf("unexpected route %s", r.URL.Path)
			}
		})

		begin := time.Now()
		page, err := n.SyncReplies(t.Context(), target, testRelayChild, id, 0)
		elapsed := time.Since(begin)
		require.NoError(t, err)
		require.Len(t, page.Messages, 1)
		require.True(t, page.Messages[0].Final)
		require.Less(t, elapsed, 1500*time.Millisecond, "adaptive settle must eliminate mandatory 2s blind sleep, took %v", elapsed)

		mu.Lock()
		gotStarts := append([]uint32(nil), starts...)
		mu.Unlock()
		require.Equal(t, []uint32{51, 52}, gotStarts, "confirmation read must fetch delta start_message_seq=52 instead of O(N) rescan from 51")
	})

	t.Run("WS wakeup with terminal marker interrupts settle immediately", func(t *testing.T) {
		n, target, _ := nativeFixture(t)
		n.dedicated = true
		n.settled = newSettledSyncCache()
		_, err := n.ResolveRelayThread(t.Context(), target, "k-wake", "")
		require.NoError(t, err)
		id, err := n.AskRelayProduct(t.Context(), target, testRelayChild, "q-wake", "query")
		require.NoError(t, err)

		var chunk2Ready atomic.Bool
		firstSeen := make(chan struct{}, 1)
		n.Adapter = newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/bot/groups/" + testRelayGroup + "/threads/" + testRelayChild:
				writeRelayFixture(t, w, delegationThread, testRelayGroup, testRelayChild, testRelayChannel, 1)
			case "/v1/bot/messages/sync":
				var req struct {
					Start uint32 `json:"start_message_seq"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch {
				case req.Start == 51:
					select {
					case firstSeen <- struct{}{}:
					default:
					}
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"501","message_seq":51,"from_uid":"expert_bot","payload":{"type":1,"content":"part 1","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
				case req.Start == 52 && chunk2Ready.Load():
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"502","message_seq":52,"from_uid":"expert_bot","payload":{"type":1,"content":"part 2\n[RELAY_DONE]","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
				default:
					writeRelayFixture(t, w, "%s", `{"messages":[]}`)
				}
			default:
				t.Errorf("unexpected route %s", r.URL.Path)
			}
		})

		go func() {
			<-firstSeen
			time.Sleep(30 * time.Millisecond)
			chunk2Ready.Store(true)
			collaboration.NotifyRemoteWakeup(testRelayChild)
		}()

		begin := time.Now()
		page, err := n.SyncReplies(t.Context(), target, testRelayChild, id, 0)
		elapsed := time.Since(begin)
		require.NoError(t, err)
		require.Len(t, page.Messages, 2)
		require.True(t, page.Messages[1].Final)
		require.Equal(t, "part 2", page.Messages[1].Text)
		require.Less(t, elapsed, 300*time.Millisecond, "WS wakeup must cut settle wait short, took %v", elapsed)
	})

	t.Run("spurious early WS wakeup does not truncate non-done settle", func(t *testing.T) {
		n, target, _ := nativeFixture(t)
		n.dedicated = true
		n.settled = newSettledSyncCache()
		_, err := n.ResolveRelayThread(t.Context(), target, "k-spurious", "")
		require.NoError(t, err)
		id, err := n.AskRelayProduct(t.Context(), target, testRelayChild, "q-spurious", "query")
		require.NoError(t, err)

		firstSeen := make(chan struct{}, 1)
		var chunk2Ready atomic.Bool
		n.Adapter = newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/bot/groups/" + testRelayGroup + "/threads/" + testRelayChild:
				writeRelayFixture(t, w, delegationThread, testRelayGroup, testRelayChild, testRelayChannel, 1)
			case "/v1/bot/messages/sync":
				var req struct {
					Start uint32 `json:"start_message_seq"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch {
				case req.Start == 51:
					select {
					case firstSeen <- struct{}{}:
					default:
					}
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"501","message_seq":51,"from_uid":"expert_bot","payload":{"type":1,"content":"chunk 1","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
				case req.Start == 52 && chunk2Ready.Load():
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"502","message_seq":52,"from_uid":"expert_bot","payload":{"type":1,"content":"chunk 2","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
				default:
					writeRelayFixture(t, w, "%s", `{"messages":[]}`)
				}
			default:
				t.Errorf("unexpected route %s", r.URL.Path)
			}
		})

		go func() {
			<-firstSeen
			// Delayed/spurious WS wakeup for chunk 1 at t=20ms (chunk 2 not yet committed).
			time.Sleep(20 * time.Millisecond)
			collaboration.NotifyRemoteWakeup(testRelayChild)
			// Chunk 2 arrives later within the 400ms settle window.
			time.Sleep(100 * time.Millisecond)
			chunk2Ready.Store(true)
			collaboration.NotifyRemoteWakeup(testRelayChild)
		}()

		// Must NOT prematurely finalize chunk 1 on the spurious t=20ms wakeup;
		// instead it must observe chunk 2 and return Complete=true with empty Messages.
		page, err := n.SyncReplies(t.Context(), target, testRelayChild, id, 0)
		require.NoError(t, err)
		require.True(t, page.Complete)
		require.Empty(t, page.Messages, "spurious early WS wakeup must not truncate multi-chunk reply before settle window")
	})

	t.Run("foreign message arriving in delta prevents premature finalization", func(t *testing.T) {
		n, target, _ := nativeFixture(t)
		n.dedicated = true
		n.settled = newSettledSyncCache()
		_, err := n.ResolveRelayThread(t.Context(), target, "k-foreign", "")
		require.NoError(t, err)
		id, err := n.AskRelayProduct(t.Context(), target, testRelayChild, "q-foreign", "query")
		require.NoError(t, err)

		var calls atomic.Int32
		n.Adapter = newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/bot/groups/" + testRelayGroup + "/threads/" + testRelayChild:
				writeRelayFixture(t, w, delegationThread, testRelayGroup, testRelayChild, testRelayChannel, 1)
			case "/v1/bot/messages/sync":
				var req struct {
					Start uint32 `json:"start_message_seq"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				c := calls.Add(1)
				if c == 1 {
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"501","message_seq":51,"from_uid":"expert_bot","payload":{"type":1,"content":"first","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
					return
				}
				if req.Start == 52 {
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":"502","message_seq":52,"from_uid":"intruder_bot","payload":{"type":1,"content":"foreign","reply":{"message_id":"%s"}}}]}`, testRelayChannel, id)
					return
				}
				writeRelayFixture(t, w, "%s", `{"messages":[]}`)
			}
		})

		page, err := n.SyncReplies(t.Context(), target, testRelayChild, id, 0)
		require.NoError(t, err)
		require.True(t, page.Complete)
		require.Empty(t, page.Messages, "delta foreign message must hold cursor instead of prematurely finalizing")
	})
}

// TestP1ProgressCardSessionPendingCountNeverExposesText verifies that active
// progress cards show only a bounded integer pending count and never include
// queued message text or show pending counts on terminal frames.
func TestP1ProgressCardSessionPendingCountNeverExposesText(t *testing.T) {
	p := &progressCard{
		message: &im.IncomingMessage{ChatType: im.ChatTypeDirect},
		updates: make(chan struct{}, 1),
		started: time.Now(),
	}
	p.ReportSessionPending(2)
	activeFrame, ok := p.renderCard(CardModeCompact, "id-1", "reasoning", []string{"knowledge"}, false, false, false, false, false, 16<<10, 0)
	require.True(t, ok)
	require.Contains(t, activeFrame.Summary, "排队中 2 条")
	require.Contains(t, activeFrame.Plain, "排队中 2 条")

	// Clamp to bounded max (99).
	p.ReportSessionPending(999)
	clampedFrame, ok := p.renderCard(CardModeCompact, "id-1", "reasoning", []string{"knowledge"}, false, false, false, false, false, 16<<10, 0)
	require.True(t, ok)
	require.Contains(t, clampedFrame.Summary, "排队中 99 条")

	// Terminal frames never expose pending counts.
	for _, state := range []string{"completed", "stopped", "error"} {
		term, ok := p.renderCard(CardModeCompact, "id-1", state, []string{"knowledge"}, false, false, false, false, false, 16<<10, 0)
		require.True(t, ok)
		require.NotContains(t, term.Summary+" "+term.Plain, "排队中")
	}
}
