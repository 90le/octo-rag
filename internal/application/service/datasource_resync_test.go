package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestDataSourceResyncHonorsSavedCursorAndSyncMode(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		start int
	}{{types.SyncModeIncremental, 1}, {types.SyncModeFull, 0}} {
		t.Run(tc.mode, func(t *testing.T) {
			h := newIngestAckHarness(t, true)
			h.ds.SyncMode = tc.mode
			cursor, err := ingestAckCursor(1).ToJSON()
			require.NoError(t, err)
			h.ds.LastSyncCursor = cursor
			before := string(h.ds.Config)
			require.NoError(t, h.svc.ProcessSync(context.Background(), h.task))
			require.Equal(t, []int{tc.start}, h.connector.starts)
			require.Equal(t, types.SyncLogStatusSuccess, h.syncLogRepo.logs[h.syncLogID].Status)
			require.Equal(t, before, string(h.ds.Config))
		})
	}
}
