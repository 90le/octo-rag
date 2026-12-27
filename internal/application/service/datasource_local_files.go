package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/datasource/snapshot"
	"github.com/Tencent/WeKnora/internal/types"
)

// ErrLocalUnquarantineSyncRunning is returned when an operator attempts to clear
// local file quarantine state while a sync is actively running on that source.
var ErrLocalUnquarantineSyncRunning = errors.New("cannot unquarantine local files while a sync is running")

// Folder access is required for snapshots too. It must not depend on the
// document connector's ability to persist per-file observations.
type localRootAuthorizer interface {
	AuthorizedRoot(context.Context, uint64, *types.DataSourceConfig) (localfolder.Root, error)
}

func (g *syncAccessGuard) checkLocalFolderAccess(ctx context.Context, cfg *types.DataSourceConfig) error {
	if g.svc.connectorRegistry == nil {
		return errors.New("server folder registry unavailable")
	}
	connector, err := g.svc.connectorRegistry.Get(localfolder.Type)
	local, ok := connector.(localRootAuthorizer)
	if err != nil || !ok {
		return errors.New("server folder registry unavailable")
	}
	if _, err := local.AuthorizedRoot(ctx, g.ds.TenantID, cfg); err != nil {
		if errors.Is(err, localfolder.ErrRootNotAuthorized) {
			return fmt.Errorf("%w: server folder authorization is no longer available", errSyncAccessChanged)
		}
		return fmt.Errorf("cannot verify current folder authorization: %w", err)
	}
	return nil
}

type localFileStateStore interface {
	RecordFileState(context.Context, uint64, string, types.LocalSourceFileState) error
	KnownFileStates(context.Context, uint64, string, string) ([]types.LocalSourceFileState, error)
	ListFileStates(context.Context, uint64, string, string, string, int) (*types.LocalSourceFilePage, error)
}

func localFileStates(connector datasource.Connector) (localFileStateStore, error) {
	store, ok := connector.(localFileStateStore)
	if !ok || connector.Type() != localfolder.Type {
		return nil, errors.New("local folder connector unavailable")
	}
	return store, nil
}

// localDocumentHandler exposes the per-file callbacks only for the selected
// local document stream. Never route another stream to the local registry.
type localDocumentHandler struct {
	*streamSyncHandler
	store     localFileStateStore
	selection string
}

var (
	_ datasource.OutcomeStreamHandler    = (*localDocumentHandler)(nil)
	_ datasource.QuarantineStreamHandler = (*localDocumentHandler)(nil)
)

func (h *streamSyncHandler) forConnector(sc datasource.StreamingConnector) (datasource.StreamHandler, error) {
	if h.ds.Type != localfolder.Type {
		return h, nil
	}
	if h.guard == nil || h.guard.config == nil || snapshot.IsSource(h.guard.config) {
		return nil, errors.New("document source unavailable")
	}
	store, err := localFileStates(sc)
	if err != nil {
		return nil, err
	}
	return &localDocumentHandler{
		streamSyncHandler: h,
		store:             store,
		selection:         snapshot.Selection(h.guard.config),
	}, nil
}

// Only the selection is fixed for the stream. The run, configuration and
// current directory grant must be verified again on every observation.
func (h *localDocumentHandler) checkAccess(ctx context.Context) error {
	if err := ensureSyncRunActive(ctx, h.runGuard); err != nil {
		return err
	}
	return h.guard.check(ctx)
}

func (h *localDocumentHandler) checkSelection(ctx context.Context, selection string) error {
	if err := h.checkAccess(ctx); err != nil {
		return err
	}
	if selection != h.selection {
		return fmt.Errorf("%w: local file selection changed", errSyncAccessChanged)
	}
	return nil
}

func (h *localDocumentHandler) RecordState(ctx context.Context, state types.LocalSourceFileState) error {
	if err := h.checkSelection(ctx, state.Selection); err != nil {
		return err
	}
	state.TenantID, state.DataSourceID = h.ds.TenantID, h.ds.ID
	return h.store.RecordFileState(ctx, h.ds.TenantID, h.ds.ID, state)
}

func (h *localDocumentHandler) KnownStates(ctx context.Context, selection string) ([]types.LocalSourceFileState, error) {
	if err := h.checkSelection(ctx, selection); err != nil {
		return nil, err
	}
	return h.store.KnownFileStates(ctx, h.ds.TenantID, h.ds.ID, selection)
}

func (h *localDocumentHandler) IsCurrent(ctx context.Context, externalID, version string) (bool, error) {
	if err := h.checkAccess(ctx); err != nil {
		return false, err
	}
	row, err := h.svc.knowledgeService.GetRepository().FindByDataSourceExternalID(ctx,
		h.ds.TenantID, h.ds.KnowledgeBaseID, h.ds.ID, externalID)
	if err != nil || row == nil {
		return false, err
	}
	var metadata map[string]string
	if json.Unmarshal(row.Metadata, &metadata) != nil {
		return false, nil
	}
	return version != "" && sourceItemVersion(metadata) == version && indexedForSync(row), nil
}

func (h *localDocumentHandler) DeletionsEnabled() bool { return h.ds.SyncDeletions }

func (h *localDocumentHandler) IsScheduledSync() bool { return h.scheduledSync }

func (h *localDocumentHandler) IsForceFullSync() bool { return h.forceFull }

// RecordQuarantinedItem records a local file skipped due to active backoff or
// persistent quarantine without inflating generic Skipped/Failed/Total counts.
func (h *localDocumentHandler) RecordQuarantinedItem(
	ctx context.Context,
	itemPath, reason string,
	quarantined bool,
) error {
	if err := h.checkAccess(ctx); err != nil {
		return err
	}
	code := strings.TrimSpace(reason)
	if code == "" {
		code = "ingest_failed"
	}
	title := sanitizeLocalQuarantineTitle(itemPath)
	msg := "File temporarily deferred for retry backoff"
	if quarantined {
		msg = "File quarantined after repeated failures; replace file or unquarantine to retry"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.result.QuarantinedCount++
	if len(h.result.QuarantinedSamples) < maxSyncResultErrors {
		h.result.QuarantinedSamples = append(h.result.QuarantinedSamples, types.SyncItemError{
			Title:   title,
			Code:    code,
			Message: msg,
		})
	}
	return nil
}

func sanitizeLocalQuarantineTitle(itemPath string) string {
	normalized := normalizeLocalRelativePath(itemPath)
	if normalized == "" {
		return path.Base(strings.ReplaceAll(strings.TrimSpace(itemPath), "\\", "/"))
	}
	return normalized
}

func normalizeLocalRelativePath(raw string) string {
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || path.IsAbs(cleaned) {
		return ""
	}
	return cleaned
}

const corruptArchiveMessage = "Incomplete archive or CRC mismatch. Replace the file or run a manual sync."

// RetainArchiveFailure reports an unchanged bad archive as a failure without
// re-uploading it. Keep the failed observation separate from the indexed hash.
func (h *localDocumentHandler) RetainArchiveFailure(ctx context.Context, path string) (bool, error) {
	if !h.scheduledIncremental {
		return false, nil
	}
	if err := h.checkAccess(ctx); err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.result.Total++
	h.result.Failed++
	recordDeterministicSyncError(h.result, types.SyncItemError{
		Title: path, Code: localfolder.CorruptArchive, Message: corruptArchiveMessage,
	})
	return true, nil
}

func (h *localDocumentHandler) EmitWithOutcome(ctx context.Context, item types.FetchedItem) (bool, string, error) {
	reason, itemResult, err := h.emit(ctx, item, false)
	if err != nil {
		return false, "", err
	}
	// Keep a deletion candidate in the cursor while deletion is disabled, so
	// turning it on later does not silently lose the source-side change.
	if item.IsDeleted && !h.ds.SyncDeletions {
		h.mu.Lock()
		h.result.Skipped++
		h.mu.Unlock()
		return false, "", nil
	}
	if itemResult.Failed > 0 {
		return false, reason, nil
	}
	if !item.IsDeleted && itemResult.Skipped > 0 {
		// A duplicate may mean an idempotent retry, but conflict_strategy=skip
		// can also retain an older version. Only acknowledge the current hash
		// if the canonical record really has it and is searchable.
		current, err := h.IsCurrent(ctx, item.ExternalID, sourceItemVersion(item.Metadata))
		if err != nil {
			return false, "", err
		}
		if current {
			return true, "", nil
		}
		h.mu.Lock()
		h.result.Skipped--
		h.result.Failed++
		recordSyncError(
			h.result,
			types.SyncItemError{
				Title:   item.Title,
				Code:    "conflict_preserved",
				Message: "Previous version retained; the changed source was not published",
			},
		)
		h.mu.Unlock()
		return false, "conflict_preserved", nil
	}
	return true, "", nil
}

// ListLocalFileStates returns a page of observed files for an authorized source.
func (s *DataSourceService) ListLocalFileStates(
	ctx context.Context,
	sourceID, status string,
	offset int,
) (*types.LocalSourceFilePage, error) {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 {
		return nil, errors.New("workspace context missing")
	}
	ds, err := s.GetDataSource(ctx, sourceID)
	if err != nil || ds == nil || ds.ID != sourceID || ds.TenantID != tenant || ds.Type != localfolder.Type {
		return nil, errors.New("source unavailable")
	}
	config, err := ds.ParseConfig()
	if err != nil || config == nil || snapshot.IsSource(config) {
		return nil, errors.New("document source unavailable")
	}
	if s.connectorRegistry == nil {
		return nil, errors.New("server folder registry unavailable")
	}
	connector, err := s.connectorRegistry.Get(ds.Type)
	if err != nil {
		return nil, err
	}
	local, err := localFileStates(connector)
	if err != nil {
		return nil, err
	}
	page, err := local.ListFileStates(ctx, tenant, ds.ID, snapshot.Selection(config), status, offset)
	if err != nil {
		return nil, err
	}
	if page != nil && len(page.Items) > 0 {
		if cursor, cursorErr := ds.ParseSyncCursor(); cursorErr == nil && cursor != nil {
			q := types.ParseLocalQuarantine(cursor)
			if len(q) > 0 {
				for i := range page.Items {
					entry, ok := q[page.Items[i].Path]
					if !ok {
						if norm := normalizeLocalRelativePath(page.Items[i].Path); norm != "" {
							entry, ok = q[norm]
						}
					}
					if !ok {
						continue
					}
					if entry.Quarantined || !entry.NextRetryAt.IsZero() {
						page.Items[i].Quarantined = entry.Quarantined
						page.Items[i].FailCount = entry.FailCount
						if !entry.NextRetryAt.IsZero() {
							retryAt := entry.NextRetryAt.UTC()
							page.Items[i].NextRetryAt = &retryAt
						}
					}
				}
			}
		}
	}
	return page, nil
}

// UnquarantineLocalFiles clears persisted backoff/quarantine entries for all
// (when paths is empty) or selected relative paths of a local folder document source.
func (s *DataSourceService) UnquarantineLocalFiles(
	ctx context.Context,
	sourceID string,
	paths []string,
) (int, error) {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 {
		return 0, errors.New("workspace context missing")
	}
	ds, err := s.GetDataSource(ctx, sourceID)
	if err != nil || ds == nil || ds.ID != sourceID || ds.TenantID != tenant || ds.Type != localfolder.Type {
		return 0, errors.New("source unavailable")
	}
	config, err := ds.ParseConfig()
	if err != nil || config == nil || snapshot.IsSource(config) {
		return 0, errors.New("document source unavailable")
	}
	if s.syncLogRepo != nil {
		running, runErr := s.syncLogRepo.HasRunningSync(ctx, ds.ID)
		if runErr != nil {
			return 0, fmt.Errorf("cannot verify active sync state: %w", runErr)
		}
		if running {
			return 0, ErrLocalUnquarantineSyncRunning
		}
	}
	cursor, err := ds.ParseSyncCursor()
	if err != nil {
		return 0, fmt.Errorf("invalid source cursor: %w", err)
	}
	if cursor == nil {
		return 0, nil
	}
	q := types.ParseLocalQuarantine(cursor)
	if len(q) == 0 {
		return 0, nil
	}

	count := 0
	resetEntry := func(key string, entry types.LocalFileQuarantineEntry) {
		if !entry.Quarantined && entry.FailCount == 0 && entry.NextRetryAt.IsZero() {
			return
		}
		if entry.Path == "" {
			entry.Path = key
		}
		entry.Quarantined = false
		entry.FailCount = 0
		entry.NextRetryAt = time.Time{}
		entry.Reason = ""
		q[key] = entry
		count++
	}
	if len(paths) == 0 {
		for key, entry := range q {
			resetEntry(key, entry)
		}
	} else {
		targets := make(map[string]bool, len(paths))
		for _, raw := range paths {
			if norm := normalizeLocalRelativePath(raw); norm != "" {
				targets[norm] = true
			}
		}
		if len(targets) == 0 {
			return 0, nil
		}
		for key, entry := range q {
			normKey := normalizeLocalRelativePath(key)
			if !targets[key] && (normKey == "" || !targets[normKey]) {
				continue
			}
			resetEntry(key, entry)
		}
	}
	if count == 0 {
		return 0, nil
	}

	types.SetLocalQuarantine(cursor, q)
	cursorJSON, err := cursor.ToJSON()
	if err != nil {
		return 0, fmt.Errorf("encode source cursor: %w", err)
	}
	ds.LastSyncCursor = cursorJSON
	if err := s.dsRepo.UpdateSyncState(ctx, ds); err != nil {
		return 0, fmt.Errorf("persist unquarantine cursor: %w", err)
	}
	return count, nil
}
