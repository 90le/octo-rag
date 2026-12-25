package im

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type gateCountingTool struct {
	calls atomic.Int64
}

func (*gateCountingTool) Name() string        { return "gate_counting_tool" }
func (*gateCountingTool) Description() string { return "counts gated executions" }
func (*gateCountingTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

func (t *gateCountingTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	t.calls.Add(1)
	return &types.ToolResult{Success: true, Output: "ok"}, nil
}

func startBlockedOctoTask(t *testing.T, f *bridgeFixture, text string) (*IncomingMessage, *qaRequest, *bridgeCall, <-chan struct{}) {
	t.Helper()
	msg := f.input(t, "owner", "group", text)
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	require.NotNil(t, req.octoBinding)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.service.executeQARequest(req)
	}()
	var call *bridgeCall
	select {
	case call = <-f.sessions.calls:
	case <-time.After(5 * time.Second):
		t.Fatal("tracked worker did not reach the blocked tool")
	}
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	require.Eventually(t, func() bool {
		return octoTaskRefByID(t, f, ref.TaskID).State == octoTaskStateRunning
	}, 5*time.Second, 10*time.Millisecond)
	return msg, req, call, done
}

func TestOctoTaskGateBlocksToolsDeliveryAndRecoversAfterTransientDBError(t *testing.T) {
	f := newBridgeFixture(t)
	f.sessions.calls = make(chan *bridgeCall, 8)
	msg, req, call, done := startBlockedOctoTask(t, f, "闸门保护任务")
	ref := octoTaskRefBySource(t, f, msg.MessageID)

	registry := agenttools.NewToolRegistry()
	tool := &gateCountingTool{}
	registry.RegisterTool(tool)
	result, err := registry.ExecuteTool(call.ctx, tool.Name(), json.RawMessage(`{}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.EqualValues(t, 1, tool.calls.Load())
	wrongLease := *req.octoBinding
	wrongLease.octoLeaseToken++
	require.ErrorIs(t, f.service.octoTaskGate(call.ctx, &wrongLease), ErrScopeDenied,
		"a stale or mismatched lease token must be denied before side effects")

	probe := *msg
	probe.MessageID = "octo:bot:gate-probe"
	require.NoError(t, sendIMFinalReply(call.ctx, f.adapter, &probe, &ReplyMessage{Content: "active probe", IsFinal: true}))
	require.NotEmpty(t, f.adapter.replies[probe.MessageID])

	var injected atomic.Bool
	injectedErr := errors.New("injected octo_task_refs query error")
	require.NoError(t, f.service.db.Callback().Query().Before("gorm:query").Register("test_octo_gate_query", func(tx *gorm.DB) {
		if injected.Load() && tx.Statement != nil && tx.Statement.Table == "octo_task_refs" {
			_ = tx.AddError(injectedErr)
		}
	}))
	injected.Store(true)
	_, err = registry.ExecuteTool(call.ctx, tool.Name(), json.RawMessage(`{}`))
	require.Error(t, err, "database errors must fail closed before a tool side effect")
	require.EqualValues(t, 1, tool.calls.Load())
	require.Error(t, authorizeIMPlatformWrite(call.ctx))
	injected.Store(false)
	_, err = registry.ExecuteTool(call.ctx, tool.Name(), json.RawMessage(`{}`))
	require.NoError(t, err, "a transient database error must not permanently disable the task")
	require.EqualValues(t, 2, tool.calls.Load())

	accepted, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope,
		DefaultOctoTeamPolicy(), octoTaskControlInput{
			RequestMessageID: "octo:bot:gate-stop", TaskID: ref.TaskID,
			SourceKind: octoSourceExplicit, Action: octoActionStop, ExpectedVersion: 0,
		})
	require.NoError(t, err)
	require.True(t, accepted.Accepted)
	require.ErrorIs(t, authorizeOctoTaskSideEffect(WithOctoTaskProgressTerminalWrite(call.ctx)), ErrScopeDenied,
		"a stop barrier must win over the fixed terminal progress-card write")
	require.ErrorIs(t, authorizeOctoTaskSideEffect(WithOctoTaskConfirmationAuxiliaryWrite(call.ctx)), ErrScopeDenied,
		"a stop barrier must win over the auxiliary confirmation-card write")
	require.NoError(t, authorizeOctoTaskSideEffect(WithOctoTaskProgressStoppedWrite(call.ctx)),
		"only the fixed stopped-state progress card may close behind a durable stop barrier")

	_, err = registry.ExecuteTool(call.ctx, tool.Name(), json.RawMessage(`{}`))
	require.Error(t, err, "the durable stop barrier must block the old worker before its next tool")
	require.EqualValues(t, 2, tool.calls.Load())
	require.ErrorIs(t, authorizeOctoTaskSideEffect(call.ctx), ErrScopeDenied)
	require.Error(t, authorizeIMPlatformWrite(call.ctx))
	afterStop := *msg
	afterStop.MessageID = "octo:bot:gate-after-stop"
	require.Error(t, sendIMFinalReply(call.ctx, f.adapter, &afterStop, &ReplyMessage{Content: "must not send", IsFinal: true}))
	f.adapter.mu.Lock()
	require.Empty(t, f.adapter.replies[afterStop.MessageID])
	f.adapter.mu.Unlock()

	close(call.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stopped worker did not finish")
	}
	require.Eventually(t, func() bool {
		ref := octoTaskRefByID(t, f, ref.TaskID)
		return ref.State == octoTaskStateStopped && ref.IsolationReleasedAt != nil
	}, 5*time.Second, 10*time.Millisecond)
}

func TestOctoTerminalCardGateRequiresCompletedGenerationWithoutStop(t *testing.T) {
	f := newBridgeFixture(t)
	f.sessions.calls = make(chan *bridgeCall, 8)
	msg, req, call, done := startBlockedOctoTask(t, f, "终态卡片范围栅栏")
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(call.release) }) }
	t.Cleanup(release)
	require.NoError(t, authorizeOctoTaskSideEffect(WithOctoTaskConfirmationAuxiliaryWrite(call.ctx)),
		"the narrow auxiliary marker must keep the normal active-task gate")
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("tracked worker did not complete")
	}
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	completed := octoTaskRefByID(t, f, ref.TaskID)
	require.Equal(t, octoTaskStateCompleted, completed.State)
	require.Nil(t, completed.StopRequestedAt)

	gateCtx := withOctoTaskControlContext(context.Background(), f.service, req.octoBinding)
	require.ErrorIs(t, authorizeOctoTaskSideEffect(gateCtx), ErrScopeDenied,
		"ordinary writes remain fenced after execution completes")
	require.NoError(t, authorizeOctoTaskSideEffect(WithOctoTaskProgressTerminalWrite(gateCtx)))
	require.NoError(t, authorizeOctoTaskSideEffect(WithOctoTaskConfirmationAuxiliaryWrite(gateCtx)))

	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			7, "channel", "bot", ref.TaskID).
		Update("lease_token", completed.LeaseToken+1).Error)
	require.ErrorIs(t, authorizeOctoTaskSideEffect(WithOctoTaskProgressTerminalWrite(gateCtx)), ErrScopeDenied,
		"a stale execution generation must not write the completed card")
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			7, "channel", "bot", ref.TaskID).
		Updates(map[string]any{
			"lease_token": completed.LeaseToken, "state": octoTaskStateStopping,
			"stop_requested_at": time.Now().UTC(),
		}).Error)
	require.ErrorIs(t, authorizeOctoTaskSideEffect(WithOctoTaskConfirmationAuxiliaryWrite(gateCtx)), ErrScopeDenied)
}

func TestOctoTaskRuntimeDatabaseErrorsFailClosedAndRecover(t *testing.T) {
	errInjected := errors.New("injected octo task database error")
	install := func(f *bridgeFixture, failQuery, failUpdate *atomic.Bool) {
		require.NoError(t, f.service.db.Callback().Query().Before("gorm:query").Register("test_runtime_query_fail", func(tx *gorm.DB) {
			if failQuery.Load() && tx.Statement != nil && tx.Statement.Table == "octo_task_refs" {
				_ = tx.AddError(errInjected)
			}
		}))
		require.NoError(t, f.service.db.Callback().Update().Before("gorm:update").Register("test_runtime_update_fail", func(tx *gorm.DB) {
			if failUpdate.Load() && tx.Statement != nil && tx.Statement.Table == "octo_task_refs" {
				_ = tx.AddError(errInjected)
			}
		}))
	}
	startWorker := func(f *bridgeFixture, text string, runCtx *atomic.Value, started chan struct{}) (*IncomingMessage, *qaRequest, <-chan struct{}) {
		f.service.octoTaskLeaseTTL = 220 * time.Millisecond
		f.service.octoHeartbeatTTL = 25 * time.Millisecond
		f.sessions.run = func(ctx context.Context, _ *types.QARequest, _ *event.EventBus) error {
			runCtx.Store(ctx)
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}
		msg := f.input(t, "owner", "group", text)
		f.send(t, msg)
		req := dequeueBridgeRequest(t, f)
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.service.executeQARequest(req)
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not start")
		}
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		require.Eventually(t, func() bool {
			return octoTaskRefByID(t, f, ref.TaskID).State == octoTaskStateRunning
		}, 5*time.Second, 10*time.Millisecond)
		return msg, req, done
	}

	t.Run("transient heartbeat and poll errors recover", func(t *testing.T) {
		f := newBridgeFixture(t)
		var failQuery, failUpdate atomic.Bool
		install(f, &failQuery, &failUpdate)
		started := make(chan struct{})
		var runCtx atomic.Value
		msg, req, done := startWorker(f, "瞬时数据库错误恢复任务", &runCtx, started)
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		initialExpiry := octoTaskRefByID(t, f, ref.TaskID).LeaseExpiresAt
		require.NotNil(t, initialExpiry)
		failQuery.Store(true)
		failUpdate.Store(true)
		time.Sleep(80 * time.Millisecond)
		ctx, _ := runCtx.Load().(context.Context)
		require.NotNil(t, ctx)
		require.Error(t, authorizeOctoTaskSideEffect(ctx), "a tool/delivery gate must reject while the database cannot prove authority")
		failQuery.Store(false)
		failUpdate.Store(false)
		require.Eventually(t, func() bool {
			current := octoTaskRefByID(t, f, ref.TaskID)
			return current.LeaseExpiresAt != nil && current.LeaseExpiresAt.After(*initialExpiry)
		}, 2*time.Second, 10*time.Millisecond, "heartbeat must resume after a transient database error")
		require.NoError(t, ctx.Err())
		require.NoError(t, authorizeOctoTaskSideEffect(ctx))

		// The stop poller must also survive the earlier query failure: a later
		// durable stop still reaches and cancels the live worker promptly.
		accepted, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope,
			DefaultOctoTeamPolicy(), octoTaskControlInput{
				RequestMessageID: "octo:bot:poll-recover-stop", TaskID: ref.TaskID,
				SourceKind: octoSourceExplicit, Action: octoActionStop, ExpectedVersion: 0,
			})
		require.NoError(t, err)
		require.True(t, accepted.Accepted)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("stop poller exited permanently after a transient database error")
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not stop")
		}
	})

	t.Run("persistent errors beyond lease TTL cancel the worker", func(t *testing.T) {
		f := newBridgeFixture(t)
		var failQuery, failUpdate atomic.Bool
		install(f, &failQuery, &failUpdate)
		started := make(chan struct{})
		var runCtx atomic.Value
		msg, _, done := startWorker(f, "持续数据库错误取消任务", &runCtx, started)
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		failQuery.Store(true)
		failUpdate.Store(true)
		ctx, _ := runCtx.Load().(context.Context)
		require.NotNil(t, ctx)
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("worker was not cancelled after database errors persisted beyond the lease TTL")
		}
		require.Error(t, authorizeOctoTaskSideEffect(context.WithoutCancel(ctx)))
		failQuery.Store(false)
		failUpdate.Store(false)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled worker did not exit")
		}
		require.NoError(t, f.service.RecoverOctoTaskControls(context.Background()))
		state := octoTaskRefByID(t, f, ref.TaskID).State
		require.Contains(t, []string{octoTaskStateFailed, octoTaskStateInterrupted}, state,
			"authority loss without a durable stop barrier must not be recorded as stopped")
	})
}

func TestOctoLeaseTouchDoesNotResurrectExpiredLease(t *testing.T) {
	f := newBridgeFixture(t)
	f.sessions.calls = make(chan *bridgeCall, 8)
	msg, req, call, done := startBlockedOctoTask(t, f, "过期租约禁止复活")
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	require.NotNil(t, ref.ExecutionStartedAt, "execution start must be explicitly persisted")
	past := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
		Update("lease_expires_at", past).Error)
	renewed, err := f.service.touchOctoTaskLease(context.Background(), req.octoBinding)
	require.NoError(t, err)
	require.False(t, renewed, "heartbeat must not extend an already expired lease")
	after := octoTaskRefByID(t, f, ref.TaskID)
	require.True(t, after.LeaseExpiresAt == nil || !after.LeaseExpiresAt.After(time.Now()))
	close(call.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not exit after lease loss")
	}
}

func TestOctoQueuedRejectTimeoutCancelAndGlobalGateDiscardSettle(t *testing.T) {
	t.Run("enqueue rejection leaves no ghost queued task", func(t *testing.T) {
		f := newBridgeFixture(t)
		f.service.qaQueue.maxSize = 0
		msg := f.input(t, "owner", "group", "排队拒绝任务")
		f.send(t, msg)
		require.Contains(t, f.reply(t, msg), "排队")
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		require.Equal(t, octoTaskStateFailed, ref.State)
		require.Equal(t, "enqueue_rejected", ref.BlockedReason)
		require.Empty(t, ref.LeaseOwner)
		require.NotNil(t, ref.QuiescentAt)
		require.NotNil(t, ref.IsolationReleasedAt)
	})

	for _, tc := range []struct {
		name, reason, state string
		timeout             bool
		cancel              bool
	}{
		{name: "queue timeout", reason: "timeout", state: octoTaskStateFailed, timeout: true},
		{name: "queued cancel", reason: "cancelled", state: octoTaskStateCancelled, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBridgeFixture(t)
			q := f.service.qaQueue
			msg := f.input(t, "owner", "group", tc.name)
			f.send(t, msg)
			q.mu.Lock()
			require.Len(t, q.queue, 1)
			if tc.timeout {
				q.queue[0].enqueuedAt = time.Now().Add(-2 * queueTimeout)
			}
			req := q.queue[0]
			q.mu.Unlock()
			if tc.cancel {
				req.cancel()
			}
			q.Stop()
			done := make(chan struct{})
			go func() {
				defer close(done)
				q.runWorker(0)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("queue worker did not discard the request")
			}
			ref := octoTaskRefBySource(t, f, msg.MessageID)
			require.Equal(t, tc.state, ref.State)
			require.Equal(t, tc.reason, ref.BlockedReason)
			require.Empty(t, ref.LeaseOwner)
			require.NotNil(t, ref.QuiescentAt)
			require.NotNil(t, ref.IsolationReleasedAt)
		})
	}

	t.Run("global gate wait keeps shared queue lease and cancels cleanly", func(t *testing.T) {
		f := newBridgeFixture(t)
		f.service.instanceID = "instance-a"
		f.service.octoHeartbeatTTL = 15 * time.Millisecond
		server := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = client.Close() })
		require.NoError(t, server.Set(RedisKeyGlobalGate, "1"))
		q := newQAQueue(1, 2, 3, 1, f.service.executeQARequest, client)
		f.service.qaQueue = q
		f.send(t, f.input(t, "owner", "group", "等待全局并发闸门"))
		q.mu.Lock()
		require.NotEmpty(t, q.queue)
		req := q.queue[0]
		q.mu.Unlock()
		ref := octoTaskRefBySource(t, f, req.msg.MessageID)
		firstExpiry := octoTaskRefByID(t, f, ref.TaskID).LeaseExpiresAt
		require.NotNil(t, firstExpiry)
		q.Stop()
		done := make(chan struct{})
		go func() {
			defer close(done)
			q.runWorker(0)
		}()
		require.Eventually(t, func() bool {
			current := octoTaskRefByID(t, f, ref.TaskID)
			return current.LeaseExpiresAt != nil && current.LeaseExpiresAt.After(*firstExpiry)
		}, 2*time.Second, 10*time.Millisecond, "dequeued request waiting for a global slot must renew its shared lease")
		require.NoError(t, f.service.RecoverOctoTaskControls(context.Background()))
		require.Equal(t, octoTaskStateQueued, octoTaskRefByID(t, f, ref.TaskID).State)
		req.cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("global gate wait was not cancelled")
		}
		settled := octoTaskRefByID(t, f, ref.TaskID)
		require.Equal(t, octoTaskStateCancelled, settled.State)
		require.Equal(t, "cancelled", settled.BlockedReason)
	})
}

func TestOctoCrossInstanceQueuedStopSuppressesTimeoutReply(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.instanceID = "instance-a"
	msg := f.input(t, "owner", "group", "跨实例停止排队任务")
	f.send(t, msg)
	q := f.service.qaQueue
	q.mu.Lock()
	require.Len(t, q.queue, 1)
	req := q.queue[0]
	req.enqueuedAt = time.Now().Add(-2 * queueTimeout)
	q.mu.Unlock()
	ref := octoTaskRefBySource(t, f, msg.MessageID)

	other := restartBridgeService(t, f)
	other.instanceID = "instance-b"
	accepted, err := other.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope,
		DefaultOctoTeamPolicy(), octoTaskControlInput{
			RequestMessageID: "octo:bot:cross-instance-queued-stop", TaskID: ref.TaskID,
			SourceKind: octoSourceExplicit, Action: octoActionStop, ExpectedVersion: 0,
		})
	require.NoError(t, err)
	require.True(t, accepted.Accepted)
	require.Equal(t, octoTaskStateStopping, octoTaskRefByID(t, f, ref.TaskID).State)

	q.Stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.runWorker(0)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("queue worker did not drain the stopped request")
	}
	f.adapter.mu.Lock()
	replies := append([]string(nil), f.adapter.replies[msg.MessageID]...)
	f.adapter.mu.Unlock()
	require.Empty(t, replies, "a task stopped by another instance must not send a timeout hint")
	settled := octoTaskRefByID(t, f, ref.TaskID)
	require.Equal(t, octoTaskStateStopped, settled.State)
	require.NotNil(t, settled.QuiescentAt)
	require.NotNil(t, settled.IsolationReleasedAt)
}

func TestOctoTaskPlanRevisionIsMonotonicAndRetriesWrites(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "计划修订单调任务")
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	ctx := context.Background()

	require.NoError(t, f.service.updateOctoTaskGroup(ctx, req.octoBinding, ref.TaskID, "group-a", 3))
	require.EqualValues(t, 3, octoTaskRefByID(t, f, ref.TaskID).PlanRevision)
	// Delayed reports from older coordinator turns must never regress revision.
	require.NoError(t, f.service.updateOctoTaskGroup(ctx, req.octoBinding, ref.TaskID, "", 2))
	require.EqualValues(t, 3, octoTaskRefByID(t, f, ref.TaskID).PlanRevision)
	require.NoError(t, f.service.updateOctoTaskGroup(ctx, req.octoBinding, ref.TaskID, "", 4))
	require.EqualValues(t, 4, octoTaskRefByID(t, f, ref.TaskID).PlanRevision)

	var transientFailures atomic.Int32
	transientFailures.Store(2)
	require.NoError(t, f.service.db.Callback().Update().Before("gorm:update").Register("test_plan_revision_transient", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "octo_task_refs" && transientFailures.Load() > 0 {
			transientFailures.Add(-1)
			_ = tx.AddError(errors.New("transient plan revision write failure"))
		}
	}))
	require.NoError(t, f.service.updateOctoTaskGroup(ctx, req.octoBinding, ref.TaskID, "", 5))
	require.EqualValues(t, 5, octoTaskRefByID(t, f, ref.TaskID).PlanRevision)
	require.EqualValues(t, 0, transientFailures.Load())

	var alwaysFail atomic.Bool
	alwaysFail.Store(true)
	require.NoError(t, f.service.db.Callback().Update().Before("gorm:update").Register("test_plan_revision_persistent", func(tx *gorm.DB) {
		if alwaysFail.Load() && tx.Statement != nil && tx.Statement.Table == "octo_task_refs" {
			_ = tx.AddError(errors.New("persistent plan revision write failure"))
		}
	}))
	require.Error(t, f.service.updateOctoTaskGroup(ctx, req.octoBinding, ref.TaskID, "", 6))
	alwaysFail.Store(false)
	require.EqualValues(t, 5, octoTaskRefByID(t, f, ref.TaskID).PlanRevision,
		"failed writes must not overwrite the last confirmed monotonic revision")
}

func TestOctoExpiredDurableLeaseStopDoesNotDependOnRedisRemote(t *testing.T) {
	f := newBridgeFixture(t)
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	f.service.redis = client

	msg := f.input(t, "owner", "group", "远程记录过期租约")
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	past := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
		Updates(map[string]any{
			"state": octoTaskStateRunning, "stage": octoStageExecuting,
			"lease_owner": "dead-instance", "lease_token": 4,
			"lease_expires_at": past, "execution_started_at": past, "updated_at": past,
		}).Error)
	f.service.publishNativeRun(context.Background(), nativeRun{
		owner: req.octoBinding.ownerDigest(), id: ref.TaskID, tenantID: 7, channelID: "channel",
	}, "remote-assistant")

	stop := f.input(t, "owner", "group", "/stop "+ref.TaskID)
	f.send(t, stop)
	reply := f.reply(t, stop)
	require.NotContains(t, reply, "任务已停止")
	require.Contains(t, reply, "等待执行端确认")
	got := octoTaskRefByID(t, f, ref.TaskID)
	require.Equal(t, octoTaskStateStopping, got.State)
	require.NotNil(t, got.StopRequestedAt)
	require.Nil(t, got.QuiescentAt)
	require.Nil(t, got.IsolationReleasedAt)
	control := octoTaskControlByMessage(t, f, stop.MessageID)
	require.Equal(t, octoControlAccepted, control.State)
	require.NotNil(t, control.StopAt)

	status := f.input(t, "owner", "group", "/status "+ref.TaskID)
	f.send(t, status)
	require.Contains(t, f.reply(t, status), "隔离状态待核")
}

func TestOctoLockFailureNoticeIsBlockedByTaskGate(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "未获锁失败提示零外发")
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	req.scope.AllowFileDelivery = true
	key := imTurnKey(&types.Session{TenantID: 7, ID: req.session.ID})
	held, release := make(chan struct{}), make(chan struct{})
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_ = f.service.localTurnLocks.withLock(context.Background(), key, func(context.Context) error {
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("turn lock was not acquired")
	}

	var failGate atomic.Bool
	failGate.Store(true)
	require.NoError(t, f.service.db.Callback().Query().Before("gorm:query").Register("test_gate_only_failure", func(tx *gorm.DB) {
		if !failGate.Load() || tx.Statement == nil || tx.Statement.Table != "octo_task_refs" {
			return
		}
		for _, column := range tx.Statement.Selects {
			if column == "stop_requested_at" {
				_ = tx.AddError(errors.New("injected gate query error"))
				return
			}
		}
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.service.executeQARequest(req)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("lock-failure path did not return")
	}
	settled := octoTaskRefByID(t, f, req.octoBinding.teamID())
	require.Equal(t, octoTaskStateFailed, settled.State)
	require.Equal(t, "turn_lock_busy", settled.BlockedReason)
	require.NotNil(t, settled.IsolationReleasedAt, "lock failure before sandbox startup has no container to drain")
	f.adapter.mu.Lock()
	require.Empty(t, f.adapter.replies[msg.MessageID], "lock-failure notice must obey the Octo task gate")
	f.adapter.mu.Unlock()
	failGate.Store(false)
	close(release)
	select {
	case <-holderDone:
	case <-time.After(5 * time.Second):
		t.Fatal("turn lock holder did not release")
	}
}
