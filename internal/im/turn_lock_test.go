package im

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestIMSessionTurnLockRejectsBusyWithoutBlockingOtherSessions(t *testing.T) {
	for _, mode := range []string{"local", "redis"} {
		t.Run(mode, func(t *testing.T) {
			service := &Service{}
			if mode == "redis" {
				server := miniredis.RunT(t)
				service.redis = redis.NewClient(&redis.Options{Addr: server.Addr()})
				defer func() { _ = service.redis.Close() }()
			}
			session := &types.Session{ID: "one", TenantID: 7}
			entered := make(chan struct{})
			release := make(chan struct{})
			firstDone := make(chan error, 1)
			go func() {
				firstDone <- service.withIMSessionTurnLock(context.Background(), session, func(context.Context) error {
					close(entered)
					<-release
					return nil
				})
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("first turn did not start")
			}
			other := &types.Session{ID: "two", TenantID: 7}
			require.NoError(
				t,
				service.withIMSessionTurnLock(context.Background(), other, func(context.Context) error { return nil }),
			)
			err := service.withIMSessionTurnLock(context.Background(), session, func(context.Context) error {
				t.Error("overlapping turns entered the same session")
				return nil
			})
			require.ErrorIs(t, err, redislock.ErrLockBusy)
			close(release)
			require.NoError(t, <-firstDone)
			require.NoError(
				t,
				service.withIMSessionTurnLock(
					context.Background(),
					session,
					func(context.Context) error { return nil },
				),
			)
			if mode == "local" {
				service.localTurnLocks.mu.Lock()
				remaining := len(service.localTurnLocks.entries)
				service.localTurnLocks.mu.Unlock()
				require.Zero(t, remaining)
			}
		})
	}
}

func TestIMLocalTurnLockHonorsAlreadyCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var locks imTurnLocks
	err := locks.withLock(ctx, "session", func(context.Context) error {
		return errors.New("canceled turn entered")
	})
	require.ErrorIs(t, err, context.Canceled)
}

func TestIMDrainDoesNotSkipQuiescenceWithoutExplicitTurn(t *testing.T) {
	for _, stripTurn := range []bool{false, true} {
		t.Run(map[bool]string{false: "nil-turn", true: "stripped-grant"}[stripTurn], func(t *testing.T) {
			service := &Service{}
			session := &types.Session{ID: "project", TenantID: 7}
			grant := types.IMSandboxGrant{
				SessionID: session.ID, TenantID: session.TenantID, ConfigID: "cfg",
				Revalidate: func(context.Context) error { return nil },
			}
			ctx := types.WithIMSandboxGrant(context.Background(), grant)
			stopped := make(chan struct{}, 1)
			err := service.runLockedIMTurn(ctx, session, func(locked context.Context, turn *context.Context) {
				current, ok := types.IMSandboxGrantFromContext(locked)
				if !ok {
					t.Error("locked context lost its sandbox grant")
					return
				}
				track, done, beginErr := current.TurnBarrier.BeginProjectWrite()
				if beginErr != nil {
					t.Error(beginErr)
					return
				}
				track("container", func(context.Context) error {
					stopped <- struct{}{}
					return nil
				})
				done()
				if stripTurn {
					*turn = types.WithoutIMSandboxExecution(locked)
				}
			})
			require.NoError(t, err)
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("lock release skipped quiescence when the callback left no explicit turn")
			}
			require.Eventually(t, func() bool { return service.sandboxDrains.Load() == 0 }, 5*time.Second, 10*time.Millisecond)
			_, _, beginErr := grant.TurnBarrier.Begin()
			require.Error(t, beginErr, "released lock left the barrier open")
		})
	}
}

type busyTurnAdapter struct {
	Adapter
	replies  []*ReplyMessage
	finished int
}

func (a *busyTurnAdapter) SendReply(_ context.Context, _ *IncomingMessage, reply *ReplyMessage) error {
	a.replies = append(a.replies, reply)
	return nil
}

func (a *busyTurnAdapter) ExecutionFinished(context.Context, *IncomingMessage) {
	a.finished++
}

func TestIMBusyTurnRespondsAndFinishesInboxWithoutEnteringWorker(t *testing.T) {
	s := &Service{}
	session := &types.Session{ID: "one", TenantID: 7}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.withIMSessionTurnLock(context.Background(), session, func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	adapter := &busyTurnAdapter{}
	ctx, cancel := context.WithCancel(context.Background())
	s.executeQARequest(&qaRequest{
		ctx: ctx, cancel: cancel, adapter: adapter, session: session,
		msg: &IncomingMessage{MessageID: "busy"}, channel: &IMChannel{Platform: "octo"},
		scope: &ExecutionScope{AllowFileDelivery: true},
	})
	require.Len(t, adapter.replies, 1)
	require.Contains(t, adapter.replies[0].Content, "已有任务")
	require.True(t, adapter.replies[0].IsFinal)
	require.Equal(t, 1, adapter.finished)
	close(release)
	require.NoError(t, <-done)
}

func TestIMBusyTurnWithTrackedOctoTaskDeliversNoticeBeforeReleasingLease(t *testing.T) {
	t.Run("busy turn delivers notice while lease is active", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "追问进度")
		f.send(t, msg)
		req := dequeueBridgeRequest(t, f)
		require.NotNil(t, req.octoBinding)
		req.scope = &ExecutionScope{AllowFileDelivery: true}

		entered, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- f.service.withIMSessionTurnLock(context.Background(), req.session, func(context.Context) error {
				close(entered)
				<-release
				return nil
			})
		}()
		<-entered

		f.service.executeQARequest(req)
		close(release)
		require.NoError(t, <-done)

		reply := f.reply(t, msg)
		require.Contains(t, reply, "当前会话已有任务正在处理")
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		require.Equal(t, octoTaskStateFailed, ref.State)
		require.Equal(t, "turn_lock_busy", ref.BlockedReason)
		require.Empty(t, ref.LeaseOwner)
		require.Nil(t, ref.LeaseExpiresAt)
		require.NotNil(t, ref.QuiescentAt)
	})

	t.Run("stopped task still blocks busy notice via octoTaskGate", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "被停止的追问")
		f.send(t, msg)
		req := dequeueBridgeRequest(t, f)
		require.NotNil(t, req.octoBinding)
		req.scope = &ExecutionScope{AllowFileDelivery: true}

		ref := octoTaskRefBySource(t, f, msg.MessageID)
		now := time.Now().UTC()
		require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
			Updates(map[string]any{
				"state":             octoTaskStateStopping,
				"stop_requested_at": now,
				"updated_at":        now,
			}).Error)

		entered, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- f.service.withIMSessionTurnLock(context.Background(), req.session, func(context.Context) error {
				close(entered)
				<-release
				return nil
			})
		}()
		<-entered

		f.service.executeQARequest(req)
		close(release)
		require.NoError(t, <-done)

		f.adapter.mu.Lock()
		replies := append([]string(nil), f.adapter.replies[msg.MessageID]...)
		f.adapter.mu.Unlock()
		require.Empty(t, replies, "a stopped task must not emit a busy notice")
	})

	t.Run("non-busy lock error records turn_lock_unavailable", func(t *testing.T) {
		f := newBridgeFixture(t)
		server := miniredis.RunT(t)
		f.service.redis = redis.NewClient(&redis.Options{Addr: server.Addr()})
		defer func() { _ = f.service.redis.Close() }()

		msg := f.input(t, "owner", "group", "锁后端异常")
		f.send(t, msg)
		req := dequeueBridgeRequest(t, f)
		require.NotNil(t, req.octoBinding)
		req.scope = &ExecutionScope{AllowFileDelivery: true}
		server.Close()

		f.service.executeQARequest(req)

		reply := f.reply(t, msg)
		require.Contains(t, reply, "本次处理未能安全开始")
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		require.Equal(t, octoTaskStateFailed, ref.State)
		require.Equal(t, "turn_lock_unavailable", ref.BlockedReason)
		require.Empty(t, ref.LeaseOwner)
	})
}

func failingDrainTurn(ctx context.Context, session *types.Session, stop func(context.Context) error) context.Context {
	turn := types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{SessionID: session.ID, TenantID: session.TenantID, ConfigID: "cfg", AllowShell: true, Revalidate: func(context.Context) error { return nil }})
	grant, _ := types.IMSandboxGrantFromContext(turn)
	track, done, _ := grant.TurnBarrier.Begin()
	track("test", stop)
	done()
	return turn
}

func TestIMDrainLeavesQueueAvailableAndRetainsSession(t *testing.T) {
	s := &Service{stopCh: make(chan struct{})}
	server := miniredis.RunT(t)
	s.redis = redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = s.redis.Close() }()
	ctx := t.Context()
	session := &types.Session{ID: "blocked", TenantID: 7}
	blocked := make(chan struct{}, 1)
	recovered := make(chan struct{})
	other := make(chan struct{})
	q := newQAQueue(1, 3, 2, 1, func(req *qaRequest) {
		if req.session == nil {
			close(other)
			return
		}
		err := s.runLockedIMTurn(ctx, session, func(locked context.Context, turn *context.Context) {
			*turn = failingDrainTurn(locked, session, func(context.Context) error {
				select {
				case <-recovered:
					return nil
				default:
					select {
					case blocked <- struct{}{}:
					default:
					}
					return errors.New("stop unavailable")
				}
			})
		})
		if err != nil {
			t.Errorf("run turn: %v", err)
		}
	}, nil)
	q.Start(s.stopCh)
	defer q.Stop()
	defer close(s.stopCh)
	for _, item := range []*types.Session{session, nil} {
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		_, err := q.Enqueue(&qaRequest{ctx: reqCtx, cancel: cancel, msg: &IncomingMessage{UserID: "user"}, session: item, userKey: "user"})
		require.NoError(t, err)
	}
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("stop not attempted")
	}
	select {
	case <-other:
	case <-time.After(3 * time.Second):
		t.Fatal("worker blocked by shutdown retry")
	}
	require.Eventually(t, func() bool { return server.Exists(imTurnKey(session) + ":drain") }, 2*time.Second, 10*time.Millisecond)
	second := &Service{redis: s.redis}
	require.ErrorIs(t, second.withIMSessionTurnLock(ctx, session, func(context.Context) error { return nil }), redislock.ErrLockBusy)
	close(recovered)
	require.Eventually(t, func() bool { return s.sandboxDrains.Load() == 0 }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, second.withIMSessionTurnLock(ctx, session, func(context.Context) error { return nil }))
}

func TestIMDrainShutdownKeepsQuarantine(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	s := &Service{redis: client, stopCh: make(chan struct{})}
	session := &types.Session{ID: "pending", TenantID: 7}
	ctx := t.Context()
	require.NoError(t, s.runLockedIMTurn(ctx, session, func(locked context.Context, turn *context.Context) {
		*turn = failingDrainTurn(locked, session, func(context.Context) error { return errors.New("stop unavailable") })
	}))
	close(s.stopCh)
	require.Eventually(t, func() bool { return s.sandboxDrains.Load() == 0 }, 3*time.Second, 10*time.Millisecond)
	server.FastForward(time.Hour)
	second := &Service{redis: client}
	require.ErrorIs(t, second.withIMSessionTurnLock(ctx, session, func(context.Context) error { return nil }), redislock.ErrLockBusy)
}

type drainMarkerOutage struct {
	gateAcquisitionFailure
	failed atomic.Bool
	key    string
}

func (h *drainMarkerOutage) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if (cmd.Name() == "set" || cmd.Name() == "setnx") && cmd.Args()[1] == h.key && h.failed.CompareAndSwap(false, true) {
			return errors.New("marker store offline")
		}
		return next(ctx, cmd)
	}
}

func TestIMDrainShutdownRetainsOriginalLeaseUntilMarkerConfirmed(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	s := &Service{redis: client, stopCh: make(chan struct{})}
	session := &types.Session{ID: "outage", TenantID: 7}
	ctx := t.Context()
	key := imTurnKey(session)
	hook := &drainMarkerOutage{key: key + ":drain"}
	client.AddHook(hook)
	require.NoError(t, s.runLockedIMTurn(ctx, session, func(locked context.Context, turn *context.Context) {
		*turn = failingDrainTurn(locked, session, func(context.Context) error { return errors.New("unconfirmed") })
	}))
	require.Eventually(t, hook.failed.Load, time.Second, 5*time.Millisecond)
	close(s.stopCh)
	second := &Service{redis: client}
	try := func() error {
		return second.withIMSessionTurnLock(ctx, session, func(context.Context) error { return nil })
	}
	require.ErrorIs(t, try(), redislock.ErrLockBusy)
	require.Eventually(t, func() bool { return s.sandboxDrains.Load() == 0 }, 5*time.Second, 10*time.Millisecond)
	require.True(t, server.Exists(key+":drain"))
	require.ErrorIs(t, try(), redislock.ErrLockBusy)
}
