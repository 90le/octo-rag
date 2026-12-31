package octo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func TestAcceptDurableAsyncDecouplesHandlerAndRespectsBackpressure(t *testing.T) {
	t.Parallel()
	a, msg1 := durableAdapter(t)
	msg1.ChatType = im.ChatTypeDirect
	msg1.ChatID = ""
	msg1.UserID = "user-a"
	msg1.MessageID = "octo:bot:5001"
	msg2 := *msg1
	msg2.MessageID = "octo:bot:5002"
	msg2.Extra = map[string]string{"octo_message_id": "5002", "octo_channel_id": "user-a", "octo_channel_type": "1"}

	intakeCtx, cancelIntake := context.WithCancel(context.Background())
	execCtx, cancelExec := context.WithCancel(context.Background())
	defer cancelExec()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var (
		mu    sync.Mutex
		order []string
	)
	handler := func(ctx context.Context, m *im.IncomingMessage) error {
		mu.Lock()
		order = append(order, m.MessageID)
		mu.Unlock()
		if m.MessageID == msg1.MessageID {
			close(firstStarted)
			<-releaseFirst
		}
		require.NoError(t, ctx.Err(), "persisted turn must execute under execCtx, not cancelled intakeCtx")
		return nil
	}

	// 1. acceptDurableAsync returns immediately while handler is blocked.
	start := time.Now()
	require.NoError(t, a.acceptDurableAsync(intakeCtx, execCtx, msg1, handler))
	require.Less(t, time.Since(start), 500*time.Millisecond)
	<-firstStarted
	require.Equal(t, "processing", inboxRow(t, a, msg1.MessageID).State)

	// 2. Cancelling intakeCtx (simulating transient WS reconnect) must not cancel msg1 or prevent msg2 ordering.
	cancelIntake()
	require.NoError(t, a.acceptDurableAsync(context.Background(), execCtx, &msg2, handler))
	require.Eventually(t, func() bool {
		return a.RuntimeDiagnostics().ExecQueueDepth >= 1
	}, time.Second, 10*time.Millisecond)

	close(releaseFirst)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(order) == 2
	}, 2*time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{msg1.MessageID, msg2.MessageID}, order)
	mu.Unlock()
	require.Equal(t, "processing", inboxRow(t, a, msg1.MessageID).State)
	require.Equal(t, "processing", inboxRow(t, a, msg2.MessageID).State)

	// 3. When asyncDispatchPool is full, acceptDurableAsync rejects BEFORE inserting into inbox.
	a.execPoolMu.Lock()
	a.execPool = newAsyncDispatchPool(1, 1)
	a.execPoolMu.Unlock()
	msg3 := msg2
	msg3.MessageID = "octo:bot:5003"
	msg4 := msg2
	msg4.MessageID = "octo:bot:5004"
	block3 := make(chan struct{})
	res, ok := a.asyncDispatch().reserve(intakeLaneKey(&msg3))
	require.True(t, ok)
	err := a.acceptDurableAsync(context.Background(), execCtx, &msg4, func(context.Context, *im.IncomingMessage) error {
		<-block3
		return nil
	})
	close(block3)
	res.release()
	require.Error(t, err)
	var count int64
	require.NoError(t, a.db.Model(&Inbox{}).Where("message_id = ?", msg4.MessageID).Count(&count).Error)
	require.Zero(t, count, "rejected message must not leave an orphan queued inbox row")
	require.Equal(t, "exec_queue_full", a.RuntimeDiagnostics().LastDropReason)
}

func TestReconnectDMSyncRecoversMissedFreshDMWithoutReplayingHistory(t *testing.T) {
	t.Parallel()
	a, realtime := durableAdapter(t)
	ctx := context.Background()
	cutoff := time.Now().Add(-30 * time.Second)
	fresh := cutoff.Add(5 * time.Second).Unix()
	peerUID := "owner-peer"

	realtime.ChatType = im.ChatTypeDirect
	realtime.ChatID = ""
	realtime.UserID = peerUID
	realtime.MessageID = "octo:bot:6002"
	realtime.Extra = map[string]string{
		"octo_message_id": "6002", "octo_channel_id": peerUID, "octo_channel_type": "1",
	}
	var dispatched []string
	route := func(_ context.Context, m *im.IncomingMessage) error {
		dispatched = append(dispatched, m.MessageID)
		return nil
	}
	require.NoError(t, a.accept(ctx, realtime, route))

	entry := func(id string, seq int, sender string, stamp int64, text string) map[string]any {
		raw := `{"type":1,"content":"` + text + `"}`
		return map[string]any{
			"message_id": json.Number(id), "message_seq": seq, "timestamp": stamp,
			"channel_id": peerUID, "channel_type": 1, "from_uid": sender,
			"payload": base64.StdEncoding.EncodeToString([]byte(raw)),
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			ID    string `json:"channel_id"`
			Kind  byte   `json:"channel_type"`
			Start uint32 `json:"start_message_seq"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Kind != 1 || body.ID != peerUID {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []map[string]any{
				entry("6000", 1, peerUID, cutoff.Unix()-5, "old history"),
				entry("6001", 2, a.uid, fresh, "bot echo"),
				entry("6002", 3, peerUID, fresh, "already received"),
				entry("6003", 4, peerUID, fresh, "missed dm"),
			},
		})
	}))
	t.Cleanup(srv.Close)
	a.api.base = srv.URL

	cursor, err := a.syncDMQuestions(ctx, peerUID, 0, cutoff, route)
	require.NoError(t, err)
	require.EqualValues(t, 4, cursor)
	require.Equal(t, []string{"octo:bot:6002", "octo:bot:6003"}, dispatched)

	var accepted im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(inboxRow(t, a, "octo:bot:6003").Input), &accepted))
	require.Equal(t, "true", accepted.Extra["octo_dm_sync_recovered"])
	require.Equal(t, peerUID, accepted.UserID)

	// Second pass with updated cursor skips everything.
	cursor2, err := a.syncDMQuestions(ctx, peerUID, cursor, cutoff, route)
	require.NoError(t, err)
	require.EqualValues(t, 4, cursor2)
	require.Len(t, dispatched, 2)
}

func TestRuntimeDiagnosticsSnapshotIsRaceFree(t *testing.T) {
	t.Parallel()
	a := &Adapter{uid: "bot-diag", channelID: "ch-diag"}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 50 {
				a.recordInboundDrop(context.Background(), "scope_denied", im.ChatTypeDirect)
				a.warnHeartbeatFailure(context.Background())
				a.rememberRecentDMPeer("u1")
				res, ok := a.asyncDispatch().reserve("1:u1")
				if ok {
					res.release()
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 50 {
				_ = a.RuntimeDiagnostics()
			}
		}()
	}
	wg.Wait()
	diag := a.RuntimeDiagnostics()
	require.Equal(t, "scope_denied", diag.LastDropReason)
	require.GreaterOrEqual(t, diag.HeartbeatFailures, int64(1))
}
