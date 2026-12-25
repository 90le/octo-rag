package collaboration

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCollaborationRuntimeChangesSkipColdPayload(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	parent, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	config := strings.Repeat("private-configuration", 9000)
	_, err = r.Spawn(ctx, scope, "k", "worker", "a", "{}", "read")
	require.NoError(t, err)
	var work Work
	answer := strings.Repeat("evidence", 18000)
	proof := &types.ResultSourceProof{
		Version: types.ResultSourceProofVersion, Complete: true,
		Authority: types.SourceProofAuthorityRuntime, AnswerDigest: strings.Repeat("b", 64),
		Sources: []types.ResumeSource{{
			Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb", KnowledgeID: "doc",
			ChunkID: "chunk", ContentRevision: 1, Digest: strings.Repeat("a", 64),
		}},
	}
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		m.ConfigJSON = config
		v := current(m)
		v.State, v.Owner, v.Lease = "running", "owner", time.Now().Add(time.Minute)
		v.Result.Answer = answer
		v.Result.SourceProof = proof
		work = Work{scope, *m, *v}
		g.FixedTeam = &FixedTeamState{ModelLimit: 8}
		g.ParentWait = &ParentWait{Snapshot: []byte("private-checkpoint")}
		g.Events = []Event{{Kind: "succeeded", Content: answer}}
		return nil
	}))
	var row Record
	require.NoError(t, s.db.First(&row).Error)
	require.NotContains(t, row.Data, config)
	require.NotContains(t, row.Data, answer)
	require.True(t, row.LeaseActive(time.Now()))
	// Detect even a same-value rewrite, not just a different body.
	for _, stmt := range []string{
		"CREATE TRIGGER forbid_payload BEFORE UPDATE ON agent_collaboration_payloads BEGIN SELECT RAISE(ABORT, 'wrote payload'); END",
		"CREATE TRIGGER forbid_core BEFORE UPDATE OF data ON agent_collaborations BEGIN SELECT RAISE(ABORT, 'wrote data'); END",
	} {
		require.NoError(t, s.db.Exec(stmt).Error)
	}
	var coldReads int
	require.NoError(t, s.db.Callback().Query().After("gorm:query").Register("test:cold", func(db *gorm.DB) {
		if strings.Contains(db.Statement.SQL.String(), "agent_collaboration_payloads") {
			coldReads++
		}
	}))
	require.NoError(t, r.RecordProgress(ctx, work, Progress{Phase: "tool_running", ToolName: "reader"}))
	require.NoError(t, s.changeRuntime(parent.Context(ctx), scope, func(g *Group) error {
		g.ParentLease = g.ParentLease.Add(time.Minute)
		current(g.Members[0]).Lease = work.Run.Lease.Add(time.Minute)
		return nil
	}))
	budget := parent.FixedModelBudget(8)
	id, err := budget.ReserveContext(ctx, "model", true)
	require.NoError(t, err)
	budget.Settle(id, nil)
	require.Zero(t, coldReads)
	g := read(t, s, scope)
	require.Equal(t, 1, coldReads)
	require.Equal(t, config, g.Members[0].ConfigJSON)
	require.Equal(t, answer, current(g.Members[0]).Result.Answer)
	require.Equal(t, proof, current(g.Members[0]).Result.SourceProof)
	require.Equal(t, answer, g.Events[0].Content)
	require.Equal(t, "reader", current(g.Members[0]).Progress.ToolName)
	require.Equal(t, []byte("private-checkpoint"), g.ParentWait.Snapshot)
	require.True(t, g.FixedTeam.Attempts[0].Finished)
	require.Equal(t, row.Version+4, g.Revision)
	// A cold failure must roll back the associated version and ownership.
	require.NoError(t, s.db.Exec("DROP TRIGGER forbid_core").Error)
	err = s.Change(ctx, scope, func(g *Group) error {
		g.ParentOwner = "different"
		g.Members[0].ConfigJSON = "replacement"
		g.Members[0].SessionID = "wrong"
		return nil
	})
	require.ErrorContains(t, err, "wrote payload")
	require.Equal(t, g, read(t, s, scope))
	ids, err := s.ChildGroups(ctx, scope.TenantID, scope.UserID, work.Member.SessionID, []string{"active"})
	require.NoError(t, err)
	require.Equal(t, []Scope{scope}, ids)
}

func TestLegacyGroupUpgradesInsideCASAndIndexesOwnedChildren(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	scope.ID = "legacy"
	scope.SessionID = "old-parent"
	g := &Group{Scope: scope, Status: "completed", ParentMessageID: "prior", Members: []*Member{{ID: "one", SessionID: "child", ConfigJSON: "original", Runs: []*Run{{ID: "first", State: "succeeded", Result: Result{Answer: "saved"}}}}}}
	raw, err := json.Marshal(g)
	require.NoError(t, err)
	require.NoError(t, s.db.Create(&Record{ID: scope.ID, TenantID: scope.TenantID, UserID: scope.UserID, SessionID: scope.SessionID, Status: g.Status, Data: string(raw), Version: 3, ParentMessageID: g.ParentMessageID}).Error)
	g.Revision = 3
	require.Equal(t, g, read(t, s, scope))
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { g.ParentMessageID = "new"; return nil }))
	rows, err := s.GroupsForMessages(ctx, scope.TenantID, scope.UserID, scope.SessionID, []string{"new"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "saved", current(rows[0].Members[0]).Result.Answer)
	require.Equal(t, "original", rows[0].Members[0].ConfigJSON)
	require.EqualValues(t, 4, rows[0].Revision)
	ids, err := s.ChildGroups(ctx, scope.TenantID, scope.UserID, "child", []string{"completed"})
	require.NoError(t, err)
	require.Equal(t, []Scope{scope}, ids)
	ids, err = s.ChildGroups(ctx, scope.TenantID+1, scope.UserID, "child", []string{"completed"})
	require.NoError(t, err)
	require.Empty(t, ids)
	rows, err = s.GroupsForMessages(ctx, scope.TenantID, "other", scope.SessionID, []string{"new"})
	require.NoError(t, err)
	require.Empty(t, rows)
	require.NoError(t, s.db.Where("group_id = ?", scope.ID).Delete(&PayloadRecord{}).Error)
	_, err = s.Read(ctx, scope)
	require.Error(t, err, "missing payload must not silently grant a default configuration")
}

func TestLiveWebSchedulerUsesOneSnapshot(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := t.Context()
	_, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	var reads int
	require.NoError(t, s.db.Callback().Query().After("gorm:query").Register("test:tick", func(*gorm.DB) { reads++ }))
	calls := 0
	r.Reconcile = func(_ context.Context, g *Group) error { calls++; require.Equal(t, scope, g.Scope); return nil }
	r.tickScopes(ctx, []Scope{scope}, false)
	require.Equal(t, 1, calls)
	require.Equal(t, 1, reads)
}

func TestPruneCannotStallSchedulerOrOverlap(t *testing.T) {
	s, scope := testStore(t)
	started, stopped, executed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r := New(s, func(context.Context, Work) (Result, error) { close(executed); return Result{Answer: "ok"}, nil })
	r.Poll = 5 * time.Millisecond
	r.PruneInterval = time.Millisecond
	var attempts atomic.Int32
	r.Prune = func(ctx context.Context) error {
		if attempts.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			close(stopped)
		}
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.Start(ctx)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("maintenance worker did not start")
	}
	_, err := r.Spawn(ctx, scope, "spawn", "child", "a", "{}", "work")
	require.NoError(t, err)
	select {
	case <-executed:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked maintenance held up scheduler")
	}
	deadline, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	require.NoError(t, r.Stop(deadline))
	require.EqualValues(t, 1, attempts.Load())
	select {
	case <-stopped:
	default:
		t.Fatal("Stop returned before maintenance exited")
	}
}

func TestTickLocalIdlePerformsZeroWritesAndZeroColdJoins(t *testing.T) {
	p := &testProduct{}
	r, b := productParent(t, p)
	r.Lease = time.Minute
	r.RemoteRequestTimeout = time.Minute
	// First tick claims & executes remote send -> transitions to waiting with empty lease.
	g := tickProduct(t, r, b)
	require.Equal(t, "waiting", current(g.Members[0]).State)
	// Simulate an active lookup lease so the group is completely idle.
	require.NoError(t, r.Store.Change(t.Context(), b.Scope, func(g *Group) error {
		v := current(g.Members[0])
		v.Owner, v.Lease = "live-lookup", time.Now().Add(time.Minute)
		return nil
	}))
	// Guard against both cold reads and DB writes across 10 consecutive idle ticks.
	var coldJoins, writes atomic.Int32
	require.NoError(t, r.Store.db.Callback().Query().After("gorm:query").Register("test:idle-cold", func(db *gorm.DB) {
		if strings.Contains(db.Statement.SQL.String(), "agent_collaboration_payloads") {
			coldJoins.Add(1)
		}
	}))
	require.NoError(t, r.Store.db.Callback().Update().After("gorm:update").Register("test:idle-writes", func(*gorm.DB) {
		writes.Add(1)
	}))
	for range 10 {
		r.TickLocal(t.Context(), b.Scope)
	}
	r.workers.Wait()
	require.Zero(t, coldJoins.Load(), "idle TickLocal must not join agent_collaboration_payloads")
	require.Zero(t, writes.Load(), "idle TickLocal must not write to the database")
}

func TestHotOnlySizeGuardIncludesRuntimeData(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	_, err := r.Spawn(ctx, scope, "k-runtime-cap", "worker", "a", "{}", "q")
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.FixedTeam = &FixedTeamState{ModelLimit: 100}
		return nil
	}))
	row, _, err := s.readParts(ctx, scope, 0, true)
	require.NoError(t, err)
	require.NotEmpty(t, row.RuntimeData)

	saved := maxAggregateBytes
	t.Cleanup(func() { maxAggregateBytes = saved })

	// Set cap so len(next.Data)+row.payloadBytes fits, while adding len(next.RuntimeData)
	// exceeds the cap and MUST force fallback to hotOnly=false (full check & history limit).
	bigAttempts := make([]ModelAttempt, 40)
	for i := range bigAttempts {
		bigAttempts[i] = ModelAttempt{Purpose: strings.Repeat("m", 64), Finished: true}
	}
	var projectedData, projectedRuntime int
	err = s.changeRuntime(ctx, scope, func(g *Group) error {
		g.FixedTeam.Attempts = bigAttempts
		next, e := splitGroup(g, 0, true, row)
		require.NoError(t, e)
		projectedData = len(next.Data)
		projectedRuntime = len(next.RuntimeData)
		return errRuntimeNoChange
	})
	require.ErrorIs(t, err, errRuntimeNoChange)
	require.Greater(t, projectedRuntime, 2000)
	maxAggregateBytes = projectedData + row.payloadBytes + projectedRuntime/2
	require.LessOrEqual(t, projectedData+row.payloadBytes, maxAggregateBytes)
	require.Greater(t, projectedData+projectedRuntime+row.payloadBytes, maxAggregateBytes)

	var coldReads atomic.Int32
	require.NoError(t, s.db.Callback().Query().After("gorm:query").Register("test:cap-cold", func(db *gorm.DB) {
		if strings.Contains(db.Statement.SQL.String(), "agent_collaboration_payloads") {
			coldReads.Add(1)
		}
	}))
	err = s.changeRuntime(ctx, scope, func(g *Group) error {
		g.FixedTeam.Attempts = bigAttempts
		return nil
	})
	require.Positive(t, coldReads.Load(), "hotOnly size guard must fall back to full read when RuntimeData pushes total over cap")
	require.ErrorIs(t, err, ErrHistoryLimit)
	require.Equal(t, "cancelled", read(t, s, scope).Status)
}

func TestChildHeartbeatSkipsWriteWhenRenewalNotDue(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	started := make(chan struct{})
	release := make(chan struct{})
	r := New(s, func(context.Context, Work) (Result, error) {
		close(started)
		<-release
		return Result{Answer: "done"}, nil
	})
	r.Poll = 50 * time.Millisecond
	r.Lease = 30 * time.Second
	_, err := r.Spawn(ctx, scope, "k-hb", "worker", "a", "{}", "work")
	require.NoError(t, err)
	r.Tick(ctx)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("child worker did not start")
	}
	var writes atomic.Int32
	require.NoError(t, s.db.Callback().Update().After("gorm:update").Register("test:hb-writes", func(*gorm.DB) {
		writes.Add(1)
	}))
	// Wait slightly past one 1s heartbeat interval while lease (30s) is far from renewalDue (10s).
	time.Sleep(1200 * time.Millisecond)
	require.Zero(t, writes.Load(), "child heartbeat must not rewrite DB when renewalDue is false")
	close(release)
	r.workers.Wait()
	require.Equal(t, "succeeded", current(read(t, s, scope).Members[0]).State)
}
