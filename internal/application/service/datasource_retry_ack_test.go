package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestStreamRetryableFailureCannotAdvanceCursor(t *testing.T) {
	h := newIngestAckHarness(t, true)
	handler := newStreamHandler(h.svc, h.ds, &types.SyncResult{}, h.syncLogRepo.logs[h.syncLogID])
	item := types.FetchedItem{}
	raw := []byte(`{"retry_on_failure":true,"metadata":{"error":"download unavailable"}}`)
	require.NoError(t, json.Unmarshal(raw, &item))
	require.Error(t, handler.Emit(context.Background(), item))
	require.Error(t, handler.Checkpoint(context.Background(), ingestAckCursor(2)))
}

func TestStreamRetryableDeletionFailureCanRetry(t *testing.T) {
	for _, stage := range []string{"lookup", "delete", "hard delete"} {
		t.Run(stage, func(t *testing.T) {
			repo := &deletionLookupKnowledgeRepo{knowledge: &types.Knowledge{ID: "attachment"}}
			ks := &sweepFakeKS{repo: repo}
			failure := errors.New("unavailable")
			switch stage {
			case "lookup":
				repo.lookupErr = failure
			case "delete":
				ks.deleteErr = failure
			case "hard delete":
				repo.hardDeleteErr = failure
			}
			h := newSyncDeletionHarness(t, true, "ds-retry", "log-retry", repo, ks)
			result := &types.SyncResult{}
			handler := newStreamHandler(h.svc, h.ds, result, h.syncLogRepo.logs[h.syncLogID])
			item := types.FetchedItem{ExternalID: "p1#file#a1", IsDeleted: true, RetryOnFailure: true}
			require.Error(t, handler.Emit(context.Background(), item))
			require.Equal(t, 1, result.DeletionFailed)
			require.Error(t, handler.Checkpoint(context.Background(), ingestAckCursor(1)))
			require.Empty(t, h.ds.LastSyncCursor)
			repo.lookupErr = nil
			ks.deleteErr = nil
			repo.hardDeleteErr = nil
			retry := newStreamHandler(h.svc, h.ds, &types.SyncResult{}, h.syncLogRepo.logs[h.syncLogID])
			require.NoError(t, retry.Emit(context.Background(), item))
			require.NoError(t, retry.Checkpoint(context.Background(), ingestAckCursor(1)))
			require.Contains(t, repo.hardDeleted, "attachment")
		})
	}
}

func TestProcessSyncRetryableFetchFailureResumesLastAcceptedItem(t *testing.T) {
	h := newIngestAckHarness(t, true)
	h.connector.items[1] = types.FetchedItem{
		ExternalID: "blocked", RetryOnFailure: true,
		Metadata: map[string]string{"error": "attachment unavailable"},
	}
	require.Error(t, h.svc.ProcessSync(context.Background(), h.task))
	cur, err := h.ds.ParseSyncCursor()
	require.NoError(t, err)
	require.Equal(t, 1, ingestAckOffset(cur))
	h.connector.items[1] = types.FetchedItem{
		ExternalID: "blocked", RetryOnFailure: true, Content: []byte("pdf"), FileName: "checklist.pdf",
	}
	h.syncLogRepo.logs[h.syncLogID].Status = types.SyncLogStatusRunning
	require.NoError(t, h.svc.ProcessSync(context.Background(), h.task))
	cur, err = h.ds.ParseSyncCursor()
	require.NoError(t, err)
	require.Equal(t, 3, ingestAckOffset(cur))
	require.Len(t, h.sink.stored, 3)
	require.Equal(t, []int{0, 1}, h.connector.starts)
}

func TestStreamDeletionFailureAlwaysBlocksCheckpoint(t *testing.T) {
	h := newSyncDeletionHarness(t, true, "ds-retry-default", "log-retry-default", nil, nil)
	h.knowledgeSvc.deleteErr = errors.New("private detail")
	result := &types.SyncResult{}
	handler := newStreamHandler(h.svc, h.ds, result, h.syncLogRepo.logs[h.syncLogID])
	handler.isolateItemFailures = true
	err := handler.Emit(context.Background(), types.FetchedItem{ExternalID: "gone", IsDeleted: true})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private detail")
	require.Equal(t, 1, result.DeletionFailed)
	require.Error(t, handler.Checkpoint(context.Background(), ingestAckCursor(1)))
	require.Empty(t, h.ds.LastSyncCursor)
}

// The normal cascade soft deletes first. A later hard-delete fault must
// remain retryable without touching a different owner's matching external ID.
type syncTombstoneService struct {
	interfaces.KnowledgeService
	repo interfaces.KnowledgeRepository
}

func (s syncTombstoneService) GetRepository() interfaces.KnowledgeRepository { return s.repo }
func (s syncTombstoneService) DeleteKnowledge(ctx context.Context, id string) error {
	return s.DeleteKnowledgeList(ctx, []string{id})
}

func (s syncTombstoneService) DeleteKnowledgeList(ctx context.Context, ids []string) error {
	return s.repo.DeleteKnowledgeList(ctx, 7, ids)
}

func TestSyncRetryPurgesOnlyOwnedTombstones(t *testing.T) {
	for _, children := range []bool{false, true} {
		t.Run(map[bool]string{false: "item", true: "subtree"}[children], func(t *testing.T) {
			f := newDocumentWriteFixture(t)
			repo := repository.NewKnowledgeRepository(f.db)
			svc := &DataSourceService{knowledgeService: syncTombstoneService{repo: repo}}
			ds := &types.DataSource{ID: "source", TenantID: 7, KnowledgeBaseID: "kb", SyncDeletions: true}
			item := types.FetchedItem{ExternalID: "a_%", IsDeleted: true, ReplacesSubtree: children, SubtreeKeep: []string{"a_%#file#keep"}}
			external := item.ExternalID
			if children {
				external += "#file#stale"
			}
			insert := func(id string, tenant uint64, kb, source, externalID string, deleted bool) {
				t.Helper()
				row := childWithExternalID(id, externalID, source)
				row.TenantID = tenant
				row.KnowledgeBaseID = kb
				require.NoError(t, f.db.Create(row).Error)
				if deleted {
					require.NoError(t, f.db.Delete(row).Error)
				}
			}
			insert("owned", 7, "kb", "source", external, false)
			insert("other-source", 7, "kb", "different", external, true)
			insert("other-tenant", 8, "kb", "source", external, true)
			insert("other-kb", 7, "other", "source", external, true)
			insert("keep", 7, "kb", "source", "a_%#file#keep", true)
			insert("wildcard", 7, "kb", "source", "abc#file#stale", true)
			insert("case", 7, "kb", "source", "A_%#file#stale", true)
			require.NoError(t, f.db.Exec("CREATE TRIGGER fail_hard_delete BEFORE DELETE ON knowledges WHEN OLD.id='owned' BEGIN SELECT RAISE(ABORT,'unavailable'); END").Error)
			run := func() error {
				handler := newStreamHandler(svc, ds, &types.SyncResult{}, &types.SyncLog{})
				return handler.Emit(f.ctx, item)
			}
			require.Error(t, run())
			var row types.Knowledge
			require.NoError(t, f.db.Unscoped().Where("id = ?", "owned").Take(&row).Error)
			require.True(t, row.DeletedAt.Valid)
			require.NoError(t, f.db.Exec("DROP TRIGGER fail_hard_delete").Error)
			require.NoError(t, run())
			var ids []string
			require.NoError(t, f.db.Unscoped().Model(&types.Knowledge{}).Where("deleted_at IS NOT NULL").Pluck("id", &ids).Error)
			require.ElementsMatch(t, []string{"other-source", "other-tenant", "other-kb", "keep", "wildcard", "case"}, ids)
		})
	}
}
