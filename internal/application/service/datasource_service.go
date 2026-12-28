package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/datasource/snapshot"
	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/hibiken/asynq"
)

// scheduledSources filters only scheduler reads. Management queries must still
// return historical sources so an administrator can inspect or remove them.
type scheduledSources struct {
	interfaces.DataSourceRepository
}

func (r scheduledSources) FindActive(ctx context.Context) ([]*types.DataSource, error) {
	sources, err := r.DataSourceRepository.FindActive(ctx)
	if err != nil {
		return nil, err
	}
	active := make([]*types.DataSource, 0, len(sources))
	for _, ds := range sources {
		if types.IsRetiredDataSourceType(ds.Type) {
			logger.Warnf(ctx, "skipping unsupported data source type during scheduling: ds=%s", ds.ID)
			continue
		}
		active = append(active, ds)
	}
	return active, nil
}

// The scheduler also reloads individual rows on remote updates and cron ticks.
func (r scheduledSources) FindByID(ctx context.Context, id string) (*types.DataSource, error) {
	ds, err := r.DataSourceRepository.FindByID(ctx, id)
	if err == nil && ds != nil && types.IsRetiredDataSourceType(ds.Type) {
		logger.Warnf(ctx, "skipping unsupported data source type during scheduling: ds=%s", id)
		return nil, datasource.ErrDataSourceNotFound
	}
	return ds, err
}

// NewDataSourceScheduler restricts cron registration to non-retired sources.
func NewDataSourceScheduler(repo interfaces.DataSourceRepository, logs interfaces.SyncLogRepository,
	queue interfaces.TaskEnqueuer,
) *datasource.Scheduler {
	return datasource.NewScheduler(scheduledSources{repo}, logs, queue)
}

// DataSourceService implements the DataSourceService interface
type DataSourceService struct {
	dsRepo            interfaces.DataSourceRepository
	syncLogRepo       interfaces.SyncLogRepository
	knowledgeService  interfaces.KnowledgeService
	processingSpans   repository.KnowledgeSpanRepository
	kbService         interfaces.KnowledgeBaseService
	taskEnqueuer      interfaces.TaskEnqueuer
	connectorRegistry *datasource.ConnectorRegistry
	scheduler         dataSourceScheduler
	tenantRepo        interfaces.TenantRepository
	tagService        interfaces.KnowledgeTagService
	audit             interfaces.AuditLogService
	manualSyncMu      sync.Mutex
}

type dataSourceScheduler interface {
	AddOrUpdate(*types.DataSource) error
	Remove(string)
}

// syncRunAtomicFinalizer is intentionally optional so lightweight test and
// alternate repositories remain usable. The production SQL repository
// implements it with a single transaction for SyncLog + DataSource state.
type syncRunAtomicFinalizer interface {
	UpdateResultAndDataSourceIfRunning(context.Context, *types.SyncLog, *types.DataSource) (bool, error)
}

// NewDataSourceService creates a new data source service
func NewDataSourceService(
	dsRepo interfaces.DataSourceRepository,
	syncLogRepo interfaces.SyncLogRepository,
	knowledgeService interfaces.KnowledgeService,
	kbService interfaces.KnowledgeBaseService,
	taskEnqueuer interfaces.TaskEnqueuer,
	connectorRegistry *datasource.ConnectorRegistry,
	scheduler *datasource.Scheduler,
	tenantRepo interfaces.TenantRepository,
	tagService interfaces.KnowledgeTagService,
	audit interfaces.AuditLogService,
	processingSpans repository.KnowledgeSpanRepository,
) interfaces.DataSourceService {
	return &DataSourceService{
		dsRepo:            dsRepo,
		syncLogRepo:       syncLogRepo,
		knowledgeService:  knowledgeService,
		processingSpans:   processingSpans,
		kbService:         kbService,
		taskEnqueuer:      taskEnqueuer,
		connectorRegistry: connectorRegistry,
		scheduler:         scheduler,
		tenantRepo:        tenantRepo,
		tagService:        tagService,
		audit:             audit,
	}
}

// CreateDataSource creates a new data source configuration
func (s *DataSourceService) CreateDataSource(ctx context.Context, ds *types.DataSource) (*types.DataSource, error) {
	if ds == nil {
		return nil, datasource.ErrDataSourceInvalid
	}
	if types.IsRetiredDataSourceType(ds.Type) {
		return nil, types.ErrUnsupportedDataSourceType
	}
	if err := datasource.ValidateSyncSchedule(ds.SyncSchedule); err != nil {
		return nil, err
	}

	// Validate knowledge base exists
	kb, err := s.kbService.GetKnowledgeBaseByID(ctx, ds.KnowledgeBaseID)
	if err != nil || kb == nil {
		return nil, datasource.ErrKnowledgeBaseNotFound
	}
	if kb.TenantID != ds.TenantID {
		return nil, datasource.ErrKnowledgeBaseNotFound
	}

	// Validate connector type
	_, err = s.connectorRegistry.Get(ds.Type)
	if err != nil {
		return nil, err
	}

	// Validate configuration
	if cfg, err := ds.ParseConfig(); err == nil && cfg != nil {
		cfg.StripNonSecretCredentials(ds.Type)
		if blob, err := cfg.ToJSON(); err == nil {
			ds.Config = blob
		}
	}
	if err := s.validateDataSourceConfig(ctx, ds, ds.Status == types.DataSourceStatusPaused); err != nil {
		return nil, err
	}

	// Create in database
	if err := s.dsRepo.Create(ctx, ds); err != nil {
		logger.Errorf(ctx, "failed to create data source: %v", err)
		return nil, err
	}

	// Register cron schedule if configured
	if ds.SyncSchedule != "" && ds.Status == types.DataSourceStatusActive {
		if err := s.scheduler.AddOrUpdate(ds); err != nil {
			logger.Warnf(ctx, "failed to register cron for ds=%s: %v", ds.ID, err)
		}
	}

	logger.Infof(ctx, "data source created: id=%s type=%s kb=%s", ds.ID, ds.Type, ds.KnowledgeBaseID)
	recordKBActivity(ctx, s.audit, ds.TenantID, ds.KnowledgeBaseID, types.AuditActionDataSourceCreated,
		"data_source", ds.ID, types.AuditOutcomeSuccess,
		map[string]any{"name": ds.Name, "type": ds.Type})
	return ds, nil
}

// GetDataSource retrieves a data source by ID
func (s *DataSourceService) GetDataSource(ctx context.Context, id string) (*types.DataSource, error) {
	ds, err := s.dsRepo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return ds, nil
}

// ListDataSources lists all data sources for a knowledge base
func (s *DataSourceService) ListDataSources(ctx context.Context, kbID string) ([]*types.DataSource, error) {
	dataSources, err := s.dsRepo.FindByKnowledgeBase(ctx, kbID)
	if err != nil {
		logger.Errorf(ctx, "failed to list data sources: %v", err)
		return nil, err
	}

	// Attach latest sync log to each data source
	if bulk, ok := s.syncLogRepo.(interface {
		FindCardSummaries(context.Context, []string) (map[string]*types.SyncLog, map[string]*time.Time, error)
	}); ok && len(dataSources) > 0 {
		ids := make([]string, 0, len(dataSources))
		for _, ds := range dataSources {
			ids = append(ids, ds.ID)
		}
		latest, successful, err := bulk.FindCardSummaries(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, ds := range dataSources {
			ds.LatestSyncLog = latest[ds.ID]
			ds.LastSuccessfulSyncAt = successful[ds.ID]
		}
		return dataSources, nil
	}
	// Lightweight repository adapters keep the established single-source
	// fallback; production uses the two bounded queries above.
	for _, ds := range dataSources {
		log, _ := s.syncLogRepo.FindLatest(ctx, ds.ID)
		if log != nil {
			ds.LatestSyncLog = log
			if log.Status == types.SyncLogStatusSuccess {
				ds.LastSuccessfulSyncAt = log.FinishedAt
			}
		}
	}

	return dataSources, nil
}

// UpdateDataSource updates an existing data source
func (s *DataSourceService) UpdateDataSource(ctx context.Context, ds *types.DataSource) (*types.DataSource, error) {
	return s.updateDataSource(ctx, ds, nil, nil)
}

// PatchDataSourceSyncSettings preserves worker state and settings omitted by the caller.
func (s *DataSourceService) PatchDataSourceSyncSettings(
	ctx context.Context, before, after *types.DataSource, fields []string,
) (*types.DataSource, error) {
	if before == nil || after == nil || before.ID != after.ID || len(fields) == 0 {
		return nil, datasource.ErrDataSourceInvalid
	}
	return s.updateDataSource(ctx, after, before, fields)
}

func (s *DataSourceService) updateDataSource(
	ctx context.Context, ds, before *types.DataSource, fields []string,
) (*types.DataSource, error) {
	if ds == nil || ds.ID == "" {
		return nil, datasource.ErrDataSourceInvalid
	}

	// Verify data source exists
	existing, err := s.dsRepo.FindByID(ctx, ds.ID)
	if err != nil {
		return nil, err
	}

	if ds.KnowledgeBaseID == "" {
		ds.KnowledgeBaseID = existing.KnowledgeBaseID
	}
	if ds.KnowledgeBaseID != existing.KnowledgeBaseID {
		return nil, fmt.Errorf("changing knowledge base is not allowed")
	}

	if ds.TenantID == 0 {
		ds.TenantID = existing.TenantID
	}
	if ds.TenantID != existing.TenantID {
		return nil, datasource.ErrDataSourceInvalid
	}
	if types.IsRetiredDataSourceType(existing.Type) || types.IsRetiredDataSourceType(ds.Type) {
		return nil, types.ErrUnsupportedDataSourceType
	}
	if err := datasource.ValidateSyncSchedule(ds.SyncSchedule); err != nil {
		return nil, err
	}

	// Credentials NEVER flow through this endpoint — they live behind the
	// /credentials subresource. Force-preserve the stored credentials map
	// regardless of what the body says. Log a warning if a stale caller
	// passes one so we can spot them and migrate later. Non-credential
	// fields of Config (Type / ResourceIDs / Settings) flow through.
	var mergedCfg, existingParsedCfg *types.DataSourceConfig
	if len(ds.Config) > 0 {
		incomingCfg, parseIncErr := ds.ParseConfig()
		existingCfg, parseExErr := existing.ParseConfig()
		if parseIncErr == nil && parseExErr == nil && incomingCfg != nil {
			if incomingCfg.HasCredentials() {
				logger.Warnf(ctx,
					"deprecated: credentials in PUT /datasource/%s body are ignored; use PUT /credentials instead",
					secutils.SanitizeForLog(ds.ID))
			}
			merged := *incomingCfg
			if existingCfg != nil {
				merged.Credentials = existingCfg.Credentials
			} else {
				merged.Credentials = nil
			}
			merged.StripNonSecretCredentials(ds.Type)
			if blob, err := merged.ToJSON(); err == nil {
				ds.Config = blob
			}
			mergedCfg = &merged
			existingParsedCfg = existingCfg
		}
	}

	// Validate new configuration if non-credential fields changed. Skip
	// when there are no stored credentials yet (validators would fail with
	// no token to call the live API) and when the parsed config is
	// structurally identical.
	configActuallyChanged := true
	if mergedCfg != nil && existingParsedCfg != nil {
		configActuallyChanged = !reflect.DeepEqual(*mergedCfg, *existingParsedCfg)
	}
	hasCreds := mergedCfg != nil && mergedCfg.HasConfiguredCredentials(ds.Type)
	connectorType := ds.Type
	if connectorType == "" {
		connectorType = existing.Type
	}
	requiresValidation := hasCreds || connectorType == types.ConnectorTypeGitHub || connectorType == localfolder.Type
	if requiresValidation && (connectorType != existing.Type || configActuallyChanged) {
		candidate := *ds
		candidate.Type = connectorType
		if len(candidate.Config) == 0 {
			candidate.Config = existing.Config
		}
		if err := s.validateDataSourceConfig(ctx, &candidate, false); err != nil {
			return nil, err
		}
	}

	if before != nil {
		err = s.dsRepo.PatchSyncSettings(ctx, ds, before.Config, fields)
	} else {
		err = s.dsRepo.Update(ctx, ds)
	}
	if err != nil {
		logger.Errorf(ctx, "failed to update data source: %v", err)
		return nil, err
	}
	if existing.Type == types.ConnectorTypeGitHub && configActuallyChanged {
		if err := cleanupGitHubSharedCache(ctx, s.dsRepo, existing); err != nil {
			logger.Warnf(ctx, "failed to release old GitHub shared cache after settings update: %v", err)
		}
	}

	if before != nil {
		// Schedule from current persisted status, never the handler's stale snapshot.
		ds, err = s.dsRepo.FindByID(ctx, ds.ID)
		if err != nil {
			return nil, err
		}
	}

	// Update cron schedule
	if err := s.scheduler.AddOrUpdate(ds); err != nil {
		logger.Warnf(ctx, "failed to update cron for ds=%s: %v", ds.ID, err)
	}

	logger.Infof(ctx, "data source updated: id=%s", ds.ID)
	recordKBActivity(ctx, s.audit, ds.TenantID, ds.KnowledgeBaseID, types.AuditActionDataSourceUpdated,
		"data_source", ds.ID, types.AuditOutcomeSuccess,
		map[string]any{"name": ds.Name, "type": ds.Type, "changed_fields": []string{"settings"}})
	return ds, nil
}

// UpdateDataSourceCredentials replaces the connector credential map. This is
// a single atomic write; the previous credential set is discarded entirely
// (callers cannot patch individual keys because half-configured connector
// auth is meaningless). After persisting, the live connection is validated
// so the caller learns immediately if the new credentials are wrong.
func (s *DataSourceService) UpdateDataSourceCredentials(
	ctx context.Context, id string, credentials map[string]interface{},
) (*types.DataSource, error) {
	if id == "" {
		return nil, datasource.ErrDataSourceInvalid
	}
	existing, err := s.dsRepo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if types.IsRetiredDataSourceType(existing.Type) {
		return nil, types.ErrUnsupportedDataSourceType
	}
	oldSource := *existing
	parsed, err := existing.ParseConfig()
	if err != nil {
		return nil, err
	}
	if parsed == nil {
		parsed = &types.DataSourceConfig{Type: existing.Type}
	}
	parsed.Credentials = credentials
	parsed.StripNonSecretCredentials(existing.Type)
	blob, err := parsed.ToJSON()
	if err != nil {
		return nil, err
	}
	existing.Config = blob

	// Run live validation now that the credentials are in place — surfaces
	// "wrong token" feedback immediately to the user instead of waiting for
	// the next scheduled sync.
	if err := s.validateDataSourceConfig(ctx, existing, false); err != nil {
		return nil, err
	}
	if err := s.dsRepo.Update(ctx, existing); err != nil {
		return nil, err
	}
	if existing.Type == types.ConnectorTypeGitHub {
		if store, storeErr := snapshot.FromEnvironment(); storeErr == nil {
			if clearErr := store.ClearPrivateDirectory(existing, "git"); clearErr != nil {
				logger.Warnf(ctx, "failed to clear GitHub transport cache after credential update: %v", clearErr)
			}
		}
		if err := cleanupGitHubSharedCache(ctx, s.dsRepo, &oldSource); err != nil {
			logger.Warnf(ctx, "failed to release old GitHub shared cache after credential update: %v", err)
		}
	}
	logger.Infof(ctx, "DataSource credentials updated: id=%s", secutils.SanitizeForLog(id))
	recordKBActivity(ctx, s.audit, existing.TenantID, existing.KnowledgeBaseID, types.AuditActionDataSourceUpdated,
		"data_source", existing.ID, types.AuditOutcomeSuccess,
		map[string]any{"name": existing.Name, "type": existing.Type, "changed_fields": []string{"credentials"}})
	return existing, nil
}

// ClearDataSourceCredentials wipes the connector credential map without
// touching any other config field. Idempotent.
func (s *DataSourceService) ClearDataSourceCredentials(ctx context.Context, id string) error {
	if id == "" {
		return datasource.ErrDataSourceInvalid
	}
	existing, err := s.dsRepo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	oldSource := *existing
	parsed, err := existing.ParseConfig()
	if err != nil {
		return err
	}
	if parsed == nil {
		return nil
	}
	parsed.StripNonSecretCredentials(existing.Type)
	// Even a legacy RSS row without auth_headers may contain other secrets.
	hadCredentials := len(parsed.Credentials) > 0
	parsed.Credentials = nil
	blob, err := parsed.ToJSON()
	if err != nil {
		return err
	}
	existing.Config = blob
	if err := s.dsRepo.Update(ctx, existing); err != nil {
		return err
	}
	if !hadCredentials {
		return nil
	}
	if existing.Type == types.ConnectorTypeGitHub {
		if store, storeErr := snapshot.FromEnvironment(); storeErr == nil {
			if clearErr := store.ClearPrivateDirectory(existing, "git"); clearErr != nil {
				logger.Warnf(ctx, "failed to clear GitHub transport cache after credential removal: %v", clearErr)
			}
		}
		if err := cleanupGitHubSharedCache(ctx, s.dsRepo, &oldSource); err != nil {
			logger.Warnf(ctx, "failed to release old GitHub shared cache after credential removal: %v", err)
		}
	}
	logger.Infof(ctx, "DataSource credentials cleared by user: id=%s", secutils.SanitizeForLog(id))
	recordKBActivity(ctx, s.audit, existing.TenantID, existing.KnowledgeBaseID, types.AuditActionDataSourceUpdated,
		"data_source", existing.ID, types.AuditOutcomeSuccess,
		map[string]any{"name": existing.Name, "type": existing.Type, "changed_fields": []string{"credentials"}})
	return nil
}

// DeleteDataSource deletes a data source (soft delete)
func (s *DataSourceService) DeleteDataSource(ctx context.Context, id string) error {
	// Verify data source exists
	existing, err := s.dsRepo.FindByID(ctx, id)
	if err != nil {
		return err
	}

	if err := s.dsRepo.Delete(ctx, id); err != nil {
		logger.Errorf(ctx, "failed to delete data source: %v", err)
		return err
	}

	// Remove only generated source snapshots, never the input folder.
	removeSourceCache(existing)
	if err := cleanupGitHubSharedCache(ctx, s.dsRepo, existing); err != nil {
		logger.Warnf(ctx, "failed to release GitHub shared cache after source deletion: %v", err)
	}
	// Remove cron schedule
	s.scheduler.Remove(id)

	// Cancel any pending/running sync logs so queued asynq tasks won't retry
	if err := s.syncLogRepo.CancelPendingByDataSource(ctx, id); err != nil {
		logger.Warnf(ctx, "failed to cancel pending sync logs for ds=%s: %v", id, err)
	}

	logger.Infof(ctx, "data source deleted: id=%s", id)
	recordKBActivity(ctx, s.audit, existing.TenantID, existing.KnowledgeBaseID, types.AuditActionDataSourceDeleted,
		"data_source", existing.ID, types.AuditOutcomeSuccess,
		map[string]any{"name": existing.Name, "type": existing.Type})
	return nil
}

// ValidateConnection tests the connection to an external data source
func (s *DataSourceService) ValidateConnection(ctx context.Context, dsID string) error {
	ds, err := s.GetDataSource(ctx, dsID)
	if err != nil {
		return err
	}

	// Get connector
	if types.IsRetiredDataSourceType(ds.Type) {
		return types.ErrUnsupportedDataSourceType
	}
	connector, err := s.connectorRegistry.Get(ds.Type)
	if err != nil {
		return err
	}

	// Parse configuration
	config, err := ds.ParseConfig()
	if err != nil {
		return datasource.ErrInvalidConfig
	}

	// Validate connection
	if err := connector.Validate(ctx, config); err != nil {
		// Update data source with error
		ds.Status = types.DataSourceStatusError
		ds.ErrorMessage = err.Error()
		_ = s.dsRepo.Update(ctx, ds)
		return err
	}

	// Clear error if it was previously in error state and re-register its cron
	// schedule (mirrors the sync-recovery path so peers restore scheduling too).
	if ds.Status == types.DataSourceStatusError {
		ds.Status = types.DataSourceStatusActive
		ds.ErrorMessage = ""
		if uerr := s.dsRepo.Update(ctx, ds); uerr == nil && s.scheduler != nil {
			if serr := s.scheduler.AddOrUpdate(ds); serr != nil {
				logger.Warnf(ctx, "failed to restore cron after connection validation for ds=%s: %v", ds.ID, serr)
			}
		}
	}

	return nil
}

// ListAvailableResources lists resources available for sync in the external system.
// parentID enables lazy (on-demand) loading of hierarchical resources: pass "" to
// list the top level, or a resource's ExternalID to list only its direct children.
func (s *DataSourceService) ListAvailableResources(
	ctx context.Context, dsID string, parentID string,
) ([]types.Resource, error) {
	ds, err := s.GetDataSource(ctx, dsID)
	if err != nil {
		return nil, err
	}

	// Get connector
	if types.IsRetiredDataSourceType(ds.Type) {
		return nil, types.ErrUnsupportedDataSourceType
	}
	connector, err := s.connectorRegistry.Get(ds.Type)
	if err != nil {
		return nil, err
	}

	// Parse configuration
	config, err := ds.ParseConfig()
	if err != nil {
		return nil, datasource.ErrInvalidConfig
	}

	// List resources
	resources, err := connector.ListResources(ctx, config, parentID)
	if err != nil {
		logger.Errorf(ctx, "failed to list resources: %v", err)
		return nil, err
	}

	return resources, nil
}

// ResolveResourceAncestors resolves the ancestor ExternalIDs needed to reveal the
// given resources in a lazily-loaded picker (see the connector method for details).
func (s *DataSourceService) ResolveResourceAncestors(
	ctx context.Context, dsID string, resourceIDs []string,
) ([]string, error) {
	if len(resourceIDs) == 0 {
		return []string{}, nil
	}

	ds, err := s.GetDataSource(ctx, dsID)
	if err != nil {
		return nil, err
	}

	if types.IsRetiredDataSourceType(ds.Type) {
		return nil, types.ErrUnsupportedDataSourceType
	}
	connector, err := s.connectorRegistry.Get(ds.Type)
	if err != nil {
		return nil, err
	}

	config, err := ds.ParseConfig()
	if err != nil {
		return nil, datasource.ErrInvalidConfig
	}

	ancestors, err := connector.ResolveResourceAncestors(ctx, config, resourceIDs)
	if err != nil {
		logger.Errorf(ctx, "failed to resolve resource ancestors: %v", err)
		return nil, err
	}

	return ancestors, nil
}

// ManualSync triggers an immediate sync for a data source
func (s *DataSourceService) ManualSync(ctx context.Context, dsID string) (*types.SyncLog, error) {
	return s.manualSync(ctx, dsID, "")
}

// ConfirmLocalDeletionReview queues a manual scan, not an immediate delete.
// The connector must re-observe exactly the reviewed missing set before it can
// apply the existing deletion policy.
func (s *DataSourceService) ConfirmLocalDeletionReview(
	ctx context.Context,
	dsID, digest string,
) (*types.SyncLog, error) {
	if len(digest) != 64 {
		return nil, errors.New("invalid deletion review")
	}
	return s.manualSync(ctx, dsID, digest)
}

func (s *DataSourceService) manualSync(ctx context.Context, dsID, approval string) (*types.SyncLog, error) {
	// Creation of the log and its queue task is a short critical section. Once
	// the first caller has enqueued a sync, later clicks observe the running log
	// instead of creating duplicate GitHub fetches for the same source.
	s.manualSyncMu.Lock()
	defer s.manualSyncMu.Unlock()
	ds, err := s.GetDataSource(ctx, dsID)
	if err != nil {
		return nil, err
	}
	if types.IsRetiredDataSourceType(ds.Type) {
		return nil, types.ErrUnsupportedDataSourceType
	}
	if approval != "" {
		if ds.Type != localfolder.Type || !ds.SyncDeletions {
			return nil, errors.New("deletion review is unavailable for this source")
		}
		cursor, err := ds.ParseSyncCursor()
		if err != nil || cursor == nil {
			return nil, errors.New("deletion review is unavailable")
		}
		review, err := localfolder.DeletionReviewFromCursor(cursor)
		if err != nil || review == nil || review.Digest != approval {
			return nil, errors.New("deletion review changed; refresh and review again")
		}
	}
	if ds.HasActiveRestartRecoveryLease(time.Now().UTC()) {
		return nil, datasource.ErrRestartRecoveryInProgress
	}
	if retryAt, cooldownErr := ds.ActiveGitHubRetryCooldown(time.Now().UTC()); cooldownErr != nil {
		return nil, errors.New("cannot verify GitHub sync cooldown; retry later")
	} else if retryAt != nil {
		return nil, fmt.Errorf("GitHub sync is deferred until %s", retryAt.UTC().Format(time.RFC3339))
	}

	if ds.Status != types.DataSourceStatusActive &&
		ds.Status != types.DataSourceStatusError &&
		ds.Status != types.DataSourceStatusPaused {
		return nil, datasource.ErrDataSourceNotActive
	}
	running, stateErr := s.syncLogRepo.HasRunningSync(ctx, dsID)
	if stateErr != nil {
		return nil, errors.New("cannot verify active sync state; retry later")
	}
	if running {
		return nil, datasource.ErrSyncAlreadyRunning
	}

	// Create sync log
	syncLog := &types.SyncLog{
		DataSourceID: dsID,
		TenantID:     ds.TenantID,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC(),
	}

	if err := s.syncLogRepo.Create(ctx, syncLog); err != nil {
		logger.Errorf(ctx, "failed to create sync log: %v", err)
		return nil, err
	}

	// Enqueue sync task
	payload := &types.DataSourceSyncPayload{
		DataSourceID:           dsID,
		TenantID:               ds.TenantID,
		SyncLogID:              syncLog.ID,
		ForceFull:              false,
		Initiator:              types.TaskInitiatorFromContext(ctx),
		Trigger:                "manual",
		ApprovedDeletionDigest: approval,
		Language:               types.LanguageFromContextOrDefault(ctx),
	}
	langfuse.InjectTracing(ctx, payload)

	payloadJSON, _ := json.Marshal(payload)
	task := asynq.NewTask(types.TypeDataSourceSync, payloadJSON,
		asynq.Queue(types.QueueSync), asynq.MaxRetry(5), asynq.Timeout(types.DataSourceSyncTaskTimeout))

	info, err := s.taskEnqueuer.Enqueue(task)
	if err != nil {
		logger.Errorf(ctx, "failed to enqueue sync task: %v", err)
		syncLog.Status = types.SyncLogStatusFailed
		syncLog.FinishedAt = timePtr(time.Now().UTC())
		syncLog.ErrorMessage = err.Error()
		_ = s.syncLogRepo.Update(ctx, syncLog)
		if ds.Status != types.DataSourceStatusPaused {
			ds.Status = types.DataSourceStatusError
		}
		ds.ErrorMessage = fmt.Sprintf("Failed to enqueue sync: %v", err)
		_ = s.dsRepo.Update(ctx, ds)
		recordKBActivity(ctx, s.audit, ds.TenantID, ds.KnowledgeBaseID, types.AuditActionDataSourceSyncFailed,
			"data_source", ds.ID, types.AuditOutcomeFailed,
			map[string]any{"name": ds.Name, "type": ds.Type, "sync_log_id": syncLog.ID, "trigger": "manual"})
		return nil, err
	}

	logger.Infof(ctx, "sync task enqueued: ds=%s syncLog=%s", dsID, syncLog.ID)
	recordKBActivity(ctx, s.audit, ds.TenantID, ds.KnowledgeBaseID, types.AuditActionDataSourceSyncStarted,
		"data_source", ds.ID, types.AuditOutcomeAccepted,
		map[string]any{
			"name": ds.Name, "type": ds.Type, "sync_log_id": syncLog.ID,
			"task_id": info.ID, "trigger": "manual", "processing_status": "pending",
		})
	return syncLog, nil
}

// PauseDataSource pauses a data source's scheduled syncs
func (s *DataSourceService) PauseDataSource(ctx context.Context, id string) error {
	ds, err := s.GetDataSource(ctx, id)
	if err != nil {
		return err
	}

	if types.IsRetiredDataSourceType(ds.Type) {
		return types.ErrUnsupportedDataSourceType
	}
	ds.Status = types.DataSourceStatusPaused
	if err := s.dsRepo.UpdateStatus(ctx, id, types.DataSourceStatusPaused); err != nil {
		logger.Errorf(ctx, "failed to pause data source: %v", err)
		return err
	}

	// Remove cron schedule
	s.scheduler.Remove(id)

	logger.Infof(ctx, "data source paused: id=%s", id)
	recordKBActivity(ctx, s.audit, ds.TenantID, ds.KnowledgeBaseID, types.AuditActionDataSourcePaused,
		"data_source", ds.ID, types.AuditOutcomeSuccess, map[string]any{"name": ds.Name, "type": ds.Type})
	return nil
}

// ResumeDataSource resumes a paused data source
func (s *DataSourceService) ResumeDataSource(ctx context.Context, id string) error {
	ds, err := s.GetDataSource(ctx, id)
	if err != nil {
		return err
	}
	if types.IsRetiredDataSourceType(ds.Type) {
		return types.ErrUnsupportedDataSourceType
	}
	if err := datasource.ValidateSyncSchedule(ds.SyncSchedule); err != nil {
		return err
	}

	ds.Status = types.DataSourceStatusActive
	if err := s.dsRepo.UpdateStatus(ctx, id, types.DataSourceStatusActive); err != nil {
		logger.Errorf(ctx, "failed to resume data source: %v", err)
		return err
	}

	// Re-register cron schedule
	if err := s.scheduler.AddOrUpdate(ds); err != nil {
		logger.Warnf(ctx, "failed to re-register cron for ds=%s: %v", ds.ID, err)
	}

	logger.Infof(ctx, "data source resumed: id=%s", id)
	recordKBActivity(ctx, s.audit, ds.TenantID, ds.KnowledgeBaseID, types.AuditActionDataSourceResumed,
		"data_source", ds.ID, types.AuditOutcomeSuccess, map[string]any{"name": ds.Name, "type": ds.Type})
	return nil
}

// GetSyncLogs retrieves sync history for a data source
func (s *DataSourceService) GetSyncLogs(
	ctx context.Context,
	dsID string,
	limit int,
	offset int,
) ([]*types.SyncLog, error) {
	logs, err := s.syncLogRepo.FindByDataSource(ctx, dsID, limit, offset)
	if err != nil {
		logger.Errorf(ctx, "failed to get sync logs: %v", err)
		return nil, err
	}
	return logs, nil
}

// GetSyncLog retrieves a specific sync log entry
func (s *DataSourceService) GetSyncLog(ctx context.Context, syncLogID string) (*types.SyncLog, error) {
	log, err := s.syncLogRepo.FindByID(ctx, syncLogID)
	if err != nil {
		return nil, err
	}
	return log, nil
}

// ProcessSync handles the actual sync operation (called by asynq task)
func (s *DataSourceService) ProcessSync(ctx context.Context, task *asynq.Task) error {
	var payload types.DataSourceSyncPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		logger.Errorf(ctx, "failed to unmarshal sync payload: %v", err)
		return err
	}
	ctx = payload.Initiator.Apply(ctx)
	ctx = types.WithTenantScope(ctx, 0, nil, payload.Language)
	taskID, _ := asynq.GetTaskID(ctx)
	ctx = withKBActivityTask(ctx, taskID, payload.Trigger)

	logger.Infof(ctx, "processing data source sync: ds=%s syncLog=%s", payload.DataSourceID, payload.SyncLogID)

	// Get data source. Only a missing row cancels the run; a read error is
	// transient, and returning nil here used to end the sync silently with no
	// retry and no trace in the log.
	ds, err := s.GetDataSource(ctx, payload.DataSourceID)
	sourceMissing := errors.Is(err, datasource.ErrDataSourceNotFound)
	if err != nil && !sourceMissing {
		return fmt.Errorf("read data source for sync: %w", err)
	}
	if sourceMissing {
		logger.Warnf(
			ctx,
			"data source not found, cancelling sync: ds=%s",
			payload.DataSourceID,
		)
		if syncLog, slErr := s.syncLogRepo.FindByID(ctx, payload.SyncLogID); slErr == nil && syncLog != nil {
			return s.cancelSyncLog(ctx, syncLog, "data source has been deleted")
		}
		return nil
	}
	wasPaused := ds.Status == types.DataSourceStatusPaused
	if ds.HasActiveRestartRecoveryLease(time.Now().UTC()) {
		// A queued sync may have been admitted in the short interval before
		// recovery acquired its database lease. It must terminate before any
		// connector fetch; the recovery plan owns the candidate metadata and
		// local reparse lifecycle for this source.
		if syncLog, slErr := s.syncLogRepo.FindByID(ctx, payload.SyncLogID); slErr == nil && syncLog != nil &&
			syncLog.Status == types.SyncLogStatusRunning {
			syncLog.Status = types.SyncLogStatusCanceled
			syncLog.FinishedAt = timePtr(time.Now().UTC())
			syncLog.ErrorMessage = datasource.ErrRestartRecoveryInProgress.Error()
			_, _ = s.syncLogRepo.UpdateResultIfRunning(ctx, syncLog)
		}
		logger.Infof(ctx, "skipping data source sync while restart recovery owns source: ds=%s", payload.DataSourceID)
		return nil
	}

	// Get sync log. A missing log is terminal (nothing to record against); a
	// read error is transient and must be retried rather than swallowed.
	syncLog, err := s.syncLogRepo.FindByID(ctx, payload.SyncLogID)
	if errors.Is(err, datasource.ErrSyncLogNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read sync log: %w", err)
	}
	if syncLog.Status != types.SyncLogStatusRunning {
		logger.Infof(ctx, "sync log is already terminal, skipping execution: ds=%s syncLog=%s status=%s",
			payload.DataSourceID, payload.SyncLogID, syncLog.Status)
		return nil
	}
	if types.IsRetiredDataSourceType(ds.Type) {
		logger.Warnf(ctx, "skipping queued sync for unsupported data source type: ds=%s", ds.ID)
		return s.cancelSyncLog(ctx, syncLog, types.ErrUnsupportedDataSourceType.Error())
	}
	runGuard := &syncRunGuard{svc: s, syncLogID: syncLog.ID}
	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, nil, wasPaused, err)
	}
	// A terminal sync-log transition (deletion, explicit cancellation, or
	// startup recovery) cancels connectors that honour context. Boundary
	// checks below still protect non-cooperative connectors before they write.
	runCtx, cancelRun := context.WithCancel(ctx)
	stopRunWatch := runGuard.watch(runCtx, cancelRun)
	defer func() {
		cancelRun()
		stopRunWatch()
	}()
	ctx = runCtx

	kb, kbErr := s.kbService.GetKnowledgeBaseByID(ctx, ds.KnowledgeBaseID)
	if kbErr != nil {
		// Only a missing knowledge base cancels the run; a read error is
		// transient and must be retried, not recorded as a deletion.
		if !errors.Is(kbErr, repository.ErrKnowledgeBaseNotFound) {
			return fmt.Errorf("read knowledge base for sync: %w", kbErr)
		}
		logger.Warnf(ctx, "knowledge base not found, cancelling sync: kb=%s ds=%s",
			ds.KnowledgeBaseID, payload.DataSourceID)
		return s.cancelSyncLog(ctx, syncLog, "knowledge base has been deleted")
	}

	ctx, err = access.WithKBTaskWrite(ctx, kb, ds.TenantID)
	if err != nil {
		cause := fmt.Errorf("data source KB does not belong to its tenant: %w", err)
		return s.failSyncRun(ctx, ds, syncLog, nil, cause.Error(), wasPaused, cause, false)
	}

	// Get connector
	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, nil, wasPaused, err)
	}
	connector, err := s.connectorRegistry.Get(ds.Type)
	if err != nil {
		logger.Errorf(ctx, "connector not found: type=%s", ds.Type)
		return s.failSyncRun(ctx, ds, syncLog, nil,
			fmt.Sprintf("Connector not found: %s", ds.Type), wasPaused, err, false)
	}

	// An empty persisted configuration parses as (nil, nil). Reject it before
	// attaching the run's cache identity or dispatching a connector.
	config, err := ds.ParseConfig()
	if err == nil && config == nil {
		err = datasource.ErrInvalidConfig
	}
	if err != nil {
		logger.Errorf(ctx, "failed to parse config: %v", err)
		return s.failSyncRun(ctx, ds, syncLog, nil,
			fmt.Sprintf("Invalid configuration: %v", err), wasPaused, err, false)
	}
	// Only the trusted sync path may supply generated-cache ownership. This
	// identity is deliberately not part of the persisted data-source config.
	config.SyncSource = &types.DataSourceSyncSource{
		TenantID: ds.TenantID, KnowledgeBaseID: ds.KnowledgeBaseID, DataSourceID: ds.ID,
		ApprovedDeletionDigest: payload.ApprovedDeletionDigest,
	}
	guard := &syncAccessGuard{svc: s, ds: ds, config: config, allowPaused: wasPaused && payload.Trigger == "manual"}
	if err := guard.prepareGitHubSharedCache(); err != nil {
		return s.failSyncRun(ctx, ds, syncLog, nil,
			"GitHub shared cache credential identity is unavailable", wasPaused, err, false)
	}
	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, nil, wasPaused, err)
	}
	if err := guard.check(ctx); err != nil {
		return s.stopSyncAfterAccessChange(ctx, ds, syncLog, nil, wasPaused, err)
	}
	if snapshot.IsSource(config) {
		return s.processSourceSnapshot(ctx, ds, config, connector, syncLog, wasPaused, runGuard)
	}
	if ds.Type == types.ConnectorTypeGitHub {
		return s.processGitHubDocumentRun(ctx, connector, ds, config, syncLog, payload, wasPaused, runGuard, guard)
	}

	// Streaming path: connectors that support it interleave fetch→ingest→
	// checkpoint so a large sync bounds memory and resumes after a timeout
	// instead of restarting (Tencent/WeKnora#2136). Others fall back below.
	if sc, ok := connector.(datasource.StreamingConnector); ok {
		return s.processSyncStreaming(ctx, sc, ds, syncLog, config, payload, wasPaused, runGuard)
	}

	// Fetch items based on sync mode
	var items []types.FetchedItem
	var nextCursor *types.SyncCursor
	var fetchErr error

	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, nil, wasPaused, err)
	}
	if payload.ForceFull || ds.SyncMode == types.SyncModeFull {
		if full, ok := connector.(datasource.FullSyncWithCursor); ok {
			cursor, _ := ds.ParseSyncCursor()
			items, nextCursor, fetchErr = full.FetchAllFromCursor(ctx, config, config.ResourceIDs, cursor)
		} else {
			items, fetchErr = connector.FetchAll(ctx, config, config.ResourceIDs)
		}
		logger.Infof(ctx, "full sync fetched %d items", len(items))
	} else {
		// Incremental sync
		cursor, _ := ds.ParseSyncCursor()
		items, nextCursor, fetchErr = connector.FetchIncremental(ctx, config, cursor)
		logger.Infof(ctx, "incremental sync fetched %d items", len(items))
	}
	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, nil, wasPaused, err)
	}
	if err := guard.check(ctx); err != nil {
		return s.stopSyncAfterAccessChange(ctx, ds, syncLog, nil, wasPaused, err)
	}

	var fetchWarnings []string
	var partialFetch *datasource.PartialFetchError
	if errors.As(fetchErr, &partialFetch) {
		fetchWarnings = partialFetch.Details
		fetchErr = nil
	}

	if fetchErr != nil {
		// Preserve progress so a transient outage does not force a full re-ingest.
		if nextCursor != nil {
			if cursorJSON, cerr := nextCursor.ToJSON(); cerr == nil {
				ds.LastSyncCursor = cursorJSON
			}
		}
		logger.Errorf(ctx, "fetch operation failed: %v", fetchErr)
		return s.failSyncRun(ctx, ds, syncLog, nil,
			fmt.Sprintf("Fetch failed: %v", fetchErr), wasPaused, fetchErr, githubSyncFailurePolicy(ds.Type, fetchErr))
	}

	// Process fetched items and write to knowledge base
	result := &types.SyncResult{
		Total: len(items), SkippedSensitive: config.SkippedSensitive, SkippedExcluded: config.SkippedExcluded,
	}
	if result.SkippedSensitive > 0 {
		logger.Warnf(
			ctx,
			"GitHub document sync skipped %d mandatory-sensitive candidate(s); historical indexed rows were not purged",
			result.SkippedSensitive,
		)
	}
	if result.SkippedExcluded > 0 {
		logger.Infof(
			ctx,
			"GitHub document sync skipped %d user-excluded candidate(s); historical indexed rows were not purged",
			result.SkippedExcluded,
		)
	}

	// Set tenant context so KnowledgeService can resolve tenant info correctly
	ctx = types.WithTenantScope(ctx, ds.TenantID, nil, "")

	tenant, err := s.tenantRepo.GetTenantByID(ctx, ds.TenantID)
	if err != nil {
		logger.Errorf(ctx, "failed to get tenant info: %v", err)
		return s.failSyncRun(ctx, ds, syncLog, nil,
			fmt.Sprintf("Failed to get tenant info: %v", err), wasPaused, err, true)
	}
	ctx = types.WithTenantScope(ctx, 0, tenant, "")

	// Auto-tag: find or create a tag for this data source so synced items are easily identifiable
	autoTagIDs := s.resolveAutoTagIDs(ctx, ds)

	var ingestErr error
	for index, item := range items {
		if err := runGuard.beforeItem(ctx, index); err != nil {
			if errors.Is(err, errSyncRunTerminated) {
				return stopSyncAfterRunTermination(err)
			}
			return s.finishSyncRunGuardError(ctx, ds, syncLog, result, wasPaused, err)
		}
		if err := guard.beforeItem(ctx, index); err != nil {
			return s.stopSyncAfterAccessChange(ctx, ds, syncLog, result, wasPaused, err)
		}
		item := item
		_, itemErr := s.applyFetchedItem(withKBActivitySuppressed(ctx), ds, &item, autoTagIDs, result)
		// Cursorless bulk imports retain partial-result reporting. A deletion
		// failure must not acknowledge an incremental cursor.
		if item.IsDeleted && nextCursor == nil {
			continue
		}
		if itemErr != nil && ingestErr == nil && ds.Type != types.ConnectorTypeGitHub && ds.Type != localfolder.Type {
			ingestErr = itemErr
		}
	}
	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, result, wasPaused, err)
	}
	if err := guard.check(ctx); err != nil {
		return s.stopSyncAfterAccessChange(ctx, ds, syncLog, result, wasPaused, err)
	}

	resultJSON, _ := result.ToJSON()
	if ingestErr != nil {
		if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
			types.SyncLogStatusFailed, ingestErr.Error(), wasPaused, true); updateErr != nil {
			return updateErr
		}
		return ingestErr
	}
	if err := allFetchedItemsFailedError(result); err != nil &&
		(ds.Type == types.ConnectorTypeGitHub || ds.Type == localfolder.Type || hasRetryableSyncFailures(result)) {
		logger.Errorf(ctx, "data source sync failed while processing fetched items: %v", err)
		retryable := allFetchedItemsRetryable(ds.Type, result)
		if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
			types.SyncLogStatusFailed, err.Error(), wasPaused, retryable); updateErr != nil {
			return updateErr
		}
		if !retryable {
			return fmt.Errorf("%w: %w", asynq.SkipRetry, err)
		}
		return err
	}

	// A cursor is only acknowledged once every item it covers is either stored
	// or permanently rejected. Advancing past an item the sink did not accept
	// makes the next run skip it: the source reports no change, so the document
	// never reappears. Defer only on retryable failures — an item the connector
	// proved cannot ever be ingested (unsupported type, duplicate owned by
	// another source) must not pin the cursor, or the source stalls forever.
	// A repository manifest is likewise only acknowledged after all selected
	// documents are usable.
	if nextCursor != nil && !hasRetryableSyncFailures(result) {
		cursorJSON, _ := nextCursor.ToJSON()
		ds.LastSyncCursor = cursorJSON
	}

	ds.LastSyncAt = timePtr(time.Now().UTC())
	syncStatus := types.SyncLogStatusSuccess
	syncErrorMessage := ""
	if len(fetchWarnings) > 0 {
		syncStatus = types.SyncLogStatusPartial
		syncErrorMessage = fmt.Sprintf("Some feeds failed: %s", strings.Join(fetchWarnings, "; "))
		for _, w := range fetchWarnings {
			result.Errors = append(result.Errors, types.SyncItemError{Message: w})
		}
		resultJSON, _ = result.ToJSON()
	}
	if result.Failed > 0 {
		// Per-document failures flip the sync to partial so the drawer shows
		// which docs didn't make it (mirrors the streaming path). Deletion
		// failures additionally only retry on a later full sync.
		syncStatus = types.SyncLogStatusPartial
		if syncErrorMessage != "" {
			syncErrorMessage += "; "
		}
		syncErrorMessage += fmt.Sprintf("%d document(s) failed to sync", result.Failed)
		if result.DeletionFailed > 0 {
			syncErrorMessage += fmt.Sprintf(
				"; %d deletion failure(s) will only retry on the next full sync", result.DeletionFailed)
		}
	}
	if err := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
		syncStatus, syncErrorMessage, wasPaused, false); err != nil {
		return err
	}

	logger.Infof(ctx, "data source sync completed: ds=%s created=%d updated=%d deleted=%d",
		payload.DataSourceID, syncLog.ItemsCreated, syncLog.ItemsUpdated, syncLog.ItemsDeleted)

	return nil
}

// resolveAutoTagIDs finds or creates the per-data-source tag applied to every
// synced item so results are identifiable in the KB. A tag failure is
// non-fatal: the sync proceeds untagged.
func (s *DataSourceService) resolveAutoTagIDs(ctx context.Context, ds *types.DataSource) []string {
	autoTagIDs := []string{}
	if autoTag, tagErr := s.tagService.FindOrCreateTagByName(ctx, ds.KnowledgeBaseID, ds.Name); tagErr != nil {
		logger.Warnf(ctx, "failed to find/create auto-tag %q: %v (proceeding without tag)", ds.Name, tagErr)
	} else if autoTag != nil {
		autoTagIDs = append(autoTagIDs, autoTag.ID)
		logger.Infof(ctx, "using auto-tag %q (id=%s) for data source sync", ds.Name, autoTag.ID)
	}
	return autoTagIDs
}

// maxSyncResultErrors bounds the per-item error sample retained in
// SyncResult.Errors. That slice is persisted as jsonb and returned in every
// sync-log list response, so an unbounded list on a sync that fails thousands of
// documents means multi-MB DB rows and payloads. The accurate failure count
// lives in SyncResult.Failed (a bounded int); this list only keeps a sample for
// display (Tencent/WeKnora#2136 / #1262).
const maxSyncResultErrors = 100

// recordSyncError appends an error sample to result.Errors, capped at
// maxSyncResultErrors. Callers still increment result.Failed for the exact count.
func recordSyncError(result *types.SyncResult, item types.SyncItemError) {
	recordSyncErrorWithClass(result, item, "other")
}

// Only internally proven ingest outcomes may contribute deterministic counts.
// A connector's error_reason_code is presentation data, not authority to
// disable retries for a failed import.
// isImportPrerequisiteMissing reports a rejection that can never succeed on
// replay because the knowledge base lacks the model the file type needs.
func isImportPrerequisiteMissing(err error) bool {
	var appErr *werrors.AppError
	return errors.As(err, &appErr) && appErr.Code == werrors.ErrImportPrerequisiteMissing
}

// appErrorMessage returns the user-facing message of a typed application
// error, falling back to the error text.
func appErrorMessage(err error) string {
	var appErr *werrors.AppError
	if errors.As(err, &appErr) && appErr.Message != "" {
		return appErr.Message
	}
	return err.Error()
}

func recordDeterministicSyncError(result *types.SyncResult, item types.SyncItemError) {
	recordSyncErrorWithClass(result, item, item.Code)
}

func recordSyncErrorWithClass(result *types.SyncResult, item types.SyncItemError, code string) {
	if result.FailureCodes == nil {
		result.FailureCodes = map[string]int{}
	}
	if !permanentSyncFailureCodes[code] {
		code = "other"
	}
	result.FailureCodes[code]++
	if len(result.Errors) < maxSyncResultErrors {
		result.Errors = append(result.Errors, item)
	}
}

// recordSyncDeletedItem appends a source-deleted item sample to
// result.DeletedItems (capped at maxSyncResultErrors and deduplicated),
// resolving a human-readable title from the item, KB row, or prior sync result.
func recordSyncDeletedItem(
	result *types.SyncResult, ds *types.DataSource,
	existing *types.Knowledge, item *types.FetchedItem,
) {
	if result == nil || item == nil || len(result.DeletedItems) >= maxSyncResultErrors {
		return
	}
	for _, d := range result.DeletedItems {
		if d.ExternalID == item.ExternalID && d.SourceResourceID == item.SourceResourceID {
			return
		}
	}
	result.DeletedItems = append(result.DeletedItems, types.SyncDeletedItem{
		ExternalID:       item.ExternalID,
		SourceResourceID: item.SourceResourceID,
		Title:            resolveDeletedItemTitle(ds, existing, item),
	})
}

func resolveDeletedItemTitle(
	ds *types.DataSource, existing *types.Knowledge, item *types.FetchedItem,
) string {
	if t := strings.TrimSpace(item.Title); t != "" {
		return t
	}
	if existing != nil {
		if t := strings.TrimSpace(existing.Title); t != "" {
			return t
		}
		if t := strings.TrimSpace(existing.FileName); t != "" {
			return t
		}
	}
	if ds != nil && len(ds.LastSyncResult) > 0 {
		var prev types.SyncResult
		if err := json.Unmarshal(ds.LastSyncResult, &prev); err == nil {
			if item.ExternalID != "" {
				for _, d := range prev.DeletedItems {
					if d.Title != "" && d.ExternalID == item.ExternalID {
						return d.Title
					}
				}
			}
			if item.SourceResourceID != "" {
				matchedTitle := ""
				ambiguous := false
				for _, d := range prev.DeletedItems {
					if d.Title == "" || d.SourceResourceID != item.SourceResourceID {
						continue
					}
					if matchedTitle == "" {
						matchedTitle = d.Title
					} else if matchedTitle != d.Title {
						ambiguous = true
						break
					}
				}
				if matchedTitle != "" && !ambiguous {
					return matchedTitle
				}
			}
		}
	}
	return ""
}

// syncErrorItemLabel formats a user-facing item label for sync error samples.
// Combine a path-qualified file name with a bare title to locate the failing file.
func syncErrorItemLabel(item *types.FetchedItem) string {
	if item == nil {
		return ""
	}
	title := strings.TrimSpace(item.Title)
	fileName := strings.TrimSpace(item.FileName)
	if fileName != "" {
		folder, base := types.SplitKnowledgeRelativePath(fileName)
		if folder != "" {
			if title == "" {
				if base != "" {
					return folder + "/" + base
				}
				return fileName
			}
			if !strings.Contains(title, "/") {
				return folder + "/" + title
			}
		}
	}
	if title != "" {
		return title
	}
	return fileName
}

// isGlobalIngestAbortError reports whether an ingestion error reflects a
// workspace/context-level failure that affects all remaining items and must
// abort streaming immediately rather than isolating per item.
func isGlobalIngestAbortError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var quotaErr *types.StorageQuotaExceededError
	return errors.As(err, &quotaErr)
}

// fetchFailureSyncError maps a connector error item into a structured, user-
// facing sample. Connectors that classify their errors provide a stable
// i18n code + params via metadata so the frontend localises it to the viewer's
// language; the raw status/body/log_id never leaves the server logs. Connectors
// without codes keep the raw text as a Message fallback. Best practice per
// Airbyte/Fivetran/Onyx: humanised, actionable, localised UI; raw detail in logs.
func fetchFailureSyncError(item *types.FetchedItem, rawMsg string) types.SyncItemError {
	e := types.SyncItemError{Title: syncErrorItemLabel(item)}
	if code := item.Metadata["error_reason_code"]; code != "" {
		e.Code = code
		if v := item.Metadata["error_reason_code_value"]; v != "" {
			e.Params = map[string]string{"code": v}
		}
		e.Message = item.Metadata["error_reason"] // fallback if the client lacks the key
	} else {
		e.Message = rawMsg
	}
	return e
}

// applyFetchedItem writes a single fetched item into the knowledge base and
// updates result counters. It is the shared core of the batch loop and the
// streaming handler so item classification (deleted / empty / ingest outcome)
// stays identical across both fetch paths.
func (s *DataSourceService) applyFetchedItem(
	ctx context.Context, ds *types.DataSource, item *types.FetchedItem,
	tagIDs []string, result *types.SyncResult,
) (string, error) {
	return s.ingestFetchedItem(ctx, ds, item, tagIDs, result, false)
}

func (s *DataSourceService) ingestFetchedItem(
	ctx context.Context, ds *types.DataSource, item *types.FetchedItem,
	tagIDs []string, result *types.SyncResult, streaming bool,
) (string, error) {
	if item.IsDeleted {
		selectedDeleted := item.Metadata[types.MetaKeySelectedResourceDeleted] == "true"
		if !ds.SyncDeletions {
			if selectedDeleted {
				var existing *types.Knowledge
				if s.knowledgeService != nil && s.knowledgeService.GetRepository() != nil && item.ExternalID != "" {
					existing, _ = s.knowledgeService.GetRepository().FindByDataSourceExternalID(
						ctx, ds.TenantID, ds.KnowledgeBaseID, ds.ID, item.ExternalID,
					)
				}
				result.Skipped++
				recordSyncDeletedItem(result, ds, existing, item)
			}
			// Sync deletion disabled: neither count nor delete.
			return "", nil
		}
		if item.ExternalID == "" {
			logger.Warnf(ctx, "skipping deletion for item %q: empty external_id", item.Title)
			result.Skipped++
			return "", nil
		}
		unconfirmed := func() (string, error) {
			result.Failed++
			result.DeletionFailed++
			recordSyncError(result, types.SyncItemError{
				Title: item.Title, Code: "deletion_unconfirmed", Message: repository.ErrSourceCleanupUnconfirmed.Error(),
			})
			return "deletion_unconfirmed", repository.ErrSourceCleanupUnconfirmed
		}
		// Perform real KB deletion, scoped to items owned by this data source
		// so identical external IDs from different data sources cannot collide.
		repo := s.knowledgeService.GetRepository()
		existing, lookupErr := repo.FindByDataSourceExternalID(
			ctx, ds.TenantID, ds.KnowledgeBaseID, ds.ID, item.ExternalID,
		)
		if lookupErr == nil && existing == nil {
			lookupErr = purgeSyncTombstones(ctx, repo, ds, item, false)
		}
		if errors.Is(lookupErr, repository.ErrSourceCleanupUnconfirmed) {
			return unconfirmed()
		}
		if lookupErr != nil {
			logger.Errorf(ctx, "failed to find deleted knowledge for external_id=%s (ds=%s, kb=%s): %v",
				item.ExternalID, ds.ID, ds.KnowledgeBaseID, lookupErr)
			result.Failed++
			result.DeletionFailed++
			recordSyncError(result, types.SyncItemError{
				Title:   item.Title,
				Code:    "deletion_lookup_failed",
				Message: "Failed to look up the item before deletion; see server logs",
			})
			return "deletion_lookup_failed", errors.New("deletion lookup failed; retry synchronization")
		}
		if existing == nil {
			// Deletion is idempotent: the source item may already have been
			// removed manually or by an earlier sync.
			if err := s.sweepStaleSubtree(ctx, ds, item); err != nil {
				if errors.Is(err, repository.ErrSourceCleanupUnconfirmed) {
					return unconfirmed()
				}
				result.Failed++
				result.DeletionFailed++
				recordSyncError(result, types.SyncItemError{
					Title: item.Title, Code: "deletion_failed", Message: "Subtree cleanup failed; retry synchronization",
				})
				return "deletion_failed", errors.New("subtree cleanup failed; retry synchronization")
			}
			result.Skipped++
			if selectedDeleted {
				recordSyncDeletedItem(result, ds, nil, item)
			}
			return "", nil
		}
		if deleteErr := s.knowledgeService.DeleteKnowledge(ctx, existing.ID); deleteErr != nil {
			result.Failed++
			result.DeletionFailed++
			logger.Errorf(ctx, "failed to delete knowledge %s for external_id=%s (ds=%s): %v",
				existing.ID, item.ExternalID, ds.ID, deleteErr)
			recordSyncError(result, types.SyncItemError{
				Title:   item.Title,
				Code:    "deletion_failed",
				Message: "Deletion failed; see server logs",
			})
			return "deletion_failed", errors.New("deletion failed; retry synchronization")
		}
		if herr := purgeSyncTombstones(ctx, repo, ds, item, false, existing.ID); herr != nil {
			if errors.Is(herr, repository.ErrSourceCleanupUnconfirmed) {
				return unconfirmed()
			}
			result.Failed++
			result.DeletionFailed++
			logger.Errorf(ctx, "failed to hard-delete knowledge %s for external_id=%s (ds=%s): %v",
				existing.ID, item.ExternalID, ds.ID, herr)
			recordSyncError(result, types.SyncItemError{
				Title:   item.Title,
				Code:    "deletion_failed",
				Message: "Deletion failed; see server logs",
			})
			return "deletion_failed", errors.New("deletion failed; retry synchronization")
		}
		if err := s.sweepStaleSubtree(ctx, ds, item); err != nil {
			if errors.Is(err, repository.ErrSourceCleanupUnconfirmed) {
				return unconfirmed()
			}
			result.Failed++
			result.DeletionFailed++
			recordSyncError(result, types.SyncItemError{
				Title: item.Title, Code: "deletion_failed", Message: "Subtree cleanup failed; retry synchronization",
			})
			return "deletion_failed", errors.New("subtree cleanup failed; retry synchronization")
		}
		result.Deleted++
		recordSyncDeletedItem(result, ds, existing, item)
		return "", nil
	}

	if len(item.Content) == 0 && item.ContentStream == nil && item.URL == "" {
		// Check if this is an error item from the connector (failed to fetch content)
		if errMsg, hasErr := item.Metadata["error"]; hasErr {
			logger.Warnf(ctx, "item %q (external_id=%s) fetch failed: %s", item.Title, item.ExternalID, errMsg)
			result.Failed++
			failure := fetchFailureSyncError(item, errMsg)
			// Only a trusted connector signal can advance a cursor. A free-form
			// error_reason_code in remote metadata must not grant that privilege.
			if item.DownloadTooLarge && failure.Code == "dingtalk_document_too_large" {
				recordDeterministicSyncError(result, failure)
			} else {
				recordSyncError(result, failure)
			}
			return failure.Code, nil
		} else {
			logger.Infof(ctx, "skipping item %q (external_id=%s): no content or URL", item.Title, item.ExternalID)
			result.Skipped++
		}
		return "", nil
	}

	isUpdate, err := s.ingestItem(ctx, ds, item, tagIDs)
	if err != nil {
		var dupErr *types.DuplicateKnowledgeError
		var quotaErr *types.StorageQuotaExceededError
		var appErr *werrors.AppError
		itemLabel := syncErrorItemLabel(item)
		switch {
		case errors.As(err, &dupErr):
			// Duplicate file/URL is not a failure — count as skipped.
			logger.Infof(ctx, "item %q (external_id=%s) already exists, skipping", item.Title, item.ExternalID)
			result.Skipped++
		case errors.Is(err, ErrInvalidFileType):
			result.Failed++
			recordDeterministicSyncError(result, types.SyncItemError{
				Title: itemLabel, Code: "unsupported_file_type", Message: "Document file type is not supported",
			})
			return "unsupported_file_type", nil
		case errors.Is(err, ErrInvalidURL):
			result.Failed++
			recordDeterministicSyncError(result, types.SyncItemError{
				Title: itemLabel, Code: "invalid_url", Message: "Invalid or unsafe URL",
			})
			return "invalid_url", nil
		case errors.Is(err, errInvalidJSONContent):
			result.Failed++
			recordDeterministicSyncError(result, types.SyncItemError{
				Title: itemLabel, Code: "invalid_json_content", Message: "Invalid or empty JSON file content",
			})
			return "invalid_json_content", nil
		case errors.As(err, &appErr) && appErr.Code == werrors.ErrValidation:
			result.Failed++
			recordDeterministicSyncError(result, types.SyncItemError{
				Title: itemLabel, Code: "invalid_item_name",
				Message: "File name or folder path contains invalid characters",
			})
			return "invalid_item_name", nil
		case isImportPrerequisiteMissing(err):
			// A missing VLM/ASR model can never succeed on replay: the file
			// waits for the operator to configure one. Classify it as a
			// permanent rejection so one image cannot abort the round and
			// force every later sync to re-fetch the same items (4712).
			result.Failed++
			recordDeterministicSyncError(result, types.SyncItemError{
				Title: itemLabel, Code: "prerequisite_not_configured", Message: appErrorMessage(err),
			})
			return "prerequisite_not_configured", nil
		case errors.Is(err, errPreparedFileOwnedByAnotherSource):
			result.Failed++
			recordDeterministicSyncError(result, types.SyncItemError{
				Title: itemLabel, Code: "duplicate_other_source",
				Message: "Identical content belongs to another source; existing document was preserved",
			})
			return "duplicate_other_source", nil
		case !streaming && item.Metadata["embedded_image"] == "true":
			// An image extracted from a document for OCR is a best-effort
			// enrichment, not the document itself. If the KB cannot ingest it
			// (VLM/object-storage not configured for images, or a transient error),
			// skip it rather than failing the whole sync: the doc body already
			// synced, and the image stays in SubtreeKeep for a later retry once the
			// KB is configured.
			logger.Infof(ctx, "skipping embedded image %q (external_id=%s), not ingested: %v",
				item.Title, item.ExternalID, err)
			result.Skipped++
		default:
			logger.Warnf(ctx, "failed to ingest item %q (external_id=%s): %v", item.Title, item.ExternalID, err)
			result.Failed++
			failure := types.SyncItemError{
				Title:   itemLabel,
				Code:    "ingest_failed",
				Message: "Ingest failed; see server logs",
			}
			var stageFailure *sourceIngestFailure
			if errors.As(err, &quotaErr) {
				failure.Code, failure.Message = "storage_quota_exceeded", "Storage quota exceeded"
			} else if errors.As(err, &stageFailure) {
				failure.Code, failure.Message = stageFailure.code, stageFailure.message
			}
			if ds.Type == localfolder.Type && failure.Code == localfolder.CorruptArchive {
				recordDeterministicSyncError(result, failure)
			} else {
				recordSyncError(result, failure)
			}
			return failure.Code, &dataSourceIngestError{cause: err}
		}
	} else if isUpdate {
		result.Updated++
	} else {
		result.Created++
	}
	return "", nil
}

// streamStartCursor decides which cursor a streaming fetch should resume from.
// A user-triggered full sync on its first attempt drops the cursor so every
// item is re-fetched; a retried full sync (attempt > 0) and every incremental
// sync resume from the last persisted checkpoint so a timed-out run converges
// instead of restarting from scratch.
func streamStartCursor(ds *types.DataSource, forceFull bool, attempt int) (*types.SyncCursor, error) {
	if forceFull && attempt == 0 {
		return nil, nil
	}
	return ds.ParseSyncCursor()
}

// Bound isolated failures so a backend outage does not exhaust the provider API budget.
const maxConsecutiveIsolatedIngestFailures = 10

// streamSyncHandler adapts a streaming fetch to the knowledge-base ingest path.
// Emit ingests each item as it arrives (bounding memory) and Checkpoint persists
// the connector cursor plus live progress counts at page boundaries.
type streamSyncHandler struct {
	scheduledSync             bool
	scheduledIncremental      bool
	forceFull                 bool
	unchangedItems            int
	isolateItemFailures       bool
	consecutiveIngestFailures int
	ingestErr                 error // protected by mu, fences checkpoints after a rejected write
	mu                        sync.Mutex
	svc                       *DataSourceService
	ds                        *types.DataSource
	tagIDs                    []string
	result                    *types.SyncResult
	syncLog                   *types.SyncLog
	guard                     *syncAccessGuard
	runGuard                  *syncRunGuard
}

// RecordUnchanged tracks healthy cursor hits without inflating the displayed
// number of fetched documents. A quiet incremental run can still be partial.
func (h *streamSyncHandler) RecordUnchanged() {
	h.mu.Lock()
	h.unchangedItems++
	h.mu.Unlock()
}

func mergeSyncResult(dst, delta *types.SyncResult) {
	if dst == nil || delta == nil {
		return
	}
	dst.Created += delta.Created
	dst.Updated += delta.Updated
	dst.Deleted += delta.Deleted
	dst.Skipped += delta.Skipped
	dst.Failed += delta.Failed
	dst.DeletionFailed += delta.DeletionFailed
	dst.QuarantinedCount += delta.QuarantinedCount
	for _, sample := range delta.QuarantinedSamples {
		if len(dst.QuarantinedSamples) >= maxSyncResultErrors {
			break
		}
		dst.QuarantinedSamples = append(dst.QuarantinedSamples, sample)
	}
	if len(delta.FailureCodes) > 0 {
		if dst.FailureCodes == nil {
			dst.FailureCodes = map[string]int{}
		}
		for code, count := range delta.FailureCodes {
			dst.FailureCodes[code] += count
		}
	}
	for _, deleted := range delta.DeletedItems {
		if len(dst.DeletedItems) >= maxSyncResultErrors {
			break
		}
		dst.DeletedItems = append(dst.DeletedItems, deleted)
	}
	for _, itemErr := range delta.Errors {
		if len(dst.Errors) >= maxSyncResultErrors {
			break
		}
		dst.Errors = append(dst.Errors, itemErr)
	}
}

// Emit stops a linear stream before the first unaccepted write. The local
// folder connector uses EmitWithOutcome and its own per-file acknowledgement.
func (h *streamSyncHandler) Emit(ctx context.Context, item types.FetchedItem) error {
	_, _, err := h.emit(ctx, item, true)
	return err
}

func (h *streamSyncHandler) emit(
	ctx context.Context, item types.FetchedItem, linear bool,
) (string, *types.SyncResult, error) {
	h.mu.Lock()
	if h.ingestErr != nil {
		err := h.ingestErr
		h.mu.Unlock()
		return "", nil, err
	}
	totalSoFar := h.result.Total
	h.mu.Unlock()
	if h.runGuard != nil {
		if err := h.runGuard.beforeItem(ctx, totalSoFar); err != nil {
			if errors.Is(err, errSyncRunTerminated) {
				return "", nil, stopSyncAfterRunTermination(err)
			}
			return "", nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if h.guard != nil {
		if err := h.guard.beforeItem(ctx, totalSoFar); err != nil {
			return "", nil, err
		}
	}
	if h.ds.Type == localfolder.Type && item.Metadata["local_unchanged"] == "true" {
		h.mu.Lock()
		h.result.Total++
		h.result.Skipped++
		h.mu.Unlock()
		return "", &types.SyncResult{Total: 1, Skipped: 1}, nil
	}
	if h.ds.Type == localfolder.Type && item.Metadata["local_unsupported"] == "true" {
		h.mu.Lock()
		h.result.Total++
		h.result.Skipped++
		h.result.SkippedUnsupported++
		if len(h.result.UnsupportedSamples) < maxSyncResultErrors {
			h.result.UnsupportedSamples = append(h.result.UnsupportedSamples, item.Title)
		}
		h.mu.Unlock()
		return "", &types.SyncResult{Total: 1, Skipped: 1, SkippedUnsupported: 1}, nil
	}
	itemResult := &types.SyncResult{Total: 1}
	reason, ingestErr := h.svc.ingestFetchedItem(
		withKBActivitySuppressed(ctx), h.ds, &item, h.tagIDs, itemResult, linear,
	)
	h.mu.Lock()
	h.result.Total++
	mergeSyncResult(h.result, itemResult)
	defer h.mu.Unlock()
	// A retryable item must block checkpoints even when a fetch or deletion
	// failure was recorded as a soft outcome instead of an ingest error.
	if (item.RetryOnFailure || item.IsDeleted) && itemResult.Failed > 0 && h.ingestErr == nil {
		h.ingestErr = ingestErr
		if h.ingestErr == nil {
			h.ingestErr = errors.New("streamed item was not accepted; retry synchronization")
		}
	}
	if itemResult.Created > 0 || itemResult.Updated > 0 {
		h.consecutiveIngestFailures = 0
	}
	if linear && ingestErr != nil && h.ingestErr == nil {
		if h.isolateItemFailures && !isGlobalIngestAbortError(ingestErr) {
			h.consecutiveIngestFailures++
			if h.consecutiveIngestFailures < maxConsecutiveIsolatedIngestFailures {
				return reason, itemResult, fmt.Errorf("%w: %w", datasource.ErrItemIngestFailed, ingestErr)
			}
		}
		h.ingestErr = ingestErr
	}
	return reason, itemResult, h.ingestErr
}

// Checkpoint persists the connector cursor onto the data source and mirrors the
// running counts into the sync log so progress survives a crash and the UI can
// reflect a long sync mid-flight instead of jumping from 0 to done.
func (h *streamSyncHandler) Checkpoint(ctx context.Context, cursor *types.SyncCursor) error {
	if cursor == nil {
		return nil
	}
	if h.runGuard != nil {
		if err := ensureSyncRunActive(ctx, h.runGuard); err != nil {
			return err
		}
	}
	if h.guard != nil {
		if err := h.guard.check(ctx); err != nil {
			return err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ingestErr != nil {
		return h.ingestErr
	}
	cursorJSON, err := cursor.ToJSON()
	if err != nil {
		return err
	}
	h.ds.LastSyncCursor = cursorJSON
	if err := h.svc.dsRepo.UpdateSyncState(ctx, h.ds); err != nil {
		return err
	}

	// Best-effort live progress; a failure here must not abort the sync.
	h.syncLog.ItemsTotal = h.result.Total
	h.syncLog.ItemsCreated = h.result.Created
	h.syncLog.ItemsUpdated = h.result.Updated
	h.syncLog.ItemsDeleted = h.result.Deleted
	h.syncLog.ItemsSkipped = h.result.Skipped
	h.syncLog.ItemsFailed = h.result.Failed
	applied, err := h.svc.syncLogRepo.UpdateResultIfRunning(ctx, h.syncLog)
	if err != nil {
		logger.Warnf(ctx, "failed to persist sync log progress at checkpoint: %v", err)
	} else if !applied {
		return stopSyncAfterRunTermination(errSyncRunTerminated)
	}
	return nil
}

// streamingFetch dispatches to FetchFullStream when a connector can re-fetch
// every item while keeping the stored cursor as the deletion baseline. Other
// streaming connectors keep FetchStream, including force-full runs that drop
// the cursor on the first attempt via streamStartCursor.
func streamingFetch(
	ctx context.Context,
	sc datasource.StreamingConnector,
	config *types.DataSourceConfig,
	forceFull bool,
	startCursor, fullBaseline *types.SyncCursor,
	h datasource.StreamHandler,
) (*types.SyncCursor, error) {
	if forceFull {
		if full, ok := sc.(datasource.FullStreamingConnector); ok {
			return full.FetchFullStream(ctx, config, fullBaseline, h)
		}
	}
	return sc.FetchStream(ctx, config, startCursor, h)
}

// processSyncStreaming runs a sync through a StreamingConnector, ingesting each
// item as it arrives and checkpointing progress so the run is memory-bounded and
// resumable after a timeout.
func (s *DataSourceService) processSyncStreaming(
	ctx context.Context, sc datasource.StreamingConnector,
	ds *types.DataSource, syncLog *types.SyncLog,
	config *types.DataSourceConfig, payload types.DataSourceSyncPayload, wasPaused bool,
	runGuard *syncRunGuard,
) error {
	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, nil, wasPaused, err)
	}
	// Tenant + auto-tag setup must precede fetching because the stream ingests
	// each item on the fly.
	ctx = types.WithTenantScope(ctx, ds.TenantID, nil, "")
	tenant, err := s.tenantRepo.GetTenantByID(ctx, ds.TenantID)
	if err != nil {
		logger.Errorf(ctx, "failed to get tenant info: %v", err)
		if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, &types.SyncResult{}, nil,
			types.SyncLogStatusFailed, fmt.Sprintf("Failed to get tenant info: %v", err), wasPaused, true); updateErr != nil {
			return updateErr
		}
		return err
	}
	ctx = types.WithTenantScope(ctx, 0, tenant, "")

	autoTagIDs := s.resolveAutoTagIDs(ctx, ds)

	forceFull := payload.ForceFull || ds.SyncMode == types.SyncModeFull
	attempt, _, _ := syncTaskAttempt(ctx)
	startCursor, err := streamStartCursor(ds, forceFull, attempt)
	if err != nil {
		logger.Errorf(ctx, "failed to parse sync cursor: %v", err)
		if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, &types.SyncResult{}, nil,
			types.SyncLogStatusFailed, fmt.Sprintf("Invalid cursor: %v", err), wasPaused, false); updateErr != nil {
			return updateErr
		}
		return fmt.Errorf("%w: %w", asynq.SkipRetry, err)
	}

	result := &types.SyncResult{}
	guard := &syncAccessGuard{svc: s, ds: ds, config: config, allowPaused: wasPaused && payload.Trigger == "manual"}
	handler := &streamSyncHandler{
		scheduledSync:        payload.Trigger == "schedule",
		scheduledIncremental: payload.Trigger == "schedule" && !forceFull,
		forceFull:            payload.ForceFull,
		svc:                  s,
		ds:                   ds,
		tagIDs:               autoTagIDs,
		result:               result,
		syncLog:              syncLog,
		guard:                guard,
		runGuard:             runGuard,
	}

	if iso, ok := sc.(datasource.ItemFailureIsolatingConnector); ok {
		handler.isolateItemFailures = iso.IsolatesItemIngestFailures()
	}
	fullBaseline := startCursor
	if forceFull {
		if _, ok := sc.(datasource.FullStreamingConnector); ok {
			baseline, cursorErr := ds.ParseSyncCursor()
			if cursorErr != nil {
				logger.Errorf(ctx, "failed to parse full-sync cursor: %v", cursorErr)
				if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, result, nil,
					types.SyncLogStatusFailed, fmt.Sprintf("Invalid cursor: %v", cursorErr), wasPaused,
					false); updateErr != nil {
					return updateErr
				}
				return cursorErr
			}
			fullBaseline = baseline
		}
	}

	var nextCursor *types.SyncCursor
	sink, fetchErr := handler.forConnector(sc)
	if fetchErr == nil {
		nextCursor, fetchErr = streamingFetch(ctx, sc, config, forceFull, startCursor, fullBaseline, sink)
	}
	if err := ensureSyncRunActive(ctx, runGuard); err != nil {
		return s.finishSyncRunGuardError(ctx, ds, syncLog, result, wasPaused, err)
	}
	if err := guard.check(ctx); err != nil {
		return s.stopSyncAfterAccessChange(ctx, ds, syncLog, result, wasPaused, err)
	}
	if errors.Is(fetchErr, errSyncAccessChanged) {
		return s.stopSyncAfterAccessChange(ctx, ds, syncLog, result, wasPaused, fetchErr)
	}
	// A connector might swallow an Emit failure and still supply a final cursor.
	abortMessage := ""
	if handler.ingestErr != nil {
		fetchErr = handler.ingestErr
		abortMessage = fetchErr.Error()
	} else if fetchErr != nil {
		abortMessage = fmt.Sprintf("Fetch failed: %v", fetchErr)
	}
	if fetchErr != nil {
		// Progress so far is already checkpointed onto ds.LastSyncCursor; leave
		// it in place so the Asynq retry resumes from there. Persist counts.
		logger.Errorf(ctx, "streaming fetch failed: %v", fetchErr)
		policy := githubSyncFailureDecisionForExecution(ctx, ds.Type, fetchErr, time.Now().UTC())
		result.RetryNotBefore = policy.DeferUntil
		resultJSON, _ := result.ToJSON()
		if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
			types.SyncLogStatusFailed, abortMessage, wasPaused,
			policy.QueueRetry); updateErr != nil {
			return updateErr
		}
		if !policy.QueueRetry {
			return fmt.Errorf("%w: %w", asynq.SkipRetry, fetchErr)
		}
		return fetchErr
	}

	resultJSON, _ := result.ToJSON()
	// A deletion review requires a human decision; queue retries cannot
	// resolve it and would keep the source locked in "running" state. Keep
	// local_deletion_guard classified as failed/non-retryable regardless of
	// unchanged or quarantined item counts.
	if guardMsg, hasGuard := localDeletionGuardFailure(ds.Type, result); hasGuard {
		reconcileStreamingCursorMetadata(ds, nextCursor)
		logger.Errorf(ctx, "streaming sync halted by local deletion guard: %s", guardMsg)
		if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
			types.SyncLogStatusFailed, guardMsg, wasPaused, false); updateErr != nil {
			return updateErr
		}
		return fmt.Errorf("%w: %s", asynq.SkipRetry, guardMsg)
	}
	// A damaged archive alone should neither trigger queue retries nor disable
	// future scans for repaired files. Count it as a partial run even if alone.
	archivesOnly := ds.Type == localfolder.Type && result.Failed > 0 &&
		result.FailureCodes[localfolder.CorruptArchive] == result.Failed
	if err := allFetchedItemsFailedError(result); err != nil && !archivesOnly &&
		handler.unchangedItems == 0 && (ds.Type == localfolder.Type || hasRetryableSyncFailures(result)) {
		logger.Errorf(ctx, "streaming sync failed while processing fetched items: %v", err)
		retryable := allFetchedItemsRetryable(ds.Type, result)
		if updateErr := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
			types.SyncLogStatusFailed, err.Error(), wasPaused, retryable); updateErr != nil {
			return updateErr
		}
		if !retryable {
			return fmt.Errorf("%w: %w", asynq.SkipRetry, err)
		}
		return err
	}

	// Persist the final cursor for the next incremental sync.
	reconcileStreamingCursorMetadata(ds, nextCursor)
	ds.LastSyncAt = timePtr(time.Now().UTC())

	// Surface per-document failures as a partial sync (not silent success), so
	// the sync-log drawer's failure detail explains which docs didn't make it —
	// the visibility gap behind "status normal but not everything syncs"
	// (Tencent/WeKnora#2136). Fetch failures abort the stream before the failed
	// page is checkpointed, so the next run retries them; deletion failures are
	// past the cursor and only retry on a full sync in the normal case (see
	// applyFetchedItem).
	status := types.SyncLogStatusSuccess
	errMsg := ""
	if result.Failed > 0 {
		status = types.SyncLogStatusPartial
		errMsg = fmt.Sprintf("%d document(s) failed to sync", result.Failed)
		if result.DeletionFailed > 0 {
			if ds.Type == localfolder.Type {
				errMsg += fmt.Sprintf("; %d deletion failure(s) remain pending for retry", result.DeletionFailed)
			} else {
				errMsg += fmt.Sprintf(
					"; %d deletion failure(s) will only retry on the next full sync", result.DeletionFailed,
				)
			}
		}
	}
	if err := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
		status, errMsg, wasPaused, false); err != nil {
		return err
	}
	logger.Infof(ctx, "streaming sync completed: ds=%s created=%d updated=%d deleted=%d skipped=%d failed=%d",
		payload.DataSourceID, result.Created, result.Updated, result.Deleted, result.Skipped, result.Failed)
	return nil
}

// cancelSyncLog persists the canceled terminal state for a sync whose data
// source or knowledge base was deleted. The caller must return its error: an
// Asynq retry is the only path that can write the state after a transient
// failure, and acknowledging with the log still "running" leaves the round
// stuck until the next sync.
func (s *DataSourceService) cancelSyncLog(
	ctx context.Context, syncLog *types.SyncLog, message string,
) error {
	syncLog.Status = types.SyncLogStatusCanceled
	syncLog.FinishedAt = timePtr(time.Now().UTC())
	syncLog.ErrorMessage = message
	// CAS on "running": a concurrent run may already have finalised the log,
	// which is not an error for us.
	if _, err := s.syncLogRepo.UpdateResultIfRunning(ctx, syncLog); err != nil {
		return fmt.Errorf("record canceled sync log: %w", err)
	}
	return nil
}

func mergeDeletedItems(cur, prev []types.SyncDeletedItem) []types.SyncDeletedItem {
	if len(prev) == 0 {
		return cur
	}
	out := make([]types.SyncDeletedItem, 0, min(len(cur)+len(prev), maxSyncResultErrors))
	for _, d := range cur {
		if len(out) >= maxSyncResultErrors {
			return out
		}
		out = append(out, d)
	}
	for _, p := range prev {
		if len(out) >= maxSyncResultErrors {
			break
		}
		seen := false
		for _, existing := range out {
			if existing.ExternalID == p.ExternalID && existing.SourceResourceID == p.SourceResourceID {
				seen = true
				break
			}
		}
		if !seen {
			out = append(out, p)
		}
	}
	return out
}

func (s *DataSourceService) updateSyncRunResult(
	ctx context.Context,
	ds *types.DataSource,
	syncLog *types.SyncLog,
	result *types.SyncResult,
	resultJSON types.JSON,
	status string,
	errorMessage string,
	wasPaused bool,
	retryable bool,
) error {
	if result == nil {
		result = &types.SyncResult{}
	}
	// Preserve a running lease between retry attempts. A log becomes failed
	// only when no retry remains (or the failure is known permanent), so a
	// fresh/duplicate task can always treat failed as terminal without needing
	// to guess who wrote it.
	retryPending := status == types.SyncLogStatusFailed && retryable && syncTaskCanRetry(ctx)
	effectiveStatus := status
	if retryPending {
		effectiveStatus = types.SyncLogStatusRunning
	}
	syncLog.ItemsTotal = result.Total
	syncLog.ItemsCreated = result.Created
	syncLog.ItemsUpdated = result.Updated
	syncLog.ItemsDeleted = result.Deleted
	syncLog.ItemsSkipped = result.Skipped
	syncLog.ItemsFailed = result.Failed
	syncLog.Status = effectiveStatus
	if retryPending {
		syncLog.FinishedAt = nil
	} else {
		syncLog.FinishedAt = timePtr(time.Now().UTC())
	}
	syncLog.ErrorMessage = errorMessage
	syncLog.Result = resultJSON
	// Prepare the whole datasource outcome before handing it to the atomic
	// repository path. The transaction must persist the status/error/result
	// belonging to this exact SyncLog outcome, not the previous in-memory state.
	previousStatus := ds.Status
	if effectiveStatus == types.SyncLogStatusFailed {
		if !wasPaused {
			// A remote GitHub outage is a failed *run*, not a broken source
			// configuration. Once queue retries are exhausted, leave the source
			// active so its next scheduled window can recover. Auth/config/size
			// failures still require operator action and become Error.
			// Likewise, a retryable local-folder failure (such as an indexing
			// timeout during vector-store recovery or a transient directory
			// change) is a failed run, not a broken configuration; keep it active
			// so the next scheduled sync recovers automatically.
			if (ds.Type == types.ConnectorTypeGitHub && (retryable || result.RetryNotBefore != nil)) ||
				(ds.Type == localfolder.Type && retryable) {
				ds.Status = types.DataSourceStatusActive
			} else {
				ds.Status = types.DataSourceStatusError
			}
		}
	} else if wasPaused {
		ds.Status = types.DataSourceStatusPaused
	} else {
		ds.Status = types.DataSourceStatusActive
	}
	ds.ErrorMessage = errorMessage
	dsResultJSON := resultJSON
	if status == types.SyncLogStatusFailed && result != nil {
		if prev, err := ds.ParseSyncResult(); err == nil && prev != nil && len(prev.DeletedItems) > 0 {
			mergedItems := mergeDeletedItems(result.DeletedItems, prev.DeletedItems)
			if len(mergedItems) > len(result.DeletedItems) {
				merged := *result
				merged.DeletedItems = mergedItems
				if b, merr := merged.ToJSON(); merr == nil {
					dsResultJSON = b
				}
			}
		}
	}
	ds.LastSyncResult = dsResultJSON
	persistCtx, cancelPersist := detachedSyncRunPersistenceContext(ctx)
	defer cancelPersist()
	var (
		applied bool
		err     error
	)
	if finalizer, ok := s.syncLogRepo.(syncRunAtomicFinalizer); ok {
		// Production path: rollback the log CAS if datasource state cannot be
		// persisted, keeping the run running for the next retry.
		applied, err = finalizer.UpdateResultAndDataSourceIfRunning(persistCtx, syncLog, ds)
	} else {
		// Safe fallback for lightweight adapters: write datasource state first,
		// so a state-write failure can never leave a terminal result behind.
		if err = s.dsRepo.UpdateSyncState(persistCtx, ds); err == nil {
			applied, err = s.syncLogRepo.UpdateResultIfRunning(persistCtx, syncLog)
		}
	}
	if err != nil {
		return fmt.Errorf("persist sync outcome: %w", err)
	}
	if !applied {
		return stopSyncAfterRunTermination(errSyncRunTerminated)
	}

	if retryPending {
		return nil
	}
	// A failed source was omitted when the scheduler loaded active rows at
	// startup. A later manual run can reactivate it after success or an
	// exhausted transient GitHub failure, but persistence alone does not
	// create its in-memory cron entry until another restart.
	// Re-register only this error -> active transition after persistence; a
	// paused source must remain unscheduled.
	if previousStatus == types.DataSourceStatusError && ds.Status == types.DataSourceStatusActive &&
		s.scheduler != nil && ds.SyncSchedule != "" {
		current, readErr := s.dsRepo.FindByID(persistCtx, ds.ID)
		if readErr != nil {
			logger.Warnf(persistCtx, "failed to reload restored data-source schedule ds=%s: %v", ds.ID, readErr)
		} else if current != nil && current.Status == types.DataSourceStatusActive {
			if scheduleErr := s.scheduler.AddOrUpdate(current); scheduleErr != nil {
				logger.Warnf(persistCtx, "failed to restore data-source schedule ds=%s: %v", ds.ID, scheduleErr)
			}
		}
	}
	action := types.AuditActionDataSourceSyncCompleted
	outcome := types.AuditOutcomeSuccess
	if effectiveStatus == types.SyncLogStatusFailed {
		action = types.AuditActionDataSourceSyncFailed
		outcome = types.AuditOutcomeFailed
	} else if status == types.SyncLogStatusPartial {
		outcome = types.AuditOutcomePartial
	}
	recordKBActivity(persistCtx, s.audit, ds.TenantID, ds.KnowledgeBaseID, action,
		"data_source", ds.ID, outcome,
		map[string]any{
			"name": ds.Name, "type": ds.Type, "sync_log_id": syncLog.ID,
			"total": result.Total, "created": result.Created, "updated": result.Updated,
			"deleted": result.Deleted, "skipped": result.Skipped, "failed": result.Failed,
		})
	return nil
}

// failSyncRun records a failure through the running-only CAS. Retryable
// failures retain the running lease until the queue has exhausted its own
// attempts; permanent failures are terminal and explicitly stop retry.
func (s *DataSourceService) failSyncRun(
	ctx context.Context,
	ds *types.DataSource,
	syncLog *types.SyncLog,
	result *types.SyncResult,
	errorMessage string,
	wasPaused bool,
	cause error,
	retryable bool,
) error {
	if result == nil {
		result = &types.SyncResult{}
	}
	if ds.Type == types.ConnectorTypeGitHub {
		policy := githubSyncFailureDecisionForExecution(ctx, ds.Type, cause, time.Now().UTC())
		retryable = policy.QueueRetry
		result.RetryNotBefore = policy.DeferUntil
	}
	resultJSON, _ := result.ToJSON()
	if err := s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
		types.SyncLogStatusFailed, errorMessage, wasPaused, retryable); err != nil {
		return err
	}
	if !retryable {
		return fmt.Errorf("%w: %w", asynq.SkipRetry, cause)
	}
	return cause
}

func localDeletionGuardFailure(dsType string, result *types.SyncResult) (string, bool) {
	if dsType != localfolder.Type || result == nil {
		return "", false
	}
	for _, itemErr := range result.Errors {
		if itemErr.Code == "local_deletion_guard" {
			msg := strings.TrimSpace(itemErr.Display())
			if msg == "" {
				msg = "deletion reconciliation requires review"
			}
			return msg, true
		}
	}
	return "", false
}

func reconcileStreamingCursorMetadata(ds *types.DataSource, nextCursor *types.SyncCursor) {
	if ds == nil || nextCursor == nil {
		return
	}
	if cursorJSON, err := nextCursor.ToJSON(); err == nil {
		ds.LastSyncCursor = cursorJSON
	}
}

func allFetchedItemsFailedError(result *types.SyncResult) error {
	if result == nil || result.Total == 0 {
		return nil
	}
	if result.Failed != result.Total || result.Created != 0 || result.Updated != 0 ||
		result.Deleted != 0 || result.Skipped != 0 {
		return nil
	}

	detail := ""
	if len(result.Errors) > 0 {
		detail = result.Errors[0].Display()
		const maxDetailLen = 500
		if len(detail) > maxDetailLen {
			// Back off to a rune boundary: a partial multi-byte rune is invalid
			// UTF-8, which PostgreSQL rejects when the error is persisted.
			cut := maxDetailLen
			for cut > 0 && !utf8.RuneStart(detail[cut]) {
				cut--
			}
			detail = detail[:cut] + "..."
		}
	}
	if detail == "" {
		return fmt.Errorf("all fetched items failed during sync (%d/%d)", result.Failed, result.Total)
	}
	return fmt.Errorf("all fetched items failed during sync (%d/%d): %s", result.Failed, result.Total, detail)
}

// ValidateCredentials tests connectivity using raw credentials without persisting anything.
func (s *DataSourceService) ValidateCredentials(
	ctx context.Context,
	connectorType string,
	credentials map[string]interface{},
) error {
	if types.IsRetiredDataSourceType(connectorType) {
		return types.ErrUnsupportedDataSourceType
	}
	connector, err := s.connectorRegistry.Get(connectorType)
	if err != nil {
		return err
	}
	config := &types.DataSourceConfig{
		Type:        connectorType,
		Credentials: credentials,
	}
	return datasource.ValidateCredentials(ctx, connector, config)
}

// Helper functions

func (s *DataSourceService) validateDataSourceConfig(ctx context.Context, ds *types.DataSource, draft bool) error {
	connector, err := s.connectorRegistry.Get(ds.Type)
	if err != nil {
		return err
	}

	config, err := ds.ParseConfig()
	if err != nil {
		return datasource.ErrInvalidConfig
	}

	if draft && config != nil && len(config.ResourceIDs) == 0 {
		return datasource.ValidateCredentials(ctx, connector, config)
	}
	return connector.Validate(ctx, config)
}

// ingestItem writes a single FetchedItem into the knowledge base.
// Existing datasource items are replaced atomically at the knowledge-row boundary.
//
// Routing logic:
//   - Has Content bytes → CreateKnowledgeFromFile (走完整的文档解析 pipeline)
//   - Has URL only      → CreateKnowledgeFromURL  (让 WeKnora 下载并解析)
//
// Returns (isUpdate, error) — isUpdate is true when an existing item was replaced.
func (s *DataSourceService) ingestItem(
	ctx context.Context,
	ds *types.DataSource,
	item *types.FetchedItem,
	tagIDs []string,
) (bool, error) {
	if ds.Type == types.ConnectorTypeGitHub || ds.Type == localfolder.Type {
		return s.ingestPreparedFile(ctx, ds, item, tagIDs)
	}
	if len(item.Content) > 0 && (IsVideoType(getFileType(item.FileName)) || !isValidFileType(item.FileName)) {
		return false, ErrInvalidFileType
	}
	if len(item.Content) == 0 && item.URL != "" && isFileURL(item.URL, item.FileName, "") {
		fileName := item.FileName
		if fileName == "" {
			fileName = extractFileNameFromURL(item.URL)
		}
		if IsVideoType(getFileType(fileName)) || !isValidFileType(fileName) {
			return false, ErrInvalidFileType
		}
	}
	// Reject a malformed JSON document before any existing version can be retired.
	if len(item.Content) > 0 && getFileType(item.FileName) == "json" {
		file, err := bytesToFileHeader(item.Content, item.FileName)
		if err != nil {
			return false, err
		}
		if err := ValidateJSONUploadContent(item.FileName, file); err != nil {
			var appErr *werrors.AppError
			if errors.As(err, &appErr) {
				return false, fmt.Errorf("%w: %w", errInvalidJSONContent, appErr)
			}
			return false, err
		}
	}
	// Use the connector ID as the source label unless metadata supplies one.
	channel := ds.Type
	if item.Metadata != nil {
		if mc, ok := item.Metadata["channel"]; ok && mc != "" {
			channel = mc
		}
	}

	metadata := map[string]string{
		"external_id":        item.ExternalID,
		"source_resource_id": item.SourceResourceID,
		"datasource_id":      ds.ID,
	}
	// The source system's own last-modified time, when the connector supplied
	// one. The knowledge row's UpdatedAt moves on every re-parse, so this is
	// the only record of how old the document itself is.
	if !item.UpdatedAt.IsZero() {
		metadata["source_updated_at"] = item.UpdatedAt.UTC().Format(time.RFC3339)
	}
	if !item.CreatedAt.IsZero() {
		metadata["source_created_at"] = item.CreatedAt.UTC().Format(time.RFC3339)
	}
	for k, v := range item.Metadata {
		metadata[k] = v
	}
	// Keep durable source links when downloaded content is ingested as a file.
	// Credentials and temporary download grants must not become citation links.
	for _, key := range []string{"source_url", "sourceUrl"} {
		if sourceURL := types.ValidSourceURL(metadata[key]); sourceURL != "" {
			metadata[key] = sourceURL
		} else {
			delete(metadata, key)
		}
	}
	if sourceURL := types.ValidSourceURL(item.URL); sourceURL != "" {
		metadata["source_url"] = sourceURL
	}

	// Existing items are replaced through a short DB transaction. Validation and
	// file storage must succeed before the previous row or resources are retired.
	if item.ExternalID != "" {
		repo := s.knowledgeService.GetRepository()
		existing, err := repo.FindByDataSourceExternalID(ctx, ds.TenantID, ds.KnowledgeBaseID, ds.ID, item.ExternalID)
		if err != nil {
			return false, fmt.Errorf("check existing datasource knowledge: %w", err)
		}
		if existing != nil {
			// Conflict strategy "skip" (跳过已存在): the item already exists in
			// the KB, so leave it untouched and report the conflict as a skip
			// via the shared DuplicateKnowledgeError path (Tencent/WeKnora#4640 —
			// this strategy was silently ignored and the item was overwritten).
			if ds.ConflictStrategy == types.ConflictStrategySkip {
				logger.Infof(
					ctx,
					"item %q (external_id=%s) already exists as knowledge %s, conflict strategy skip → skipping",
					item.Title, item.ExternalID, existing.ID,
				)
				return false, &types.DuplicateKnowledgeError{
					Message: fmt.Sprintf(
						"knowledge already exists for external_id %s (conflict strategy: skip)",
						item.ExternalID,
					),
					Knowledge: existing,
				}
			}
			_, err := s.knowledgeService.ReplaceKnowledgeFromDataSource(
				ctx, existing.ID, item, metadata, tagIDs, channel)
			var dupErr *types.DuplicateKnowledgeError
			if err == nil || (errors.As(err, &dupErr) && dupIsSameNode(dupErr, item)) {
				if sweepErr := s.sweepStaleSubtree(ctx, ds, item); sweepErr != nil {
					return false, errors.New("subtree cleanup failed; retry synchronization")
				}
			}
			return err == nil, err
		}
	}

	// Case 1: content already fetched → build a FileHeader from bytes and call CreateKnowledgeFromFile
	if len(item.Content) > 0 {
		// Images ride inline as base64 data URIs; ProcessDocument's image
		// resolver stores them on the file service and swaps in persistent
		// provider:// URLs before chunking.
		fh, err := bytesToFileHeader(item.Content, item.FileName)
		if err != nil {
			return false, fmt.Errorf("build file header: %w", err)
		}
		if _, err := s.knowledgeService.CreateKnowledgeFromFile(
			ctx,
			ds.KnowledgeBaseID,
			fh,
			metadata,
			nil,           // use KB default for multimodal
			item.FileName, // customFileName — must include extension for file-type validation
			tagIDs,        // auto-tag from data source
			channel,
			nil,
		); err != nil {
			var dupErr *types.DuplicateKnowledgeError
			if errors.As(err, &dupErr) && dupIsSameNode(dupErr, item) {
				// Identical content is already present in the KB under THIS node's
				// own external_id, so the parent effectively exists — reconcile the
				// subtree so children removed from the doc do not linger.
				if sweepErr := s.sweepStaleSubtree(ctx, ds, item); sweepErr != nil {
					return false, errors.New("subtree cleanup failed; retry synchronization")
				}
			}
			return false, err
		}
		if sweepErr := s.sweepStaleSubtree(ctx, ds, item); sweepErr != nil {
			return false, errors.New("subtree cleanup failed; retry synchronization")
		}
		return false, nil
	}

	// Case 2: only a remote URL — let WeKnora handle downloading and parsing
	if item.URL != "" {
		created, err := s.knowledgeService.CreateKnowledgeFromURL(
			ctx,
			ds.KnowledgeBaseID,
			item.URL,
			item.FileName,
			"",  // auto-detect file type
			nil, // use KB default for multimodal
			item.Title,
			tagIDs, // auto-tag from data source
			channel,
			nil,
		)
		if err != nil {
			var dupErr *types.DuplicateKnowledgeError
			if errors.As(err, &dupErr) && dupIsSameNode(dupErr, item) {
				// Identical content is already present in the KB under THIS node's
				// own external_id, so the parent effectively exists — reconcile the
				// subtree so children removed from the doc do not linger.
				if sweepErr := s.sweepStaleSubtree(ctx, ds, item); sweepErr != nil {
					return false, errors.New("subtree cleanup failed; retry synchronization")
				}
			}
			return false, err
		}
		// URL-created knowledge has no metadata, so a later deletion could
		// never find it. Attach the datasource keys on fresh creation only;
		// the duplicate path reuses an existing row that must not be re-tagged.
		if created != nil {
			metadataBytes, mErr := json.Marshal(metadata)
			if mErr != nil {
				return false, fmt.Errorf("marshal datasource metadata: %w", mErr)
			}
			created.Metadata = types.JSON(metadataBytes)
			// Only the metadata column: the processing task is already
			// queued, and a full-row save of this snapshot could put
			// parse_status back to "pending" under a worker that has moved
			// it on, which then skips post-process and strands the row.
			if uErr := s.knowledgeService.GetRepository().UpdateKnowledgeColumn(
				ctx, created.ID, "metadata", created.Metadata,
			); uErr != nil {
				return false, fmt.Errorf("attach datasource metadata: %w", uErr)
			}
		}
		if sweepErr := s.sweepStaleSubtree(ctx, ds, item); sweepErr != nil {
			return false, errors.New("subtree cleanup failed; retry synchronization")
		}
		return false, nil
	}

	return false, fmt.Errorf("item has neither content nor URL")
}

// dupIsSameNode reports whether a duplicate-content error means the parent still
// exists in the KB *under this item's own external_id* — i.e. a content-dedup hit
// against this same node, so reconciling its subtree is safe. File deduplication
// keys on file_hash plus file_type (CheckKnowledgeExists), so an updated node whose rebuilt body
// happens to hash-collide with a DIFFERENT knowledge item (another node, or a
// manually-uploaded file with no external_id) would otherwise sweep this node's
// children even though its own parent row was just deleted for the update and
// never recreated — deleting those children with no parent to replace them. In
// that case the matched row's external_id differs (or is absent), so we skip the
// sweep and leave the children intact.
func dupIsSameNode(dupErr *types.DuplicateKnowledgeError, item *types.FetchedItem) bool {
	return dupErr != nil && dupErr.Knowledge != nil &&
		dupErr.Knowledge.GetMetadata()["external_id"] == item.ExternalID
}

// SQL stores keep tombstones after the service deletion cascade. Backends
// without soft deletes have nothing to reconcile.
func purgeSyncTombstones(ctx context.Context, repo interfaces.KnowledgeRepository,
	ds *types.DataSource, item *types.FetchedItem, children bool, confirmedIDs ...string,
) error {
	if cleaner, ok := repo.(interface {
		PurgeSyncTombstones(context.Context, uint64, string, string, string, bool, []string, ...string) error
	}); ok {
		return cleaner.PurgeSyncTombstones(ctx, ds.TenantID, ds.KnowledgeBaseID, ds.ID, item.ExternalID, children, item.SubtreeKeep, confirmedIDs...)
	}
	if len(confirmedIDs) == 0 {
		return nil
	}
	if children {
		return repo.HardDeleteKnowledgeList(ctx, ds.TenantID, confirmedIDs)
	}
	return repo.HardDeleteKnowledge(ctx, ds.TenantID, confirmedIDs[0])
}

// sweepStaleSubtree deletes STALE sub-items of item — knowledge whose external_id
// is prefixed with "<item.ExternalID>#" (e.g. attachment children of a docx node)
// that is NOT listed in item.SubtreeKeep, i.e. no longer present in the source.
//
// It runs only AFTER the parent item exists in the KB (freshly (re)created, or
// confirmed present via a duplicate-hash error), so a genuinely failed parent
// write never destroys existing children. Children still present in the source
// are preserved via SubtreeKeep even when they could not be re-ingested this
// cycle (e.g. a transient attachment download failure), so a still-present
// attachment never loses its previously-synced good copy. The "<id>#" prefix
// never matches the parent's own "<id>" external_id, so the parent is never
// self-swept.
func (s *DataSourceService) sweepStaleSubtree(ctx context.Context, ds *types.DataSource, item *types.FetchedItem) error {
	if !item.ReplacesSubtree || item.ExternalID == "" {
		return nil
	}
	repo := s.knowledgeService.GetRepository()
	if err := purgeSyncTombstones(ctx, repo, ds, item, true); err != nil {
		return err
	}
	children, err := repo.FindByMetadataKeyPrefix(
		ctx,
		ds.TenantID,
		ds.KnowledgeBaseID,
		"external_id",
		types.SubtreeChildPrefix(item.ExternalID),
	)
	if err != nil {
		logger.Warnf(ctx, "failed to list subtree of external_id=%s: %v", item.ExternalID, err)
		return err
	}
	if len(children) == 0 {
		return nil
	}
	ids := make([]string, 0, len(children))
	for _, child := range children {
		// Scope to this data source so identical external_id prefixes from
		// another connector in the same KB cannot be swept.
		if child.GetMetadata()["datasource_id"] != ds.ID || !strings.HasPrefix(child.GetMetadata()["external_id"], types.SubtreeChildPrefix(item.ExternalID)) {
			continue
		}
		// A child still present in the source is preserved even if it could not be
		// re-ingested this sync; only children that vanished from the source are
		// stale and swept. Every child here was selected by the external_id-prefix
		// query, so its external_id is guaranteed present and readable (a malformed
		// row could not have matched the SQL predicate), and GetMetadata resolves
		// it identically to the keep-set entries the connector built. SubtreeKeep
		// holds one entry per still-present sub-item of this node (a small set), so
		// a linear scan is cheaper than materializing a lookup map.
		if slices.Contains(item.SubtreeKeep, child.GetMetadata()["external_id"]) {
			continue
		}
		ids = append(ids, child.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	// Batch the deletion so a node whose attachment set shrank from N pays one
	// round of the delete fan-out rather than N sequential ones.
	if derr := s.knowledgeService.DeleteKnowledgeList(ctx, ids); derr != nil {
		logger.Warnf(ctx, "failed to delete %d stale sub-item(s) of external_id=%s: %v",
			len(ids), item.ExternalID, derr)
		return derr
	} else if herr := purgeSyncTombstones(ctx, repo, ds, item, true, ids...); herr != nil {
		logger.Warnf(ctx, "failed to hard-delete %d stale sub-item(s) of external_id=%s: %v",
			len(ids), item.ExternalID, herr)
		return herr
	}
	return nil
}

// bytesToFileHeader wraps a []byte into a *multipart.FileHeader so it can be
// consumed by KnowledgeService.CreateKnowledgeFromFile.
func bytesToFileHeader(data []byte, filename string) (*multipart.FileHeader, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, fmt.Errorf("create multipart part: %w", err)
	}

	if _, err := part.Write(data); err != nil {
		return nil, fmt.Errorf("write data to part: %w", err)
	}

	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close multipart writer: %w", err)
	}

	// Parse the multipart data to get a FileHeader
	reader := multipart.NewReader(&buf, writer.Boundary())
	form, err := reader.ReadForm(int64(len(data)) + 1024)
	if err != nil {
		return nil, fmt.Errorf("read multipart form: %w", err)
	}

	files := form.File["file"]
	if len(files) == 0 {
		return nil, fmt.Errorf("no file in multipart form")
	}

	return files[0], nil
}

// streamToFileHeader writes a bounded-memory multipart upload. ReadForm spills
// large parts to the process temp directory; the caller must remove the form
// after CreateKnowledgeFromFile has saved it to its configured storage.
func streamToFileHeader(src io.Reader, filename string) (*multipart.FileHeader, *multipart.Form, error) {
	reader, writer := io.Pipe()
	mw := multipart.NewWriter(writer)
	done := make(chan error, 1)
	go func() {
		part, err := mw.CreateFormFile("file", filename)
		if err == nil {
			_, err = io.Copy(part, src)
		}
		if err == nil {
			err = mw.Close()
		}
		_ = writer.CloseWithError(err)
		done <- err
	}()
	form, err := multipart.NewReader(reader, mw.Boundary()).ReadForm(1 << 20)
	_ = reader.Close()
	writeErr := <-done
	if err != nil {
		return nil, nil, err
	}
	if writeErr != nil {
		_ = form.RemoveAll()
		return nil, nil, writeErr
	}
	if len(form.File["file"]) != 1 {
		_ = form.RemoveAll()
		return nil, nil, errors.New("multipart stream did not produce one file")
	}
	return form.File["file"][0], form, nil
}

func timePtr(t time.Time) *time.Time {
	utc := t.UTC()
	return &utc
}
