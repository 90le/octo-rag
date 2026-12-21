package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DataSourceRepository provides data access for data sources
type DataSourceRepository struct {
	db *gorm.DB
}

// NewDataSourceRepository creates a new data source repository
func NewDataSourceRepository(db *gorm.DB) interfaces.DataSourceRepository {
	return &DataSourceRepository{db: db}
}

// NewGitHubPlanRecoverer exposes the same repository as the sweeper's narrow
// GitHub-plan interface. Returning the concrete type keeps the assertion out of
// the container: a missing method is a compile error here instead of a runtime
// panic there.
func NewGitHubPlanRecoverer(db *gorm.DB) datasource.GitHubPlanRecoverer {
	return &DataSourceRepository{db: db}
}

// Create inserts a new data source record
func (r *DataSourceRepository) Create(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	// GORM treats false as the zero value of bool. For a field tagged
	// default:true it replaces both the INSERT value and the in-memory field
	// with true, so a caller-selected false would be lost. Capture it, force
	// the column write, then restore the struct so Create's return value (and
	// the HTTP 201 body) match the database.
	syncDeletions := ds.SyncDeletions
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(ds).Error; err != nil {
			return err
		}
		return tx.Model(&types.DataSource{}).
			Where("id = ?", ds.ID).
			UpdateColumn("sync_deletions", syncDeletions).Error
	})
	ds.SyncDeletions = syncDeletions
	return err
}

// FindByID retrieves a data source by ID
func (r *DataSourceRepository) FindByID(ctx context.Context, id string) (*types.DataSource, error) {
	if id == "" {
		return nil, errors.New("id is empty")
	}
	var ds types.DataSource
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		Where("deleted_at IS NULL").
		First(&ds).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, datasource.ErrDataSourceNotFound
		}
		return nil, err
	}
	return &ds, nil
}

// FindByKnowledgeBase lists all data sources for a knowledge base
func (r *DataSourceRepository) FindByKnowledgeBase(ctx context.Context, kbID string) ([]*types.DataSource, error) {
	if kbID == "" {
		return nil, errors.New("knowledge base id is empty")
	}
	var dataSources []*types.DataSource
	if err := r.db.WithContext(ctx).
		Where("knowledge_base_id = ?", kbID).
		Where("deleted_at IS NULL").
		Order("created_at DESC").
		Find(&dataSources).Error; err != nil {
		return nil, err
	}
	return dataSources, nil
}

// FindGitHubByTenant is used only while deciding whether a physical Git
// mirror still has subscribers. Include paused/error sources: they still own
// their configured repository and may resume without reconfiguration.
func (r *DataSourceRepository) FindGitHubByTenant(ctx context.Context, tenantID uint64) ([]*types.DataSource, error) {
	if tenantID == 0 {
		return nil, errors.New("tenant id is empty")
	}
	var sources []*types.DataSource
	err := r.db.WithContext(ctx).Where("tenant_id = ? AND type = ? AND deleted_at IS NULL", tenantID, types.ConnectorTypeGitHub).Find(&sources).Error
	return sources, err
}

// Update updates an existing data source
func (r *DataSourceRepository) Update(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	if ds.ID == "" {
		return errors.New("data source id is empty")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(ds).Updates(ds).Error; err != nil {
			return err
		}
		// GORM Updates(struct) deliberately skips zero values, which would make
		// a user-selected sync_deletions=false or manual-only schedule impossible to persist.
		return tx.Model(&types.DataSource{}).
			Where("id = ?", ds.ID).
			UpdateColumns(map[string]interface{}{
				"sync_deletions": ds.SyncDeletions,
				"sync_schedule":  ds.SyncSchedule,
			}).Error
	})
}

// UpdateGitHubScheduleIfUnchanged is the narrow compare-and-swap used by an
// administrator-confirmed migration of the old GitHub batch default. It never
// changes source configuration, status or sync state. The active sync check is
// part of the same SQL statement as the update, not an earlier advisory read.
func (r *DataSourceRepository) UpdateGitHubScheduleIfUnchanged(
	ctx context.Context, tenantID uint64, kbID, dsID string, expectedUpdatedAt time.Time, proposed string,
) (bool, error) {
	result := r.db.WithContext(ctx).Model(&types.DataSource{}).
		Where("data_sources.id = ? AND data_sources.tenant_id = ? AND data_sources.knowledge_base_id = ?", dsID, tenantID, kbID).
		Where("data_sources.type = ? AND data_sources.status = ? AND data_sources.sync_schedule = ? AND data_sources.updated_at = ?",
			types.ConnectorTypeGitHub, types.DataSourceStatusActive, "0 0 */6 * * *", expectedUpdatedAt).
		Where("NOT EXISTS (SELECT 1 FROM sync_logs WHERE sync_logs.data_source_id = data_sources.id AND sync_logs.status = ?)",
			types.SyncLogStatusRunning).
		Updates(map[string]interface{}{"sync_schedule": proposed, "updated_at": time.Now().UTC()})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// UpdateStatus changes only the lifecycle status. Pause and resume use this
// instead of Update: a full-row write from the caller's snapshot would roll
// back last_sync_cursor, last_sync_at, last_sync_result or error_message that
// an in-flight sync persisted after the snapshot was read.
func (r *DataSourceRepository) UpdateStatus(ctx context.Context, id, status string) error {
	if id == "" {
		return errors.New("data source id is empty")
	}
	return r.db.WithContext(ctx).
		Model(&types.DataSource{}).
		Where("id = ?", id).
		UpdateColumns(map[string]interface{}{
			"status":     status,
			"updated_at": time.Now().UTC(),
		}).Error
}

// UpdateSyncState updates only fields managed by sync execution. GORM's
// Updates(struct) skips zero values, so use a map here to persist cleared error
// messages without broadening the generic Update method.
func (r *DataSourceRepository) UpdateSyncState(ctx context.Context, ds *types.DataSource) error {
	return updateDataSourceSyncState(r.db.WithContext(ctx), ds)
}

func updateDataSourceSyncState(db *gorm.DB, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	if ds.ID == "" {
		return errors.New("data source id is empty")
	}
	// Only an explicit pause or resume may cross the paused boundary.
	// Evaluate against the stored status in the update itself, so a worker's
	// snapshot cannot undo a pause or resume that happened during fetching.
	status := gorm.Expr("CASE WHEN status = ? OR ? = ? THEN status ELSE ? END",
		types.DataSourceStatusPaused, ds.Status, types.DataSourceStatusPaused, ds.Status)
	result := db.
		Model(&types.DataSource{}).
		Where("id = ?", ds.ID).
		Where("deleted_at IS NULL").
		Updates(map[string]interface{}{
			"status":           status,
			"last_sync_at":     normalizeTimePtrUTC(ds.LastSyncAt),
			"last_sync_cursor": ds.LastSyncCursor,
			"last_sync_result": ds.LastSyncResult,
			"error_message":    ds.ErrorMessage,
			"updated_at":       time.Now().UTC(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return datasource.ErrDataSourceNotFound
	}
	return nil
}

// Delete performs a soft delete
func (r *DataSourceRepository) Delete(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("id is empty")
	}
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		Delete(&types.DataSource{}).Error; err != nil {
		return err
	}
	return nil
}

// FindActive retrieves all active data sources (used for scheduling)
func (r *DataSourceRepository) FindActive(ctx context.Context) ([]*types.DataSource, error) {
	var dataSources []*types.DataSource
	if err := r.db.WithContext(ctx).
		Where("status = ?", types.DataSourceStatusActive).
		Where("deleted_at IS NULL").
		Where("sync_schedule != ''").
		Order("created_at DESC").
		Find(&dataSources).Error; err != nil {
		return nil, err
	}
	return dataSources, nil
}

// SyncLogRepository provides data access for sync logs
type SyncLogRepository struct {
	db *gorm.DB
}

var errSyncLogNoLongerRunning = errors.New("sync log is no longer running")

// NewSyncLogRepository creates a new sync log repository
func NewSyncLogRepository(db *gorm.DB) interfaces.SyncLogRepository {
	return &SyncLogRepository{db: db}
}

// Create inserts a new sync log entry
func (r *SyncLogRepository) Create(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	log.StartedAt = normalizeTimeUTC(log.StartedAt)
	log.FinishedAt = normalizeTimePtrUTC(log.FinishedAt)
	log.CreatedAt = normalizeTimeUTC(log.CreatedAt)
	log.UpdatedAt = normalizeTimeUTC(log.UpdatedAt)
	db := r.db.WithContext(ctx)
	if log.Status == types.SyncLogStatusRunning {
		// The preflight HasRunningSync is advisory across schedulers and replicas.
		db = db.Clauses(clause.OnConflict{DoNothing: true})
	}
	result := db.Create(log)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return datasource.ErrSyncAlreadyRunning
	}
	return nil
}

// FindByID retrieves a sync log by ID
func (r *SyncLogRepository) FindByID(ctx context.Context, id string) (*types.SyncLog, error) {
	if id == "" {
		return nil, errors.New("id is empty")
	}
	var log types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		First(&log).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, datasource.ErrSyncLogNotFound
		}
		return nil, err
	}
	return &log, nil
}

// FindByDataSource lists sync logs for a data source with pagination
func (r *SyncLogRepository) FindByDataSource(ctx context.Context, dsID string, limit int, offset int) ([]*types.SyncLog, error) {
	if dsID == "" {
		return nil, errors.New("data source id is empty")
	}
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}
	var logs []*types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("data_source_id = ?", dsID).
		Order("started_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&logs).Error; err != nil {
		return nil, err
	}
	return logs, nil
}

// FindLatest retrieves the most recent sync log for a data source
func (r *SyncLogRepository) FindLatest(ctx context.Context, dsID string) (*types.SyncLog, error) {
	if dsID == "" {
		return nil, errors.New("data source id is empty")
	}
	var log types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("data_source_id = ?", dsID).
		Order("started_at DESC").
		Limit(1).
		First(&log).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &log, nil
}

// FindCardSummaries reads the latest attempt and last complete success for a
// list of source cards without one sync-log query per source. Window ranking
// bounds the returned latest rows even when a source has years of history;
// the second grouped query exposes only a timestamp, never error bodies.
func (r *SyncLogRepository) FindCardSummaries(
	ctx context.Context, ids []string,
) (map[string]*types.SyncLog, map[string]*time.Time, error) {
	latest := make(map[string]*types.SyncLog, len(ids))
	successful := make(map[string]*time.Time, len(ids))
	const chunkSize = 500
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		var rows []types.SyncLog
		if err := r.db.WithContext(ctx).Raw(`
			SELECT * FROM (
				SELECT sync_logs.*, ROW_NUMBER() OVER (
					PARTITION BY data_source_id ORDER BY started_at DESC, created_at DESC, id DESC
				) AS card_rank
				FROM sync_logs WHERE data_source_id IN ?
			) AS ranked WHERE card_rank = 1`, chunk).Scan(&rows).Error; err != nil {
			return nil, nil, err
		}
		for index := range rows {
			log := rows[index]
			latest[log.DataSourceID] = &log
		}
		// SQLite returns MAX(timestamp) as an untyped string; ranking a real
		// SyncLog row preserves the declared finished_at type for both SQLite
		// and PostgreSQL without parsing locale-dependent timestamp text.
		var successRows []types.SyncLog
		if err := r.db.WithContext(ctx).Raw(`
			SELECT * FROM (
				SELECT sync_logs.*, ROW_NUMBER() OVER (
					PARTITION BY data_source_id ORDER BY finished_at DESC, started_at DESC, id DESC
				) AS card_rank
				FROM sync_logs WHERE data_source_id IN ? AND status = ? AND finished_at IS NOT NULL
			) AS ranked WHERE card_rank = 1`, chunk, types.SyncLogStatusSuccess).Scan(&successRows).Error; err != nil {
			return nil, nil, err
		}
		for _, row := range successRows {
			successful[row.DataSourceID] = row.FinishedAt
		}
	}
	return latest, successful, nil
}

// HasRunningSync checks if a data source has any sync currently in "running" status.
func (r *SyncLogRepository) HasRunningSync(ctx context.Context, dsID string) (bool, error) {
	if dsID == "" {
		return false, errors.New("data source id is empty")
	}
	var count int64
	if err := r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("data_source_id = ?", dsID).
		Where("status = ?", types.SyncLogStatusRunning).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// runningSyncLogQuery is the single definition of "a running sync log that may
// be recovered". One sync_logs row spans every Asynq retry attempt: the payload
// keeps the same SyncLogID and a retryable failure deliberately leaves the row
// running while refreshing updated_at. updated_at is therefore the durable
// activity lease, and started_at is only its fallback for rows that predate the
// column. A nil before means "any running row" (startup recovery of a process
// whose in-memory workers are gone); a value means the lease must have expired.
func runningSyncLogQuery(db *gorm.DB, before *time.Time) *gorm.DB {
	q := db.Model(&types.SyncLog{}).Where("status = ?", types.SyncLogStatusRunning)
	if before != nil {
		q = q.Where("COALESCE(updated_at, started_at) < ?", before.UTC())
	}
	return q
}

// FindRunningSyncLogs lists running sync logs whose activity lease expired
// before the cutoff (nil lists them all). Callers that recover rows must still
// prove no live attempt exists when the queue backend can hold one; a row
// inside its lease is either a healthy worker, a backlogged task, or a queued
// retry, and must not be failed.
func (r *SyncLogRepository) FindRunningSyncLogs(
	ctx context.Context, before *time.Time,
) ([]*types.SyncLog, error) {
	var logs []*types.SyncLog
	if err := runningSyncLogQuery(r.db.WithContext(ctx), before).Find(&logs).Error; err != nil {
		return nil, err
	}
	return logs, nil
}

// FailRunningSyncLogIfStale is the compare-and-set recovery write for one
// running row. The same lease condition as FindRunningSyncLogs is re-checked
// inside the UPDATE, so a worker that recorded progress after the scan keeps
// its run. Returns false when the row is already terminal or active again.
func (r *SyncLogRepository) FailRunningSyncLogIfStale(
	ctx context.Context, id string, before *time.Time, message string, finishedAt time.Time,
) (bool, error) {
	if id == "" {
		return false, errors.New("sync log id is empty")
	}
	finishedAt = finishedAt.UTC()
	result := runningSyncLogQuery(r.db.WithContext(ctx), before).
		Where("id = ?", id).
		Updates(map[string]interface{}{
			"status":        types.SyncLogStatusFailed,
			"error_message": message,
			"finished_at":   &finishedAt,
			"updated_at":    finishedAt,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// FailOrphanedGitHubDocumentRuns retires running GitHub document plans that no
// worker owns any more and returns how many rows it changed.
//
// A live sync renews its 90-second lease continuously, so lease_until is the
// authority here: NULL or already expired means no worker holds the plan. The
// age condition guards the one case the lease cannot see, a worker that died
// before ever acquiring it. Both are re-checked inside the UPDATE, so a worker
// that takes the lease between the scan and the write keeps its run.
//
// Without this sweep an interrupted plan keeps status "running" forever: the
// half-hourly planner only supersedes a plan whose selection or scope changed,
// and the release drain counts every running row.
func (r *DataSourceRepository) FailOrphanedGitHubDocumentRuns(
	ctx context.Context, before time.Time, live func(context.Context, string) (bool, error),
) (int, error) {
	now := time.Now().UTC()
	query := func() *gorm.DB {
		return r.db.WithContext(ctx).Model(&types.GitHubDocumentRun{}).
			Where("status = ?", types.GitHubDocumentRunRunning).
			Where("(lease_until IS NULL OR lease_until <= ?)", now).
			Where("updated_at <= ?", before.UTC())
	}
	var rows []types.GitHubDocumentRun
	if err := query().Select("id", "data_source_id").Find(&rows).Error; err != nil {
		return 0, err
	}
	changed := 0
	for _, row := range rows {
		if row.ID == "" {
			continue
		}
		// A chunk releases its lease between tasks, so an empty lease alone does
		// not mean the plan is abandoned. Only the task backend can tell whether
		// the next chunk is still pending; when it cannot be asked, keep the row
		// rather than risk retiring a live plan.
		if live != nil {
			alive, probeErr := live(ctx, row.DataSourceID)
			if probeErr != nil || alive {
				continue
			}
		}
		result := query().Where("id = ?", row.ID).
			Updates(map[string]interface{}{
				"status":      types.GitHubDocumentRunSuperseded,
				"lease_id":    "",
				"lease_until": nil,
				"updated_at":  now,
			})
		if result.Error != nil {
			return changed, result.Error
		}
		changed += int(result.RowsAffected)
	}
	return changed, nil
}

// Update updates an existing sync log entry
func (r *SyncLogRepository) Update(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	if log.ID == "" {
		return errors.New("sync log id is empty")
	}
	log.StartedAt = normalizeTimeUTC(log.StartedAt)
	log.FinishedAt = normalizeTimePtrUTC(log.FinishedAt)
	log.CreatedAt = normalizeTimeUTC(log.CreatedAt)
	log.UpdatedAt = normalizeTimeUTC(log.UpdatedAt)
	if err := r.db.WithContext(ctx).
		Model(log).
		Updates(log).Error; err != nil {
		return err
	}
	return nil
}

// UpdateResult updates only fields produced by sync execution. Use an explicit
// map so empty error messages are written when a later sync succeeds.
func (r *SyncLogRepository) UpdateResult(ctx context.Context, log *types.SyncLog) error {
	_, err := r.updateResult(ctx, log, false)
	return err
}

// UpdateResultIfRunning is the compare-and-set write used by a live sync
// worker. A cancellation or restart-recovery failure is terminal; a stale
// worker must observe that transition rather than replacing it with a late
// checkpoint or success result.
func (r *SyncLogRepository) UpdateResultIfRunning(ctx context.Context, log *types.SyncLog) (bool, error) {
	return r.updateResult(ctx, log, true)
}

// UpdateResultAndDataSourceIfRunning commits the sync outcome and the paired
// datasource cursor/status in one transaction. The datasource row is updated
// first, matching the datasource-delete → sync-log-cancel lock order. If the
// log CAS subsequently misses, the transaction rolls that datasource update
// back; a terminal cancellation can never coexist with this run's stale
// cursor/result.
func (r *SyncLogRepository) UpdateResultAndDataSourceIfRunning(
	ctx context.Context,
	log *types.SyncLog,
	ds *types.DataSource,
) (bool, error) {
	if ds == nil {
		return false, errors.New("data source is nil")
	}
	if ds.ID == "" {
		return false, errors.New("data source id is empty")
	}
	applied := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := updateDataSourceSyncState(tx, ds); err != nil {
			return err
		}
		written, err := r.updateResultWithDB(tx, log, true)
		if err != nil {
			return err
		}
		if !written {
			return errSyncLogNoLongerRunning
		}
		applied = true
		return nil
	})
	if errors.Is(err, errSyncLogNoLongerRunning) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return applied, nil
}

func (r *SyncLogRepository) updateResult(ctx context.Context, log *types.SyncLog, onlyRunning bool) (bool, error) {
	return r.updateResultWithDB(r.db.WithContext(ctx), log, onlyRunning)
}

func (r *SyncLogRepository) updateResultWithDB(db *gorm.DB, log *types.SyncLog, onlyRunning bool) (bool, error) {
	if log == nil {
		return false, errors.New("sync log is nil")
	}
	if log.ID == "" {
		return false, errors.New("sync log id is empty")
	}
	query := db.
		Model(&types.SyncLog{}).
		Where("id = ?", log.ID)
	if onlyRunning {
		query = query.Where("status = ?", types.SyncLogStatusRunning)
	}
	result := query.Updates(map[string]interface{}{
		"status":        log.Status,
		"finished_at":   normalizeTimePtrUTC(log.FinishedAt),
		"items_total":   log.ItemsTotal,
		"items_created": log.ItemsCreated,
		"items_updated": log.ItemsUpdated,
		"items_deleted": log.ItemsDeleted,
		"items_skipped": log.ItemsSkipped,
		"items_failed":  log.ItemsFailed,
		"error_message": log.ErrorMessage,
		"result":        log.Result,
		"updated_at":    time.Now().UTC(),
	})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// CancelPendingByDataSource marks all non-terminal sync logs for a data source as canceled.
func (r *SyncLogRepository) CancelPendingByDataSource(ctx context.Context, dsID string) error {
	if dsID == "" {
		return errors.New("data source id is empty")
	}
	now := time.Now().UTC()
	return r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("data_source_id = ?", dsID).
		Where("status IN ?", []string{types.SyncLogStatusRunning, "pending"}).
		Updates(map[string]interface{}{
			"status":        types.SyncLogStatusCanceled,
			"finished_at":   &now,
			"error_message": "data source deleted",
		}).Error
}

// CleanupOldLogs applies each source's retention policy, including soft-deleted
// sources. Missing sources and non-positive policies use the default (normally
// 30 days). Failed logs of live sources may still be retried by Asynq.
func (r *SyncLogRepository) CleanupOldLogs(ctx context.Context, defaultRetentionDays int) error {
	if defaultRetentionDays <= 0 {
		defaultRetentionDays = 30
	}
	var periods []int
	if err := r.db.WithContext(ctx).Unscoped().Model(&types.DataSource{}).
		Where("sync_log_retention_days > 0 AND sync_log_retention_days <> ?", defaultRetentionDays).
		Distinct().Pluck("sync_log_retention_days", &periods).Error; err != nil {
		return err
	}
	periods = append(periods, defaultRetentionDays)
	now := time.Now().UTC()
	sourceByID := "data_sources.id = sync_logs.data_source_id"
	sourceMatch := sourceByID + " AND data_sources.tenant_id = sync_logs.tenant_id"
	liveSource := r.db.WithContext(ctx).Model(&types.DataSource{}).Select("1").Where(sourceByID)
	terminal := r.db.WithContext(ctx).
		Where("status IN ?", []string{
			types.SyncLogStatusSuccess, types.SyncLogStatusPartial, types.SyncLogStatusCanceled,
		}).
		Or("status = ? AND NOT EXISTS (?)", types.SyncLogStatusFailed, liveSource)
	for _, days := range periods {
		// A very large user policy must not overflow a time.Duration and turn
		// into a recent cutoff. No valid log can predate year 1.
		if days > now.Year()*366 {
			continue
		}
		cutoff := now.AddDate(0, 0, -days)
		if cutoff.Year() < 1 {
			continue
		}
		sources := r.db.WithContext(ctx).Unscoped().Model(&types.DataSource{}).
			Select("1")
		policy := "EXISTS (?)"
		if days == defaultRetentionDays {
			// Also retire orphan logs after the default horizon instead of
			// keeping them forever once their source has been removed.
			policy = "NOT EXISTS (?)"
			sources = sources.Where(sourceByID).
				Where("sync_log_retention_days > 0 AND sync_log_retention_days <> ?", days)
		} else {
			sources = sources.Where(sourceMatch).
				Where("sync_log_retention_days = ?", days)
		}
		if err := r.db.WithContext(ctx).
			Where(terminal).
			Where("COALESCE(finished_at, started_at) < ?", cutoff).
			Where(policy, sources).
			Delete(&types.SyncLog{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// PatchSyncSettings never writes runtime state or fields omitted by the request.
func (r *DataSourceRepository) PatchSyncSettings(
	ctx context.Context, ds *types.DataSource, expectedConfig types.JSON, fields []string,
) error {
	if ds == nil || ds.ID == "" || ds.TenantID == 0 || len(fields) == 0 {
		return errors.New("data source identity and settings are required")
	}
	values := map[string]any{}
	query := r.db.WithContext(ctx).Model(&types.DataSource{}).
		Where("id = ? AND tenant_id = ?", ds.ID, ds.TenantID)
	for _, field := range fields {
		switch field {
		case "sync_schedule":
			values[field] = ds.SyncSchedule
		case "sync_mode":
			values[field] = ds.SyncMode
		case "conflict_strategy":
			values[field] = ds.ConflictStrategy
		case "sync_deletions":
			values[field] = ds.SyncDeletions
		case "config":
			values[field] = ds.Config
			// Config includes credentials and connector settings. Refuse to replace
			// them if another request changed them while selection was being edited.
			query = query.Where("config = ?", expectedConfig)
		default:
			return errors.New("unsupported sync setting")
		}
	}
	result := query.Updates(values)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return types.ErrDataSourceSettingsConflict
	}
	return nil
}
