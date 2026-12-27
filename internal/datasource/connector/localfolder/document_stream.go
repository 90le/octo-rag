package localfolder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/snapshot"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
)

// CorruptArchive marks a failed parser integrity check for the observed file hash.
const CorruptArchive = "local_archive_corrupt"

// Only the PPTX reader gained bounded recovery. Invalidate old negative
// observations for that format without changing source hashes or cursors.
func archiveFailureReason(name string) string {
	if strings.EqualFold(path.Ext(name), ".pptx") {
		return "local_archive_corrupt_pptx_v2"
	}
	return CorruptArchive
}

// Only a scheduled sync can acknowledge a previously failed archive without
// retrying. A handler without this capability always retries the document.
type archiveFailureHandler interface {
	RetainArchiveFailure(context.Context, string) (bool, error)
}

const (
	defaultLocalFolderSyncConcurrency = 1
	maxLocalFolderSyncConcurrency     = 8
)

var localChangeRetryDelays = []time.Duration{
	500 * time.Millisecond,
	1500 * time.Millisecond,
}

// recentWriteWindow is how recently a file must have been modified for the scan
// to treat it as possibly still being written. Files copied into the watched
// folder while the walk runs are the production case: a file whose bytes are
// still arriving can pass a same-instant size/mtime comparison, get uploaded
// half-finished, and fail parsing (for Office documents: "File is not a zip
// file").
//
// Ten minutes covers a slow copy of a multi-gigabyte file while leaving every
// file that has been sitting in the folder untouched — a walk over thousands of
// old files adds no wait at all.
const recentWriteWindow = 10 * time.Minute

// recentWriteSettleDelay is the pause between the two samples of a recently
// written file. It is short enough to keep one pass cheap and long enough that
// an in-progress copy of a typical document changes size or mtime across it.
const recentWriteSettleDelay = 3 * time.Second

// Wait between the two stability samples. A variable so tests can run without
// sleeping; production always uses recentWriteSettleDelay.
var stabilitySettleDelay = func(ctx context.Context) error {
	return sleepWithContext(ctx, recentWriteSettleDelay)
}

func localFolderSyncConcurrency() int {
	raw := strings.TrimSpace(os.Getenv("LOCAL_FOLDER_SYNC_CONCURRENCY"))
	if raw == "" {
		return defaultLocalFolderSyncConcurrency
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return defaultLocalFolderSyncConcurrency
	}
	if n > maxLocalFolderSyncConcurrency {
		return maxLocalFolderSyncConcurrency
	}
	return n
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// FetchStream processes one stable document at a time and checkpoints only
// successful versions. A failed file remains eligible for a subsequent retry.
func (c *Connector) FetchStream(
	ctx context.Context,
	cfg *types.DataSourceConfig,
	old *types.SyncCursor,
	h datasource.StreamHandler,
) (*types.SyncCursor, error) {
	return c.streamDocuments(ctx, cfg, old, h, false)
}

// FetchFullStream reprocesses present files while retaining the previous
// manifest for safe deletion reconciliation after a complete scan.
func (c *Connector) FetchFullStream(
	ctx context.Context,
	cfg *types.DataSourceConfig,
	old *types.SyncCursor,
	h datasource.StreamHandler,
) (*types.SyncCursor, error) {
	return c.streamDocuments(ctx, cfg, old, h, true)
}

func (c *Connector) streamDocuments(
	ctx context.Context,
	cfg *types.DataSourceConfig,
	old *types.SyncCursor,
	h datasource.StreamHandler,
	full bool,
) (*types.SyncCursor, error) {
	if snapshot.IsSource(cfg) {
		return nil, errors.New("source mode must use the snapshot pipeline")
	}
	outcomes, ok := h.(datasource.OutcomeStreamHandler)
	if !ok {
		return nil, errors.New("local document sync requires per-file outcomes")
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	registered, err := c.AuthorizedRoot(ctx, tenant, cfg)
	if err != nil {
		return nil, err
	}
	s, err := parse(cfg)
	if err != nil {
		return nil, err
	}
	// Neither the source snapshot cache nor temporary staging may become input.
	for _, candidate := range []string{os.Getenv("DATASOURCE_SNAPSHOT_DIR"), os.TempDir()} {
		if candidate == "" {
			continue
		}
		rel, relErr := filepath.Rel(registered.Path, candidate)
		if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, errors.New("source storage must be outside approved input folders")
		}
	}
	top, err := openRegisteredRoot(registered)
	if err != nil {
		return nil, errors.New("source folder unavailable")
	}
	defer func() { _ = top.Close() }()
	root, err := descend(top, s.Directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	selection := snapshot.Selection(cfg)
	files := map[string]string{}
	oldSelection := ""
	if old != nil {
		oldSelection, _ = old.ConnectorCursor["selection"].(string)
	}
	var quarantine map[string]types.LocalFileQuarantineEntry
	if old != nil && oldSelection == selection {
		b, _ := json.Marshal(old.ConnectorCursor["files"])
		if err := json.Unmarshal(b, &files); err != nil {
			return nil, errors.New("invalid local folder sync cursor")
		}
		quarantine = types.ParseLocalQuarantine(old)
	} else {
		quarantine = map[string]types.LocalFileQuarantineEntry{}
	}
	if files == nil {
		files = map[string]string{}
	}
	// File observations are written after successful publication but before a
	// batched cursor checkpoint. Recover those committed versions if a worker
	// stopped in that interval, so a subsequent source deletion is not lost.
	// observations maps a path to the size and modification time the last
	// successful observation recorded from the file itself. A file whose size
	// and mtime still match is skipped without reading its bytes: hashing every
	// unchanged file on every pass is what made a multi-gigabyte folder take
	// hours per round. A mismatch only means "maybe changed" — the walk still
	// hashes it. Rows written before source_mod_time existed carry a zero time
	// and never match, so they take the slow path once and then fill it in.
	observations := map[string]recentlyWrittenSample{}
	unreadable := map[string]string{}
	archiveHandler, _ := h.(archiveFailureHandler)
	qh, hasQuarantine := h.(datasource.QuarantineStreamHandler)
	known, err := outcomes.KnownStates(ctx, selection)
	if err != nil {
		return nil, err
	}
	for _, state := range known {
		if !full && (hasQuarantine || archiveHandler != nil) && state.Status == "failed" && state.Reason == archiveFailureReason(state.Path) {
			unreadable[state.Path] = state.SourceVersion
		}
		if state.SyncedVersion != "" {
			files[state.Path] = state.SyncedVersion
			if state.SourceSize > 0 && !state.SourceModTime.IsZero() && state.Status == "indexed" {
				observations[state.Path] = recentlyWrittenSample{
					size: state.SourceSize, modTime: state.SourceModTime,
				}
			}
		}
		if state.Status == "processing" && state.SourceVersion != "" {
			current, err := outcomes.IsCurrent(ctx, "local:"+s.RootID+":"+state.Path, state.SourceVersion)
			if err != nil {
				return nil, err
			}
			if current {
				files[state.Path] = state.SourceVersion
			}
		}
	}
	cursor := &types.SyncCursor{ConnectorCursor: map[string]interface{}{"selection": selection, "files": files}}
	if old != nil && oldSelection == selection {
		if dr, ok := old.ConnectorCursor["deletion_review"]; ok && dr != nil {
			cursor.ConnectorCursor["deletion_review"] = dr
		}
	}
	types.SetLocalQuarantine(cursor, quarantine)
	seen := map[string]bool{}
	complete := true
	var stateMu sync.Mutex
	record := func(p, status, reason string, size int64, version string, previous bool) error {
		stateMu.Lock()
		synced := files[p]
		stateMu.Unlock()
		if status == "indexed" {
			synced = version
		}
		if status == "removed" {
			synced = ""
		}
		return outcomes.RecordState(
			ctx,
			types.LocalSourceFileState{
				Selection:     selection,
				Path:          p,
				Status:        status,
				Reason:        reason,
				SourceSize:    size,
				SourceVersion: version,
				SyncedVersion: synced,
				HasPrevious:   previous,
			},
		)
	}
	// recordObserved is the variant that also stores the file's own modification
	// time. Only the indexed path needs it: that is what the next pass compares
	// against to skip a file without reading it.
	recordObserved := func(p string, modTime time.Time, size int64, version string) error {
		return outcomes.RecordState(
			ctx,
			types.LocalSourceFileState{
				Selection:     selection,
				Path:          p,
				Status:        "indexed",
				SourceSize:    size,
				SourceVersion: version,
				SourceModTime: modTime,
				SyncedVersion: version,
				HasPrevious:   true,
			},
		)
	}
	// Persist periodically rather than rewriting the complete manifest for each
	// file. Replays after interruption are idempotent and check the indexed row.
	pending := 0
	lastCheckpoint := time.Now()
	checkpoint := func(force bool) error {
		stateMu.Lock()
		if !force {
			pending++
			if pending < 20 && time.Since(lastCheckpoint) < 30*time.Second {
				stateMu.Unlock()
				return nil
			}
		}
		boundQuarantineLocked(quarantine, types.MaxLocalQuarantineEntries)
		filesCopy := make(map[string]string, len(files))
		for k, v := range files {
			filesCopy[k] = v
		}
		quarantineCopy := make(map[string]types.LocalFileQuarantineEntry, len(quarantine))
		for k, v := range quarantine {
			quarantineCopy[k] = v
		}
		deletionReviewCopy := cursor.ConnectorCursor["deletion_review"]
		pending = 0
		lastCheckpoint = time.Now()
		stateMu.Unlock()
		snap := &types.SyncCursor{ConnectorCursor: map[string]interface{}{"selection": selection, "files": filesCopy}}
		if deletionReviewCopy != nil {
			snap.ConnectorCursor["deletion_review"] = deletionReviewCopy
		}
		types.SetLocalQuarantine(snap, quarantineCopy)
		return h.Checkpoint(ctx, snap)
	}
	failedWithVersion := func(p, code, message, sourceVersion string, size int64, trackQuarantine bool) error {
		stateMu.Lock()
		complete = false
		hasPrev := files[p] != ""
		if trackQuarantine && p != "" && sourceVersion != "" {
			recordQuarantineFailureLocked(quarantine, p, sourceVersion, code, quarantineClock())
		}
		stateMu.Unlock()
		_, _, err := outcomes.EmitWithOutcome(ctx, types.FetchedItem{
			ExternalID: "local:" + s.RootID + ":" + p, Title: p,
			Metadata: map[string]string{
				"error":                   message,
				"error_reason_code":       code,
				"error_reason":            message,
				"error_reason_code_value": fmt.Sprint(utils.GetMaxFileSizeMB()),
			},
		})
		if err != nil || p == "" {
			return err
		}
		return record(p, "failed", code, size, sourceVersion, hasPrev)
	}
	failed := func(p, code, message string) error {
		return failedWithVersion(p, code, message, "", 0, false)
	}
	concurrency := localFolderSyncConcurrency()
	var (
		ingestWG  sync.WaitGroup
		ingestSem chan struct{}
		errMu     sync.Mutex
		firstErr  error
	)
	if concurrency > 1 {
		ingestSem = make(chan struct{}, concurrency)
	}
	setFirstErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}
	getFirstErr := func() error {
		errMu.Lock()
		defer errMu.Unlock()
		return firstErr
	}
	processStaged := func(
		p string, size int64, modTime time.Time, version string, tmp *os.File, stageName string, item types.FetchedItem,
	) error {
		defer func() {
			_ = tmp.Close()
			_ = os.Remove(stageName)
		}()
		stateMu.Lock()
		hasPrev := files[p] != ""
		stateMu.Unlock()
		if err := record(p, "processing", "", size, version, hasPrev); err != nil {
			return err
		}
		accepted, reason, emitErr := outcomes.EmitWithOutcome(ctx, item)
		if emitErr != nil {
			return emitErr
		}
		if accepted {
			if err := recordObserved(p, storedModTime(modTime), size, version); err != nil {
				return err
			}
			stateMu.Lock()
			files[p] = version
			delete(quarantine, p)
			stateMu.Unlock()
			return checkpoint(false)
		}
		if reason == "" {
			reason = "ingest_failed"
		}
		stateMu.Lock()
		complete = false
		recordQuarantineFailureLocked(quarantine, p, version, reason, quarantineClock())
		stateMu.Unlock()
		return record(p, "failed", reason, size, version, hasPrev)
	}
	// Files copied into the watched folder while the walk runs can be read
	// half-written: the in-read size/mtime comparison below only proves the
	// bytes did not change while they were being read, not that the writer had
	// finished. Take one observation of every recently modified file first, pause
	// once, and read only the files whose size and mtime stayed put.
	//
	// The pre-pass walks the same (already-descended) directory handle with the
	// same prefix the document walk uses, so its paths match the reported paths.
	// Re-sampling goes through top, the undescended root, because candidate keys
	// are relative to it (the same rule sourcePathMissing follows).
	recent, err := recentlyWrittenCandidates(ctx, root, s.Directory, cfg, recentWriteClock())
	if err != nil {
		return nil, err
	}
	unstable := map[string]bool{}
	if len(recent) > 0 {
		// One settle window per pass, not per file: a folder of old files does not
		// wait at all, and thousands of recent files still cost one pause. A file
		// that changed here is recorded as failed and retried next pass.
		unstable, err = unstableRecentlyWrittenFiles(ctx, top, recent, stabilitySettleDelay)
		if err != nil {
			return nil, err
		}
	}
	var walk func(*os.Root, string) error
	walk = func(dir *os.Root, prefix string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		dh, err := dir.Open(".")
		if err != nil {
			return errors.New("source directory read failed")
		}
		entries, err := dh.ReadDir(-1)
		_ = dh.Close()
		if err != nil {
			return errors.New("source directory read failed")
		}
	nextEntry:
		for _, entry := range entries {
			p := path.Join(prefix, entry.Name())
			if snapshot.Excluded(p, snapshot.Excludes(cfg)) {
				continue
			}
			officeLock := strings.HasPrefix(entry.Name(), "~$") && snapshot.DocumentPath(p)
			before, err := dir.Lstat(entry.Name())
			if errors.Is(err, os.ErrNotExist) {
				// Office can remove its lock between listing and opening a document.
				// A disappearing source entry, however, makes deletion unsafe this run.
				seen[p] = true
				if !officeLock || !entry.Type().IsRegular() {
					if err := failed(p, "local_changed", "source entry disappeared during scan"); err != nil {
						return err
					}
				}
				continue
			}
			if err != nil {
				return errors.New("source changed during scan")
			}
			if before.Mode()&os.ModeSymlink != 0 || (!before.IsDir() && !before.Mode().IsRegular()) {
				// An inaccessible replacement of a formerly indexed file is not a
				// confirmed deletion, and a symlink subtree is never traversed.
				seen[p] = true
				statVersion := preHashSourceVersion(before.Size(), before.ModTime())
				if hasQuarantine {
					stateMu.Lock()
					qEntry, qOK := checkQuarantineEntryLocked(quarantine, p, statVersion)
					hasPrev := files[p] != ""
					stateMu.Unlock()
					if qOK && shouldSkipQuarantined(qh, qEntry, quarantineClock()) {
						if err := qh.RecordQuarantinedItem(ctx, p, qEntry.Reason, qEntry.Quarantined); err != nil {
							return err
						}
						if err := record(p, "failed", qEntry.Reason, before.Size(), statVersion, hasPrev); err != nil {
							return err
						}
						continue
					}
				}
				if err := failedWithVersion(
					p, "local_unsafe_file",
					"symbolic links and special files are not read; deletion reconciliation was skipped",
					statVersion, before.Size(), true,
				); err != nil {
					return err
				}
				continue
			}
			if before.IsDir() {
				child, err := descend(dir, entry.Name())
				if err != nil {
					return err
				}
				err = walk(child, p)
				_ = child.Close()
				if err != nil {
					return err
				}
				continue
			}
			seen[p] = true
			// Each path is walked once, but workers can publish other paths to
			// the same map while we inspect this file. Snapshot before any
			// fast path, then release the lock before I/O and callbacks.
			stateMu.Lock()
			knownVersion := files[p]
			stateMu.Unlock()
			if officeLock {
				stateMu.Lock()
				delete(quarantine, p)
				stateMu.Unlock()
				if err := record(p, "ignored", "office_lock_file", before.Size(), "", knownVersion != ""); err != nil {
					return err
				}
				continue
			}
			if !snapshot.DocumentPath(p) {
				// Unsupported files are intentionally ignored, rather than breaking
				// an otherwise complete scan. A previous entry at this exact path
				// remains present in seen and cannot be inferred as deleted.
				stateMu.Lock()
				delete(quarantine, p)
				stateMu.Unlock()
				if err := h.Emit(ctx, types.FetchedItem{
					Title: p, Metadata: map[string]string{"local_unsupported": "true"},
				}); err != nil {
					return err
				}
				if err := record(p, "ignored", "unsupported_file_type", before.Size(), "", knownVersion != ""); err != nil {
					return err
				}
				continue
			}
			statVersion := preHashSourceVersion(before.Size(), before.ModTime())
			if unstable[p] {
				// The second sample after the settle pause differed: a writer was
				// still active, so this pass skips the file instead of uploading a
				// partial copy. It stays eligible for the next pass.
				if err := failedWithVersion(
					p, "local_changed", "source document was still being written; it will be retried",
					statVersion, before.Size(), true,
				); err != nil {
					return err
				}
				continue
			}
			if hasQuarantine {
				stateMu.Lock()
				qEntry, qOK := quarantine[p]
				preHashEntry := qOK && strings.HasPrefix(qEntry.SourceVersion, "stat:")
				if preHashEntry && qEntry.SourceVersion != statVersion {
					delete(quarantine, p)
					qOK = false
					preHashEntry = false
				}
				stateMu.Unlock()
				if preHashEntry && shouldSkipQuarantined(qh, qEntry, quarantineClock()) {
					if err := qh.RecordQuarantinedItem(ctx, p, qEntry.Reason, qEntry.Quarantined); err != nil {
						return err
					}
					if err := record(p, "failed", qEntry.Reason, before.Size(), statVersion, knownVersion != ""); err != nil {
						return err
					}
					continue
				}
			}
			// Fast path: size and modification time still match what the last
			// successful observation recorded, so the bytes cannot have changed
			// without a touch. Skipping here avoids hashing every unchanged file
			// on every pass, which is what made a five-gigabyte folder take hours
			// per round. Anything that does not match is hashed as before, so a
			// modified file is still detected; the settlement sample above has
			// already ruled out a write in progress.
			//
			// A same-size rewrite would only slip through if the filesystem also
			// kept the modification time unchanged. Every filesystem this runs on
			// updates mtime to at least the second, and the settle sample above
			// compares the same values, so that case is already outside what this
			// walk can observe. The stored size and mtime stay the authority: a
			// mismatch always re-reads.
			if !full {
				if prev, ok := observations[p]; ok &&
					prev.size == before.Size() && sameModTime(prev.modTime, before.ModTime()) &&
					knownVersion != "" {
					stateMu.Lock()
					delete(quarantine, p)
					stateMu.Unlock()
					if err := h.Emit(ctx, types.FetchedItem{
						Title: p, Metadata: map[string]string{"local_unchanged": "true"},
					}); err != nil {
						return err
					}
					// Keep the stored version and the observation timestamp: the
					// file did not change, so the fast path stays valid next pass.
					if err := recordObserved(p, storedModTime(before.ModTime()), before.Size(), knownVersion); err != nil {
						return err
					}
					continue
				}
			}
			if before.Size() <= 0 || before.Size() > utils.GetMaxFileSize() {
				message := fmt.Sprintf(
					"source document is empty or exceeds the configured %d MiB limit", utils.GetMaxFileSizeMB(),
				)
				if err := failedWithVersion(p, "local_size", message, statVersion, before.Size(), true); err != nil {
					return err
				}
				continue
			}
			if err := getFirstErr(); err != nil {
				return err
			}
			// Retry transient concurrent writes (e.g. external drive-sync tools
			// updating files in place) briefly before recording local_changed.
			var (
				version   string
				tmp       *os.File
				stageName string
				unchanged bool
				failCode  string
				failMsg   string
			)
			for attempt := 0; attempt <= len(localChangeRetryDelays); attempt++ {
				if attempt > 0 {
					if err := sleepWithContext(ctx, localChangeRetryDelays[attempt-1]); err != nil {
						return err
					}
					reStat, reErr := dir.Lstat(entry.Name())
					if reErr != nil {
						failCode, failMsg = "local_changed", "source entry disappeared during scan"
						break
					}
					if reStat.Mode()&os.ModeSymlink != 0 || !reStat.Mode().IsRegular() {
						failCode = "local_unsafe_file"
						failMsg = "symbolic links and special files are not read; deletion reconciliation was skipped"
						break
					}
					if reStat.Size() <= 0 || reStat.Size() > utils.GetMaxFileSize() {
						failCode = "local_size"
						failMsg = fmt.Sprintf(
							"source document is empty or exceeds the configured %d MiB limit", utils.GetMaxFileSizeMB(),
						)
						break
					}
					before = reStat
				}
				failCode, failMsg = "", ""
				f, openErr := dir.Open(entry.Name())
				if openErr != nil {
					failCode, failMsg = "local_read", "source document could not be read"
					break
				}
				actual, statErr := f.Stat()
				if statErr != nil || !os.SameFile(before, actual) {
					_ = f.Close()
					failCode, failMsg = "local_changed", "source document changed during scan"
					continue
				}
				digest := sha256.New()
				n, readErr := io.Copy(
					digest, io.LimitReader(&contextReader{ctx: ctx, reader: f}, utils.GetMaxFileSize()+1),
				)
				after, statErr := f.Stat()
				if readErr != nil || statErr != nil || n != before.Size() || !before.ModTime().Equal(after.ModTime()) {
					_ = f.Close()
					if err := ctx.Err(); err != nil {
						return err
					}
					failCode, failMsg = "local_changed", "source document changed or could not be read"
					continue
				}
				version = hex.EncodeToString(digest.Sum(nil))
				if !full && knownVersion == version {
					current, err := outcomes.IsCurrent(ctx, "local:"+s.RootID+":"+p, version)
					if err != nil {
						_ = f.Close()
						return err
					}
					if current {
						_ = f.Close()
						unchanged = true
						break
					}
				}
				// A recent write can have the same size and mtime as the failed
				// observation. Only reuse the failure after verifying every byte.
				if hasQuarantine {
					stateMu.Lock()
					qEntry, qOK := checkQuarantineEntryLocked(quarantine, p, version)
					if !qOK && unreadable[p] == version && qh.IsScheduledSync() && !qh.IsForceFullSync() {
						now := quarantineClock()
						qEntry = types.LocalFileQuarantineEntry{
							Path:          p,
							SourceVersion: version,
							Reason:        archiveFailureReason(p),
							FailCount:     types.MaxLocalFileRetryBeforeQuarantine,
							FirstFailedAt: now,
							LastFailedAt:  now,
							Quarantined:   true,
						}
						quarantine[p] = qEntry
						qOK = true
					}
					stateMu.Unlock()
					if qOK && shouldSkipQuarantined(qh, qEntry, quarantineClock()) {
						_ = f.Close()
						if err := qh.RecordQuarantinedItem(ctx, p, qEntry.Reason, qEntry.Quarantined); err != nil {
							return err
						}
						if err := record(p, "failed", qEntry.Reason, before.Size(), version, knownVersion != ""); err != nil {
							return err
						}
						continue nextEntry
					}
				} else if archiveHandler != nil && unreadable[p] == version {
					retain, err := archiveHandler.RetainArchiveFailure(ctx, p)
					if err != nil {
						_ = f.Close()
						return err
					}
					if retain {
						_ = f.Close()
						stateMu.Lock()
						complete = false
						stateMu.Unlock()
						if err := record(p, "failed", CorruptArchive, n, version, knownVersion != ""); err != nil {
							return err
						}
						continue nextEntry
					}
				}
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					_ = f.Close()
					failCode, failMsg = "local_read", "source document could not be reread"
					break
				}
				// The private temporary copy pins the bytes to the hash even if the
				// source changes while the downstream parser creates its upload.
				staged, createErr := os.CreateTemp("", "octo-local-document-*")
				if createErr != nil {
					_ = f.Close()
					return errors.New("cannot stage source document")
				}
				stagedPath := staged.Name()
				// On Linux an unlinked open file remains readable through its file
				// descriptor and is reclaimed automatically if the process crashes.
				// Platforms that cannot unlink an open file use the later cleanup.
				_ = os.Remove(stagedPath)
				stageHash := sha256.New()
				n, readErr = io.Copy(
					io.MultiWriter(staged, stageHash),
					io.LimitReader(&contextReader{ctx: ctx, reader: f}, utils.GetMaxFileSize()+1),
				)
				after, statErr = f.Stat()
				_ = f.Close()
				if readErr != nil || statErr != nil || n != before.Size() ||
					!before.ModTime().Equal(after.ModTime()) ||
					hex.EncodeToString(stageHash.Sum(nil)) != version {
					_ = staged.Close()
					_ = os.Remove(stagedPath)
					if err := ctx.Err(); err != nil {
						return err
					}
					failCode, failMsg = "local_changed", "source document changed during staging"
					continue
				}
				if _, err := staged.Seek(0, io.SeekStart); err != nil {
					_ = staged.Close()
					_ = os.Remove(stagedPath)
					return err
				}
				tmp, stageName = staged, stagedPath
				break
			}
			if unchanged {
				stateMu.Lock()
				delete(quarantine, p)
				stateMu.Unlock()
				if err := h.Emit(ctx, types.FetchedItem{
					Title: p, Metadata: map[string]string{"local_unchanged": "true"},
				}); err != nil {
					return err
				}
				// Record the observation through the variant that also stores the
				// file's own modification time. Without it the next pass has nothing
				// to compare against, so every round keeps reading and hashing the
				// whole file -- the cost this fast path exists to avoid.
				if err := recordObserved(p, storedModTime(before.ModTime()), before.Size(), version); err != nil {
					return err
				}
				continue
			}
			if failCode != "" {
				failVersion := preHashSourceVersion(before.Size(), before.ModTime())
				if err := failedWithVersion(p, failCode, failMsg, failVersion, before.Size(), true); err != nil {
					return err
				}
				continue
			}
			item := types.FetchedItem{
				ExternalID: "local:" + s.RootID + ":" + p, FileName: path.Join(s.RootID, p), Title: p,
				ContentStream: tmp, SourceResourceID: s.RootID,
				Metadata: map[string]string{
					"channel":        Type,
					"source_type":    Type,
					"source_version": version,
					"source_path":    p,
				},
			}
			if concurrency <= 1 {
				if err := processStaged(p, before.Size(), before.ModTime(), version, tmp, stageName, item); err != nil {
					return err
				}
				continue
			}
			select {
			case ingestSem <- struct{}{}:
			case <-ctx.Done():
				_ = tmp.Close()
				_ = os.Remove(stageName)
				return ctx.Err()
			}
			if err := getFirstErr(); err != nil {
				<-ingestSem
				_ = tmp.Close()
				_ = os.Remove(stageName)
				return err
			}
			filePath, fileSize, fileModTime, fileVersion := p, before.Size(), before.ModTime(), version
			stagedFile, stagedName, stagedItem := tmp, stageName, item
			ingestWG.Add(1)
			go func() {
				defer ingestWG.Done()
				defer func() { <-ingestSem }()
				if err := processStaged(
					filePath, fileSize, fileModTime, fileVersion, stagedFile, stagedName, stagedItem,
				); err != nil {
					setFirstErr(err)
				}
			}()
		}
		return nil
	}
	walkErr := walk(root, s.Directory)
	ingestWG.Wait()
	if walkErr != nil {
		return nil, walkErr
	}
	if err := getFirstErr(); err != nil {
		return nil, err
	}
	// Never infer deletion from an incomplete or partially failed scan.
	if complete {
		missing := []string{}
		for p := range files {
			if !seen[p] {
				missing = append(missing, p)
			}
		}
		if outcomes.DeletionsEnabled() {
			for _, p := range missing {
				absent, verifyErr := sourcePathMissing(top, p)
				if verifyErr != nil || !absent {
					if err := failed(
						p, "local_changed", "source changed after scanning; deletion reconciliation was skipped",
					); err != nil {
						return nil, err
					}
					break
				}
			}
		}
		// An empty/disconnected mount can look like a successful scan. Do not
		// allow that observation, or an unexpectedly large disappearance, to
		// immediately erase indexed data even when deletion sync is enabled.
		approval := ""
		if cfg.SyncSource != nil {
			approval = cfg.SyncSource.ApprovedDeletionDigest
		}
		massDisappearance := len(missing) == len(files) || (len(missing) >= 20 && len(missing)*2 >= len(files))
		if complete && outcomes.DeletionsEnabled() && len(missing) > 0 && (massDisappearance || approval != "") {
			review := deletionReview(selection, files, missing)
			approved := approval != "" && approval == review.Digest
			if !approved {
				stateMu.Lock()
				cursor.ConnectorCursor["deletion_review"] = review
				stateMu.Unlock()
				for _, p := range missing {
					if err := record(p, "pending_delete", "local_deletion_guard", 0, files[p], true); err != nil {
						return nil, err
					}
				}
				message := fmt.Sprintf(
					"%d previously indexed files are missing; deletion reconciliation requires review", len(missing),
				)
				if err := failed("", "local_deletion_guard", message); err != nil {
					return nil, err
				}
			} else {
				stateMu.Lock()
				delete(cursor.ConnectorCursor, "deletion_review")
				stateMu.Unlock()
			}
		} else if complete {
			stateMu.Lock()
			delete(cursor.ConnectorCursor, "deletion_review")
			stateMu.Unlock()
		}
	}
	if complete {
		for p := range files {
			if seen[p] {
				continue
			}
			if outcomes.DeletionsEnabled() {
				absent, verifyErr := sourcePathMissing(top, p)
				if verifyErr != nil || !absent {
					if err := failed(
						p, "local_changed", "source changed before deletion; remaining deletions were skipped",
					); err != nil {
						return nil, err
					}
					break
				}
			}
			accepted, _, err := outcomes.EmitWithOutcome(
				ctx,
				types.FetchedItem{ExternalID: "local:" + s.RootID + ":" + p, Title: p, IsDeleted: true},
			)
			if err != nil {
				return nil, err
			}
			if accepted {
				if err := record(p, "removed", "", 0, files[p], true); err != nil {
					return nil, err
				}
				delete(files, p)
				if err := checkpoint(false); err != nil {
					return nil, err
				}
			} else if !outcomes.DeletionsEnabled() {
				if err := record(p, "missing_retained", "", 0, files[p], true); err != nil {
					return nil, err
				}
			} else {
				if err := record(p, "failed", "deletion_failed", 0, files[p], true); err != nil {
					return nil, err
				}
			}
		}
	}
	if complete {
		for _, state := range known {
			if !seen[state.Path] && files[state.Path] == "" && state.Status != "removed" {
				if err := record(state.Path, "removed", "", 0, "", state.SyncedVersion != ""); err != nil {
					return nil, err
				}
			}
		}
	}
	stateMu.Lock()
	pruneQuarantineLocked(quarantine, seen, types.MaxLocalQuarantineEntries)
	types.SetLocalQuarantine(cursor, quarantine)
	stateMu.Unlock()
	if err := checkpoint(true); err != nil {
		return nil, err
	}
	return cursor, nil
}

// sourcePathMissing fails closed if any path component is a symlink, changes
// identity, is inaccessible, or is replaced with a non-directory. Only a
// genuine not-found result permits source-side deletion reconciliation.
func sourcePathMissing(root *os.Root, relative string) (bool, error) {
	if !snapshot.SafePath(relative) {
		return false, errors.New("invalid source path")
	}
	current, err := root.OpenRoot(".")
	if err != nil {
		return false, err
	}
	defer func() { _ = current.Close() }()
	parts := strings.Split(relative, "/")
	for index, part := range parts {
		before, err := current.Lstat(part)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if before.Mode()&os.ModeSymlink != 0 {
			return false, nil
		}
		if index == len(parts)-1 {
			return false, nil
		}
		if !before.IsDir() {
			return false, nil
		}
		next, err := current.OpenRoot(part)
		if err != nil {
			return false, err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			_ = next.Close()
			return false, errors.New("source directory changed")
		}
		_ = current.Close()
		current = next
	}
	return false, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
