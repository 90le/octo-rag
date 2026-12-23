package collaboration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

type switchFixture struct {
	r   *Runtime
	s   *Store
	w   Work
	cfg *types.CollaborationConfig
}

func newSwitchFixture(t *testing.T) switchFixture {
	t.Helper()
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := t.Context()
	cfg := &types.CollaborationConfig{MaxConcurrency: 4, TimeoutSeconds: 300}
	parent, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, parent.ParentOwner, cfg))
	_, err = r.Spawn(ctx, scope, "worker", "worker", "agent", "{}", "task")
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		v.Attempt, v.State, v.Owner, v.Lease = 1, "running", "owner-1", now.Add(time.Minute)
		v.ControlVersion = 1
		m.startLogicalClock(g, v, now.Add(-time.Minute))
		return nil
	}))
	g := read(t, s, scope)
	w := Work{Scope: scope, Member: *g.Members[0], Run: *current(g.Members[0])}
	// Mirror the marker Tick stamps on claimed work so the parent lease fence
	// and commit path behave exactly as for a scheduled worker.
	w.Run.claimParent = g.ParentOwner
	return switchFixture{
		r: r, s: s,
		w:   w,
		cfg: cfg,
	}
}

func (f switchFixture) stored(t *testing.T) (*Group, *Run) {
	t.Helper()
	g := read(t, f.s, f.w.Scope)
	return g, current(g.Members[0])
}

func (f switchFixture) request(ctx context.Context, id, from, to string, version int64, source string) ModelSwitchRequest {
	return ModelSwitchRequest{
		RequestID: id, CurrentModelID: from, ModelID: to, Source: source,
		Operator: "operator-1", Reason: "switch to the model chosen by the user",
		ExpectedControlVersion: version,
	}
}

func allowModel(string) func(context.Context, string) error {
	return func(context.Context, string) error { return nil }
}

func TestRunningModelSwitchAppliesAtNextRequestWithoutResettingClock(t *testing.T) {
	f := newSwitchFixture(t)
	ctx := t.Context()
	before := f.w.Member.Clock
	require.NotNil(t, before)

	var authorized []string
	req := f.request(ctx, "switch-1", "model-a", "model-b", 1, ModelSwitchSourceExplicit)
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, req,
		func(_ context.Context, id string) error { authorized = append(authorized, id); return nil }))
	require.Equal(t, []string{"model-b"}, authorized)

	_, v := f.stored(t)
	require.Nil(t, v.Model, "running switch waits for the safe boundary")
	require.Zero(t, v.ModelGeneration)
	require.Equal(t, int64(1), v.ControlVersion)
	require.NotNil(t, v.PendingModelSwitch)
	require.Equal(t, before.StartedAt, f.w.Member.Clock.StartedAt)
	require.Equal(t, before.Deadline, f.w.Member.Clock.Deadline)

	// An identical retry is idempotent; a changed intent with the same ID is not.
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, req, allowModel("")))
	changed := req
	changed.ModelID = "model-c"
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, changed, allowModel("")), ErrConflict)
	// A second different request while one is pending is fenced too.
	other := f.request(ctx, "switch-2", "model-a", "model-c", 1, ModelSwitchSourceExplicit)
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, other, allowModel("")), ErrConflict)

	res, err := f.r.ClaimModelSwitch(ctx, f.w, allowModel(""))
	require.NoError(t, err)
	require.True(t, res.Changed)
	require.True(t, res.GenerationChanged)
	require.False(t, res.Rejected)
	require.Equal(t, "model-b", res.Binding.ModelID)
	require.Equal(t, int64(1), res.Binding.Generation)

	_, v = f.stored(t)
	require.Nil(t, v.PendingModelSwitch)
	require.NotNil(t, v.Model)
	require.Equal(t, int64(1), v.ModelGeneration)
	require.Equal(t, int64(2), v.ControlVersion)
	require.Equal(t, before.StartedAt, f.w.Member.Clock.StartedAt)
	require.Equal(t, before.Deadline, f.w.Member.Clock.Deadline)
	require.Equal(t, before.TimeoutSeconds, f.w.Member.Clock.TimeoutSeconds)
	require.Equal(t, TaskClockSourcePolicy, f.w.Member.Clock.Source)
	require.Len(t, v.ModelSwitches, 2)
	require.Equal(t, ModelSwitchPhaseRequested, v.ModelSwitches[0].Phase)
	require.Equal(t, ModelSwitchBoundaryNextRequest, v.ModelSwitches[0].Boundary)
	require.Equal(t, ModelSwitchPhaseApplied, v.ModelSwitches[1].Phase)

	// The old execution generation can no longer publish a late answer.
	require.ErrorIs(t, f.r.commitResult(ctx, f.w, Result{Answer: "late from model-a"}, nil), ErrConflict)
	_, v = f.stored(t)
	require.Equal(t, "running", v.State)
	require.Empty(t, v.Result.Answer)

	// After adopting the new generation the same work commits normally.
	adopted := f.w
	adopted.Run.ModelGeneration = res.Binding.Generation
	require.NoError(t, f.r.commitResult(ctx, adopted, Result{Answer: "answer from model-b"}, nil))
	_, v = f.stored(t)
	require.Equal(t, "succeeded", v.State)
}

func TestPausedModelSwitchAppliesImmediatelyAndReauthorizesOnAdoption(t *testing.T) {
	f := newSwitchFixture(t)
	ctx := t.Context()
	require.NoError(t, f.r.Control(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, "pause", ""))
	g, v := f.stored(t)
	require.True(t, v.Paused)
	require.Equal(t, int64(2), v.ControlVersion)

	before := *g.Members[0].Clock
	req := f.request(ctx, "switch-paused", "model-a", "model-b", v.ControlVersion, ModelSwitchSourceMainSnapshot)
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, req, allowModel("")))
	// Retrying the same request after it applied is idempotent even though
	// the caller's FromModel pre-dates the override.
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, req, allowModel("")))
	g, v = f.stored(t)
	require.NotNil(t, v.Model, "paused switch applies immediately")
	require.Equal(t, "model-b", v.Model.ModelID)
	require.Equal(t, int64(1), v.ModelGeneration)
	require.Nil(t, v.PendingModelSwitch)
	require.Equal(t, before.StartedAt, g.Members[0].Clock.StartedAt)
	require.Equal(t, before.Deadline, g.Members[0].Clock.Deadline)
	require.Equal(t, before.TimeoutSeconds, g.Members[0].Clock.TimeoutSeconds)

	// While paused the superseded generation waits rather than committing.
	require.ErrorIs(t, f.r.commitResult(ctx, f.w, Result{Answer: "old"}, nil), errPaused)

	// Adoption must re-authorize the new binding. A revocation that happened
	// while paused is never bypassed by claiming the applied switch.
	_, err := f.r.ClaimModelSwitch(ctx, f.w, func(context.Context, string) error { return ErrScope })
	require.ErrorIs(t, err, ErrScope)

	var asked string
	res, err := f.r.ClaimModelSwitch(ctx, f.w, func(_ context.Context, id string) error { asked = id; return nil })
	require.NoError(t, err)
	require.Equal(t, "model-b", asked)
	require.True(t, res.Changed)
	require.True(t, res.GenerationChanged)
	require.Equal(t, "model-b", res.Binding.ModelID)
	require.Equal(t, int64(1), res.Binding.Generation)

	// After resume the old generation is fenced, and the adopted one can run.
	require.NoError(t, f.r.Control(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, "resume", ""))
	require.ErrorIs(t, f.r.commitResult(ctx, f.w, Result{Answer: "late old"}, nil), ErrConflict)
	adopted := f.w
	adopted.Run.ModelGeneration = res.Binding.Generation
	require.NoError(t, f.r.commitResult(ctx, adopted, Result{Answer: "new answer"}, nil))
	g, v = f.stored(t)
	require.Equal(t, "succeeded", v.State)
	require.Equal(t, before.StartedAt, g.Members[0].Clock.StartedAt)
	require.Equal(t, before.Deadline, g.Members[0].Clock.Deadline)
}

func TestRejectedCandidateContinuesWithCurrentModelOnlyIfStillAuthorized(t *testing.T) {
	f := newSwitchFixture(t)
	ctx := t.Context()
	req := f.request(ctx, "switch-reject", "model-a", "model-b", 1, ModelSwitchSourceExplicit)
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, req, allowModel("")))

	var asked []string
	res, err := f.r.ClaimModelSwitch(ctx, f.w, func(_ context.Context, id string) error {
		asked = append(asked, id)
		if id == "model-b" {
			return ErrScope
		}
		return nil
	})
	require.NoError(t, err, "a rejected candidate must not fail the task while model-a remains valid")
	require.True(t, res.Rejected)
	require.False(t, res.Changed)
	require.False(t, res.GenerationChanged)
	require.Equal(t, ErrScope.Error(), res.RejectionReason)
	require.Equal(t, []string{"model-b", "model-a"}, asked)

	_, v := f.stored(t)
	require.Nil(t, v.PendingModelSwitch)
	require.Nil(t, v.Model)
	require.Zero(t, v.ModelGeneration)
	require.NotEmpty(t, v.ModelSwitches)
	last := v.ModelSwitches[len(v.ModelSwitches)-1]
	require.Equal(t, ModelSwitchPhaseRejected, last.Phase)
	require.Equal(t, "model-b", last.ToModelID)

	// If both the candidate and the current binding lost authorization, the
	// task must stop instead of silently continuing with an unauthorized model.
	next := f.request(ctx, "switch-revoke", "model-a", "model-b", 1, ModelSwitchSourceExplicit)
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, next, allowModel("")))
	_, err = f.r.ClaimModelSwitch(ctx, f.w, func(context.Context, string) error { return ErrScope })
	require.ErrorIs(t, err, ErrScope)
}

func TestModelSwitchNoOpAndGuards(t *testing.T) {
	f := newSwitchFixture(t)
	ctx := t.Context()
	first := f.request(ctx, "switch-first", "model-a", "model-b", 1, ModelSwitchSourceExplicit)
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, first, allowModel("")))
	res, err := f.r.ClaimModelSwitch(ctx, f.w, allowModel(""))
	require.NoError(t, err)
	require.Equal(t, int64(1), res.Binding.Generation)
	_, v := f.stored(t)
	require.Equal(t, int64(2), v.ControlVersion)

	// A caller-supplied CurrentModelID that contradicts the authoritative
	// binding is rejected rather than recorded as audit history.
	liar := f.request(ctx, "switch-liar", "model-x", "model-c", v.ControlVersion, ModelSwitchSourceExplicit)
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, liar, allowModel("")), ErrConflict)

	// Switching to the already-effective model is an idempotent no-op: no new
	// generation, no control version bump, no forced client rebuild.
	noop := f.request(ctx, "switch-noop", "model-b", "model-b", v.ControlVersion, ModelSwitchSourceExplicit)
	require.NoError(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, noop, allowModel("")))
	_, v = f.stored(t)
	require.Equal(t, int64(1), v.ModelGeneration)
	require.Equal(t, int64(2), v.ControlVersion)
	require.Equal(t, "model-b", v.Model.ModelID)
	require.Nil(t, v.PendingModelSwitch)

	// An adopted worker sees no pending change and keeps its binding.
	adopted := f.w
	adopted.Run.ModelGeneration = 1
	res, err = f.r.ClaimModelSwitch(ctx, adopted, allowModel(""))
	require.NoError(t, err)
	require.False(t, res.Changed)
	require.False(t, res.Rejected)
	require.Zero(t, res.Binding.Generation)

	// A worker that claims a generation the server never issued is fenced.
	ahead := adopted
	ahead.Run.ModelGeneration = 2
	_, err = f.r.ClaimModelSwitch(ctx, ahead, allowModel(""))
	require.ErrorIs(t, err, ErrConflict)

	// Authorization failure on the initial request mutates nothing.
	denied := f.request(ctx, "switch-denied", "model-b", "model-c", v.ControlVersion, ModelSwitchSourceExplicit)
	deniedErr := errors.New("model unavailable")
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, denied,
		func(context.Context, string) error { return deniedErr }), deniedErr)
	_, v = f.stored(t)
	require.Equal(t, "model-b", v.Model.ModelID)
	require.Equal(t, int64(1), v.ModelGeneration)
	require.Equal(t, int64(2), v.ControlVersion)

	// Invalid payloads are rejected before any store access.
	bad := first
	bad.RequestID = ""
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, bad, allowModel("")), ErrInvalidControl)
	bad = first
	bad.Source = "self"
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, bad, allowModel("")), ErrInvalidControl)
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, first, nil), ErrInvalidControl)
}

func TestExpiredTaskCannotSwitchModel(t *testing.T) {
	f := newSwitchFixture(t)
	ctx := t.Context()
	require.NoError(t, f.s.Change(ctx, f.w.Scope, func(g *Group) error {
		m := g.Members[0]
		m.Clock.Deadline = time.Now().Add(-time.Second)
		return nil
	}))
	req := f.request(ctx, "switch-expired", "model-a", "model-b", 1, ModelSwitchSourceExplicit)
	require.ErrorIs(t, f.r.RequestModelSwitch(ctx, f.w.Scope, f.w.Member.ID, f.w.Run.ID, req, allowModel("")), ErrConflict)
	_, v := f.stored(t)
	require.Nil(t, v.Model)
	require.Nil(t, v.PendingModelSwitch)
}

func TestModelSwitchHistoryIsBounded(t *testing.T) {
	v := &Run{ID: "r"}
	for i := 0; i < 40; i++ {
		v.appendModelSwitch(ModelSwitchRecord{RequestID: uuidForTest(i), Phase: ModelSwitchPhaseApplied})
	}
	require.Len(t, v.ModelSwitches, 16)
	require.Equal(t, uuidForTest(39), v.ModelSwitches[15].RequestID)
	require.Equal(t, uuidForTest(24), v.ModelSwitches[0].RequestID)
}

func uuidForTest(i int) string {
	const digits = "0123456789abcdef"
	if i < 10 {
		return "req-0" + string(digits[i])
	}
	return "req-" + string(digits[i/10]) + string(digits[i%10])
}
