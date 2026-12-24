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
