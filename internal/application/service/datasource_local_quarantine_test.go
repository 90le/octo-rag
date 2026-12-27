package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/datasource/snapshot"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

type selectiveQuarantineKnowledgeSvc struct {
	interfaces.KnowledgeService
	repo      *preparedRepo
	failPaths map[string]string
	created   []string
}

func (s *selectiveQuarantineKnowledgeSvc) GetRepository() interfaces.KnowledgeRepository {
	return s.repo
}

func (s *selectiveQuarantineKnowledgeSvc) CreateKnowledgeFromFile(
	_ context.Context,
	kb string,
	_ *multipart.FileHeader,
	m map[string]string,
	_ *bool,
	_ string,
	_ []string,
	_ string,
	_ *types.KnowledgeProcessOverrides,
) (*types.Knowledge, error) {
	srcPath := m["source_path"]
	s.created = append(s.created, srcPath)
	now := time.Now().UTC()
	id := "doc-" + srcPath
	rawMeta, _ := json.Marshal(m)
	k := &types.Knowledge{
		ID:              id,
		TenantID:        1,
		KnowledgeBaseID: kb,
		Metadata:        rawMeta,
		ParseStatus:     types.ParseStatusCompleted,
		EnableStatus:    "enabled",
		ProcessedAt:     &now,
	}
	if errMsg, fail := s.failPaths[srcPath]; fail {
		k.ParseStatus = types.ParseStatusFailed
		k.EnableStatus = "disabled"
		k.ErrorMessage = errMsg
	}
	s.repo.rows[id] = k
	return k, nil
}

func (s *selectiveQuarantineKnowledgeSvc) DeleteKnowledge(_ context.Context, id string) error {
	delete(s.repo.rows, id)
	return nil
}

func newQuarantineServiceFixture(t *testing.T) (*syncGuardFixture, string, *selectiveQuarantineKnowledgeSvc) {
	t.Helper()
	f := newSyncGuardFixture(t)
	for _, migration := range []string{"000049_local_source_file_states.up.sql", "000060_local_source_file_mod_time.up.sql"} {
		sql, err := os.ReadFile("../../../migrations/sqlite/" + migration)
		require.NoError(t, err)
		require.NoError(t, f.db.Exec(string(sql)).Error)
	}
	f.cfg.Settings["mode"] = "documents"
	cfgJSON, err := f.cfg.ToJSON()
	require.NoError(t, err)
	f.ds.Config = cfgJSON
	f.ds.SyncMode = types.SyncModeIncremental
	require.NoError(t, f.db.Model(&types.DataSource{}).Where("id = ?", f.ds.ID).Update("config", cfgJSON).Error)

	ks := &selectiveQuarantineKnowledgeSvc{
		repo:      &preparedRepo{rows: map[string]*types.Knowledge{}},
		failPaths: map[string]string{},
	}
	f.svc.knowledgeService = ks
	f.svc.tenantRepo = &processSyncTenantRepo{tenant: &types.Tenant{ID: f.ds.TenantID}}
	f.svc.tagService = &processSyncTagService{}
	f.log.Status = types.SyncLogStatusCanceled
	_, err = f.svc.syncLogRepo.UpdateResultIfRunning(f.ctx, f.log)
	require.NoError(t, err)
	return f, filepath.Dir(f.filename), ks
}

func writeAgedSyntheticFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	old := time.Now().UTC().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(full, old, old))
}

func expireQuarantineBackoff(t *testing.T, f *syncGuardFixture) {
	t.Helper()
	cursor, err := f.ds.ParseSyncCursor()
	require.NoError(t, err)
	q := types.ParseLocalQuarantine(cursor)
	past := time.Now().UTC().Add(-time.Minute)
	for k, v := range q {
		if !v.Quarantined && !v.NextRetryAt.IsZero() {
			v.NextRetryAt = past
			q[k] = v
		}
	}
	types.SetLocalQuarantine(cursor, q)
	raw, err := cursor.ToJSON()
	require.NoError(t, err)
	f.ds.LastSyncCursor = raw
	require.NoError(t, f.svc.dsRepo.UpdateSyncState(f.ctx, f.ds))
}

func resetSyncLogRunning(t *testing.T, f *syncGuardFixture, id string) *types.SyncLog {
	t.Helper()
	log := &types.SyncLog{
		ID:           id,
		TenantID:     f.ds.TenantID,
		DataSourceID: f.ds.ID,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC(),
	}
	require.NoError(t, f.svc.syncLogRepo.Create(f.ctx, log))
	f.log = log
	return log
}

func TestLocalFolderBackoffAndQuarantineStopsPartialFlood(t *testing.T) {
	f, root, ks := newQuarantineServiceFixture(t)
	require.NoError(t, os.Remove(f.filename))

	writeAgedSyntheticFile(t, root, "healthy.txt", "healthy synthetic document\n")
	writeAgedSyntheticFile(t, root, "broken-a.pdf", "broken payload a\n")
	writeAgedSyntheticFile(t, root, "broken-b.pdf", "broken payload b\n")
	ks.failPaths["broken-a.pdf"] = "synthetic parse failure"
	ks.failPaths["broken-b.pdf"] = "synthetic parse failure"

	// Run 1 (scheduled): 1 healthy + 2 failing -> partial, FailCount=1 with backoff.
	run1 := resetSyncLogRunning(t, f, "run-1")
	err := f.svc.processSyncStreaming(f.ctx, f.local, f.ds, run1, f.cfg,
		types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusPartial, run1.Status)
	require.Equal(t, 1, run1.ItemsCreated)
	require.Equal(t, 2, run1.ItemsFailed)

	cursor1, err := f.ds.ParseSyncCursor()
	require.NoError(t, err)
	q1 := types.ParseLocalQuarantine(cursor1)
	require.Len(t, q1, 2)
	require.Equal(t, 1, q1["broken-a.pdf"].FailCount)
	require.False(t, q1["broken-a.pdf"].Quarantined)
	require.False(t, q1["broken-a.pdf"].NextRetryAt.IsZero())

	// Run 2 (scheduled within backoff): backed-off files are skipped cleanly -> SyncLogStatusSuccess!
	ks.created = nil
	run2 := resetSyncLogRunning(t, f, "run-2")
	err = f.svc.processSyncStreaming(f.ctx, f.local, f.ds, run2, f.cfg,
		types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil)
	require.NoError(t, err)
	require.Empty(t, ks.created, "backed-off files must not be re-uploaded during backoff window")
	require.Equal(t, types.SyncLogStatusSuccess, run2.Status)
	require.Zero(t, run2.ItemsFailed)
	require.Equal(t, 1, run2.ItemsSkipped, "only healthy.txt counts toward Skipped; quarantined items must not")

	var res2 types.SyncResult
	require.NoError(t, json.Unmarshal(run2.Result, &res2))
	require.Equal(t, 2, res2.QuarantinedCount)
	require.Len(t, res2.QuarantinedSamples, 2)

	// Expire backoff -> Run 3 (failure #2) -> expire backoff -> Run 4 (failure #3 -> Quarantined=true).
	expireQuarantineBackoff(t, f)
	run3 := resetSyncLogRunning(t, f, "run-3")
	require.NoError(t, f.svc.processSyncStreaming(f.ctx, f.local, f.ds, run3, f.cfg,
		types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil))
	require.Equal(t, types.SyncLogStatusPartial, run3.Status)

	expireQuarantineBackoff(t, f)
	run4 := resetSyncLogRunning(t, f, "run-4")
	require.NoError(t, f.svc.processSyncStreaming(f.ctx, f.local, f.ds, run4, f.cfg,
		types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil))
	require.Equal(t, types.SyncLogStatusPartial, run4.Status)

	cursor4, err := f.ds.ParseSyncCursor()
	require.NoError(t, err)
	q4 := types.ParseLocalQuarantine(cursor4)
	require.True(t, q4["broken-a.pdf"].Quarantined)
	require.Equal(t, 3, q4["broken-a.pdf"].FailCount)
	require.True(t, q4["broken-b.pdf"].Quarantined)
	require.Equal(t, 3, q4["broken-b.pdf"].FailCount)

	// Run 5 (scheduled incremental AND scheduled SyncModeFull): stops partial flood cleanly.
	for idx, mode := range []string{types.SyncModeIncremental, types.SyncModeFull} {
		f.ds.SyncMode = mode
		ks.created = nil
		runN := resetSyncLogRunning(t, f, fmt.Sprintf("run-q-%d", idx))
		err = f.svc.processSyncStreaming(f.ctx, f.local, f.ds, runN, f.cfg,
			types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil)
		require.NoError(t, err)
		require.Equal(t, types.SyncLogStatusSuccess, runN.Status)
		require.Zero(t, runN.ItemsFailed)
		require.NotContains(t, ks.created, "broken-a.pdf")
		require.NotContains(t, ks.created, "broken-b.pdf")

		var syncRes, dsRes types.SyncResult
		require.NoError(t, json.Unmarshal(runN.Result, &syncRes))
		require.NoError(t, json.Unmarshal(f.ds.LastSyncResult, &dsRes))
		require.Equal(t, 2, syncRes.QuarantinedCount)
		require.Equal(t, 2, dsRes.QuarantinedCount)
		require.Len(t, syncRes.QuarantinedSamples, 2)
	}

	// ListLocalFileStates hydrates Quarantined and FailCount.
	page, err := f.svc.ListLocalFileStates(f.ctx, f.ds.ID, "failed", 0)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	for _, item := range page.Items {
		require.True(t, item.Quarantined, item.Path)
		require.Equal(t, 3, item.FailCount, item.Path)
	}
}

func TestLocalFolderQuarantineDoesNotMaskDeletionGuard(t *testing.T) {
	f, root, ks := newQuarantineServiceFixture(t)
	f.ds.SyncDeletions = true
	require.NoError(t, f.db.Model(&types.DataSource{}).Where("id = ?", f.ds.ID).Update("sync_deletions", true).Error)
	require.NoError(t, os.Remove(f.filename))

	for i := 0; i < 20; i++ {
		writeAgedSyntheticFile(t, root, fmt.Sprintf("keep_%02d.txt", i), fmt.Sprintf("healthy-%d\n", i))
	}
	writeAgedSyntheticFile(t, root, "stay.txt", "still here\n")
	writeAgedSyntheticFile(t, root, "broken-a.pdf", "bad-a\n")
	writeAgedSyntheticFile(t, root, "broken-b.pdf", "bad-b\n")
	ks.failPaths["broken-a.pdf"] = "parse failed"
	ks.failPaths["broken-b.pdf"] = "parse failed"

	// Drive broken-a and broken-b to quarantine while indexing keep_00..19 and stay.txt.
	run1 := resetSyncLogRunning(t, f, "guard-1")
	require.NoError(t, f.svc.processSyncStreaming(f.ctx, f.local, f.ds, run1, f.cfg,
		types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil))
	for i := 2; i <= 3; i++ {
		expireQuarantineBackoff(t, f)
		runN := resetSyncLogRunning(t, f, fmt.Sprintf("guard-%d", i))
		require.NoError(t, f.svc.processSyncStreaming(f.ctx, f.local, f.ds, runN, f.cfg,
			types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil))
	}
	cursorAfterQ, err := f.ds.ParseSyncCursor()
	require.NoError(t, err)
	require.True(t, types.ParseLocalQuarantine(cursorAfterQ)["broken-a.pdf"].Quarantined)
	require.True(t, types.ParseLocalQuarantine(cursorAfterQ)["broken-b.pdf"].Quarantined)

	// Delete 20 healthy files -> mass disappearance triggers local_deletion_guard even with
	// 2 quarantined files and 1 healthy unchanged file (stay.txt).
	for i := 0; i < 20; i++ {
		require.NoError(t, os.Remove(filepath.Join(root, fmt.Sprintf("keep_%02d.txt", i))))
	}
	runGuard := resetSyncLogRunning(t, f, "guard-trigger")
	err = f.svc.processSyncStreaming(f.ctx, f.local, f.ds, runGuard, f.cfg,
		types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil)
	require.ErrorIs(t, err, asynq.SkipRetry)
	require.Equal(t, types.SyncLogStatusFailed, runGuard.Status)
	require.Equal(t, types.DataSourceStatusError, f.ds.Status)
	require.Contains(t, runGuard.ErrorMessage, "missing")

	var guardRes types.SyncResult
	require.NoError(t, json.Unmarshal(runGuard.Result, &guardRes))
	require.Equal(t, 2, guardRes.QuarantinedCount)

	// Cursor must retain both deletion_review and quarantine.
	postCursor, err := f.ds.ParseSyncCursor()
	require.NoError(t, err)
	review, err := localfolder.DeletionReviewFromCursor(postCursor)
	require.NoError(t, err)
	require.NotNil(t, review)
	require.Len(t, review.Paths, 20)
	require.Len(t, types.ParseLocalQuarantine(postCursor), 2)
}

func TestLocalFolderQuarantineInvalidatedByFileChangeAndUnquarantine(t *testing.T) {
	f, root, ks := newQuarantineServiceFixture(t)
	old := time.Now().UTC().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(f.filename, old, old))

	writeAgedSyntheticFile(t, root, "broken-a.pdf", "bad-a\n")
	writeAgedSyntheticFile(t, root, "broken-b.pdf", "bad-b\n")
	writeAgedSyntheticFile(t, root, "corrupt.pptx", "bad-archive\n")
	corruptBytes, err := os.ReadFile(filepath.Join(root, "corrupt.pptx"))
	require.NoError(t, err)
	corruptSum := sha256.Sum256(corruptBytes)
	require.NoError(t, f.local.RecordFileState(f.ctx, f.ds.TenantID, f.ds.ID, types.LocalSourceFileState{
		Selection:     snapshot.Selection(f.cfg),
		Path:          "corrupt.pptx",
		Status:        "failed",
		Reason:        localfolder.CorruptArchive,
		SourceVersion: hex.EncodeToString(corruptSum[:]),
	}))
	ks.failPaths["broken-a.pdf"] = "parse failed"
	ks.failPaths["broken-b.pdf"] = "parse failed"

	for i := 1; i <= 3; i++ {
		if i > 1 {
			expireQuarantineBackoff(t, f)
		}
		runN := resetSyncLogRunning(t, f, fmt.Sprintf("unq-setup-%d", i))
		require.NoError(t, f.svc.processSyncStreaming(f.ctx, f.local, f.ds, runN, f.cfg,
			types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil))
	}
	require.NotContains(t, ks.created, "corrupt.pptx", "legacy CorruptArchive must migrate directly to quarantine without re-uploading")

	// Cross-tenant and running-sync conflict checks on UnquarantineLocalFiles.
	_, err = f.svc.UnquarantineLocalFiles(types.WithExecutionTenant(context.Background(), 999), f.ds.ID, nil)
	require.Error(t, err)

	running := resetSyncLogRunning(t, f, "unq-running")
	_, err = f.svc.UnquarantineLocalFiles(f.ctx, f.ds.ID, nil)
	require.ErrorIs(t, err, ErrLocalUnquarantineSyncRunning)
	running.Status = types.SyncLogStatusCanceled
	_, err = f.svc.syncLogRepo.UpdateResultIfRunning(f.ctx, running)
	require.NoError(t, err)

	// Selective unquarantine of broken-a.pdf and corrupt.pptx clears only those two.
	cleared, err := f.svc.UnquarantineLocalFiles(f.ctx, f.ds.ID, []string{"broken-a.pdf", "corrupt.pptx"})
	require.NoError(t, err)
	require.Equal(t, 2, cleared)

	// Second call on already-unquarantined paths is idempotent and returns 0.
	clearedAgain, err := f.svc.UnquarantineLocalFiles(f.ctx, f.ds.ID, []string{"broken-a.pdf", "corrupt.pptx"})
	require.NoError(t, err)
	require.Zero(t, clearedAgain)

	page, err := f.svc.ListLocalFileStates(f.ctx, f.ds.ID, "failed", 0)
	require.NoError(t, err)
	byPath := map[string]types.LocalSourceFileState{}
	for _, item := range page.Items {
		byPath[item.Path] = item
	}
	require.False(t, byPath["broken-a.pdf"].Quarantined)
	require.Zero(t, byPath["broken-a.pdf"].FailCount)
	require.Nil(t, byPath["broken-a.pdf"].NextRetryAt)
	require.False(t, byPath["corrupt.pptx"].Quarantined)
	require.Zero(t, byPath["corrupt.pptx"].FailCount)
	require.Nil(t, byPath["corrupt.pptx"].NextRetryAt)
	require.True(t, byPath["broken-b.pdf"].Quarantined)
	require.Equal(t, 3, byPath["broken-b.pdf"].FailCount)

	// Unquarantined corrupt.pptx and broken-a.pdf MUST retry on next scheduled sync
	// (corrupt.pptx must not be re-quarantined by legacy archive-failure state),
	// and disk modification clears quarantine on broken-b.pdf.
	delete(ks.failPaths, "broken-a.pdf")
	delete(ks.failPaths, "broken-b.pdf")
	writeAgedSyntheticFile(t, root, "broken-b.pdf", "repaired-b\n")

	ks.created = nil
	reloadedDS, err := f.svc.GetDataSource(f.ctx, f.ds.ID)
	require.NoError(t, err)
	f.ds = reloadedDS
	runRecover := resetSyncLogRunning(t, f, "unq-recover")
	require.NoError(t, f.svc.processSyncStreaming(f.ctx, f.local, f.ds, runRecover, f.cfg,
		types.DataSourceSyncPayload{Trigger: "schedule"}, false, nil))
	require.Equal(t, types.SyncLogStatusSuccess, runRecover.Status)
	require.ElementsMatch(t, []string{"broken-a.pdf", "broken-b.pdf", "corrupt.pptx"}, ks.created)

	finalCursor, err := f.ds.ParseSyncCursor()
	require.NoError(t, err)
	require.Empty(t, types.ParseLocalQuarantine(finalCursor))
	require.NotContains(t, finalCursor.ConnectorCursor, types.LocalQuarantineCursorKey)
}

func TestLocalDocumentQuarantineHandlerContract(t *testing.T) {
	f, _ := newLocalDocumentStream(t)
	h := &localDocumentHandler{
		streamSyncHandler: &streamSyncHandler{
			scheduledSync: true,
			forceFull:     false,
			svc:           f.svc,
			ds:            f.ds,
			result:        &types.SyncResult{},
			guard:         &syncAccessGuard{svc: f.svc, ds: f.ds, config: f.cfg},
			runGuard:      &syncRunGuard{svc: f.svc, syncLogID: f.log.ID},
		},
		selection: snapshot.Selection(f.cfg),
	}
	var qh datasource.QuarantineStreamHandler = h
	require.True(t, qh.IsScheduledSync())
	require.False(t, qh.IsForceFullSync())

	for i := 0; i < maxSyncResultErrors+15; i++ {
		require.NoError(t, qh.RecordQuarantinedItem(f.ctx, fmt.Sprintf("sub/file-%03d.pdf", i), "document_parse_failed", true))
	}
	require.Equal(t, maxSyncResultErrors+15, h.result.QuarantinedCount)
	require.Len(t, h.result.QuarantinedSamples, maxSyncResultErrors)
	require.Zero(t, h.result.Skipped)
	require.Zero(t, h.result.Failed)
	require.Zero(t, h.result.Total)

	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	err := qh.RecordQuarantinedItem(cancelled, "sub/file.pdf", "document_parse_failed", false)
	require.True(t, errors.Is(err, context.Canceled))
}
