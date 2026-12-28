package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestEvaluationMemoryEviction(t *testing.T) {
	s := newEvaluationMemoryStorage()
	register := func(id string, status types.EvaluationStatue) error {
		return s.register(&types.EvaluationDetail{Task: &types.EvaluationTask{ID: id, Status: status}})
	}
	for i := range evaluationMemoryLimit {
		require.NoError(t, register(fmt.Sprint(i), types.EvaluationStatueRunning))
		require.NoError(t, register(fmt.Sprintf("done-%d", i), types.EvaluationStatueSuccess))
	}
	// Even a stale timestamp must never expire active work.
	old := s.store["0"]
	old.expiresAt = time.Now().Add(-time.Hour)
	s.store["0"] = old
	require.Error(t, register("overflow", types.EvaluationStatuePending))
	require.Error(t, register("0", types.EvaluationStatueSuccess))
	before, err := s.get("0")
	require.NoError(t, err)
	require.NoError(t, s.update("0", func(d *types.EvaluationDetail) { d.Task.Finished++ }))
	require.Zero(t, before.Task.Finished)
	oldest := s.store["done-0"]
	oldest.expiresAt = time.Now().Add(time.Hour)
	s.store["done-0"] = oldest
	start := time.Now()
	require.NoError(t, s.update("1", func(d *types.EvaluationDetail) { d.Task.Status = types.EvaluationStatueFailed }))
	require.WithinRange(t, s.store["1"].expiresAt, start.Add(evaluationMemoryTTL), time.Now().Add(evaluationMemoryTTL))
	require.NotContains(t, s.store, "done-0")
	require.NoError(t, register("new", types.EvaluationStatuePending))
	require.Len(t, s.store, 2*evaluationMemoryLimit)
	require.Error(t, register("overflow", types.EvaluationStatueRunning))
	require.Contains(t, s.store, "new")
	for i := range evaluationMemoryLimit {
		require.Contains(t, s.store, fmt.Sprint(i))
	}
	for _, id := range []string{"1", "done-1", "done-2", "new"} {
		entry := s.store[id]
		entry.expiresAt = time.Now().Add(-time.Second)
		s.store[id] = entry
	}
	_, err = s.get("1")
	require.Error(t, err)
	require.Error(t, s.update("done-1", func(*types.EvaluationDetail) { t.Fatal("revived expired task") }))
	require.Error(t, register("overflow", types.EvaluationStatuePending))
	require.NotContains(t, s.store, "done-2")
	pending, err := s.get("new")
	require.NoError(t, err)
	require.Equal(t, types.EvaluationStatuePending, pending.Task.Status)
}
