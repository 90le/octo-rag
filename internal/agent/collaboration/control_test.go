package collaboration

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestConfigureFreezesTeamAndAtomicallyAdmitsMembers(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.Members = []*Member{{
			ID: "inherited", Name: "review", Inherited: true,
			Runs: []*Run{{ID: "old", Inherited: true, State: "succeeded"}},
		}}
		return nil
	}))
	cfg := &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, MaxConcurrency: 1, TimeoutSeconds: 20,
		Members: []types.CollaborationMember{{Name: "review", SkillNames: []string{}}, {Name: "summary"}},
	}
	require.ErrorIs(t, r.Configure(ctx, scope, "not-owner", cfg), ErrConflict)
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, cfg))
	cfg.MaxConcurrency = 3
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, cfg))
	g := read(t, s, scope)
	require.Equal(t, 1, g.Config.MaxConcurrency)
	require.NotNil(t, g.Config.Members[0].SkillNames)
	require.Empty(t, g.Members)
	_, err = r.Spawn(ctx, scope, "outside", "unlisted", "", "", "unexpected")
	require.ErrorIs(t, err, ErrScope)
	_, err = r.Spawn(ctx, scope, "other", "review", "different", "", "unexpected")
	require.ErrorIs(t, err, ErrScope)
	bad := []SpawnRequest{{Key: "a", Name: "review", Query: "read"}, {Key: "b", Name: "review", Query: "check"}}
	_, err = r.SpawnBatch(b.Context(ctx), scope, bad)
	require.Error(t, err)
	require.Empty(t, read(t, s, scope).Members, "no worker from a rejected batch can run")
	bad[1].Name = "summary"
	ids, err := r.SpawnBatch(b.Context(ctx), scope, bad)
	require.NoError(t, err)
	repeated, err := r.SpawnBatch(b.Context(ctx), scope, bad)
	require.NoError(t, err)
	require.Equal(t, ids, repeated)
	_, err = r.Spawn(ctx, scope, "a", "summary", "", "", "crossed key")
	require.ErrorIs(t, err, ErrConflict)
	require.NotEqual(t, "inherited", ids[0])
	require.Len(t, read(t, s, scope).Members, 2)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentLease = time.Time{}
		return nil
	}))
	next := scope
	next.ID = uuid.NewString()
	resumed, err := r.AcquireParent(ctx, next)
	require.NoError(t, err)
	require.True(t, resumed.Recovered)
	require.NoError(t, r.Configure(ctx, resumed.Scope, resumed.ParentOwner, nil))
	require.Equal(t, 1, read(t, s, scope).Config.MaxConcurrency)
	require.ErrorIs(t, r.Configure(ctx, scope, b.ParentOwner, cfg), ErrConflict)
}

func TestGroupLimitAndQueuedPauseAcrossSchedulers(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	started := make(chan Work, 3)
	release := make(chan struct{})
	run := func(ctx context.Context, w Work) (Result, error) {
		started <- w
		select {
		case <-release:
			return Result{Answer: "ok"}, nil
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
	r := New(s, run)
	other := New(NewStore(s.db), run)
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, &types.CollaborationConfig{MaxConcurrency: 1, TimeoutSeconds: 10}))
	ids, err := r.SpawnBatch(ctx, scope, []SpawnRequest{
		{Key: "one", Name: "first", Query: "one"}, {Key: "two", Name: "second", Query: "two"},
	})
	require.NoError(t, err)
	initial := read(t, s, scope).StatusView().Tasks[0]
	require.ErrorIs(t, r.Control(ctx, scope, "first", initial.RunID, "pause", ""), ErrScope)
	require.NoError(t, r.ControlAtVersion(ctx, scope, ids[0], initial.RunID, "pause", "", 0))
	r.Tick(ctx)
	eventually(t, func() bool { return len(started) == 1 })
	w := <-started
	require.Equal(t, ids[1], w.Member.ID)
	require.NotNil(t, w.Run.Deadline)
	require.NoError(t, other.ControlAtVersion(ctx, scope, ids[0], initial.RunID, "resume", "", 1))
	require.ErrorIs(t, r.ControlAtVersion(ctx, scope, ids[0], initial.RunID, "pause", "", 0), ErrConflict)
	other.Tick(ctx)
	require.Equal(t, "queued", read(t, s, scope).StatusView().Tasks[0].Status)
	close(release)
	r.workers.Wait()
	other.Tick(ctx)
	other.workers.Wait()
	require.Len(t, started, 1)
	require.Equal(t, ids[0], (<-started).Member.ID)
	require.Len(t, read(t, s, scope).Events, 2)
}

func TestRunningPauseRetainsLeaseAndRevalidatesTool(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	authStarted := make(chan struct{})
	release := make(chan struct{})
	var checks, executed atomic.Int32
	r := New(s, nil)
	r.Lease, r.Poll = 600*time.Millisecond, 5*time.Millisecond
	r.Run = func(ctx context.Context, w Work) (Result, error) {
		err := r.GuardTool(ctx, w, func(ctx context.Context) error {
			if checks.Add(1) == 1 {
				close(authStarted)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return errors.New("access changed while paused")
		})
		if err == nil {
			executed.Add(1)
		}
		return Result{}, err
	}
	id, err := r.Spawn(ctx, scope, "key", "worker", "", "", "question")
	require.NoError(t, err)
	r.Tick(ctx)
	select {
	case <-authStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not reach its authorization guard")
	}
	g := read(t, s, scope)
	v := current(g.Members[0])
	require.NoError(t, r.Control(ctx, scope, id, v.ID, "pause", ""))
	close(release)
	eventually(t, func() bool {
		return current(read(t, s, scope).Members[0]).Lease.After(v.Lease)
	})
	g = read(t, s, scope)
	require.Equal(t, "paused", g.StatusView().Tasks[0].Status)
	require.Empty(t, g.Events)
	require.Equal(t, int32(1), checks.Load())
	require.NoError(t, r.Control(ctx, scope, id, v.ID, "resume", ""))
	r.workers.Wait()
	require.Equal(t, int32(2), checks.Load())
	require.Zero(t, executed.Load())
	g = read(t, s, scope)
	require.Equal(t, "failed", g.StatusView().Tasks[0].Status)
	require.Len(t, g.Members[0].Runs, 1)
}

func TestRetryAndTakeoverFenceOldExecutors(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	var calls atomic.Int32
	started := make(chan Work, 1)
	r := New(s, func(ctx context.Context, w Work) (Result, error) {
		if calls.Add(1) == 1 {
			return Result{Usage: &Usage{PromptTokens: 30}}, errors.New("temporary model failure")
		}
		started <- w
		<-ctx.Done()
		return Result{Answer: "late completion"}, nil
	})
	id, err := r.Spawn(ctx, scope, "key", "worker", "", "", "original assignment")
	require.NoError(t, err)
	r.Tick(ctx)
	r.workers.Wait()
	g := read(t, s, scope)
	old := current(g.Members[0])
	require.Contains(t, g.StatusView().Tasks[0].Actions, "retry")
	require.NoError(t, r.Control(ctx, scope, id, old.ID, "retry", ""))
	require.ErrorIs(t, r.Control(ctx, scope, id, old.ID, "retry", ""), ErrConflict)
	r.Tick(ctx)
	eventually(t, func() bool { return len(started) == 1 })
	w := <-started
	require.NotEqual(t, old.ID, w.Run.ID)
	require.Equal(t, old.Query, w.Run.Query)
	require.NoError(t, r.Control(ctx, scope, id, w.Run.ID, "pause", ""))
	require.NoError(t, r.Control(ctx, scope, id, w.Run.ID, "takeover", "human conclusion"))
	r.workers.Wait()
	require.ErrorIs(t, r.CheckOwner(ctx, w), ErrConflict)
	require.ErrorIs(t, r.Control(ctx, scope, id, w.Run.ID, "resume", ""), ErrConflict)
	_, err = r.Send(ctx, scope, "new", id, "try again", w.Run.ID, true)
	require.Error(t, err)
	g = read(t, s, scope)
	require.Len(t, g.Events, 2)
	require.Equal(t, "taken_over", g.Events[1].Kind)
	require.Contains(t, g.Events[1].Content, "human conclusion")
	require.NotContains(t, g.Events[1].Content, "late completion")
	require.Equal(t, 30, g.StatusViewForAdmin().Tasks[0].Usage.TotalTokens)
	require.Equal(t, int32(2), calls.Load())
}

func TestNoRetryAfterToolPanicOrPendingApproval(t *testing.T) {
	for _, kind := range []string{"tool", "panic", "recovered_panic", "approval"} {
		t.Run(kind, func(t *testing.T) {
			s, scope := testStore(t)
			ctx := t.Context()
			r := New(s, nil)
			r.Run = func(ctx context.Context, w Work) (Result, error) {
				switch kind {
				case "panic":
					panic("PRIVATE_PROVIDER_ERROR")
				case "recovered_panic":
					return Result{Uncertain: true, Answer: "PRIVATE_PROVIDER_ERROR"}, errors.New("PRIVATE_PROVIDER_ERROR")
				case "approval":
					return Result{Suspended: true}, r.AwaitPrompt(ctx, w, PromptState{ID: "pending"})
				default:
					if err := r.GuardTool(ctx, w, func(context.Context) error { return nil }); err != nil {
						return Result{}, err
					}
					return Result{}, fmt.Errorf("tool failure")
				}
			}
			id, err := r.Spawn(ctx, scope, "key", "worker", "", "", "original assignment")
			require.NoError(t, err)
			r.Tick(ctx)
			r.workers.Wait()
			g := read(t, s, scope)
			v := current(g.Members[0])
			require.NotContains(t, g.StatusView().Tasks[0].Actions, "retry")
			require.NotContains(t, g.Events[0].Content, "PRIVATE_PROVIDER_ERROR")
			require.ErrorIs(t, r.Control(ctx, scope, id, v.ID, "retry", ""), ErrConflict)
			if kind == "approval" {
				require.Empty(t, g.StatusView().Tasks[0].Actions)
				require.ErrorIs(t, r.Control(ctx, scope, id, v.ID, "takeover", "ok"), ErrConflict)
			}
		})
	}
}

func TestConcurrentRetriesConsumeExactlyOneTurnAndRespectBudget(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, func(context.Context, Work) (Result, error) {
		return Result{}, errors.New("model unavailable")
	})
	other := New(NewStore(s.db), nil)
	id, err := r.Spawn(ctx, scope, "spawn", "task", "", "", "original")
	require.NoError(t, err)
	for turn := 1; turn <= 8; turn++ {
		r.Tick(ctx)
		r.workers.Wait()
		g := read(t, s, scope)
		require.Len(t, g.Members[0].Runs, turn)
		require.Len(t, g.Events, turn)
		v := current(g.Members[0])
		if turn == 8 {
			require.Empty(t, g.StatusView().Tasks[0].Actions)
			require.ErrorIs(t, r.Control(ctx, scope, id, v.ID, "retry", ""), ErrConflict)
			break
		}
		results := make(chan error, 2)
		for _, instance := range []*Runtime{r, other} {
			go func() {
				results <- instance.ControlAtVersion(ctx, scope, id, v.ID, "retry", "", v.ControlVersion)
			}()
		}
		first, second := <-results, <-results
		if first != nil {
			first, second = second, first
		}
		require.NoError(t, first)
		require.ErrorIs(t, second, ErrConflict)
	}
}

func TestRunningToolCannotBeTakenOverBeforeApprovalIsRegistered(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	r.Run = func(ctx context.Context, w Work) (Result, error) {
		if err := r.GuardTool(ctx, w, func(context.Context) error { return nil }); err != nil {
			return Result{}, err
		}
		err := r.Control(ctx, scope, w.Member.ID, w.Run.ID, "takeover", "approve")
		if !errors.Is(err, ErrConflict) {
			return Result{}, fmt.Errorf("takeover error = %v", err)
		}
		return Result{Suspended: true}, r.AwaitPrompt(ctx, w, PromptState{ID: "approval"})
	}
	_, err := r.Spawn(ctx, scope, "key", "worker", "", "", "read")
	require.NoError(t, err)
	r.Tick(ctx)
	r.workers.Wait()
	g := read(t, s, scope)
	require.Equal(t, "waiting", g.StatusView().Tasks[0].Status)
	require.Empty(t, g.StatusView().Tasks[0].Actions)
	require.Len(t, g.Events, 1)
	require.Equal(t, "waiting", g.Events[0].Kind)
}

func TestTemplateAndExplicitEmptyRosterDoNotInheritLegacyGrants(t *testing.T) {
	for _, previousTemplate := range []bool{false, true} {
		t.Run(fmt.Sprintf("previous_template=%t", previousTemplate), func(t *testing.T) {
			s, scope := testStore(t)
			ctx := t.Context()
			r := New(s, func(context.Context, Work) (Result, error) { return Result{}, nil })
			b, err := r.AcquireParent(ctx, scope)
			require.NoError(t, err)
			var previous, next *types.CollaborationConfig
			if previousTemplate {
				previous = &types.CollaborationConfig{Members: []types.CollaborationMember{{Name: "worker"}}}
			} else {
				next = &types.CollaborationConfig{Members: []types.CollaborationMember{}}
			}
			require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, previous))
			_, err = r.Spawn(ctx, scope, "one", "worker", "", "old grant", "old task")
			require.NoError(t, err)
			r.Tick(ctx)
			r.workers.Wait()
			finished, err := r.Finish(ctx, scope, read(t, s, scope).NextSequence)
			require.NoError(t, err)
			require.True(t, finished)
			scope.ID = uuid.NewString()
			b, err = r.AcquireParent(ctx, scope)
			require.NoError(t, err)
			require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, next))
			require.Empty(t, read(t, s, scope).Members)
			_, err = r.Send(b.Context(ctx), scope, "two", "worker", "continue", "", true)
			require.Error(t, err)
		})
	}
}
