package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type rejectedSessionDelete struct {
	interfaces.SessionRepository
	err error
}

func (r rejectedSessionDelete) Delete(context.Context, uint64, string, string) (int64, error) {
	return 0, r.err
}

type taskGate struct {
	recordingDeleteListener
	aborted []interfaces.SessionRef
	failID  string
}

func (g *taskGate) OnDelete(ctx context.Context, ref interfaces.SessionRef) error {
	if err := g.recordingDeleteListener.OnDelete(ctx, ref); err != nil {
		return err
	}
	if ref.SessionID == g.failID {
		return errors.New("stop failed")
	}
	return nil
}

func (g *taskGate) OnDeleteAborted(_ context.Context, ref interfaces.SessionRef) error {
	g.aborted = append(g.aborted, ref)
	return nil
}

func addBackgroundNotice(t *testing.T, svc *sessionService, ref interfaces.SessionRef) {
	t.Helper()
	notice := interfaces.BackgroundNotice{ID: "done", Text: "unchanged", FinishedAt: time.Now()}
	for _, want := range []bool{true, false} {
		first, err := svc.background.Inbox.Push(t.Context(), ref, notice)
		require.NoError(t, err)
		require.Equal(t, want, first)
	}
}

func requireBackgroundNotice(t *testing.T, svc *sessionService, ref interfaces.SessionRef, present bool) {
	t.Helper()
	pending, err := svc.background.Inbox.Pending(t.Context(), ref)
	require.NoError(t, err)
	if present {
		require.Len(t, pending, 1)
		require.Equal(t, "unchanged", pending[0].Text)
	} else {
		require.Empty(t, pending)
	}
}

func TestBackgroundDeleteRepositoryFailureAndRetry(t *testing.T) {
	ctx := testSessionScopeContext(1, "u1")
	svc, _ := newDeleteBackgroundFixture(t, "s1")
	ref := interfaces.SessionRef{TenantID: 1, SessionID: "s1"}
	other := interfaces.SessionRef{TenantID: 2, SessionID: ref.SessionID}
	addBackgroundNotice(t, svc, ref)
	addBackgroundNotice(t, svc, other)
	gate := &taskGate{}
	svc.background.Listeners.Register(gate)
	repo := svc.sessionRepo
	svc.sessionRepo = rejectedSessionDelete{SessionRepository: repo, err: context.Canceled}
	require.ErrorIs(t, svc.DeleteSession(ctx, ref.SessionID), context.Canceled)
	require.Equal(t, []interfaces.SessionRef{ref}, gate.aborted)
	requireBackgroundNotice(t, svc, ref, true)
	live, err := svc.background.Registry.List(ctx, ref)
	require.NoError(t, err)
	require.Len(t, live, 1)

	svc.sessionRepo = repo
	require.NoError(t, svc.DeleteSession(ctx, ref.SessionID))
	requireNoBackgroundLeft(t, svc, ref.SessionID)
	requireBackgroundNotice(t, svc, ref, false)
	requireBackgroundNotice(t, svc, other, true)
	require.Equal(t, []interfaces.SessionRef{ref}, gate.aborted)
}

func TestBackgroundDeleteBatchStopFailurePreservesEarlierSessions(t *testing.T) {
	ctx := testSessionScopeContext(1, "u1")
	svc, _ := newDeleteBackgroundFixture(t, "a", "b")
	refs := []interfaces.SessionRef{{TenantID: 1, SessionID: "a"}, {TenantID: 1, SessionID: "b"}}
	for _, ref := range refs {
		addBackgroundNotice(t, svc, ref)
	}
	gate := &taskGate{failID: "b"}
	svc.background.Listeners.Register(gate)
	require.ErrorContains(t, svc.BatchDeleteSessions(ctx, []string{"a", "a", "b"}), "stop failed")
	require.Equal(t, refs, gate.deleted)
	require.ElementsMatch(t, refs, gate.aborted)
	for _, ref := range refs {
		requireBackgroundNotice(t, svc, ref, true)
		live, err := svc.background.Registry.List(ctx, ref)
		require.NoError(t, err)
		require.Len(t, live, 1)
	}
	gate.failID = ""
	require.NoError(t, svc.BatchDeleteSessions(ctx, []string{"a", "b"}))
	for _, ref := range refs {
		requireBackgroundNotice(t, svc, ref, false)
	}
}

// Simulate one row concurrently becoming ineligible for a batch delete.
type shortSessionDelete struct {
	interfaces.SessionRepository
}

func (r shortSessionDelete) BatchDelete(ctx context.Context, tenantID uint64, userID string, ids []string) (int64, error) {
	return r.SessionRepository.BatchDelete(ctx, tenantID, userID, ids[:1])
}

func TestBackgroundDeleteShortCountRechecksRows(t *testing.T) {
	ctx := testSessionScopeContext(1, "u1")
	svc, _ := newDeleteBackgroundFixture(t, "first", "second")
	first := interfaces.SessionRef{TenantID: 1, SessionID: "first"}
	second := interfaces.SessionRef{TenantID: 1, SessionID: "second"}
	addBackgroundNotice(t, svc, first)
	addBackgroundNotice(t, svc, second)
	gate := &taskGate{}
	svc.background.Listeners.Register(gate)
	svc.sessionRepo = shortSessionDelete{SessionRepository: svc.sessionRepo}
	require.NoError(t, svc.BatchDeleteSessions(ctx, []string{first.SessionID, second.SessionID}))
	require.Equal(t, []interfaces.SessionRef{second}, gate.aborted)
	requireBackgroundNotice(t, svc, first, false)
	requireBackgroundNotice(t, svc, second, true)
}
