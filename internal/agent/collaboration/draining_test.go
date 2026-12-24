package collaboration

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestT0451LateInvalidatedWorkerMergesUsageAndKeepsConcurrencySlot(t *testing.T) {
	s, scope := testStore(t)
	scope = Scope{TenantID: scope.TenantID, UserID: "imc:late-drain", SessionID: "late-drain-parent", ID: "late-drain"}
	origin := strings.Repeat("a", 64)
	ctx := t.Context()
	started := make(chan string, 4)
	release := make(chan struct{})
	r := New(s, func(_ context.Context, w Work) (Result, error) {
		started <- w.Run.ID
		if w.Run.Query != "research v1" {
			return Result{
				Answer:  "new answer",
				Usage:   &Usage{PromptTokens: 20, CompletionTokens: 10, TotalTokens: 30},
				ModelID: "new-model",
			}, nil
		}
		// A blocking tool may ignore cancellation until its call returns.
		<-release
		return Result{
			Answer:  "late answer",
			Usage:   &Usage{PromptTokens: 70, CompletionTokens: 50, TotalTokens: 120},
			ModelID: "late-model",
		}, nil
	})
	r.Poll = 10 * time.Second
	b, err := r.AcquireRecoverableParent(ctx, scope, origin)
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, b.Scope, b.ParentOwner,
		&types.CollaborationConfig{
			Mode: types.CollaborationModeAuto, MaxConcurrency: 1,
			Members: []types.CollaborationMember{{Name: "research"}},
		}))
	require.NoError(t, b.SaveWait(ctx, []byte("checkpoint"), time.Now().Add(time.Minute)))

	rev0 := planRevisionPointer(0)
	spawned, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "research_key", Name: "research", Query: "research v1", ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	memberID, oldRun := spawned[0].MemberID, spawned[0].RunID
	r.TickLocal(ctx, scope)
	select {
	case got := <-started:
		require.Equal(t, oldRun, got)
	case <-time.After(5 * time.Second):
		t.Fatal("old worker did not start")
	}
	var oldOwner string
	require.Eventually(t, func() bool {
		g := read(t, s, scope)
		v := current(groupMemberByID(g, memberID))
		if v != nil && v.ID == oldRun && v.State == "running" && v.Owner != "" && time.Now().Before(v.Lease) {
			oldOwner = v.Owner
			return true
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, r.ReviseGoals(b.Context(ctx), scope, GoalRevision{
		RequestID: "redo", Expected: 0, Goal: "redo research for the revised goal",
		AffectedRuns: []RunRef{{TaskID: memberID, RunID: oldRun}},
	}))
	g := read(t, s, scope)
	m := groupMemberByID(g, memberID)
	old := findRun(m, oldRun)
	require.NotNil(t, old)
	require.Equal(t, "interrupted", old.State)
	require.Equal(t, oldOwner, old.DrainingOwner)
	require.Empty(t, old.Owner)
	require.Contains(t, old.Result.Error, "invalidated by goal revision 1")
	require.NotNil(t, m.Clock)
	require.Equal(t, "interrupted", m.Clock.Terminal)
	interrupted := false
	for _, event := range g.Events {
		if event.RunID == oldRun && event.Kind == "interrupted" {
			interrupted = true
		}
	}
	require.True(t, interrupted)

	rev1 := planRevisionPointer(1)
	reopened, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "research_key", Name: "research", Query: "research v2 revised", ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.NoError(t, err)
	newRun := reopened[0].RunID
	afterReopen := read(t, s, scope)
	oldAfterReopen := findRun(groupMemberByID(afterReopen, memberID), oldRun)
	require.NotEmpty(t, oldAfterReopen.DrainingOwner)
	require.True(t, time.Now().Before(oldAfterReopen.Lease))

	// The displaced worker still occupies the only concurrency slot, so the
	// revised run remains queued.
	r.TickLocal(ctx, scope)
	select {
	case id := <-started:
		t.Fatalf("new run started while old worker still drains: %s", id)
	case <-time.After(100 * time.Millisecond):
	}
	g = read(t, s, scope)
	require.Equal(t, "queued", current(groupMemberByID(g, memberID)).State)
	require.Equal(t, 1, g.activeMemberSlots())

	// A restarted runtime cannot steal the parent while the displaced lease is
	// live, and the record reports an active lease to recovery callers.
	row, _, err := s.read(ctx, scope)
	require.NoError(t, err)
	require.True(t, row.LeaseActive(time.Now()))
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		return nil
	}))
	fresh := New(s, nil)
	_, err = fresh.ResumeLocalParent(ctx, scope, origin, func(context.Context) error { return nil })
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentLease = time.Now().Add(time.Minute)
		return nil
	}))

	// The late worker returns: only accounting merges into the closed old run.
	close(release)
	require.Eventually(t, func() bool {
		g := read(t, s, scope)
		old := findRun(groupMemberByID(g, memberID), oldRun)
		return old != nil && old.DrainingOwner == "" && old.Result.Usage != nil && old.Result.Usage.TotalTokens == 120
	}, 5*time.Second, 10*time.Millisecond, "late usage must merge without replacing the new run")
	g = read(t, s, scope)
	m = groupMemberByID(g, memberID)
	require.Equal(t, newRun, current(m).ID)
	require.Equal(t, "queued", current(m).State)
	old = findRun(m, oldRun)
	require.Equal(t, "interrupted", old.State)
	require.Contains(t, old.Result.Error, "invalidated by goal revision 1")
	require.Empty(t, old.Result.Answer)

	// Releasing the drain frees the slot and the revised run executes normally.
	r.TickLocal(ctx, scope)
	select {
	case id := <-started:
		require.Equal(t, newRun, id)
	case <-time.After(5 * time.Second):
		t.Fatal("revised run did not start after the drain ended")
	}
	require.Eventually(t, func() bool {
		g := read(t, s, scope)
		cur := current(groupMemberByID(g, memberID))
		return cur.ID == newRun && cur.State == "succeeded" && cur.Result.Usage != nil && cur.Result.Usage.TotalTokens == 30
	}, 5*time.Second, 10*time.Millisecond)
	final := read(t, s, scope)
	finalMember := groupMemberByID(final, memberID)
	require.Equal(t, "succeeded", finalMember.Clock.Terminal)
	require.False(t, finalMember.Clock.EndedAt.IsZero())
	usage := taskUsage(finalMember, types.CollaborationMember{})
	require.NotNil(t, usage)
	require.Equal(t, 150, usage.TotalTokens, "late old usage and the revised attempt are both accounted")
	require.Equal(t, 0, final.activeMemberSlots())
}

func TestT0451WaitingInvalidatedRunClosesTerminal(t *testing.T) {
	rt, b, scope, plan := fixedRevisionTestGroup(t, map[string]FixedSeat{
		"research": {Target: MemberRef{Ref: "research", Version: 1}},
	})
	ctx := t.Context()
	store := rt.Store
	d0 := FixedDecision{Actor: "entry", Revision: 0, CoordinatorRunID: "coord-0"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d0, nil))
	first, err := rt.SpawnBatchWithReceipts(b.FixedContext(ctx, d0), scope, []SpawnRequest{fixedRevisionSeatRequest(plan, "research", "research v1")})
	require.NoError(t, err)
	require.NoError(t, store.Change(ctx, scope, func(g *Group) error {
		v := current(mustMember(t, g, "research"))
		v.State = "waiting"
		return nil
	}))
	require.NoError(t, rt.ReviseGoals(b.Context(ctx), scope, GoalRevision{
		RequestID: "redo-waiting", Expected: 0, Goal: "redo waiting step",
		AffectedRuns: []RunRef{{TaskID: first[0].MemberID, RunID: first[0].RunID}},
	}))
	closed := read(t, store, scope)
	old := findRun(mustMember(t, closed, "research"), first[0].RunID)
	require.NotNil(t, old)
	require.Equal(t, "interrupted", old.State)
	require.True(t, old.CancelRequested)
	require.Contains(t, old.Result.Error, "invalidated by goal revision 1")
	require.False(t, closed.AcceptsRun(first[0].MemberID, first[0].RunID))
}

func openDrainTestStore(t *testing.T, path string) (*Store, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(path+"?_busy_timeout=5000&_journal_mode=WAL"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)},
	)
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Record{}, &PayloadRecord{}, &ChildRecord{}))
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return NewStore(db), db
}

// TestT0451ExpiredDrainReleasesSlotAcrossReopenedStore proves a displaced
// worker that never returns stops blocking concurrency and terminal delivery
// once its lease expires, while independent work still runs before expiry.
func TestT0451ExpiredDrainReleasesSlotAcrossReopenedStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drain-reopen.db")
	s1, _ := openDrainTestStore(t, path)
	scope := Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "drain-reopen"}
	ctx := context.Background()
	require.NoError(t, s1.Ensure(ctx, scope))
	started := make(chan string, 2)
	never := make(chan struct{})
	v2Done := make(chan struct{}, 1)
	r1 := New(s1, func(_ context.Context, w Work) (Result, error) {
		started <- w.Run.ID
		if w.Run.Query == "v1" {
			<-never
			return Result{Answer: "late never delivered"}, nil
		}
		v2Done <- struct{}{}
		return Result{Answer: "independent v2", Usage: &Usage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}}, nil
	})
	r1.Poll = 10 * time.Second
	rev0 := int64(0)
	spawned, err := r1.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "worker_key", Name: "worker", Query: "v1", ExplicitPlan: true, ExpectedPlanRevision: &rev0,
	}})
	require.NoError(t, err)
	memberID, oldRun := spawned[0].MemberID, spawned[0].RunID
	r1.Tick(ctx)
	select {
	case got := <-started:
		require.Equal(t, oldRun, got)
	case <-time.After(5 * time.Second):
		t.Fatal("old worker did not start")
	}
	require.Eventually(t, func() bool {
		g := read(t, s1, scope)
		v := current(groupMemberByID(g, memberID))
		return v != nil && v.State == "running" && time.Now().Before(v.Lease)
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, r1.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "redo-v2", Expected: 0, Goal: "redo the task",
		AffectedRuns: []RunRef{{TaskID: memberID, RunID: oldRun}},
	}))
	rev1 := int64(1)
	reopened, err := r1.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "worker_key", Name: "worker", Query: "v2", ExplicitPlan: true, ExpectedPlanRevision: &rev1,
	}})
	require.NoError(t, err)
	newRun := reopened[0].RunID
	r1.Tick(ctx)
	select {
	case <-v2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("independent revised work must not be blocked by a live drain")
	}
	require.Eventually(t, func() bool {
		g := read(t, s1, scope)
		return current(groupMemberByID(g, memberID)).ID == newRun && current(groupMemberByID(g, memberID)).State == "succeeded"
	}, 5*time.Second, 10*time.Millisecond)
	live := read(t, s1, scope)
	require.True(t, live.HasLiveDrainingRun(time.Now()))
	require.Equal(t, 1, live.activeMemberSlots())
	finished, err := r1.Finish(ctx, scope, live.NextSequence)
	require.NoError(t, err)
	require.False(t, finished, "a live displaced worker blocks terminal completion")

	// Even if status were already completed, delivery/ReviewGoals must stay
	// fail-closed while the displaced lease is live.
	require.NoError(t, s1.Change(ctx, scope, func(g *Group) error {
		g.Status = "completed"
		return nil
	}))
	completedWithDrain := read(t, s1, scope)
	require.False(t, completedWithDrain.ReviewGoals(nil).Complete)
	drainReceipt := GoalReceipt{Ordinal: -1, Digest: strings.Repeat("a", 64)}
	require.ErrorIs(t, s1.ClaimDelivery(ctx, scope, 1, drainReceipt), ErrConflict)
	require.NoError(t, s1.Change(ctx, scope, func(g *Group) error {
		g.Status = "active"
		return nil
	}))

	// Expire the abandoned worker's lease without it ever returning, then
	// reopen the store as a fresh Runtime.
	require.NoError(t, s1.Change(ctx, scope, func(g *Group) error {
		old := findRun(groupMemberByID(g, memberID), oldRun)
		old.Lease = time.Now().Add(-time.Second)
		return nil
	}))
	expired := read(t, s1, scope)
	require.False(t, expired.HasLiveDrainingRun(time.Now()))
	require.Zero(t, expired.activeMemberSlots(), "an expired drain no longer holds a concurrency slot")

	s2, _ := openDrainTestStore(t, path)
	r2 := New(s2, nil)
	r2.Tick(ctx)
	released := read(t, s2, scope)
	oldAfterRelease := findRun(groupMemberByID(released, memberID), oldRun)
	require.NotNil(t, oldAfterRelease)
	require.Empty(t, oldAfterRelease.DrainingOwner, "a fresh runtime clears the expired drain marker")
	require.Equal(t, newRun, current(groupMemberByID(released, memberID)).ID)
	finished, err = r2.Finish(ctx, scope, released.NextSequence)
	require.NoError(t, err)
	require.True(t, finished, "completion succeeds after the drain lease expires without the old worker returning")
	done := read(t, s2, scope)
	require.True(t, done.ReviewGoals(nil).Complete)
	require.NoError(t, s2.ClaimDelivery(ctx, scope, 1, drainReceipt))
	require.NoError(t, s2.CommitDelivery(ctx, scope, 1, GoalReceipt{Ordinal: -1, Digest: drainReceipt.Digest, State: "sent"}, false))

	close(never)
	r1.workers.Wait()
	final := read(t, s2, scope)
	require.Equal(t, newRun, current(groupMemberByID(final, memberID)).ID,
		"the late worker cannot replace the successor after the reopened runtime released its drain")
	require.Equal(t, "interrupted", findRun(groupMemberByID(final, memberID), oldRun).State)
	require.Empty(t, findRun(groupMemberByID(final, memberID), oldRun).DrainingOwner)
}

// TestT0451ExpiredDrainReschedulesQueuedWorkAfterReopen proves a live drain
// still occupies the group's only concurrency slot, while lease expiry lets a
// fresh Runtime release that slot and run the queued successor even though the
// displaced worker never returns.
func TestT0451ExpiredDrainReschedulesQueuedWorkAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drain-reschedule.db")
	s1, _ := openDrainTestStore(t, path)
	scope := Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "drain-reschedule"}
	ctx := context.Background()
	require.NoError(t, s1.Ensure(ctx, scope))
	require.NoError(t, s1.Change(ctx, scope, func(g *Group) error {
		g.Config = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 1}
		return nil
	}))
	never := make(chan struct{})
	started := make(chan string, 1)
	r1 := New(s1, func(_ context.Context, w Work) (Result, error) {
		started <- w.Run.ID
		<-never
		return Result{Answer: "never returned"}, nil
	})
	r1.Poll = 10 * time.Second
	defer func() {
		close(never)
		r1.workers.Wait()
	}()
	rev0 := int64(0)
	spawned, err := r1.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "worker_key", Name: "worker", Query: "v1", ExplicitPlan: true, ExpectedPlanRevision: &rev0,
	}})
	require.NoError(t, err)
	memberID, oldRun := spawned[0].MemberID, spawned[0].RunID
	r1.Tick(ctx)
	select {
	case got := <-started:
		require.Equal(t, oldRun, got)
	case <-time.After(5 * time.Second):
		t.Fatal("old worker did not start")
	}
	require.Eventually(t, func() bool {
		g := read(t, s1, scope)
		v := current(groupMemberByID(g, memberID))
		return v != nil && v.State == "running" && time.Now().Before(v.Lease)
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, r1.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "redo-v2", Expected: 0, Goal: "redo the task",
		AffectedRuns: []RunRef{{TaskID: memberID, RunID: oldRun}},
	}))
	rev1 := int64(1)
	reopened, err := r1.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "worker_key", Name: "worker", Query: "v2", ExplicitPlan: true, ExpectedPlanRevision: &rev1,
	}})
	require.NoError(t, err)
	newRun := reopened[0].RunID
	r1.Tick(ctx)
	require.Eventually(t, func() bool {
		g := read(t, s1, scope)
		v := current(groupMemberByID(g, memberID))
		return v != nil && v.ID == newRun && v.State == "queued"
	}, 5*time.Second, 10*time.Millisecond, "the live drain still holds the only concurrency slot")
	select {
	case got := <-started:
		t.Fatalf("queued successor started while the old drain was live: %s", got)
	case <-time.After(100 * time.Millisecond):
	}

	require.NoError(t, s1.Change(ctx, scope, func(g *Group) error {
		findRun(groupMemberByID(g, memberID), oldRun).Lease = time.Now().Add(-time.Second)
		return nil
	}))
	s2, _ := openDrainTestStore(t, path)
	v2Done := make(chan struct{}, 1)
	r2 := New(s2, func(_ context.Context, w Work) (Result, error) {
		if w.Run.ID != newRun {
			return Result{}, ErrConflict
		}
		v2Done <- struct{}{}
		return Result{Answer: "successor ran after expiry"}, nil
	})
	r2.Tick(ctx)
	select {
	case <-v2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("new runtime did not reschedule the successor after the drain expired")
	}
	require.Eventually(t, func() bool {
		g := read(t, s2, scope)
		v := current(groupMemberByID(g, memberID))
		return v != nil && v.ID == newRun && v.State == "succeeded"
	}, 5*time.Second, 10*time.Millisecond)
	done := read(t, s2, scope)
	old := findRun(groupMemberByID(done, memberID), oldRun)
	require.Equal(t, "interrupted", old.State)
	require.Empty(t, old.DrainingOwner)
	require.Equal(t, newRun, current(groupMemberByID(done, memberID)).ID)
	require.Zero(t, done.activeMemberSlots())
}
