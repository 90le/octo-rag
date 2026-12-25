package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type testProduct struct {
	sends, checks, reads, cancels, followups atomic.Int32
	revoked                                  atomic.Bool
	send, read                               Runner
}

func (*testProduct) Kind() MemberKind { return MemberOctoProduct }

func (p *testProduct) Capabilities(_ context.Context, w Work) error {
	p.checks.Add(1)
	if w.Member.Target.Ref != "private-target" || w.Member.Target.Version != 2 || p.revoked.Load() {
		return ErrScope
	}
	return nil
}

func (p *testProduct) Execute(ctx context.Context, w Work) (Result, error) {
	p.sends.Add(1)
	if p.send != nil {
		return p.send(ctx, w)
	}
	return testReceipt(w), nil
}

func testReceipt(w Work) Result {
	h := *w.Run.Remote
	h.TurnID, h.Receipt, h.Cursor = "private-turn", "private-receipt", 3
	return Result{Remote: &h}
}

func (p *testProduct) Followup(_ context.Context, prior ExecutionHandle, w Work) (Result, error) {
	if prior.RequestID == w.Run.Remote.RequestID || prior.TurnID != "private-turn" {
		return Result{}, ErrScope
	}
	p.followups.Add(1)
	return testReceipt(w), nil
}

func (p *testProduct) Lookup(ctx context.Context, w Work) (Result, error) {
	p.reads.Add(1)
	if p.read != nil {
		return p.read(ctx, w)
	}
	return Result{Answer: "verified"}, nil
}

func (p *testProduct) Cancel(context.Context, Work) error {
	p.cancels.Add(1)
	return ErrCancelUnsupported
}

func productAssignment() SpawnRequest {
	return SpawnRequest{Key: "request", Name: "product", Query: "private-input-ref", Target: MemberRef{Kind: MemberOctoProduct, Ref: "private-target", Version: 2}}
}

func productParent(t *testing.T, p *testProduct) (*Runtime, *Binding) {
	t.Helper()
	s, base := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	req := productAssignment()
	require.NoError(t, r.RegisterExecutor(p))
	require.ErrorIs(t, r.RegisterExecutor(p), ErrConflict)
	_, err := r.SpawnBatch(ctx, base, []SpawnRequest{req})
	require.ErrorIs(t, err, ErrScope)
	scope := Scope{base.TenantID, "imc:validated", base.SessionID, uuid.NewString()}
	b, err := r.AcquireRecoverableParent(ctx, scope, strings.Repeat("a", 64))
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, scope, b.ParentOwner, nil))
	require.NoError(t, b.SaveWait(ctx, []byte("original-checkpoint"), time.Now().Add(time.Minute)))
	_, err = r.SpawnBatch(b.Context(ctx), scope, []SpawnRequest{req})
	require.NoError(t, err)
	req.Target.Version++
	_, err = r.SpawnBatch(b.Context(ctx), scope, []SpawnRequest{req})
	require.ErrorIs(t, err, ErrConflict)
	return r, b
}

func tickProduct(t *testing.T, r *Runtime, b *Binding) *Group {
	t.Helper()
	r.TickLocal(t.Context(), b.Scope)
	r.workers.Wait()
	return read(t, r.Store, b.Scope)
}

func TestRemoteMemberWaitCallbacksAndFollowup(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	g := tickProduct(t, r, b)
	v := current(g.Members[0])
	require.Equal(t, "waiting", v.State)
	require.Empty(t, v.PromptID)
	require.Empty(t, v.Owner)
	require.Empty(t, g.Events)
	require.Equal(t, int64(0), r.running.Load())
	ctx := b.Context(t.Context())
	h := *v.Remote
	_, err := r.Send(ctx, b.Scope, "follow", h.MemberID, "ask again", h.RunID, true)
	require.ErrorIs(t, err, ErrConflict)
	report := Result{Answer: "accepted"}
	for _, mutate := range []func(*ExecutionHandle){
		func(other *ExecutionHandle) { other.Attempt++ },
		func(other *ExecutionHandle) { other.RunID = "stale" },
		func(other *ExecutionHandle) { other.RequestID = "stale" },
		func(other *ExecutionHandle) { other.Cursor-- },
		func(other *ExecutionHandle) { other.PlanRevision++ },
		func(other *ExecutionHandle) { other.Receipt = "foreign" },
		func(other *ExecutionHandle) { other.Deadline = time.Now().Add(-time.Second) },
	} {
		stale := h
		mutate(&stale)
		require.Error(t, r.ResolveRemote(ctx, b.Scope, stale, report))
	}
	foreign := b.Scope
	foreign.TenantID++
	require.Error(t, r.ResolveRemote(ctx, foreign, h, report))
	p.revoked.Store(true)
	require.ErrorIs(t, r.ResolveRemote(ctx, b.Scope, h, report), ErrScope)
	p.revoked.Store(false)
	require.NoError(t, r.ControlAtVersion(ctx, b.Scope, h.MemberID, h.RunID, "pause", "", 0))
	require.NoError(t, r.ResolveRemote(ctx, b.Scope, h, report))
	require.Empty(t, tickProduct(t, r, b).Events)
	require.NoError(t, r.ControlAtVersion(ctx, b.Scope, h.MemberID, h.RunID, "resume", "", 1))
	g = tickProduct(t, r, b)
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, "accepted")
	require.Equal(t, "succeeded", current(g.Members[0]).State)
	require.Equal(t, h.Receipt, current(g.Members[0]).Remote.Receipt)
	require.Error(t, r.ResolveRemote(ctx, b.Scope, h, report))
	data, err := json.Marshal([]any{g.Events, g.StatusView(), g.StatusViewForAdmin()})
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-")
	require.NotContains(t, string(data), h.RequestID)
	_, err = r.Send(ctx, b.Scope, "follow", h.MemberID, "new authorized question", h.RunID, true)
	require.NoError(t, err)
	require.Equal(t, "waiting", current(tickProduct(t, r, b).Members[0]).State)
	require.Error(t, r.ResolveRemote(ctx, b.Scope, h, report))
	require.Equal(t, "succeeded", current(tickProduct(t, r, b).Members[0]).State)
	require.Equal(t, int32(1), p.followups.Load())
	require.Equal(t, int32(1), p.sends.Load())
	require.Equal(t, int32(1), p.reads.Load())
}

func TestRemoteRequestDeadlineIsIndependentAndAlwaysBounded(t *testing.T) {
	require.Equal(t, DefaultRemoteRequestTimeout, (&Runtime{}).remoteRequestTimeout())
	require.Equal(t, DefaultRemoteRequestTimeout,
		(&Runtime{RemoteRequestTimeout: -time.Second}).remoteRequestTimeout())
	require.Equal(t, MaxRemoteRequestTimeout,
		(&Runtime{RemoteRequestTimeout: 2 * MaxRemoteRequestTimeout}).remoteRequestTimeout())

	r, b := productParent(t, &testProduct{})
	r.RemoteRequestTimeout = 2 * time.Minute
	before := time.Now()
	g := tickProduct(t, r, b)
	v := current(g.Members[0])
	require.Equal(t, "waiting", v.State)
	require.True(t, g.Deadline.IsZero())
	require.True(t, g.Members[0].Clock.Deadline.IsZero(), "transport bound must not enter the logical task clock")
	require.Nil(t, v.Deadline, "legacy projection must not acquire a transport deadline")
	require.False(t, v.Remote.Deadline.IsZero())
	require.True(t, v.Remote.Deadline.After(before))
	require.False(t, v.Remote.Deadline.After(before.Add(2*time.Minute+time.Second)))
}

func TestRemoteRunningRequestSurvivesTickBeforeDeadline(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	p := &testProduct{send: func(_ context.Context, w Work) (Result, error) {
		close(entered)
		<-release
		return testReceipt(w), nil
	}}
	r, b := productParent(t, p)
	r.RemoteRequestTimeout = time.Minute
	r.TickLocal(t.Context(), b.Scope)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("remote executor did not start")
	}

	// A scheduler tick while the adapter is still submitting must not treat the
	// in-flight worker as superseded before its independent deadline arrives.
	r.TickLocal(t.Context(), b.Scope)
	running := read(t, r.Store, b.Scope)
	require.Equal(t, "running", current(running.Members[0]).State)
	require.Empty(t, current(running.Members[0]).DrainingOwner)

	unblock()
	r.workers.Wait()
	waiting := read(t, r.Store, b.Scope)
	v := current(waiting.Members[0])
	require.Equal(t, "waiting", v.State)
	require.NotNil(t, v.Remote)
	require.Equal(t, "private-receipt", v.Remote.Receipt)
	require.False(t, v.Remote.Deadline.IsZero())
}

func TestRemoteDispatchDeadlineRaceClassifiesTimedOutWithoutTick(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	r.RemoteRequestTimeout = 30 * time.Millisecond
	p.send = func(ctx context.Context, _ Work) (Result, error) {
		<-ctx.Done()
		time.Sleep(5 * time.Millisecond)
		return Result{}, ctx.Err()
	}
	g := tickProduct(t, r, b)
	v := current(g.Members[0])
	require.Equal(t, "timed_out", v.State)
	require.NotEqual(t, "failed", v.State)
	require.True(t, v.CancelRequested)
	require.True(t, g.Members[0].Clock.Deadline.IsZero(), "remote wait expiry must not alter the logical task clock")
}

func TestRemoteLookupDeadlineRaceWinsBeforeTick(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	r.RemoteRequestTimeout = 80 * time.Millisecond
	entered := make(chan struct{})
	p.read = func(ctx context.Context, _ Work) (Result, error) {
		close(entered)
		<-ctx.Done()
		time.Sleep(5 * time.Millisecond)
		return Result{}, ctx.Err()
	}
	g := tickProduct(t, r, b)
	v := current(g.Members[0])
	require.Equal(t, "waiting", v.State)
	var work Work
	require.NoError(t, r.Store.Change(t.Context(), b.Scope, func(g *Group) error {
		v := current(g.Members[0])
		v.Owner, v.Lease = "lookup-race", time.Now().Add(time.Minute)
		work = remoteWork(g, g.Members[0], v)
		return nil
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.lookup(t.Context(), work)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("lookup did not start")
	}
	// No Tick writes timed_out first. The persisted absolute remote deadline
	// must still classify the lookup race as timed_out rather than failed.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("lookup did not finish at the remote deadline")
	}
	g = read(t, r.Store, b.Scope)
	v = current(g.Members[0])
	require.Equal(t, "timed_out", v.State)
	require.NotEqual(t, "failed", v.State)
	require.True(t, v.CancelRequested)
	require.True(t, g.Members[0].Clock.Deadline.IsZero(), "remote wait expiry must not alter the logical task clock")
}

func TestRemoteMissingDeadlineFailsClosed(t *testing.T) {
	p := &testProduct{send: func(_ context.Context, w Work) (Result, error) {
		h := *w.Run.Remote
		h.TurnID, h.Receipt, h.Cursor, h.Deadline = "private-turn", "private-receipt", 1, time.Time{}
		return Result{Remote: &h}, nil
	}}
	r, b := productParent(t, p)
	g := tickProduct(t, r, b)
	v := current(g.Members[0])
	require.Equal(t, "needs_attention", v.State)
	require.Zero(t, p.reads.Load())
	require.True(t, g.Members[0].Clock.Deadline.IsZero())
	require.True(t, g.Deadline.IsZero())
}

func TestRemoteExpiredOrMissingPersistedDeadlineOnlyEndsRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{name: "expired", at: time.Now().Add(-time.Second), want: "timed_out"},
		{name: "missing", at: time.Time{}, want: "needs_attention"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &testProduct{}
			r, b := productParent(t, p)
			g := tickProduct(t, r, b)
			original := *g.Members[0].Clock
			require.NoError(t, r.Store.Change(b.Context(t.Context()), b.Scope, func(g *Group) error {
				current(g.Members[0]).Remote.Deadline = tc.at
				return nil
			}))
			g = tickProduct(t, r, b)
			v := current(g.Members[0])
			require.Equal(t, tc.want, v.State)
			require.True(t, v.CancelRequested)
			require.False(t, v.RetrySafe)
			require.Equal(t, original, *g.Members[0].Clock, "remote request end must not alter the logical clock")
			require.Zero(t, p.reads.Load())
		})
	}
}

func TestRemoteMemberEarlyReplyAndDuplicateCallback(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	p.send = func(ctx context.Context, w Work) (Result, error) {
		ack := testReceipt(w)
		if err := r.ResolveRemote(ctx, w.Scope, *ack.Remote, Result{Answer: "early"}); err != nil {
			return Result{}, err
		}
		return ack, nil
	}
	require.Empty(t, tickProduct(t, r, b).Events)
	g := tickProduct(t, r, b)
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, "early")
	require.Zero(t, p.reads.Load())

	p = &testProduct{}
	r, b = productParent(t, p)
	h := *current(tickProduct(t, r, b).Members[0]).Remote
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r.ResolveRemote(t.Context(), b.Scope, h, Result{Answer: "once"}) == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int32(1), wins.Load())
	require.Len(t, read(t, r.Store, b.Scope).Events, 1)
}

func TestRemoteMemberUncertainNeverReplays(t *testing.T) {
	for name, send := range map[string]Runner{
		"ambiguous":  func(context.Context, Work) (Result, error) { return Result{}, ErrRemoteUnknown },
		"no receipt": func(context.Context, Work) (Result, error) { return Result{}, nil },
		"panic":      func(context.Context, Work) (Result, error) { panic("secret-payload") },
	} {
		t.Run(name, func(t *testing.T) {
			p := &testProduct{send: send}
			r, b := productParent(t, p)
			for range 3 {
				tickProduct(t, r, b)
			}
			g := read(t, r.Store, b.Scope)
			v := current(g.Members[0])
			require.Equal(t, "needs_attention", v.State)
			require.NotContains(t, v.Result.Error, "secret-payload")
			require.False(t, v.RetrySafe)
			require.Empty(t, g.StatusView().Tasks[0].Actions)
			require.Error(t, r.Control(b.Context(t.Context()), b.Scope, g.Members[0].ID, v.ID, "retry", ""))
			require.Error(t, r.Control(b.Context(t.Context()), b.Scope, g.Members[0].ID, v.ID, "takeover", "manual conclusion"))
			require.Equal(t, int32(1), p.sends.Load())
			require.Zero(t, p.reads.Load())
		})
	}
}

func TestRemoteWaitingBranchRejectsTakeoverAndDoesNotReplay(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	ctx := b.Context(t.Context())
	g := tickProduct(t, r, b)
	v := current(g.Members[0])
	require.Equal(t, "waiting", v.State)
	task := g.StatusView().Tasks[0]
	require.NotContains(t, task.Actions, "takeover")
	require.ErrorIs(t, r.ApplyControl(ctx, b.Scope, ControlCommand{
		RequestID: uuid.NewString(), TaskID: task.ID, RunID: task.RunID, Action: "takeover",
		Content: "manual product conclusion", Expected: task.ControlVersion,
	}), ErrConflict)

	pauseID := uuid.NewString()
	pause := ControlCommand{
		RequestID: pauseID, TaskID: task.ID, RunID: task.RunID, Action: "pause", Expected: task.ControlVersion,
	}
	require.NoError(t, r.ApplyControl(ctx, b.Scope, pause))
	paused := read(t, r.Store, b.Scope).StatusView().Tasks[0]
	require.Equal(t, "paused", paused.Status)
	require.NotContains(t, paused.Actions, "takeover")
	require.Contains(t, paused.Actions, "resume")
	require.NoError(t, r.ApplyControl(ctx, b.Scope, pause))
	require.ErrorIs(t, r.ApplyControl(ctx, b.Scope, ControlCommand{
		RequestID: uuid.NewString(), TaskID: task.ID, RunID: task.RunID, Action: "takeover",
		Content: "manual product conclusion", Expected: paused.ControlVersion,
	}), ErrConflict)

	resume := ControlCommand{
		RequestID: uuid.NewString(), TaskID: task.ID, RunID: task.RunID, Action: "resume", Expected: paused.ControlVersion,
	}
	require.NoError(t, r.ApplyControl(ctx, b.Scope, resume))
	revision := read(t, r.Store, b.Scope).Revision
	require.NoError(t, r.ApplyControl(ctx, b.Scope, resume))
	require.Equal(t, revision, read(t, r.Store, b.Scope).Revision)
	g = tickProduct(t, r, b)
	require.Equal(t, "succeeded", current(g.Members[0]).State)
	require.Equal(t, int32(1), p.sends.Load())
	require.Equal(t, int32(1), p.reads.Load())
	require.Zero(t, p.cancels.Load())
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, "verified")
	require.NotContains(t, g.Events[0].Content, "manual product conclusion")
}

func TestRemoteMemberStopAndStaleLookup(t *testing.T) {
	for _, revoke := range []bool{true, false} {
		p := &testProduct{}
		r, b := productParent(t, p)
		ctx := b.Context(t.Context())
		h := *current(tickProduct(t, r, b).Members[0]).Remote
		p.read = func(context.Context, Work) (Result, error) {
			if revoke {
				p.revoked.Store(true)
			} else if err := r.Cancel(ctx, b.Scope); err != nil {
				return Result{}, err
			}
			return Result{Answer: "late"}, nil
		}
		g := tickProduct(t, r, b)
		require.Len(t, g.Events, 1)
		require.NotContains(t, g.Events[0].Content, "late")
		require.Error(t, r.ResolveRemote(ctx, b.Scope, h, Result{Answer: "late"}))
		v := current(g.Members[0])
		if revoke {
			require.Equal(t, "failed", v.State)
			require.Zero(t, p.cancels.Load())
		} else {
			require.Equal(t, "cancelled", v.State)
			require.Equal(t, "local_only", v.RemoteCancel)
			require.NoError(t, r.Cancel(ctx, b.Scope))
			require.Equal(t, int32(1), p.cancels.Load())
		}
	}
}

func TestRemoteMemberPauseDuringLookup(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	h := *current(tickProduct(t, r, b).Members[0]).Remote
	ctx := b.Context(t.Context())
	p.read = func(context.Context, Work) (Result, error) {
		if err := r.ControlAtVersion(ctx, b.Scope, h.MemberID, h.RunID, "pause", "", 0); err != nil {
			return Result{}, err
		}
		return Result{Answer: "paused in flight"}, nil
	}
	g := tickProduct(t, r, b)
	require.Empty(t, g.Events)
	require.Empty(t, current(g.Members[0]).Owner)
	require.NoError(t, r.ControlAtVersion(ctx, b.Scope, h.MemberID, h.RunID, "resume", "", 1))
	g = tickProduct(t, r, b)
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, "paused in flight")
	require.Equal(t, int32(1), p.reads.Load())
}

func TestRemoteMemberCommitMustMatchCurrentPlan(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	h := *current(tickProduct(t, r, b).Members[0]).Remote
	ctx := b.Context(t.Context())
	require.NoError(t, r.Store.Change(ctx, b.Scope, func(g *Group) error { g.PlanRevision++; return nil }))
	require.ErrorIs(t, r.ResolveRemote(ctx, b.Scope, h, Result{Answer: "old plan"}), ErrConflict)
	require.NoError(t, r.Store.Change(ctx, b.Scope, func(g *Group) error {
		current(g.Members[0]).AcceptedPlanRevision = g.PlanRevision
		return nil
	}))
	require.NoError(t, r.ResolveRemote(ctx, b.Scope, h, Result{Answer: "retained member"}))
	g := read(t, r.Store, b.Scope)
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, "retained member")
}

func TestRecoverableChannelRequiresLiveReauthorization(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	old := b.Context(t.Context())
	g := tickProduct(t, r, b)
	h := *current(g.Members[0]).Remote
	ctx := t.Context()
	other := New(NewStore(r.Store.db), nil)
	require.NoError(t, other.RegisterExecutor(p))
	allow := func(context.Context) error { return nil }
	_, err := other.ResumeLocalParent(ctx, b.Scope, g.OriginDigest, allow)
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, r.Store.Change(old, b.Scope, func(g *Group) error { g.ParentLease = time.Now().Add(-time.Second); return nil }))
	other.Tick(ctx)
	other.workers.Wait()
	require.Equal(t, "active", read(t, r.Store, b.Scope).Status)
	require.Zero(t, p.reads.Load())
	_, err = other.ResumeLocalParent(ctx, b.Scope, strings.Repeat("b", 64), allow)
	require.ErrorIs(t, err, ErrScope)
	_, err = other.ResumeLocalParent(ctx, b.Scope, g.OriginDigest, nil)
	require.ErrorIs(t, err, ErrScope)
	_, err = other.ResumeLocalParent(ctx, b.Scope, g.OriginDigest, func(context.Context) error { return errors.New("revoked") })
	require.ErrorIs(t, err, ErrScope)
	_, err = other.ResumeLocalParent(ctx, b.Scope, g.OriginDigest, func(context.Context) error {
		return other.Store.Change(ctx, b.Scope, func(g *Group) error { g.ParentWait.Snapshot = []byte("changed"); return nil })
	})
	require.ErrorIs(t, err, ErrConflict)
	fresh, err := other.ResumeLocalParent(ctx, b.Scope, g.OriginDigest, allow)
	require.NoError(t, err)
	require.NotEqual(t, b.ParentOwner, fresh.ParentOwner)
	b.End(false)
	require.Error(t, b.ClearWait(ctx))
	require.Error(t, r.ResolveRemote(old, b.Scope, h, Result{Answer: "late"}))
	require.Equal(t, "waiting", current(tickProduct(t, other, fresh).Members[0]).State)
	require.Zero(t, p.reads.Load())
	require.NoError(t, other.Store.Change(fresh.Context(ctx), b.Scope, func(g *Group) error { g.Rebinding = false; return nil }))
	g = tickProduct(t, other, fresh)
	require.Equal(t, "succeeded", current(g.Members[0]).State)
	require.Equal(t, int32(1), p.reads.Load())
	require.Equal(t, int32(1), p.sends.Load())
	require.Len(t, g.Events, 1)
}

func TestRecoverableChannelExpiryWhileRebinding(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	g := tickProduct(t, r, b)
	ctx := t.Context()
	require.NoError(t, r.Store.Change(b.Context(ctx), b.Scope, func(g *Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		return nil
	}))
	other := New(NewStore(r.Store.db), nil)
	require.NoError(t, other.RegisterExecutor(p))
	fresh, err := other.ResumeLocalParent(ctx, b.Scope, g.OriginDigest, func(context.Context) error { return nil })
	require.NoError(t, err)
	require.NoError(t, other.Store.Change(fresh.Context(ctx), b.Scope, func(g *Group) error {
		g.ParentWait.Until = time.Now().Add(-time.Second)
		return nil
	}))
	require.Equal(t, "cancelled", tickProduct(t, other, fresh).Status)
	require.Zero(t, p.reads.Load())
}

func TestRemoteMemberAnswerByteBoundary(t *testing.T) {
	source := Result{Answer: strings.Repeat("字段", 30000), Evidence: strings.Repeat("链接", 4000)}
	got := remoteAnswer(source)
	require.False(t, got.Truncated)
	require.Equal(t, source.Answer, got.Answer)
	require.Equal(t, source.Evidence, got.Evidence)
	source.Answer = strings.Repeat("x", memberAnswerBytes+1)
	got = remoteAnswer(source)
	require.True(t, got.Truncated)
	require.Empty(t, got.Answer)
}

func TestRemoteLookupContinuousWakeupAfterBackoff(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	r.Lease = 30 * time.Second
	r.RemoteRequestTimeout = time.Minute
	g := tickProduct(t, r, b)
	h := *current(g.Members[0]).Remote
	require.Equal(t, "waiting", current(g.Members[0]).State)

	var writes atomic.Int32
	require.NoError(t, r.Store.db.Callback().Update().After("gorm:update").Register("test:lookup-writes", func(*gorm.DB) {
		writes.Add(1)
	}))

	var ready atomic.Bool
	backoffReached := make(chan struct{})
	var notifyOnce sync.Once
	p.read = func(_ context.Context, w Work) (Result, error) {
		if ready.Load() {
			return Result{Remote: w.Run.Remote, Answer: "woken"}, nil
		}
		if p.reads.Load() >= 3 {
			// At read #3, backoff is 2s (after 500ms and 1s empty polls).
			notifyOnce.Do(func() { close(backoffReached) })
		}
		return Result{Remote: w.Run.Remote}, nil
	}

	var work Work
	require.NoError(t, r.Store.Change(t.Context(), b.Scope, func(g *Group) error {
		v := current(g.Members[0])
		v.Owner, v.Lease = "lookup-wake", time.Now().Add(r.Lease)
		work = remoteWork(g, g.Members[0], v)
		return nil
	}))
	writesBefore := writes.Load()

	done := make(chan struct{})
	go func() {
		defer close(done)
		r.lookup(t.Context(), work)
	}()

	select {
	case <-backoffReached:
	case <-time.After(5 * time.Second):
		t.Fatal("lookup did not reach backoff polls")
	}
	// Allow lookup to enter its 2s backoff select, proving 0 DB writes while polling empty.
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, writesBefore, writes.Load(), "empty lookup polls must not write to DB")

	ready.Store(true)
	start := time.Now()
	NotifyRemoteWakeup(h.TurnID)
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("wakeup took too long (>200ms) while in backoff")
	}
	elapsed := time.Since(start)
	require.Less(t, elapsed, 200*time.Millisecond)

	g = read(t, r.Store, b.Scope)
	require.Equal(t, "succeeded", current(g.Members[0]).State)
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, "woken")
	// Only the final storeReply commit should have written after claim.
	require.Equal(t, writesBefore+1, writes.Load())
}

func TestRemoteLookupSkipsDuplicatePostCapabilitiesOnEmptyPoll(t *testing.T) {
	p := &testProduct{}
	w := Work{
		Member: Member{Target: MemberRef{Kind: MemberOctoProduct, Ref: "private-target", Version: 2}},
		Run:    Run{Remote: &ExecutionHandle{RequestID: "req", MemberID: "m", RunID: "r", Attempt: 1, TurnID: "t", Receipt: "rc", Cursor: 1, Deadline: time.Now().Add(time.Minute)}},
	}
	p.read = func(_ context.Context, w Work) (Result, error) { return Result{Remote: w.Run.Remote}, nil }
	_, err := lookupResult(t.Context(), p, w, nil)
	require.NoError(t, err)
	require.Equal(t, int32(1), p.checks.Load(), "empty poll must skip duplicate post-lookup Capabilities")

	p.checks.Store(0)
	p.read = func(context.Context, Work) (Result, error) { return Result{Answer: "verified"}, nil }
	_, err = lookupResult(t.Context(), p, w, nil)
	require.NoError(t, err)
	require.Equal(t, int32(2), p.checks.Load(), "answer return must still verify Capabilities before and after Lookup")

	p.checks.Store(0)
	p.read = func(_ context.Context, w Work) (Result, error) {
		next := *w.Run.Remote
		next.Cursor++
		return Result{Remote: &next}, nil
	}
	_, err = lookupResult(t.Context(), p, w, nil)
	require.NoError(t, err)
	require.Equal(t, int32(2), p.checks.Load(), "handle update must still verify Capabilities before and after Lookup")
}
