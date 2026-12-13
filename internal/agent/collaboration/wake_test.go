package collaboration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Hold the first mailbox read after SQL has returned. A commit in the gap
// between that read and sleeping must still wake the caller.
func TestWaitObservesCommitBetweenReadAndSleep(t *testing.T) {
	for _, separate := range []bool{false, true} {
		t.Run(map[bool]string{false: "same process", true: "other replica"}[separate], func(t *testing.T) {
			s, scope := testStore(t)
			r := New(s, nil)
			r.Poll = time.Hour
			writer := r
			if separate {
				r.Poll = 20 * time.Millisecond
				writer = New(NewStore(s.db), nil)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			_, err := r.Spawn(ctx, scope, "spawn", "task", "agent", "{}", "work")
			require.NoError(t, err)

			type waiting struct{}
			readDone, resume := make(chan struct{}), make(chan struct{})
			var first sync.Once
			require.NoError(t, s.db.Callback().Query().After("gorm:query").Register("test:read", func(tx *gorm.DB) {
				if tx.Statement.Context.Value(waiting{}) == nil {
					return
				}
				first.Do(func() {
					close(readDone)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				})
			}))
			parent := &Binding{Runtime: r, Scope: scope}
			result := make(chan bool, 1)
			go func() {
				updated, err := parent.Wait(context.WithValue(ctx, waiting{}, true), 0, time.Second)
				result <- updated && err == nil
			}()
			select {
			case <-readDone:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.NoError(t, writer.Interrupt(ctx, scope, "task", ""))
			close(resume)
			select {
			case ok := <-result:
				require.True(t, ok, "mailbox event should be visible before timeout")
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.Empty(t, s.wakeups.scopes)
			require.Zero(t, parent.Seen, "waiting must not consume any messages")
			events, err := parent.Poll(ctx)
			require.NoError(t, err)
			require.Len(t, events, 1)
			require.Equal(t, "interrupted", events[0].Kind)
		})
	}
}

// Neither a stale parent nor a stale child ID may interrupt a successor.
// The other child keeps running until the group itself is cancelled.
func TestCommittedCancellationWakesOnlyTargetedWorkers(t *testing.T) {
	s, scope := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	started := make(chan Work, 2)
	stopped := make(chan string, 2)
	r := New(s, func(ctx context.Context, w Work) (Result, error) {
		started <- w
		<-ctx.Done()
		stopped <- w.Member.Name
		return Result{}, ctx.Err()
	})
	defer func() { cancel(); r.workers.Wait() }()
	r.Poll, r.Lease = time.Hour, time.Hour
	for _, name := range []string{"first", "second"} {
		_, err := r.Spawn(ctx, scope, name, name, "agent", "{}", "work")
		require.NoError(t, err)
	}
	r.Tick(ctx)
	runs := make(map[string]string)
	for range 2 {
		select {
		case w := <-started:
			runs[w.Member.Name] = w.Run.ID
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	require.NoError(t, r.CancelMessage(ctx, scope, "old-message"))
	require.ErrorIs(t, r.Interrupt(ctx, scope, "second", "stale"), ErrConflict)
	require.NoError(t, r.Interrupt(ctx, scope, "first", runs["first"]))
	select {
	case task := <-stopped:
		require.Equal(t, "first", task)
	case <-time.After(time.Second):
		t.Fatal("interrupt waited for the next heartbeat")
	}
	eventually(t, func() bool { return current(read(t, s, scope).Members[0]).State == "interrupted" })
	require.Equal(t, "running", current(read(t, s, scope).Members[1]).State)
	require.NoError(t, r.CancelMessage(ctx, scope, scope.ID))
	select {
	case task := <-stopped:
		require.Equal(t, "second", task)
	case <-time.After(time.Second):
		t.Fatal("cancel waited for the next heartbeat")
	}
	r.workers.Wait()
	require.Empty(t, s.wakeups.scopes)
	require.Equal(t, "cancelled", read(t, s, scope).Status)
}

func TestInterruptBeforeWorkerStartsDoesNotCallRunner(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	called := false
	r := New(s, func(context.Context, Work) (Result, error) {
		called = true
		return Result{}, nil
	})
	_, err := r.Spawn(ctx, scope, "spawn", "task", "agent", "{}", "work")
	require.NoError(t, err)
	var work Work
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		v.State, v.Owner, v.Lease = "running", "worker", time.Now().Add(time.Minute)
		work = Work{scope, *m, *v}
		return nil
	}))
	require.NoError(t, r.Interrupt(ctx, scope, "task", work.Run.ID))
	r.execute(ctx, work)
	require.False(t, called)
	require.Equal(t, "interrupted", current(read(t, s, scope).Members[0]).State)
}

// This is deliberately independent of SQL and of the public OnStatus callback.
// The UI sees progress, but a model must not wake for every telemetry update.
func TestLocalWakeupsAreScopedCoalescedAndReleased(t *testing.T) {
	var w localWakeups
	scope := Scope{TenantID: 7, UserID: "user", SessionID: "session", ID: "group"}
	parent, unwatch := w.listen(scope, "")
	observer, stopObserver := w.listen(scope, "")
	child, stopChild := w.listen(scope, "worker")
	run := &Run{State: "running", Owner: "worker"}
	g := &Group{Status: "active", Members: []*Member{{Runs: []*Run{run}}}}
	run.Progress = &Progress{Phase: "tool_running"}
	g.NextSequence++ // A message to a child does not enter the parent mailbox.
	w.committed(scope, g, 0)
	require.Empty(t, parent)
	require.Empty(t, child)

	g.Events = []Event{{Kind: "message", Sequence: 2}}
	for _, other := range []Scope{
		{8, "user", "session", "group"},
		{7, "guest", "session", "group"},
		{7, "user", "other", "group"},
		{7, "user", "session", "newer"},
	} {
		w.committed(other, g, 0)
	}
	require.Empty(t, parent)
	for range 3 {
		w.committed(scope, g, 0)
	}
	require.Len(t, parent, 1)
	require.Len(t, observer, 1)
	require.Empty(t, child)
	<-parent
	<-observer
	unwatch()
	run.CancelRequested = true
	w.committed(scope, g, len(g.Events))
	require.Len(t, child, 1)
	require.Empty(t, observer)
	g.Status = "cancelling"
	w.committed(scope, g, len(g.Events))
	require.Len(t, observer, 1)
	require.Empty(t, parent)
	unwatch()
	stopChild()
	stopObserver()
	require.Empty(t, w.scopes)
}

func TestWakeupsIgnoreRejectedChangesAndReleaseStoppedWaits(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	ch, stop := s.wakeups.listen(scope, "")
	require.ErrorIs(t, s.Change(ctx, scope, func(g *Group) error {
		g.Events = append(g.Events, Event{Sequence: 1})
		return ErrConflict
	}), ErrConflict)
	require.Empty(t, ch)
	stop()

	updated, err := r.Wait(ctx, scope, 0, 0)
	require.NoError(t, err)
	require.False(t, updated)
	require.Empty(t, s.wakeups.scopes)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = r.Wait(cancelled, scope, 0, time.Hour)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, s.wakeups.scopes)
}

func TestWaitSkipsUnchangedHistoryAndStillChecksScope(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	g := read(t, s, scope)
	row, same, err := s.readChanged(ctx, scope, g.Revision)
	require.NoError(t, err)
	require.Nil(t, same)
	require.Empty(t, row.Data)
	require.Equal(t, g.Revision, row.Version)
	other := scope
	other.UserID = "other"
	_, _, err = s.readChanged(ctx, other, g.Revision)
	require.ErrorIs(t, err, ErrScope)
	r := New(s, nil)
	require.NoError(t, r.Cancel(ctx, scope))
	_, changed, err := s.readChanged(ctx, scope, g.Revision)
	require.NoError(t, err)
	require.NotNil(t, changed)
	require.Equal(t, "cancelled", changed.Status)
	_, err = r.Wait(ctx, scope, 0, time.Second)
	require.ErrorIs(t, err, ErrClosed)
	require.Empty(t, s.wakeups.scopes)
}

func TestChildPollChecksOwnerOnEmptyMailboxWithOneRead(t *testing.T) {
	r, w := promptWork(t)
	ctx := t.Context()
	require.NoError(t, r.Store.Change(ctx, w.Scope, func(g *Group) error {
		v := current(g.Members[0])
		v.State, v.Owner, v.Lease = "running", "worker", time.Now().Add(time.Minute)
		w.Run = *v
		return nil
	}))
	reads := 0
	require.NoError(t, r.Store.db.Callback().Query().After("gorm:query").Register("test:reads", func(*gorm.DB) {
		reads++
	}))
	b := &Binding{Runtime: r, Scope: w.Scope, Child: &w}
	events, err := b.Poll(ctx)
	require.NoError(t, err)
	require.Empty(t, events)
	require.Equal(t, 1, reads)
	w.Run.Owner = "stale"
	_, err = b.Poll(ctx)
	require.ErrorIs(t, err, ErrConflict)
	require.Equal(t, 2, reads)
}
