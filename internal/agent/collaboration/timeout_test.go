package collaboration

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestDeadlineCancelsActiveExecutionAndRejectsLateSuccess(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	result := make(chan error, 1)
	r := New(s, func(ctx context.Context, _ Work) (Result, error) {
		<-ctx.Done()
		result <- ctx.Err()
		return Result{Answer: "late answer", Usage: &Usage{PromptTokens: 1}}, nil
	})
	id, err := r.Spawn(ctx, scope, "key", "worker", "", "", "assignment")
	require.NoError(t, err)
	// A short remaining continuation window exercises the real deadline without
	// slowing the suite down by the ten-second minimum for new assignments.
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		deadline := time.Now().Add(400 * time.Millisecond)
		current(g.Members[0]).Deadline = &deadline
		return nil
	}))
	r.Tick(ctx)
	select {
	case err := <-result:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(3 * time.Second):
		t.Fatal("execution context did not time out")
	}
	r.workers.Wait()
	g := read(t, s, scope)
	require.Len(t, g.Events, 1)
	require.Equal(t, "timed_out", g.Events[0].Kind)
	require.NotContains(t, g.Events[0].Content, "late answer")
	require.Equal(t, 1, g.StatusViewForAdmin().Tasks[0].Usage.TotalTokens)
	require.NotContains(t, g.StatusView().Tasks[0].Actions, "retry")
	require.ErrorIs(t, r.Control(ctx, scope, id, current(g.Members[0]).ID, "retry", ""), ErrConflict)
	g = read(t, s, scope)
	require.Equal(t, "expired", g.Members[0].Clock.Terminal)
	require.Len(t, g.Members[0].Runs, 1, "an expired logical task cannot gain a new attempt")
}

func TestSafeFailureRetryBeforeDeadlineReusesOriginalClock(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, func(context.Context, Work) (Result, error) {
		return Result{}, errors.New("provider unavailable before side effect")
	})
	parent, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, parent.ParentOwner,
		&types.CollaborationConfig{MaxConcurrency: 1, TimeoutSeconds: 300}))
	id, err := r.Spawn(ctx, scope, "key", "worker", "", "", "assignment")
	require.NoError(t, err)
	r.Tick(ctx)
	r.workers.Wait()

	before := read(t, s, scope)
	member := before.Members[0]
	original := *member.Clock
	require.Equal(t, "failed", member.Clock.Terminal)
	require.Contains(t, before.StatusView().Tasks[0].Actions, "retry")
	require.True(t, original.Deadline.After(time.Now()))

	require.NoError(t, r.Control(ctx, scope, id, current(member).ID, "retry", ""))
	after := read(t, s, scope)
	member = after.Members[0]
	require.Len(t, member.Runs, 2)
	require.Equal(t, original.StartedAt, member.Clock.StartedAt)
	require.Equal(t, original.Deadline, member.Clock.Deadline)
	require.Equal(t, original.TimeoutSeconds, member.Clock.TimeoutSeconds)
	require.Empty(t, member.Clock.Terminal)
	require.Equal(t, original.Deadline, *current(member).Deadline)
}

func TestDeadlineFencesApprovalContinuationAndWaitsForBrokerCleanup(t *testing.T) {
	r, w := promptWork(t)
	ctx := t.Context()
	require.NoError(t, r.Store.Change(ctx, w.Scope, func(g *Group) error {
		past := time.Now().Add(-time.Second)
		current(g.Members[0]).Deadline = &past
		return nil
	}))
	require.NoError(t, r.ReconcilePrompt(ctx, w, PromptState{ID: w.Run.PromptID, Status: "answered"}))
	r.Tick(ctx)
	g := read(t, r.Store, w.Scope)
	require.Len(t, g.Events, 1)
	require.Equal(t, "timed_out", g.Events[0].Kind)
	require.Empty(t, g.StatusView().Tasks[0].Actions)
	done, err := r.Finish(ctx, w.Scope, g.NextSequence)
	require.NoError(t, err)
	require.False(t, done)
	require.NoError(t, r.ClearCanceledPrompt(ctx, w))
	done, err = r.Finish(ctx, w.Scope, g.NextSequence)
	require.NoError(t, err)
	require.True(t, done)
	require.ErrorIs(t, r.Control(ctx, w.Scope, w.Member.ID, w.Run.ID, "retry", ""), ErrClosed)
}

func TestLateWorkerAfterTimeoutMergesOnlyProvableAccounting(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	r := New(s, func(context.Context, Work) (Result, error) {
		close(started)
		<-release
		return Result{
			Answer: "late answer", Evidence: "late evidence",
			Artifacts: types.MessageArtifacts{{
				URL: "provider://late", FileName: "late.txt", FileType: ".txt",
			}},
			MessageID: "late-message", ModelID: "model-late", ConsumedSequence: 4,
			Usage: &Usage{PromptTokens: 102, CompletionTokens: 32, TotalTokens: 144},
		}, nil
	})
	parent, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, parent.ParentOwner,
		&types.CollaborationConfig{MaxConcurrency: 1, TimeoutSeconds: 300}))
	_, err = r.Spawn(ctx, scope, "member", "worker", "agent", "{}", "assignment")
	require.NoError(t, err)
	r.Tick(ctx)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not start")
	}

	past := time.Now().Add(-time.Second)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		m.Clock.Deadline, v.Deadline = past, &past
		v.Result = Result{
			Usage:   &Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
			ModelID: "model-early", ConsumedSequence: 1, MessageID: "earlier-message",
		}
		return nil
	}))
	r.Tick(ctx)
	before := read(t, s, scope)
	run := current(before.Members[0])
	require.Equal(t, "timed_out", run.State)
	require.NotEmpty(t, run.DrainingOwner, "the timeout must win before the late worker returns")
	require.Equal(t, 15, run.Result.Usage.TotalTokens)
	require.Len(t, before.Events, 1)

	unblock()
	r.workers.Wait()
	after := read(t, s, scope)
	run = current(after.Members[0])
	require.Equal(t, "timed_out", run.State)
	require.Empty(t, run.DrainingOwner)
	require.False(t, run.RetrySafe)
	require.Equal(t, 144, run.Result.Usage.TotalTokens)
	require.Equal(t, 102, run.Result.Usage.PromptTokens)
	require.Equal(t, 32, run.Result.Usage.CompletionTokens)
	require.Equal(t, "model-late", run.Result.ModelID)
	require.Equal(t, int64(4), run.Result.ConsumedSequence)
	require.Equal(t, "earlier-message", run.Result.MessageID)
	require.Empty(t, run.Result.Answer)
	require.Empty(t, run.Result.Evidence)
	require.Empty(t, run.Result.Artifacts)
	require.Len(t, after.Events, 1, "late business output must not be published")
	require.NotContains(t, after.Events[0].Content, "late")
	require.Equal(t, 144, after.StatusViewForAdmin().Tasks[0].Usage.TotalTokens)
	require.Equal(t, "model-late", after.StatusViewForAdmin().Tasks[0].ModelID)
}

func TestMergeLateAccountingIsMonotonicAndEvidenceOnly(t *testing.T) {
	dst := Result{
		Usage:   &Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7},
		ModelID: "known-model", ConsumedSequence: 2, MessageID: "terminal-message",
	}
	mergeLateAccounting(&dst, Result{
		Answer: "late", Evidence: "late", MessageID: "late-message", ModelID: "invalid\nmodel",
		ConsumedSequence: 1, Usage: &Usage{PromptTokens: 3, CompletionTokens: 1, TotalTokens: 4},
	})
	require.Equal(t, 7, dst.Usage.TotalTokens)
	require.Equal(t, "known-model", dst.ModelID)
	require.Equal(t, int64(2), dst.ConsumedSequence)
	require.Equal(t, "terminal-message", dst.MessageID)
	require.Empty(t, dst.Answer)
	require.Empty(t, dst.Evidence)

	mergeLateAccounting(&dst, Result{
		Usage:   &Usage{PromptTokens: 8, CompletionTokens: 4, TotalTokens: 12},
		ModelID: "new-model", ConsumedSequence: 3,
	})
	require.Equal(t, 12, dst.Usage.TotalTokens)
	require.Equal(t, 8, dst.Usage.PromptTokens)
	require.Equal(t, 4, dst.Usage.CompletionTokens)
	require.Equal(t, "new-model", dst.ModelID)
	require.Equal(t, int64(3), dst.ConsumedSequence)
}

func TestRecoveredLimitsCanOnlyShrinkAndKeepOriginalStart(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	cfg := &types.CollaborationConfig{MaxConcurrency: 4, TimeoutSeconds: 300}
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, cfg))
	_, err = r.Spawn(ctx, scope, "one", "worker", "", "", "task")
	require.NoError(t, err)
	started := time.Now().Add(-time.Minute)
	legacyDeadline := started.Add(300 * time.Second)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		v := current(g.Members[0])
		v.Attempt, v.State = 1, "queued"
		// Pre-upgrade aggregate: only the run's legacy start/deadline exist.
		v.StartedAt, v.Deadline = &started, &legacyDeadline
		return nil
	}))
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner,
		&types.CollaborationConfig{MaxConcurrency: 1, TimeoutSeconds: 10}))
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, cfg))
	g := read(t, s, scope)
	require.Equal(t, 1, g.Config.MaxConcurrency)
	require.Equal(t, 10, g.Config.TimeoutSeconds)
	m := current(g.Members[0])
	require.True(t, m.Deadline.Equal(started.Add(10*time.Second)))
	require.NotNil(t, g.Members[0].Clock, "legacy timer is materialized before tightening")
	require.True(t, started.Equal(g.Members[0].Clock.StartedAt), "tightening never refreshes the start")
	require.Equal(t, TaskClockSourcePolicyTightened, g.Members[0].Clock.Source)
	r.Tick(ctx)
	g = read(t, s, scope)
	require.Equal(t, "timed_out", current(g.Members[0]).State)
	require.NotContains(t, g.StatusView().Tasks[0].Actions, "retry")
}

func TestNonCooperativeWorkerLosesAuthorityBeforeItsSlot(t *testing.T) {
	s, scope := testStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan Work, 2)
	release := make(chan struct{})
	r := New(s, func(_ context.Context, w Work) (Result, error) {
		started <- w
		if w.Member.Name == "first" {
			<-release // simulate a provider that ignores context cancellation
			return Result{Answer: "late"}, nil
		}
		return Result{Answer: "next"}, nil
	})
	defer func() {
		cancel()
		select {
		case <-release:
		default:
			close(release)
		}
		r.workers.Wait()
	}()
	r.Concurrency = 1
	_, err := r.SpawnBatch(ctx, scope, []SpawnRequest{
		{Key: "one", Name: "first", Query: "one"}, {Key: "two", Name: "second", Query: "two"},
	})
	require.NoError(t, err)
	r.Tick(ctx)
	eventually(t, func() bool { return len(started) == 1 })
	w := <-started
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		expired := time.Now().Add(-time.Second)
		current(g.Members[0]).Deadline = &expired
		return nil
	}))
	r.Tick(ctx)
	r.Tick(ctx)
	g := read(t, s, scope)
	require.Len(t, g.Events, 1)
	require.Equal(t, "timed_out", g.Events[0].Kind)
	require.ErrorIs(t, r.CheckOwner(ctx, w), ErrConflict)
	require.ErrorIs(t, r.Control(ctx, scope, w.Member.ID, w.Run.ID, "retry", ""), ErrConflict)
	require.Equal(t, "queued", current(g.Members[1]).State)
	require.Empty(t, current(g.Members[0]).Owner)
	close(release)
	r.workers.Wait()
	r.Tick(ctx)
	r.workers.Wait()
	g = read(t, s, scope)
	require.Len(t, g.Events, 2)
	require.NotContains(t, g.Events[0].Content, "late")
	require.Equal(t, "succeeded", current(g.Members[1]).State)
	require.Empty(t, current(g.Members[0]).DrainingOwner)
}
