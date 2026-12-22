package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func executionStore(t *testing.T, path string) *Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path+"?_journal_mode=WAL&_busy_timeout=5000"), &gorm.Config{})
	require.NoError(t, err)
	sql, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sql.Close()) })
	require.NoError(t, db.AutoMigrate(&Record{}, &PayloadRecord{}, &ChildRecord{}))
	return NewStore(db)
}

// Terminate the writer process without Go cleanups so no callback can
// manufacture a checkpoint after the simulated crash.
func TestExecutionCheckpointCrashRecovery(t *testing.T) {
	scope := Scope{TenantID: 7, UserID: "imc:checkpoint", SessionID: "synthetic", ID: "parent"}
	ctx := t.Context()
	if phase := os.Getenv("OCTO_TEST_CHECKPOINT_PHASE"); phase != "" {
		r := New(executionStore(t, os.Getenv("OCTO_TEST_CHECKPOINT_FILE")), nil)
		b, err := r.AcquireLocalParent(ctx, scope)
		require.NoError(t, err)
		require.NoError(t, r.ConfigureLocal(ctx, scope, b.ParentOwner, nil))
		if phase == "before" {
			os.Exit(77)
		}
		_, err = r.Spawn(b.Context(ctx), scope, "request", "worker", "", "", "private assignment")
		require.NoError(t, err)
		if phase == "dispatched" {
			os.Exit(77)
		}
		require.NoError(t, b.RecordSummary(ctx, "private turn ID", 0))
		if phase == "summary" {
			os.Exit(77)
		}
		claim, err := b.BeginEffect(ctx, "private call", "write", []byte(`{"secret":"private value"}`))
		require.NoError(t, err)
		if phase == "unknown" {
			os.Exit(77)
		}
		require.NoError(t, claim.Finish(ctx))
		if phase == "cancelled" {
			require.NoError(t, r.CancelChannel(b.Context(ctx), scope, nil))
		}
		os.Exit(77)
	}
	for _, phase := range []string{"before", "dispatched", "summary", "unknown", "done", "cancelled"} {
		t.Run(phase, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "checkpoint.db")
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestExecutionCheckpointCrashRecovery$")
			cmd.Env = append(os.Environ(), "OCTO_TEST_CHECKPOINT_PHASE="+phase, "OCTO_TEST_CHECKPOINT_FILE="+path)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, "%s", output)
			require.Equal(t, 77, exit.ExitCode(), "%s", output)
			s := executionStore(t, path)
			g := read(t, s, scope)
			p := g.ExecutionPoint()
			require.False(t, p.Legacy)
			data, err := json.Marshal([]any{g.Execution, p})
			require.NoError(t, err)
			require.NotContains(t, string(data), "private")
			require.NotContains(t, string(data), g.ParentOwner)
			if phase == "before" {
				require.Empty(t, p.Pending)
				return
			}
			if phase == "cancelled" {
				require.Equal(t, "cancelled", p.Phase)
				require.Empty(t, p.Pending)
			} else {
				require.Len(t, p.Pending, 1)
			}
			if phase == "dispatched" {
				require.Empty(t, p.Summaries)
				return
			}
			require.Len(t, p.Summaries, 1)
			require.Equal(t, phase == "unknown", p.AwaitingReconciliation)
			if phase == "done" || phase == "cancelled" {
				require.Len(t, p.Completed, 1)
			}
			foreign := &Binding{Scope: scope, Runtime: New(s, nil), ParentOwner: g.ParentOwner}
			_, err = foreign.BeginEffect(ctx, "private call", "write", nil)
			require.ErrorIs(t, err, ErrScope)
		})
	}
}

func TestExecutionCheckpointEffectFence(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	args := []byte(`{"v":1,"target":"private"}`)
	first, err := b.BeginEffect(ctx, "a", "tool", args)
	require.NoError(t, err)
	_, err = b.BeginEffect(ctx, "other", "tool", []byte(`{"target":"private", "v":1}`))
	require.ErrorIs(t, err, ErrEffectPending)
	require.ErrorIs(t, b.RestorePlan(ctx), ErrEffectPending)
	_, err = b.BeginEffect(ctx, "a", "other-tool", args)
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, first.Finish(ctx))
	next, err := b.BeginEffect(ctx, "new-id", "tool", args)
	require.NoError(t, err)
	require.NoError(t, next.Finish(ctx))
	require.NoError(t, b.RestorePlan(ctx))
	_, err = b.BeginEffect(ctx, "a", "tool", args)
	require.ErrorIs(t, err, ErrEffectCompleted)
	_, err = b.BeginEffect(ctx, "a", "other-tool", args)
	require.ErrorIs(t, err, ErrConflict)
	_, err = b.BeginEffect(ctx, "a", "tool", []byte("{}"))
	require.ErrorIs(t, err, ErrConflict)
	late, err := b.BeginEffect(ctx, "b", "tool", []byte("different"))
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { g.ParentLease = time.Now().Add(-time.Second); return nil }))
	require.ErrorIs(t, late.Finish(ctx), ErrConflict)
	restarted := New(NewStore(s.db), nil)
	resume, err := restarted.AcquireParent(ctx, scope)
	require.NoError(t, err)
	_, err = resume.BeginEffect(ctx, "changed", "tool", args)
	require.ErrorIs(t, err, ErrEffectCompleted)
	require.ErrorIs(t, resume.RestorePlan(ctx), ErrEffectPending)
}

func TestExecutionPointClockSources(t *testing.T) {
	started := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	until := started.Add(time.Minute)
	v := &Run{ID: "private-run", State: "queued", StartedAt: &started, Deadline: &until}
	m := &Member{ID: "private-member", Runs: []*Run{v}}
	g := &Group{Execution: &ExecutionJournal{Version: 1}, Members: []*Member{m}}
	key := checkpointKey("member", v.ID)
	p := g.ExecutionPoint()
	require.True(t, p.RootDeadline.IsZero())
	require.False(t, p.RunClocks[key].LocalStart)
	v.State, v.Attempt = "running", 1
	require.True(t, g.ExecutionPoint().RunClocks[key].LocalStart)
	m.Target.Kind = MemberOctoProduct
	v.Remote = &ExecutionHandle{MemberID: m.ID, RunID: v.ID, RequestID: "private-request", Attempt: 1, Deadline: until}
	c := g.ExecutionPoint().RunClocks[key]
	require.True(t, c.Remote)
	require.False(t, c.LocalStart)
	require.False(t, c.DispatchConfirmed)
	v.Remote.Receipt, v.Remote.TurnID = "private-receipt", "private-turn"
	v.Remote.Attempt = 2
	require.False(t, g.ExecutionPoint().RunClocks[key].DispatchConfirmed)
	v.Remote.Attempt = 1
	p = g.ExecutionPoint()
	require.True(t, p.RunClocks[key].DispatchConfirmed)
	require.False(t, p.RunClocks[key].LocalStart)
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private")
}

func TestExecutionCheckpointClocksSurviveRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "clocks.db")
	s := executionStore(t, path)
	scope := Scope{TenantID: 7, UserID: "u", SessionID: "clocks", ID: "parent"}
	require.NoError(t, s.Ensure(ctx, scope))
	started := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	localEnd := started.Add(time.Minute)
	remoteEnd := started.Add(2 * time.Minute)
	rootEnd := started.Add(time.Hour)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.RootStartedAt, g.Deadline = started.Add(-time.Minute), rootEnd
		g.Members = []*Member{
			{ID: "m1", Name: "paused", Runs: []*Run{
				{ID: "prior", State: "failed", Attempt: 1, StartedAt: &started, Deadline: &localEnd},
				{ID: "local", State: "running", Attempt: 2, Paused: true, StartedAt: &started, Deadline: &localEnd},
			}},
			{ID: "m2", Name: "external", Target: MemberRef{Kind: MemberOctoProduct, Ref: "product", Version: 1}, Runs: []*Run{
				{ID: "remote", State: "running", Attempt: 1, StartedAt: &started, Deadline: &remoteEnd},
			}},
			{ID: "m3", Name: "pending", Runs: []*Run{{ID: "queued", State: "queued"}}},
		}
		return nil
	}))
	p := read(t, s, scope).ExecutionPoint()
	db, err := s.db.DB()
	require.NoError(t, err)
	require.NoError(t, db.Close())
	restored := read(t, executionStore(t, path), scope)
	got := restored.ExecutionPoint()
	require.Equal(t, p, got)
	require.Len(t, got.RunClocks, 4)
	require.Equal(t, rootEnd, got.RootDeadline)
	require.Equal(t, started.Add(-time.Minute), got.RootStartedAt)
	require.Equal(t, RunClock{}, got.RunClocks[checkpointKey("member", "queued")])
	for _, runID := range []string{"local", "prior"} {
		require.Equal(t, RunClock{StartedAt: started, Deadline: localEnd, LocalStart: true}, got.RunClocks[checkpointKey("member", runID)])
	}
	require.Equal(t, RunClock{StartedAt: started, Deadline: remoteEnd, Remote: true}, got.RunClocks[checkpointKey("member", "remote")])
	*current(restored.Members[0]).Deadline = time.Time{}
	*current(restored.Members[0]).StartedAt = time.Time{}
	require.Equal(t, p, got, "checkpoint clocks must not alias mutable runs")
}

func TestExecutionCheckpointProjection(t *testing.T) {
	g := &Group{
		Execution:    &ExecutionJournal{Version: 1},
		PlanRevision: 2, NextSequence: 17, Status: "active",
		ParentWait:   &ParentWait{After: 11, Snapshot: []byte("private")},
		ModelSettled: ModelTotals{Calls: 2, Tokens: 10, Unknown: 1},
		SettledBreakdown: &types.CollaborationUsage{
			Total:    types.AttemptTotals{Calls: 2, TotalTokens: 10, Unknown: 1},
			Business: types.AttemptTotals{Calls: 1, Unknown: 1},
			Summary:  types.AttemptTotals{Calls: 1, TotalTokens: 10},
			Retry:    types.AttemptTotals{Calls: 1, TotalTokens: 10},
		},
		ModelAccount: &ModelAccount{Attempts: []ModelAttempt{{Finished: false, Ticket: "private"}}},
	}
	p := g.ExecutionPoint()
	require.Equal(t, "waiting", p.Phase)
	require.Equal(t, int64(17), p.Event)
	require.Equal(t, int64(11), p.Consumed)
	require.Equal(t, 3, p.Attempts)
	require.Equal(t, int64(10), p.TotalTokens)
	require.Equal(t, 1, p.MissingUsage)
	require.Equal(t, 1, p.Unsettled)
	require.EqualValues(t, 10, p.Usage.Summary.TotalTokens)
	require.EqualValues(t, 10, p.Usage.Retry.TotalTokens)
	g.SettledBreakdown = nil
	legacy := g.ExecutionPoint()
	require.Equal(t, 2, legacy.MissingUsage)
	require.Zero(t, legacy.TotalTokens)
	require.Equal(t, 3, legacy.Attempts)
	body, err := json.Marshal(p)
	require.NoError(t, err)
	require.NotContains(t, string(body), "private")
	require.Equal(t, effectFingerprint("s", "tool", []byte(`{"b":2,"a":1000000000000000001}`)), effectFingerprint("s", "tool", []byte(`{"a":1000000000000000001, "b":2}`)))
	require.NotEqual(t, effectFingerprint("s", "tool", []byte("1000000000000000001")), effectFingerprint("s", "tool", []byte("1000000000000000002")))
}

func TestExecutionCheckpointPauseAndLateCallbacks(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := t.Context()
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	_, err = r.Spawn(b.Context(ctx), scope, "request", "child", "", "", "work")
	require.NoError(t, err)
	var work Work
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		v.State, v.Owner, v.Lease = "running", "actor", time.Now().Add(time.Minute)
		v.claimParent = g.ParentOwner
		work = Work{Scope: scope, Member: *m, Run: *v}
		return nil
	}))
	child := &Binding{Runtime: r, Scope: scope, Child: &work}
	require.NoError(t, r.Control(ctx, scope, work.Member.ID, work.Run.ID, "pause", ""))
	_, err = child.BeginEffect(ctx, "first", "tool", nil)
	require.ErrorIs(t, err, ErrConflict)
	p := read(t, s, scope).ExecutionPoint()
	require.Len(t, p.Pending, 1)
	require.NoError(t, r.Control(ctx, scope, work.Member.ID, work.Run.ID, "resume", ""))
	claim, err := child.BeginEffect(ctx, "second", "tool", nil)
	require.NoError(t, err)
	require.NoError(t, r.Cancel(ctx, scope))
	require.Error(t, claim.Finish(ctx))
	require.True(t, read(t, s, scope).ExecutionPoint().AwaitingReconciliation)
}

func TestExecutionCheckpointDeliveryAndLegacy(t *testing.T) {
	r, scope, _ := goalFixture(t, "author")
	s, ctx := r.Store, t.Context()
	digest := strings.Repeat("b", 64)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { goalResult(g, g.Members[0], digest); return nil }))
	done, err := r.Finish(ctx, scope, 1)
	require.NoError(t, err)
	require.True(t, done)
	ref := read(t, s, scope).ReviewGoals(nil).Items[0].Requirements[0]
	require.NoError(t, s.ClaimDelivery(ctx, scope, 0, ref))
	s = NewStore(s.db)
	p := read(t, s, scope).ExecutionPoint()
	require.True(t, p.AwaitingReconciliation)
	require.Empty(t, p.Saved)
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, ref), ErrConflict)
	ref.State = "saved"
	require.NoError(t, s.CommitDelivery(ctx, scope, 0, ref, false))
	p = read(t, NewStore(s.db), scope).ExecutionPoint()
	require.False(t, p.AwaitingReconciliation)
	require.Equal(t, []string{digest}, p.Saved)
	require.Equal(t, int64(1), p.Event)
}

func TestExecutionCheckpointRejectLegacyAndForeignPlan(t *testing.T) {
	s, scope := testStore(t)
	ctx := context.Background()
	r := New(s, nil)
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { g.Execution = nil; return nil }))
	require.True(t, read(t, s, scope).ExecutionPoint().Legacy)
	require.ErrorIs(t, b.RestorePlan(ctx), ErrEffectPending)
	_, err = b.BeginEffect(ctx, "id", "tool", nil)
	require.True(t, errors.Is(err, ErrEffectPending))
}
