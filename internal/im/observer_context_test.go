package im

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type imTaskValueKey struct{}

func TestIMTaskContextDetachesObserverCancellation(t *testing.T) {
	observer, disconnect := context.WithCancel(context.WithValue(context.Background(), imTaskValueKey{}, "identity"))
	task, stop := imTaskContext(observer)
	disconnect()
	require.NoError(t, task.Err(), "channel or HTTP observer cancellation must not cancel the task")
	require.Equal(t, "identity", task.Value(imTaskValueKey{}), "task identity values must survive detachment")
	stop()
	require.ErrorIs(t, task.Err(), context.Canceled, "explicit stop must still cancel the task")
}

func TestIMTaskContextPreservesExplicitDeadline(t *testing.T) {
	deadline := time.Now().Add(80 * time.Millisecond)
	request, cancelRequest := context.WithDeadline(context.Background(), deadline)
	defer cancelRequest()
	observer, disconnect := context.WithCancel(request)
	task, stop := imTaskContext(observer)
	defer stop()

	got, ok := task.Deadline()
	require.True(t, ok)
	require.True(t, got.Equal(deadline), "business deadline must survive observer detachment")
	disconnect()
	require.NoError(t, task.Err(), "observer cancellation must not cancel the task")
	require.Eventually(t, func() bool {
		return errors.Is(task.Err(), context.DeadlineExceeded)
	}, 2*time.Second, 5*time.Millisecond, "explicit deadline must still cancel the task")
}

func TestHandleMessageExplicitDeadlineCancelsAndSealsTask(t *testing.T) {
	f := newBridgeFixture(t)
	started := make(chan context.Context, 1)
	f.sessions.run = func(ctx context.Context, _ *types.QARequest, _ *event.EventBus) error {
		started <- ctx
		<-ctx.Done()
		return ctx.Err()
	}

	msg := f.input(t, "owner", "group", "在明确截止前完成任务")
	deadline := time.Now().Add(700 * time.Millisecond)
	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	request, cancelRequest := context.WithDeadline(base, deadline)
	defer cancelRequest()
	observer, disconnect := context.WithCancel(request)
	defer disconnect()
	require.NoError(t, f.service.HandleMessage(observer, msg, "channel"))
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	taskDeadline, ok := req.ctx.Deadline()
	require.True(t, ok)
	require.True(t, taskDeadline.Equal(deadline))
	disconnect()
	require.NoError(t, req.ctx.Err(), "observer disconnect must not cancel the admitted task")

	done := make(chan struct{})
	go func() {
		f.service.executeQARequest(req)
		close(done)
	}()
	var runCtx context.Context
	select {
	case runCtx = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("QA was not dispatched before the explicit deadline")
	}
	<-runCtx.Done()
	require.ErrorIs(t, runCtx.Err(), context.DeadlineExceeded)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deadline did not stop the task")
	}
	require.ErrorIs(t, req.ctx.Err(), context.DeadlineExceeded)
	f.adapter.mu.Lock()
	replies := append([]string(nil), f.adapter.replies[msg.MessageID]...)
	f.adapter.mu.Unlock()
	require.Empty(t, replies, "explicit deadline must seal later delivery")
	require.Nil(t, f.service.messageService.(*fullOutputMessageService).latestUpdate(), "explicit deadline must seal later writes")
}

func TestHandleMessageExpiredQueuedTaskIsNotDispatched(t *testing.T) {
	f := newBridgeFixture(t)
	dispatched := make(chan struct{}, 1)
	f.sessions.run = func(context.Context, *types.QARequest, *event.EventBus) error {
		dispatched <- struct{}{}
		return nil
	}
	msg := f.input(t, "owner", "group", "已过期任务不得派发")
	parent, cancel := context.WithDeadline(context.Background(), time.Now().Add(150*time.Millisecond))
	defer cancel()
	require.NoError(t, f.service.HandleMessage(parent, msg, "channel"))
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	select {
	case <-req.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("admitted task did not honor its explicit deadline")
	}
	require.ErrorIs(t, req.ctx.Err(), context.DeadlineExceeded)
	f.service.executeQARequest(req)
	select {
	case <-dispatched:
		t.Fatal("expired queued task was dispatched")
	default:
	}
	require.Empty(t, f.adapter.replies)
}
