package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

func rejectedStreamItem(i int) types.FetchedItem {
	return types.FetchedItem{ExternalID: fmt.Sprint(i), FileName: "video.mp4", Content: []byte("video")}
}

func TestProcessSyncPermanentItemRejectionsKeepSchedule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rejected int
		paused   bool
	}{
		{"single", 1, false},
		{"above sample cap", maxSyncResultErrors + 1, false},
		{"manual while paused", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newIngestAckHarness(t)
			h.ds.SyncSchedule = "@every 1h"
			if tc.paused {
				h.ds.Status = types.DataSourceStatusPaused
			}
			initial := h.ds.Status
			h.connector.items = make([]types.FetchedItem, tc.rejected)
			for i := range h.connector.items {
				h.connector.items[i] = rejectedStreamItem(i)
			}
			payload, err := json.Marshal(types.DataSourceSyncPayload{
				DataSourceID: h.ds.ID, TenantID: h.ds.TenantID, SyncLogID: h.syncLogID, Trigger: "manual",
			})
			require.NoError(t, err)
			require.NoError(t, h.svc.ProcessSync(context.Background(), asynq.NewTask(types.TypeDataSourceSync, payload)))
			log := h.syncLogRepo.snapshot(h.syncLogID)
			require.Equal(t, types.SyncLogStatusPartial, log.Status)
			require.Equal(t, initial, h.ds.Status)
			require.Equal(t, "@every 1h", h.ds.SyncSchedule)
			result, err := log.ParseResult()
			require.NoError(t, err)
			require.Equal(t, tc.rejected, result.Failed)
			require.Len(t, result.Errors, min(tc.rejected, maxSyncResultErrors))
			require.Equal(t, "unsupported_file_type", result.Errors[0].Code)
			cursor, err := h.ds.ParseSyncCursor()
			require.NoError(t, err)
			require.Equal(t, tc.rejected, ingestAckOffset(cursor))
		})
	}
}

// Offer a final cursor without an intermediate checkpoint so the service
// must decide whether the reported failure permits committing this run.
type metadataFailureStream struct {
	deletedItemConnector
	code string
}

func (c metadataFailureStream) FetchStream(
	ctx context.Context, _ *types.DataSourceConfig, _ *types.SyncCursor, h datasource.StreamHandler,
) (*types.SyncCursor, error) {
	return emitTestItems(ctx, h, []types.FetchedItem{{
		Title: "document", Metadata: map[string]string{"error": "download failed", "error_reason_code": c.code},
	}}, nil)
}

func TestProcessSyncConnectorMetadataCannotMakeFetchFailurePermanent(t *testing.T) {
	for _, code := range []string{"dingtalk_document_too_large", "unsupported_file_type"} {
		t.Run(code, func(t *testing.T) {
			h := newIngestAckHarness(t)
			prior := string(h.ds.LastSyncCursor)
			require.NoError(t, h.svc.connectorRegistry.Register(metadataFailureStream{code: code}))
			require.ErrorContains(t, h.svc.ProcessSync(context.Background(), h.task), "all fetched items failed")
			log := h.syncLogRepo.snapshot(h.syncLogID)
			require.Equal(t, types.SyncLogStatusFailed, log.Status)
			require.Equal(t, types.DataSourceStatusError, h.ds.Status)
			require.JSONEq(t, prior, string(h.ds.LastSyncCursor))
			result, err := log.ParseResult()
			require.NoError(t, err)
			require.Len(t, result.Errors, 1)
			require.Equal(t, code, result.Errors[0].Code)
		})
	}
	require.True(t, hasRetryableSyncFailures(&types.SyncResult{
		Failed: 1, FailureCodes: map[string]int{"dingtalk_document_too_large": 1},
	}))
}

type syncScheduleRecorder struct{ tasks chan *asynq.Task }

func (r syncScheduleRecorder) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	r.tasks <- task
	return &asynq.TaskInfo{ID: "scheduled-after-file-failure"}, nil
}

func TestSchedulerRestartsAfterPermanentItemRejection(t *testing.T) {
	ctx := context.Background()
	f := newSQLiteDataSourceDeleteFixture(t)
	config, err := (&types.DataSourceConfig{Type: deletedItemConnectorType}).ToJSON()
	require.NoError(t, err)
	f.ds.Type = deletedItemConnectorType
	f.ds.Config = config
	f.ds.SyncMode = types.SyncModeIncremental
	f.ds.SyncSchedule = "@every 1s"
	require.NoError(t, f.dsRepo.Update(ctx, f.ds))
	h := newSyncDeletionHarness(t, false, f.ds.ID, f.runningLog.ID, nil, nil)
	h.svc.dsRepo = f.dsRepo
	h.svc.syncLogRepo = f.syncLogRepo
	h.svc.kbService = &processSyncKBService{kb: &types.KnowledgeBase{
		ID: f.ds.KnowledgeBaseID, TenantID: f.ds.TenantID,
	}}
	require.NoError(t, h.svc.connectorRegistry.Register(&ingestAckConnector{items: []types.FetchedItem{rejectedStreamItem(0)}}))
	payload, err := json.Marshal(types.DataSourceSyncPayload{
		DataSourceID: f.ds.ID, TenantID: f.ds.TenantID, SyncLogID: f.runningLog.ID,
	})
	require.NoError(t, err)
	require.NoError(t, h.svc.ProcessSync(ctx, asynq.NewTask(types.TypeDataSourceSync, payload)))
	found, err := f.dsRepo.FindByID(ctx, f.ds.ID)
	require.NoError(t, err)
	require.Equal(t, types.DataSourceStatusActive, found.Status)
	cursor, err := found.ParseSyncCursor()
	require.NoError(t, err)
	require.Equal(t, 1, ingestAckOffset(cursor))
	log, err := f.syncLogRepo.FindByID(ctx, f.runningLog.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusPartial, log.Status)
	require.Equal(t, 1, log.ItemsFailed)
	recorder := syncScheduleRecorder{tasks: make(chan *asynq.Task, 2)}
	restarted := datasource.NewScheduler(f.dsRepo, f.syncLogRepo, recorder)
	require.NoError(t, restarted.Start(ctx))
	defer restarted.Stop()
	require.Equal(t, 1, restarted.EntryCount())
	select {
	case task := <-recorder.tasks:
		var scheduled types.DataSourceSyncPayload
		require.NoError(t, json.Unmarshal(task.Payload(), &scheduled))
		require.Equal(t, f.ds.ID, scheduled.DataSourceID)
		require.Equal(t, "schedule", scheduled.Trigger)
	case <-time.After(5 * time.Second):
		t.Fatal("next scheduled sync was not enqueued after a permanent item rejection")
	}
}
