package collaboration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestControlReceiptCacheIsBoundedAndLegacyCompatible(t *testing.T) {
	var legacy Group
	require.NoError(t, json.Unmarshal([]byte(`{"Scope":{"TenantID":7,"UserID":"u","SessionID":"s","ID":"g"},"Status":"active","Members":[],"Events":[],"Requests":{},"NextSequence":0}`), &legacy))
	require.Nil(t, legacy.ControlReceipts)
	require.Zero(t, legacy.ControlOrder)
	require.Nil(t, legacy.CancelExpected)

	g := &Group{}
	for i := 0; i < maxControlReceipts+5; i++ {
		g.rememberControl(fmt.Sprintf("key-%d", i), fmt.Sprintf("digest-%d", i))
	}
	require.Len(t, g.ControlReceipts, maxControlReceipts)
	require.NotContains(t, g.ControlReceipts, "key-0")
	newest := fmt.Sprintf("key-%d", maxControlReceipts+4)
	require.Contains(t, g.ControlReceipts, newest)
	require.EqualValues(t, maxControlReceipts+5, g.ControlOrder)

	g.rememberControl(newest, "updated")
	require.Len(t, g.ControlReceipts, maxControlReceipts)
	require.Equal(t, "updated", g.ControlReceipts[newest].Digest)

	raw, err := json.Marshal(g)
	require.NoError(t, err)
	var decoded Group
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, g.ControlReceipts, decoded.ControlReceipts)
	require.Equal(t, g.ControlOrder, decoded.ControlOrder)
}

func TestValidControlRequestID(t *testing.T) {
	require.True(t, validControlRequestID("request-1"))
	require.True(t, validControlRequestID(strings.Repeat("x", maxControlRequestIDBytes)))
	for _, bad := range []string{"", " ", "\t", "a\x00b", string([]byte{0xff}), strings.Repeat("x", maxControlRequestIDBytes+1)} {
		require.False(t, validControlRequestID(bad))
	}
}

func TestApplyControlRequestIDIsIdempotentAndPreservesClocks(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	id, err := r.Spawn(ctx, scope, "request", "worker", "", "", "question")
	require.NoError(t, err)

	deadline := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.Deadline = deadline
		g.InputBytes = 123
		m := g.Members[0]
		m.Clock = &TaskClock{TaskID: m.ID, StartedAt: started, Deadline: deadline, Source: TaskClockSourceGroupDeadline}
		v := current(m)
		m.syncRunClock(v)
		v.Result.Usage = &Usage{PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15}
		v.Result.ModelID = "model-a"
		return nil
	}))
	before := read(t, s, scope)
	beforeV := current(before.Members[0])
	require.NotNil(t, beforeV.Deadline)
	beforeClock := *before.Members[0].Clock
	beforeRunDeadline := *beforeV.Deadline
	beforeUsage := *beforeV.Result.Usage

	pause := ControlCommand{
		RequestID: uuid.NewString(), TaskID: id, RunID: beforeV.ID, Action: "pause", Expected: beforeV.ControlVersion,
	}
	require.NoError(t, r.ApplyControl(ctx, scope, pause))
	paused := read(t, s, scope)
	pausedV := current(paused.Members[0])
	require.True(t, pausedV.Paused)
	require.EqualValues(t, beforeV.ControlVersion+1, pausedV.ControlVersion)
	require.Equal(t, before.Deadline, paused.Deadline)
	require.Equal(t, beforeClock, *paused.Members[0].Clock)
	require.Equal(t, beforeRunDeadline, *pausedV.Deadline)
	require.Equal(t, beforeUsage, *pausedV.Result.Usage)
	require.Equal(t, before.InputBytes, paused.InputBytes)
	require.Equal(t, before.NextSequence, paused.NextSequence)

	// A transport retry returns the executed result without another CAS bump.
	pauseRevision := paused.Revision
	require.NoError(t, r.ApplyControl(ctx, scope, pause))
	duplicatePause := read(t, s, scope)
	require.Equal(t, pauseRevision, duplicatePause.Revision)
	require.Equal(t, paused.NextSequence, duplicatePause.NextSequence)
	require.ErrorIs(t, r.ControlAtVersion(ctx, scope, id, beforeV.ID, "pause", "", beforeV.ControlVersion), ErrConflict)

	resume := ControlCommand{
		RequestID: uuid.NewString(), TaskID: id, RunID: pausedV.ID, Action: "resume", Expected: pausedV.ControlVersion,
	}
	require.NoError(t, r.ApplyControl(ctx, scope, resume))
	resumed := read(t, s, scope)
	resumedV := current(resumed.Members[0])
	require.False(t, resumedV.Paused)
	require.EqualValues(t, pausedV.ControlVersion+1, resumedV.ControlVersion)
	require.Equal(t, before.Deadline, resumed.Deadline)
	require.Equal(t, beforeClock, *resumed.Members[0].Clock)
	require.Equal(t, beforeUsage, *resumedV.Result.Usage)

	resumeRevision := resumed.Revision
	require.NoError(t, r.ApplyControl(ctx, scope, resume))
	require.Equal(t, resumeRevision, read(t, s, scope).Revision)

	// Replaying an already executed pause after resume is a no-op, not a
	// delayed pause against the new state.
	require.NoError(t, r.ApplyControl(ctx, scope, pause))
	replayed := read(t, s, scope)
	require.False(t, current(replayed.Members[0]).Paused)
	require.EqualValues(t, resumedV.ControlVersion, current(replayed.Members[0]).ControlVersion)
	require.Equal(t, resumeRevision, replayed.Revision)

	changed := resume
	changed.Expected++
	require.ErrorIs(t, r.ApplyControl(ctx, scope, changed), ErrConflict)
	changed = resume
	changed.Action = "pause"
	require.ErrorIs(t, r.ApplyControl(ctx, scope, changed), ErrConflict)
	require.ErrorIs(t, r.ApplyControl(ctx, scope, ControlCommand{
		RequestID: uuid.NewString(), TaskID: id, RunID: pausedV.ID, Action: "pause", Expected: pausedV.ControlVersion,
	}), ErrConflict)

	for _, invalid := range []ControlCommand{
		{RequestID: "", TaskID: id, RunID: pausedV.ID, Action: "pause", Expected: resumedV.ControlVersion},
		{RequestID: "  ", TaskID: id, RunID: pausedV.ID, Action: "pause", Expected: resumedV.ControlVersion},
		{RequestID: "bad\x00id", TaskID: id, RunID: pausedV.ID, Action: "pause", Expected: resumedV.ControlVersion},
		{RequestID: strings.Repeat("x", maxControlRequestIDBytes+1), TaskID: id, RunID: pausedV.ID, Action: "pause", Expected: resumedV.ControlVersion},
		{RequestID: uuid.NewString(), TaskID: id, RunID: pausedV.ID, Action: "pause", Expected: -1},
	} {
		require.ErrorIs(t, r.ApplyControl(ctx, scope, invalid), ErrInvalidControl)
	}

	restarted := New(NewStore(s.db), nil)
	beforeRestart := read(t, s, scope)
	require.NoError(t, restarted.ApplyControl(ctx, scope, resume))
	require.NoError(t, restarted.ApplyControl(ctx, scope, pause))
	afterRestart := read(t, s, scope)
	require.Equal(t, beforeRestart.Revision, afterRestart.Revision)
	require.False(t, current(afterRestart.Members[0]).Paused)
}

func TestApplyControlRetryIsIdempotent(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	id, err := r.Spawn(ctx, scope, "retry", "worker", "", "", "question")
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		v := current(g.Members[0])
		v.State, v.Attempt, v.RetrySafe, v.ToolStarted = "failed", 1, true, false
		return nil
	}))
	before := read(t, s, scope)
	task := before.StatusView().Tasks[0]
	require.Contains(t, task.Actions, "retry")
	cmd := ControlCommand{
		RequestID: uuid.NewString(), TaskID: id, RunID: task.RunID, Action: "retry", Expected: task.ControlVersion,
	}
	require.NoError(t, r.ApplyControl(ctx, scope, cmd))
	first := read(t, s, scope)
	require.Len(t, first.Members[0].Runs, 2)
	require.NotEqual(t, task.RunID, current(first.Members[0]).ID)
	revision := first.Revision

	require.NoError(t, r.ApplyControl(ctx, scope, cmd))
	second := read(t, s, scope)
	require.Len(t, second.Members[0].Runs, 2)
	require.Equal(t, revision, second.Revision)

	changed := cmd
	changed.Action = "pause"
	require.ErrorIs(t, r.ApplyControl(ctx, scope, changed), ErrConflict)
	require.ErrorIs(t, r.ApplyControl(ctx, scope, ControlCommand{
		RequestID: uuid.NewString(), TaskID: id, RunID: task.RunID, Action: "retry", Expected: task.ControlVersion,
	}), ErrConflict)
}

func TestApplyControlTakeoverAdvancesVersionAndFencesLateWorker(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	id, err := r.Spawn(ctx, scope, "takeover", "worker", "", "", "question")
	require.NoError(t, err)
	lease := time.Now().Add(time.Minute)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		v := current(g.Members[0])
		v.State, v.Owner, v.Lease, v.Attempt, v.ToolStarted = "running", "worker-a", lease, 1, false
		return nil
	}))
	g := read(t, s, scope)
	v := current(g.Members[0])
	work := Work{Scope: scope, Member: *g.Members[0], Run: *v}
	task := g.StatusView().Tasks[0]
	require.Contains(t, task.Actions, "takeover")

	cmd := ControlCommand{
		RequestID: uuid.NewString(), TaskID: id, RunID: task.RunID, Action: "takeover", Content: "manual conclusion", Expected: task.ControlVersion,
	}
	require.NoError(t, r.ApplyControl(ctx, scope, cmd))
	taken := read(t, s, scope)
	takenV := current(taken.Members[0])
	require.Equal(t, "taken_over", takenV.State)
	require.EqualValues(t, task.ControlVersion+1, takenV.ControlVersion)
	require.Equal(t, "worker-a", takenV.DrainingOwner)
	require.Empty(t, takenV.Owner)
	require.Nil(t, takenV.PendingRemote)
	require.Len(t, taken.Events, 1)
	revision := taken.Revision

	require.NoError(t, r.ApplyControl(ctx, scope, cmd))
	require.Equal(t, revision, read(t, s, scope).Revision)

	called := false
	require.ErrorIs(t, r.GuardTool(ctx, work, func(context.Context) error {
		called = true
		return nil
	}), ErrConflict)
	require.False(t, called)

	require.NoError(t, r.commitResult(ctx, work, Result{
		Answer: "late conclusion", Usage: &Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
	}, nil))
	after := read(t, s, scope)
	afterV := current(after.Members[0])
	require.Equal(t, "taken_over", afterV.State)
	require.EqualValues(t, task.ControlVersion+1, afterV.ControlVersion)
	require.Empty(t, afterV.DrainingOwner)
	require.Empty(t, afterV.Result.Answer)
	require.Len(t, after.Events, 1)
	require.Equal(t, "taken_over", after.Events[0].Kind)
	require.Contains(t, after.Events[0].Content, "manual conclusion")
	require.NotContains(t, after.Events[0].Content, "late conclusion")
	require.NotNil(t, afterV.Result.Usage)
	require.Equal(t, 6, afterV.Result.Usage.TotalTokens)
	require.ErrorIs(t, r.Control(ctx, scope, id, task.RunID, "resume", ""), ErrConflict)
}

func TestConcurrentStopWinsOverControls(t *testing.T) {
	for _, action := range []string{"pause", "resume", "takeover", "revise"} {
		t.Run(action, func(t *testing.T) {
			s, scope := testStore(t)
			ctx := t.Context()
			r := New(s, nil)
			id, err := r.Spawn(ctx, scope, "race", "worker", "", "", "question")
			require.NoError(t, err)

			g := read(t, s, scope)
			v := current(g.Members[0])
			expected := v.ControlVersion
			if action == "resume" {
				require.NoError(t, r.ControlAtVersion(ctx, scope, id, v.ID, "pause", "", expected))
				g = read(t, s, scope)
				v = current(g.Members[0])
				expected = v.ControlVersion
			}
			runID := v.ID
			refs := []RunRef{{TaskID: id, RunID: runID}}
			control := ControlCommand{RequestID: uuid.NewString(), TaskID: id, RunID: runID, Action: action, Expected: expected}
			if action == "takeover" {
				control.Content = "manual conclusion"
			}
			revision := GoalRevision{
				RequestID: uuid.NewString(), Expected: g.PlanRevision, Goal: "only retained", Keep: refs, NoFiles: true,
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			var stopErr, controlErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				stopErr = r.CancelUserMessage(ctx, scope, "")
			}()
			go func() {
				defer wg.Done()
				<-start
				if action == "revise" {
					controlErr = r.ReviseGoals(ctx, scope, revision)
					return
				}
				controlErr = r.ApplyControl(ctx, scope, control)
			}()
			close(start)
			wg.Wait()
			require.NoError(t, stopErr)
			if controlErr != nil {
				require.ErrorIs(t, controlErr, ErrClosed)
			}

			final := read(t, s, scope)
			require.Equal(t, "cancelled", final.Status)
			require.Equal(t, "user_stop", final.StopReason)
			require.Empty(t, final.StatusView().Tasks[0].Actions)
			for _, m := range final.Members {
				require.False(t, active(current(m)))
			}
			sealedRevision := final.Revision
			sealedSequence := final.NextSequence

			currentV := current(final.Members[0])
			for _, later := range []ControlCommand{
				{RequestID: uuid.NewString(), TaskID: id, RunID: currentV.ID, Action: "pause", Expected: currentV.ControlVersion},
				{RequestID: uuid.NewString(), TaskID: id, RunID: currentV.ID, Action: "resume", Expected: currentV.ControlVersion},
				{RequestID: uuid.NewString(), TaskID: id, RunID: currentV.ID, Action: "takeover", Content: "late manual", Expected: currentV.ControlVersion},
			} {
				require.ErrorIs(t, r.ApplyControl(ctx, scope, later), ErrClosed)
			}
			require.ErrorIs(t, r.ReviseGoals(ctx, scope, GoalRevision{
				RequestID: uuid.NewString(), Expected: final.PlanRevision, Goal: "late change",
			}), ErrClosed)
			after := read(t, s, scope)
			require.Equal(t, sealedRevision, after.Revision)
			require.Equal(t, sealedSequence, after.NextSequence)

			if controlErr == nil {
				if action == "revise" {
					require.NoError(t, r.ReviseGoals(ctx, scope, revision))
				} else {
					require.NoError(t, r.ApplyControl(ctx, scope, control))
				}
				replayed := read(t, s, scope)
				require.Equal(t, sealedRevision, replayed.Revision)
				require.Equal(t, sealedSequence, replayed.NextSequence)
				require.Equal(t, "cancelled", replayed.Status)
			}
		})
	}
}

func TestStopFencesWorkerBeforeToolAndLateResult(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	id, err := r.Spawn(ctx, scope, "stop", "worker", "", "", "question")
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		v := current(g.Members[0])
		v.State, v.Owner, v.Lease, v.Attempt = "running", "worker-a", time.Now().Add(time.Minute), 1
		return nil
	}))
	g := read(t, s, scope)
	v := current(g.Members[0])
	work := Work{Scope: scope, Member: *g.Members[0], Run: *v}

	checked := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- r.GuardTool(ctx, work, func(context.Context) error {
			close(checked)
			<-release
			return nil
		})
	}()
	select {
	case <-checked:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not reach authorization check")
	}
	require.NoError(t, r.CancelUserMessage(ctx, scope, ""))
	close(release)
	require.ErrorIs(t, <-done, ErrConflict)

	stopping := read(t, s, scope)
	require.Equal(t, "cancelling", stopping.Status)
	require.Empty(t, stopping.StatusView().Tasks[0].Actions)
	sealedRevision, sealedSequence := stopping.Revision, stopping.NextSequence
	for _, cmd := range []ControlCommand{
		{RequestID: uuid.NewString(), TaskID: id, RunID: v.ID, Action: "pause", Expected: v.ControlVersion},
		{RequestID: uuid.NewString(), TaskID: id, RunID: v.ID, Action: "resume", Expected: v.ControlVersion},
		{RequestID: uuid.NewString(), TaskID: id, RunID: v.ID, Action: "takeover", Content: "late manual", Expected: v.ControlVersion},
	} {
		require.ErrorIs(t, r.ApplyControl(ctx, scope, cmd), ErrClosed)
	}
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: uuid.NewString(), Expected: stopping.PlanRevision, Goal: "late change",
	}), ErrClosed)
	unchanged := read(t, s, scope)
	require.Equal(t, sealedRevision, unchanged.Revision)
	require.Equal(t, sealedSequence, unchanged.NextSequence)

	require.NoError(t, r.commitResult(ctx, work, Result{Answer: "late answer", Evidence: "late evidence"}, nil))
	final := read(t, s, scope)
	require.Equal(t, "cancelled", final.Status)
	finalV := current(final.Members[0])
	require.Equal(t, "cancelled", finalV.State)
	require.Empty(t, finalV.Result.Answer)
	require.Empty(t, finalV.Result.Evidence)
	require.Len(t, final.Events, 1)
	require.Equal(t, "cancelled", final.Events[0].Kind)
	require.NotContains(t, final.Events[0].Content, "late answer")
	require.NotContains(t, final.Events[0].Content, "late evidence")
	require.ErrorIs(t, r.commitResult(ctx, work, Result{Answer: "second late"}, nil), ErrConflict)
	require.ErrorIs(t, r.CheckOwner(ctx, work), ErrConflict)
}

func TestControlActionsOnlyAllowSafeBranches(t *testing.T) {
	now := time.Now()
	g := &Group{Status: "active"}
	m := &Member{ID: "member", Name: "worker"}
	v := &Run{ID: "run", State: "queued", Query: "question"}
	m.Runs = []*Run{v}

	require.Equal(t, []string{"pause", "takeover"}, g.actions(m, v))

	v.State, v.Owner, v.Lease, v.ToolStarted = "running", "owner", now.Add(time.Minute), true
	require.Equal(t, []string{"pause"}, g.actions(m, v))
	v.ToolStarted = false
	require.Equal(t, []string{"pause", "takeover"}, g.actions(m, v))
	v.Paused = true
	require.Equal(t, []string{"resume", "takeover"}, g.actions(m, v))

	remote := &Member{ID: "remote", Name: "product", Target: MemberRef{Kind: MemberOctoProduct, Ref: "target", Version: 1}}
	rv := &Run{ID: "remote-run", State: "waiting", Remote: &ExecutionHandle{}, Paused: false}
	remote.Runs = []*Run{rv}
	require.Equal(t, []string{"pause"}, g.actions(remote, rv))
	rv.Paused = true
	require.Equal(t, []string{"resume"}, g.actions(remote, rv))

	rv.PromptID = "approval"
	require.Empty(t, g.actions(remote, rv))
	g.Status = "cancelling"
	require.Empty(t, g.actions(m, v))
}

func TestRetainRejectsDependencyCycles(t *testing.T) {
	now := time.Now()
	g := &Group{
		Scope: Scope{TenantID: 7, UserID: "u", SessionID: "s", ID: "g"}, Status: "active",
		Members: []*Member{
			{ID: "m1", Name: "one", SessionID: "s1", Runs: []*Run{{ID: "r1", State: "queued", Query: "one"}}},
			{ID: "m2", Name: "two", SessionID: "s2", Runs: []*Run{{ID: "r2", State: "queued", Query: "two"}}},
		},
	}
	refs := []RunRef{{TaskID: "m1", RunID: "r1"}, {TaskID: "m2", RunID: "r2"}}
	g.Members[0].Runs[0].InputRuns = []string{"r2"}
	g.Members[1].Runs[0].InputRuns = []string{"r1"}
	_, _, err := g.retain(refs, now)
	require.ErrorIs(t, err, ErrConflict)

	g.Members[0].Runs[0].InputRuns = []string{"r1"}
	g.Members[1].Runs[0].InputRuns = nil
	_, _, err = g.retain(refs, now)
	require.ErrorIs(t, err, ErrConflict)

	g.Members[0].Runs[0].InputRuns = nil
	g.Members[1].Runs[0].InputRuns = []string{"r1"}
	kept, names, err := g.retain(refs, now)
	require.NoError(t, err)
	require.Len(t, kept, 2)
	require.Equal(t, []string{"one", "two"}, names)
}

func TestCancelAtRevisionReplaysOnlySameObservation(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	_, err := r.Spawn(ctx, scope, "cancel", "worker", "", "", "question")
	require.NoError(t, err)
	observed := read(t, s, scope).Revision
	require.NoError(t, r.CancelAtRevision(ctx, scope, observed))
	cancelled := read(t, s, scope)
	require.Equal(t, "cancelled", cancelled.Status)
	require.Equal(t, "user_stop", cancelled.StopReason)
	sealedRevision := cancelled.Revision

	require.NoError(t, r.CancelAtRevision(ctx, scope, observed))
	after := read(t, s, scope)
	require.Equal(t, sealedRevision, after.Revision)
	require.Equal(t, "cancelled", after.Status)
	require.Error(t, r.CancelAtRevision(ctx, scope, observed+1))
}
