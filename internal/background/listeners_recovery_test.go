package background

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type recoveryListener struct {
	fault bool
	calls []string
}

func (r *recoveryListener) call(phase string) error {
	r.calls = append(r.calls, phase)
	if r.fault {
		panic("sensitive-provider-detail")
	}
	return nil
}

func (r *recoveryListener) OnStop(context.Context, interfaces.SessionRef) error {
	return r.call("stop")
}

func (r *recoveryListener) OnDelete(context.Context, interfaces.SessionRef) error {
	return r.call("delete")
}

func (r *recoveryListener) OnDeleteAborted(context.Context, interfaces.SessionRef) error {
	return r.call("abort")
}

func TestBackgroundListenerRetryAfterPanic(t *testing.T) {
	ctx := t.Context()
	ref := interfaces.SessionRef{TenantID: 7, SessionID: "demo"}
	registry := NewMemoryActivityRegistry(nil)
	inbox := NewMemoryNoticeInbox(nil)
	var logs []string
	listeners := NewListeners(registry, inbox, func(_ context.Context, format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	first := &recoveryListener{fault: true}
	last := &recoveryListener{}
	listeners.Register(first)
	listeners.Register(last)
	require.NoError(t, registry.Add(ctx, ref, interfaces.BackgroundActivity{ID: "live"}, time.Hour, 0))
	notice := interfaces.BackgroundNotice{ID: "done", Text: "private-notice", FinishedAt: time.Now()}
	_, err := inbox.Push(ctx, ref, notice)
	require.NoError(t, err)

	listeners.NotifyStop(ctx, ref)
	err = listeners.PrepareDelete(ctx, ref)
	require.ErrorContains(t, err, "listener panicked")
	require.NotContains(t, err.Error(), "sensitive-provider-detail")
	listeners.NotifyDeleteAborted(ctx, ref)
	require.Equal(t, []string{"stop", "delete", "abort"}, last.calls)
	require.Len(t, logs, 3)
	for _, line := range logs {
		require.Contains(t, line, "tenant=7")
		require.Contains(t, line, "session=\"demo\"")
		require.NotContains(t, line, "sensitive-provider-detail")
		require.NotContains(t, line, "private-notice")
	}
	require.Contains(t, strings.Join(logs, " "), "OnDeleteAborted")
	pending, err := inbox.Pending(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, []interfaces.BackgroundNotice{notice}, pending)

	first.fault = false
	require.NoError(t, listeners.PrepareDelete(ctx, ref))
	live, err := registry.List(ctx, ref)
	require.NoError(t, err)
	require.Len(t, live, 1)
	listeners.CommitDelete(ctx, ref)
	live, err = registry.List(ctx, ref)
	require.NoError(t, err)
	require.Empty(t, live)
	pending, err = inbox.Pending(ctx, ref)
	require.NoError(t, err)
	require.Empty(t, pending)
}

func TestBackgroundCompletionCannotConsumeAnotherTask(t *testing.T) {
	f := newLifecycleFixture()
	ctx := t.Context()
	for _, id := range []string{"one", "two"} {
		require.NoError(t, f.registry.Add(ctx, lcSess, lcActivity(id), time.Hour, 0))
	}
	n := interfaces.BackgroundNotice{ID: "one", FinishedAt: time.Now()}
	r := interfaces.WorkResult{ID: "two", Terminal: true, State: interfaces.WorkStateCancelled}
	require.ErrorIs(t, f.l.Finish(ctx, lcSess, n, r, "msg"), interfaces.ErrWorkNotFound)
	pending, err := f.inbox.Pending(ctx, lcSess)
	require.NoError(t, err)
	require.Empty(t, pending)
	require.Empty(t, f.events.finished)
	require.ElementsMatch(t, []string{"one", "two"}, liveIDs(t, f.registry))

	r.ID = n.ID
	require.NoError(t, f.l.Finish(ctx, lcSess, n, r, "msg"))
	require.NoError(t, f.l.Finish(ctx, lcSess, n, r, "msg"))
	require.Equal(t, []interfaces.WorkResult{r}, f.events.finished)
	require.Equal(t, []string{"two"}, liveIDs(t, f.registry))
}
