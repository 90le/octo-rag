package service

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestFAQImportProgressSweepsExpiredMemory(t *testing.T) {
	s := &knowledgeService{}
	expired := memProgressEntry[*types.FAQImportProgress]{value: &types.FAQImportProgress{TaskID: "old", ValidEntryIndices: []int{1}}, expiresAt: time.Now().Add(-time.Second)}
	s.memFAQProgress.Store("old", expired)
	live := &types.FAQImportProgress{TaskID: "live", Progress: 20}
	before := time.Now()
	require.NoError(t, s.saveFAQImportProgress(t.Context(), live))
	_, found := s.memFAQProgress.Load("old")
	require.False(t, found)
	entry, _ := s.memFAQProgress.Load("live")
	require.WithinRange(t, entry.(memProgressEntry[*types.FAQImportProgress]).expiresAt, before.Add(faqImportProgressTTL), time.Now().Add(faqImportProgressTTL))
	s.memFAQProgress.Store("old", expired)
	live.Progress = 50
	got, err := s.GetFAQImportProgress(t.Context(), "live")
	require.NoError(t, err)
	require.Equal(t, 20, got.Progress)
	_, found = s.memFAQProgress.Load("old")
	require.False(t, found)
	s.memFAQProgress.Store("live", expired)
	_, err = s.GetFAQImportProgress(t.Context(), "live")
	require.Error(t, err)
	require.NoError(t, s.saveFAQImportProgress(t.Context(), live))
	got, err = s.GetFAQImportProgress(t.Context(), "live")
	require.NoError(t, err)
	require.Equal(t, 50, got.Progress)
}
