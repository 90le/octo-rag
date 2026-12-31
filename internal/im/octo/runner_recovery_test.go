package octo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestKickAutoRecoverUsesExponentialBackoffRandomDeviceAndPersistsEvents(t *testing.T) {
	t.Parallel()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&im.ChannelRuntimeEvent{}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"robot_id":"bot-1","im_token":"tok","ws_url":"wss://im.deepminer.com.cn/ws"}`))
	}))
	defer srv.Close()

	a := &Adapter{
		uid:       "bot-1",
		channelID: "ch-1",
		tenantID:  7,
		db:        db,
		api:       &apiClient{http: srv.Client(), base: srv.URL},
		recoveryPolicy: func(context.Context) im.OctoRecoveryPolicy {
			return im.OctoRecoveryPolicy{AutoRecoverOnKick: true, KickRecoverInterval: 15 * time.Second}
		},
	}
	a.cardProfile.set(http.StatusOK, http.Header{}, []byte(`{"ok":true}`))
	a.scopeDocs.set("/v1/bot/groups/g1/md", "rule", 1)
	a.setCachedProfile("u1", "Alice")
	reconnectCh := a.reconnectSyncChan()

	var calls int
	var seenDeviceIDs []string
	var waited []time.Duration
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	connect := func(_ context.Context, creds wire.Credentials,
		_ func(context.Context, *wire.Message) error, onReady ...func(),
	) error {
		calls++
		seenDeviceIDs = append(seenDeviceIDs, creds.DeviceID)
		onReady[0]()
		if calls <= 2 {
			return &wire.DisconnectError{Reason: 12}
		}
		cancel()
		return context.Canceled
	}
	wait := func(_ context.Context, d time.Duration) error {
		waited = append(waited, d)
		if a.RuntimeStatus().State != "reconnecting" || a.RuntimeStatus().ErrorCode != "server_disconnect_12" {
			t.Fatalf("expected reconnecting kick status, got %+v", a.RuntimeStatus())
		}
		return nil
	}

	_ = a.run(ctx, func(context.Context, *im.IncomingMessage) error { return nil }, connect, wait)

	if calls != 3 {
		t.Fatalf("expected 3 connect attempts (2 kicks + recovery), got %d", calls)
	}
	if len(waited) != 2 || waited[0] != time.Second || waited[1] != 2*time.Second {
		t.Fatalf("expected exponential backoff [1s 2s], got %v", waited)
	}
	for i, id := range seenDeviceIDs {
		if id != "" {
			t.Fatalf("expected empty DeviceID so wire generates fresh random ID (call %d got %q)", i, id)
		}
	}
	if _, ok := a.getCachedProfile("u1"); ok {
		t.Fatal("expected profile cache invalidated on reconnect")
	}
	if _, _, _, ok := a.cardProfile.get(); ok {
		t.Fatal("expected cardProfile cache invalidated on reconnect")
	}
	if _, ok := a.scopeDocs.get("/v1/bot/groups/g1/md"); ok {
		t.Fatal("expected scopeDocs cache invalidated on reconnect")
	}
	select {
	case <-reconnectCh:
	default:
		t.Fatal("expected reconnect sync signal to fire")
	}
	if a.RuntimeDiagnostics().ReconnectCount != 2 {
		t.Fatalf("expected 2 reconnects recorded, got %d", a.RuntimeDiagnostics().ReconnectCount)
	}

	events, err := im.ListChannelRuntimeEvents(context.Background(), db, 7, "ch-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	// Expect: kicked, recovered, kicked, recovered (in reverse chronological order)
	if len(events) != 4 {
		t.Fatalf("expected 4 persisted runtime events, got %d: %+v", len(events), events)
	}
	if events[0].EventType != im.RuntimeEventRecovered || events[0].DowntimeSeconds < 1 {
		t.Fatalf("expected latest event to be recovered with downtime >= 1, got %+v", events[0])
	}
	if events[1].EventType != im.RuntimeEventKicked || events[1].ReasonCode != "server_disconnect_12" {
		t.Fatalf("expected kicked event, got %+v", events[1])
	}
}

func TestKickStopsWhenAutoRecoverDisabled(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"robot_id":"bot-1","im_token":"tok","ws_url":"wss://im.deepminer.com.cn/ws"}`))
	}))
	defer srv.Close()

	a := &Adapter{
		uid: "bot-1",
		api: &apiClient{http: srv.Client(), base: srv.URL},
		recoveryPolicy: func(context.Context) im.OctoRecoveryPolicy {
			return im.OctoRecoveryPolicy{AutoRecoverOnKick: false, KickRecoverInterval: 15 * time.Second}
		},
	}
	calls := 0
	err := a.run(
		context.Background(),
		func(context.Context, *im.IncomingMessage) error { return nil },
		func(_ context.Context, _ wire.Credentials,
			_ func(context.Context, *wire.Message) error, onReady ...func(),
		) error {
			calls++
			onReady[0]()
			return &wire.DisconnectError{Reason: 12}
		},
		func(context.Context, time.Duration) error {
			t.Fatal("wait should not be called when auto recover is disabled")
			return nil
		},
	)
	if err == nil || calls != 1 || a.RuntimeStatus().State != "stopped" {
		t.Fatalf("expected stop after 1 kick, got calls=%d err=%v status=%+v", calls, err, a.RuntimeStatus())
	}
}

func TestOctoRunnerKickDisconnectSteppedBackoff(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"robot_id":"bot-synth","im_token":"tok","ws_url":"wss://im.example.invalid/ws"}`))
	}))
	defer srv.Close()

	a := &Adapter{
		uid:       "bot-synth",
		channelID: "ch-synth",
		api:       &apiClient{http: srv.Client(), base: srv.URL},
		recoveryPolicy: func(context.Context) im.OctoRecoveryPolicy {
			return im.OctoRecoveryPolicy{AutoRecoverOnKick: true, KickRecoverInterval: 15 * time.Second}
		},
	}

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	var calls int
	var waited []time.Duration
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Phase 1: 7 consecutive rapid kicks (uptime < 30s) -> 1s, 2s, 4s, 8s, 16s, 30s, 30s.
	// Phase 2 (call 8): healthy online connection >= 30s resets counter -> next kick waits 1s.
	// Phase 3 (calls 9..11): rapid kicks again -> 1s, 2s, 4s.
	connect := func(_ context.Context, _ wire.Credentials,
		_ func(context.Context, *wire.Message) error, onReady ...func(),
	) error {
		calls++
		onReady[0]()
		switch {
		case calls <= 7:
			now = now.Add(5 * time.Second)
			return &wire.DisconnectError{Reason: 12}
		case calls == 8:
			now = now.Add(35 * time.Second)
			return &wire.DisconnectError{Reason: 12}
		case calls <= 11:
			now = now.Add(5 * time.Second)
			return &wire.DisconnectError{Reason: 12}
		default:
			cancel()
			return context.Canceled
		}
	}
	wait := func(_ context.Context, d time.Duration) error {
		waited = append(waited, d)
		now = now.Add(d)
		return nil
	}

	_ = a.runWithClock(ctx, func(context.Context, *im.IncomingMessage) error { return nil }, connect, wait, nowFn)

	want := []time.Duration{
		1 * time.Second,  // rapid kick 1
		2 * time.Second,  // rapid kick 2
		4 * time.Second,  // rapid kick 3
		8 * time.Second,  // rapid kick 4
		16 * time.Second, // rapid kick 5
		30 * time.Second, // rapid kick 6 (capped at 30s)
		30 * time.Second, // rapid kick 7 (capped at 30s)
		1 * time.Second,  // kick after >=30s healthy session (counter reset)
		2 * time.Second,  // rapid kick 2 after reset
		4 * time.Second,  // rapid kick 3 after reset
		8 * time.Second,  // rapid kick 4 after reset
	}
	if len(waited) != len(want) {
		t.Fatalf("got %d waits (%v), want %d (%v)", len(waited), waited, len(want), want)
	}
	for i := range want {
		if waited[i] != want[i] {
			t.Fatalf("waited[%d] = %v, want %v (all=%v)", i, waited[i], want[i], waited)
		}
	}
}

type guardStubAdapter struct{}

func (*guardStubAdapter) Platform() im.Platform             { return Platform }
func (*guardStubAdapter) VerifyCallback(*gin.Context) error { return nil }
func (*guardStubAdapter) ParseCallback(*gin.Context) (*im.IncomingMessage, error) {
	return nil, nil
}

func (*guardStubAdapter) SendReply(context.Context, *im.IncomingMessage, *im.ReplyMessage) error {
	return nil
}
func (*guardStubAdapter) HandleURLVerification(*gin.Context) bool { return false }

func TestOctoChannelSameAccountBotGuard(t *testing.T) {
	t.Parallel()
	mkChannel := func(id, accountID, botUID string) *im.IMChannel {
		return &im.IMChannel{
			ID:          id,
			TenantID:    1,
			AgentID:     "agent-synth",
			Platform:    string(Platform),
			Enabled:     true,
			Mode:        "websocket",
			OutputMode:  "full",
			SessionMode: string(im.SessionModeUser),
			Credentials: im.Credentials(`{"account_id":"` + accountID + `","bot_uid":"` + botUID + `","token":"tok"}`),
		}
	}

	t.Run("in-process single-instance blocks second channel and releases cleanly", func(t *testing.T) {
		svc := im.NewService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		t.Cleanup(svc.Stop)

		var starts, stops atomic.Int32
		svc.RegisterAdapterFactory(string(Platform), func(
			context.Context, *im.IMChannel, func(context.Context, *im.IncomingMessage) error,
		) (im.Adapter, context.CancelFunc, error) {
			starts.Add(1)
			var once sync.Once
			return &guardStubAdapter{}, func() { once.Do(func() { stops.Add(1) }) }, nil
		})

		ch1 := mkChannel("ch-octo-1", "acct-1", "bot-1")
		ch2 := mkChannel("ch-octo-2", "acct-1", "bot-1")
		chOther := mkChannel("ch-octo-3", "acct-1", "bot-2")

		if err := svc.StartChannel(ch1); err != nil {
			t.Fatalf("start ch1: %v", err)
		}
		if err := svc.StartChannel(ch2); err == nil {
			t.Fatal("expected second channel sharing (account_id, bot_uid) to be blocked")
		}
		if _, _, active := svc.GetChannelAdapter(ch2.ID); active {
			t.Fatal("ch2 must not hold an active adapter while ch1 owns (account_id, bot_uid)")
		}
		// Distinct bot_uid on the same account_id must still start.
		if err := svc.StartChannel(chOther); err != nil {
			t.Fatalf("start chOther with distinct bot_uid: %v", err)
		}
		// Reconnecting/reloading ch1 itself must never self-block.
		if err := svc.StartChannel(ch1); err != nil {
			t.Fatalf("restart ch1: %v", err)
		}
		if starts.Load() != 3 || stops.Load() != 1 {
			t.Fatalf("unexpected starts/stops after restart: starts=%d stops=%d", starts.Load(), stops.Load())
		}

		// Stopping ch1 releases the guard so ch2 can now start.
		svc.StopChannel(ch1.ID)
		if err := svc.StartChannel(ch2); err != nil {
			t.Fatalf("start ch2 after ch1 stopped: %v", err)
		}
		if _, _, active := svc.GetChannelAdapter(ch2.ID); !active {
			t.Fatal("ch2 should be active after ch1 stopped")
		}
	})

	t.Run("multi-instance redis leader guard blocks competing channel and releases on stop", func(t *testing.T) {
		mr := miniredis.RunT(t)
		r1 := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		r2 := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = r1.Close(); _ = r2.Close() })

		svc1 := im.NewService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, r1, nil, nil, nil, nil)
		svc2 := im.NewService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, r2, nil, nil, nil, nil)
		t.Cleanup(svc1.Stop)
		t.Cleanup(svc2.Stop)

		var starts1, starts2 atomic.Int32
		svc1.RegisterAdapterFactory(string(Platform), func(
			context.Context, *im.IMChannel, func(context.Context, *im.IncomingMessage) error,
		) (im.Adapter, context.CancelFunc, error) {
			starts1.Add(1)
			return &guardStubAdapter{}, func() {}, nil
		})
		svc2.RegisterAdapterFactory(string(Platform), func(
			context.Context, *im.IMChannel, func(context.Context, *im.IncomingMessage) error,
		) (im.Adapter, context.CancelFunc, error) {
			starts2.Add(1)
			return &guardStubAdapter{}, func() {}, nil
		})

		ch1 := mkChannel("ch-octo-r1", "acct-r", "bot-r")
		ch2 := mkChannel("ch-octo-r2", "acct-r", "bot-r")

		if err := svc1.StartChannel(ch1); err != nil {
			t.Fatalf("svc1 start ch1: %v", err)
		}
		if _, _, active := svc1.GetChannelAdapter(ch1.ID); !active || starts1.Load() != 1 {
			t.Fatalf("expected svc1 ch1 active, active=%v starts=%d", active, starts1.Load())
		}

		// svc2 trying to start ch2 (different channel ID, same account_id + bot_uid) must NOT start an adapter
		// and must NOT retain im:ws:leader:<ch2.ID>.
		if err := svc2.StartChannel(ch2); err != nil {
			t.Fatalf("svc2 start ch2 returned unexpected error: %v", err)
		}
		if _, _, active := svc2.GetChannelAdapter(ch2.ID); active || starts2.Load() != 0 {
			t.Fatalf("svc2 ch2 must stay inactive while ch1 holds bot lock, active=%v starts=%d", active, starts2.Load())
		}
		if mr.Exists(im.RedisKeyLeader + ch2.ID) {
			t.Fatal("svc2 must release per-channel ws leader lock when bot lock is held elsewhere")
		}

		// Once svc1 stops ch1, svc2 can take over ch2 immediately.
		svc1.StopChannel(ch1.ID)
		if err := svc2.StartChannel(ch2); err != nil {
			t.Fatalf("svc2 start ch2 after ch1 stopped: %v", err)
		}
		if _, _, active := svc2.GetChannelAdapter(ch2.ID); !active || starts2.Load() != 1 {
			t.Fatalf("expected svc2 ch2 active after ch1 stop, active=%v starts=%d", active, starts2.Load())
		}
	})
}
