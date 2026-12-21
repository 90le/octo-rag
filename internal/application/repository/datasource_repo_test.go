package repository

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupDataSourceRepoTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.DataSource{}, &types.SyncLog{}))
	return db
}

// A sync worker persists the status it loaded when its run started. Only an
// explicit pause or resume may cross the paused boundary, so that snapshot
// must not undo a pause or resume issued while the run was in progress.
func TestDataSourceRepositoryUpdateSyncStateKeepsPauseAndResume(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	const (
		active = types.DataSourceStatusActive
		paused = types.DataSourceStatusPaused
		failed = types.DataSourceStatusError
	)
	cases := []struct {
		name, stored, worker, want string
	}{
		{"finish after a pause stays paused", paused, active, paused},
		{"failure after a pause stays paused", paused, failed, paused},
		{"paused snapshot keeps a later resume", active, paused, active},
		{"finish replaces an earlier error", failed, active, active},
		{"failure is recorded", active, failed, failed},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := &types.DataSource{
				ID:              fmt.Sprintf("ds-%d", i),
				TenantID:        1,
				KnowledgeBaseID: "kb-1",
				Name:            "Feishu",
				Type:            types.ConnectorTypeFeishu,
				Status:          tc.stored,
			}
			require.NoError(t, repo.Create(ctx, ds))
			// The administrator acts while the worker holds an older snapshot.
			require.NoError(t, repo.UpdateStatus(ctx, ds.ID, tc.stored))

			worker := &types.DataSource{ID: ds.ID, Status: tc.worker, ErrorMessage: "worker state"}
			require.NoError(t, repo.UpdateSyncState(ctx, worker))

			var stored types.DataSource
			require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
			require.Equal(t, tc.want, stored.Status)
		})
	}
}

func TestDataSourceRepositoryUpdateSyncStateClearsErrorMessage(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	now := time.Now().UTC()
	result := types.JSON(`{"total":0}`)

	ds := &types.DataSource{
		ID:              "ds-1",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		Status:          types.DataSourceStatusError,
		ErrorMessage:    "previous failure",
	}
	require.NoError(t, repo.Create(context.Background(), ds))

	ds.Status = types.DataSourceStatusActive
	ds.ErrorMessage = ""
	ds.LastSyncAt = &now
	ds.LastSyncResult = result
	require.NoError(t, repo.UpdateSyncState(context.Background(), ds))

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.Equal(t, types.DataSourceStatusActive, stored.Status)
	assert.Empty(t, stored.ErrorMessage)
	assert.Equal(t, result.ToString(), stored.LastSyncResult.ToString())
	require.NotNil(t, stored.LastSyncAt)
}

func TestDataSourceRepositoryUpdatePersistsDisabledSyncDeletions(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	ds := &types.DataSource{
		ID:              "ds-sync-deletions",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		SyncDeletions:   true,
	}
	require.NoError(t, repo.Create(ctx, ds))

	ds.SyncDeletions = false
	require.NoError(t, repo.Update(ctx, ds))
	assert.False(t, ds.SyncDeletions)

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.False(t, stored.SyncDeletions)

	ds.SyncDeletions = true
	require.NoError(t, repo.Update(ctx, ds))
	assert.True(t, ds.SyncDeletions)
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.True(t, stored.SyncDeletions)
}

func TestDataSourceRepositoryCreatePersistsDisabledSyncDeletions(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	ds := &types.DataSource{
		ID:              "ds-create-sync-deletions",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		SyncDeletions:   false,
	}
	require.NoError(t, repo.Create(ctx, ds))
	assert.False(t, ds.SyncDeletions, "Create must not leave the in-memory field hydrated to the GORM default")

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.False(t, stored.SyncDeletions)

	// A later Updates() on the same pointer must not persist the hydrated default.
	ds.Name = "Renamed"
	require.NoError(t, repo.Update(ctx, ds))
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.False(t, stored.SyncDeletions)
	assert.Equal(t, "Renamed", stored.Name)
}

func TestDataSourceRepositoryCreatePersistsEnabledSyncDeletions(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	ds := &types.DataSource{
		ID:              "ds-create-sync-deletions-enabled",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		SyncDeletions:   true,
	}
	require.NoError(t, repo.Create(ctx, ds))
	assert.True(t, ds.SyncDeletions)

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.True(t, stored.SyncDeletions)
}

func TestDataSourceRepositoryDeleteSoftDeletesOnSQLite(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	target := &types.DataSource{
		ID:              "ds-delete-target",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Delete target",
		Type:            types.ConnectorTypeFeishu,
	}
	other := &types.DataSource{
		ID:              "ds-delete-other",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Other data source",
		Type:            types.ConnectorTypeFeishu,
	}
	require.NoError(t, repo.Create(ctx, target))
	require.NoError(t, repo.Create(ctx, other))

	require.NoError(t, repo.Delete(ctx, target.ID))

	var deleted types.DataSource
	require.NoError(t, db.Unscoped().First(&deleted, "id = ?", target.ID).Error)
	assert.True(t, deleted.DeletedAt.Valid)

	found, err := repo.FindByID(ctx, target.ID)
	assert.Error(t, err)
	assert.Nil(t, found)

	untouched, err := repo.FindByID(ctx, other.ID)
	require.NoError(t, err)
	assert.Equal(t, other.ID, untouched.ID)
}

func TestSyncLogRepositoryUpdateResultClearsErrorMessage(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	finishedAt := time.Now().UTC()
	result := types.JSON(`{"total":0}`)

	log := &types.SyncLog{
		ID:           "log-1",
		DataSourceID: "ds-1",
		TenantID:     1,
		Status:       types.SyncLogStatusFailed,
		ErrorMessage: "previous failure",
		ItemsTotal:   1,
		ItemsFailed:  1,
	}
	require.NoError(t, repo.Create(context.Background(), log))

	log.Status = types.SyncLogStatusSuccess
	log.ErrorMessage = ""
	log.FinishedAt = &finishedAt
	log.ItemsTotal = 0
	log.ItemsFailed = 0
	log.Result = result
	require.NoError(t, repo.UpdateResult(context.Background(), log))

	var stored types.SyncLog
	require.NoError(t, db.First(&stored, "id = ?", log.ID).Error)
	assert.Equal(t, types.SyncLogStatusSuccess, stored.Status)
	assert.Empty(t, stored.ErrorMessage)
	assert.Zero(t, stored.ItemsTotal)
	assert.Zero(t, stored.ItemsFailed)
	assert.Equal(t, result.ToString(), stored.Result.ToString())
	require.NotNil(t, stored.FinishedAt)
}

func TestSyncLogRepositoryUpdateResultIfRunningDoesNotOverwriteTerminalState(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	log := &types.SyncLog{
		ID:           "log-terminal-cas",
		DataSourceID: "ds-1",
		TenantID:     1,
		Status:       types.SyncLogStatusCanceled,
		ErrorMessage: "operator cancelled this run",
	}
	require.NoError(t, repo.Create(context.Background(), log))

	stale := *log
	stale.Status = types.SyncLogStatusSuccess
	stale.ErrorMessage = ""
	applied, err := repo.UpdateResultIfRunning(context.Background(), &stale)
	require.NoError(t, err)
	assert.False(t, applied)

	var stored types.SyncLog
	require.NoError(t, db.First(&stored, "id = ?", log.ID).Error)
	assert.Equal(t, types.SyncLogStatusCanceled, stored.Status)
	assert.Equal(t, "operator cancelled this run", stored.ErrorMessage)
}

func TestSyncLogRepositoryFindRunningSyncLogsHonoursActivityLease(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	ctx := context.Background()
	window := types.DataSourceSyncStaleWindow
	now := time.Now().UTC()

	// started_at is old for every row; only updated_at tells activity apart.
	rows := []*types.SyncLog{
		{
			ID: "log-stale", DataSourceID: "ds-stale", Status: types.SyncLogStatusRunning,
			StartedAt: now.Add(-4 * time.Hour), UpdatedAt: now.Add(-window - time.Minute),
		},
		{
			ID: "log-active", DataSourceID: "ds-active", Status: types.SyncLogStatusRunning,
			StartedAt: now.Add(-4 * time.Hour), UpdatedAt: now.Add(-time.Minute),
		},
		{
			ID: "log-done", DataSourceID: "ds-done", Status: types.SyncLogStatusSuccess,
			StartedAt: now.Add(-4 * time.Hour), UpdatedAt: now.Add(-window - time.Minute),
		},
	}
	for _, row := range rows {
		require.NoError(t, repo.Create(ctx, row))
	}
	cutoff := now.Add(-window).In(time.FixedZone("UTC+8", 8*60*60))

	found, err := repo.FindRunningSyncLogs(ctx, &cutoff)
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "log-stale", found[0].ID)

	all, err := repo.FindRunningSyncLogs(ctx, nil)
	require.NoError(t, err)
	assert.Len(t, all, 2, "nil cutoff lists every running row, not terminal ones")
}

func TestSyncLogRepositoryFailRunningSyncLogIfStaleIsCompareAndSet(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	ctx := context.Background()
	window := types.DataSourceSyncStaleWindow
	now := time.Now().UTC()
	cutoff := now.Add(-window).In(time.FixedZone("UTC+8", 8*60*60))

	log := &types.SyncLog{
		ID: "log-cas", DataSourceID: "ds-1", Status: types.SyncLogStatusRunning,
		StartedAt: now.Add(-window - time.Minute), UpdatedAt: now.Add(-window - time.Minute),
	}
	require.NoError(t, repo.Create(ctx, log))

	// A worker checkpoints after the row was selected: updated_at moves inside
	// the window, so the stale write must not apply.
	require.NoError(t, db.Model(&types.SyncLog{}).Where("id = ?", log.ID).
		Update("updated_at", now).Error)
	applied, err := repo.FailRunningSyncLogIfStale(ctx, log.ID, &cutoff, "stale", now)
	require.NoError(t, err)
	assert.False(t, applied)

	// Once the lease really is stale the write lands and records the outcome.
	require.NoError(t, db.Model(&types.SyncLog{}).Where("id = ?", log.ID).
		Update("updated_at", now.Add(-window-time.Minute)).Error)
	applied, err = repo.FailRunningSyncLogIfStale(ctx, log.ID, &cutoff, "stale reason", now.In(cutoff.Location()))
	require.NoError(t, err)
	assert.True(t, applied)

	var stored types.SyncLog
	require.NoError(t, db.First(&stored, "id = ?", log.ID).Error)
	assert.Equal(t, types.SyncLogStatusFailed, stored.Status)
	assert.Equal(t, "stale reason", stored.ErrorMessage)
	require.NotNil(t, stored.FinishedAt)
	var raw string
	require.NoError(t, db.Raw("SELECT CAST(finished_at AS TEXT) FROM sync_logs WHERE id = ?", log.ID).Scan(&raw).Error)
	requireRawUTCTimestamp(t, raw, "sync_logs.finished_at")
}

func TestSyncLogRepositoryFailRunningSyncLogIfStaleLeavesTerminalRows(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	log := &types.SyncLog{
		ID: "log-terminal", DataSourceID: "ds-1", Status: types.SyncLogStatusCanceled,
		StartedAt: now.Add(-4 * time.Hour), UpdatedAt: now.Add(-4 * time.Hour),
	}
	require.NoError(t, repo.Create(ctx, log))

	cutoff := now.Add(-types.DataSourceSyncStaleWindow)
	applied, err := repo.FailRunningSyncLogIfStale(ctx, log.ID, &cutoff, "stale", now)
	require.NoError(t, err)
	assert.False(t, applied)

	var stored types.SyncLog
	require.NoError(t, db.First(&stored, "id = ?", log.ID).Error)
	assert.Equal(t, types.SyncLogStatusCanceled, stored.Status,
		"a terminal row keeps its own outcome")
}

func TestSyncRunOutcomeTransactionRollsBackLogWhenDataSourceStateFails(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	finalizer, ok := repo.(interface {
		UpdateResultAndDataSourceIfRunning(context.Context, *types.SyncLog, *types.DataSource) (bool, error)
	})
	require.True(t, ok)

	ds := &types.DataSource{
		ID: "ds-outcome-tx", TenantID: 1, KnowledgeBaseID: "kb-1", Name: "Source",
		Type: types.ConnectorTypeGitHub, Status: types.DataSourceStatusActive,
	}
	require.NoError(t, db.Create(ds).Error)
	log := &types.SyncLog{
		ID: "log-outcome-tx", DataSourceID: ds.ID, TenantID: ds.TenantID,
		Status: types.SyncLogStatusRunning,
	}
	require.NoError(t, repo.Create(context.Background(), log))
	require.NoError(t, db.Exec(`
		CREATE TRIGGER fail_sync_state
		BEFORE UPDATE OF last_sync_at ON data_sources
		WHEN NEW.id = 'ds-outcome-tx'
		BEGIN
			SELECT RAISE(FAIL, 'forced datasource state failure');
		END;
	`).Error)

	now := time.Now().UTC()
	ds.LastSyncAt = &now
	ds.LastSyncResult = types.JSON(`{"created":1}`)
	log.Status = types.SyncLogStatusSuccess
	log.FinishedAt = &now
	log.Result = types.JSON(`{"created":1}`)
	applied, err := finalizer.UpdateResultAndDataSourceIfRunning(context.Background(), log, ds)
	require.ErrorContains(t, err, "forced datasource state failure")
	assert.False(t, applied)

	var storedLog types.SyncLog
	require.NoError(t, db.First(&storedLog, "id = ?", log.ID).Error)
	assert.Equal(t, types.SyncLogStatusRunning, storedLog.Status)
	assert.Nil(t, storedLog.FinishedAt)
	var storedDS types.DataSource
	require.NoError(t, db.First(&storedDS, "id = ?", ds.ID).Error)
	assert.Nil(t, storedDS.LastSyncAt)
	assert.Empty(t, storedDS.LastSyncResult)
}

func TestSyncRunOutcomeTransactionRollsBackDataSourceWhenLogIsTerminal(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	finalizer, ok := repo.(interface {
		UpdateResultAndDataSourceIfRunning(context.Context, *types.SyncLog, *types.DataSource) (bool, error)
	})
	require.True(t, ok)

	ds := &types.DataSource{
		ID: "ds-terminal-tx", TenantID: 1, KnowledgeBaseID: "kb-1", Name: "Source",
		Type: types.ConnectorTypeGitHub, Status: types.DataSourceStatusError, ErrorMessage: "previous state",
	}
	require.NoError(t, db.Create(ds).Error)
	log := &types.SyncLog{
		ID: "log-terminal-tx", DataSourceID: ds.ID, TenantID: ds.TenantID,
		Status: types.SyncLogStatusCanceled, ErrorMessage: "source deleted",
	}
	require.NoError(t, repo.Create(context.Background(), log))

	now := time.Now().UTC()
	ds.Status = types.DataSourceStatusActive
	ds.ErrorMessage = ""
	ds.LastSyncAt = &now
	ds.LastSyncResult = types.JSON(`{"created":1}`)
	stale := *log
	stale.Status = types.SyncLogStatusSuccess
	stale.FinishedAt = &now
	stale.Result = types.JSON(`{"created":1}`)
	applied, err := finalizer.UpdateResultAndDataSourceIfRunning(context.Background(), &stale, ds)
	require.NoError(t, err)
	assert.False(t, applied)

	var storedLog types.SyncLog
	require.NoError(t, db.First(&storedLog, "id = ?", log.ID).Error)
	assert.Equal(t, types.SyncLogStatusCanceled, storedLog.Status)
	var storedDS types.DataSource
	require.NoError(t, db.First(&storedDS, "id = ?", ds.ID).Error)
	assert.Equal(t, types.DataSourceStatusError, storedDS.Status)
	assert.Equal(t, "previous state", storedDS.ErrorMessage)
	assert.Nil(t, storedDS.LastSyncAt)
	assert.Empty(t, storedDS.LastSyncResult)
}

// A chunk releases its lease between tasks, so an empty lease and an old row
// are not enough to retire a plan: the task backend must also report no live
// sync task for that source.
func TestFailOrphanedGitHubDocumentRunsKeepsAPlanWithALiveTask(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.GitHubDocumentRun{}))
	repo := &DataSourceRepository{db: db}

	old := time.Now().UTC().Add(-time.Hour)
	run := &types.GitHubDocumentRun{
		ID: "run-1", TenantID: 1, KnowledgeBaseID: "kb", DataSourceID: "ds-1",
		Status: types.GitHubDocumentRunRunning, CreatedAt: old, UpdatedAt: old,
	}
	require.NoError(t, db.Create(run).Error)

	// The backend still holds the next chunk: nothing may change.
	changed, err := repo.FailOrphanedGitHubDocumentRuns(
		context.Background(), time.Now().UTC().Add(-10*time.Minute),
		func(context.Context, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	require.Zero(t, changed)
	var after types.GitHubDocumentRun
	require.NoError(t, db.First(&after, "id = ?", "run-1").Error)
	require.Equal(t, types.GitHubDocumentRunRunning, after.Status)

	// A probe that cannot answer must keep the row rather than guess.
	changed, err = repo.FailOrphanedGitHubDocumentRuns(
		context.Background(), time.Now().UTC().Add(-10*time.Minute),
		func(context.Context, string) (bool, error) { return false, errors.New("queue unavailable") })
	require.NoError(t, err)
	require.Zero(t, changed)

	// With no live task the plan is retired.
	changed, err = repo.FailOrphanedGitHubDocumentRuns(
		context.Background(), time.Now().UTC().Add(-10*time.Minute),
		func(context.Context, string) (bool, error) { return false, nil })
	require.NoError(t, err)
	require.Equal(t, 1, changed)
	require.NoError(t, db.First(&after, "id = ?", "run-1").Error)
	require.Equal(t, types.GitHubDocumentRunSuperseded, after.Status)
}

func TestSyncLogRepositoryDuplicateRunningUsesConflictContract(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	require.NoError(t, db.Exec("CREATE UNIQUE INDEX running ON sync_logs(data_source_id) WHERE status='running'").Error)
	repo := NewSyncLogRepository(db)
	create := func(id, status string) error {
		return repo.Create(context.Background(), &types.SyncLog{ID: id, DataSourceID: "ds", TenantID: 1, Status: status})
	}
	require.NoError(t, create("a", types.SyncLogStatusRunning))
	require.ErrorIs(t, create("b", types.SyncLogStatusRunning), datasource.ErrSyncAlreadyRunning)
	require.NoError(t, create("c", types.SyncLogStatusFailed))
}
