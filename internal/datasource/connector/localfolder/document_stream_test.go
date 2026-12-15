package localfolder

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource/snapshot"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type localStreamRecorder struct {
	mu             sync.Mutex
	items          []types.FetchedItem
	checkpoints    []*types.SyncCursor
	allowDeletions bool
	failTitle      string
	missingCurrent bool
	states         []types.LocalSourceFileState
	known          []types.LocalSourceFileState
	afterEmit      func(types.FetchedItem)
}

func TestDocumentStreamAcceptsAnydocFormats(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	for _, ext := range []string{"docm", "odp", "ods", "odt", "pptm", "rtf", "xlsm"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, "example."+ext), []byte("fixture"), 0o600))
	}
	h := &localStreamRecorder{}
	cursor, err := connector.FetchStream(ctx, cfg, nil, h)
	require.NoError(t, err)
	versions := cursor.ConnectorCursor["files"].(map[string]string)
	for _, ext := range []string{"docm", "odp", "ods", "odt", "pptm", "rtf", "xlsm"} {
		require.Contains(t, versions, "example."+ext)
	}
}

func (h *localStreamRecorder) Emit(ctx context.Context, item types.FetchedItem) error {
	if item.Metadata["local_unchanged"] == "true" {
		h.mu.Lock()
		h.items = append(h.items, item)
		h.mu.Unlock()
		return nil
	}
	_, _, err := h.EmitWithOutcome(ctx, item)
	return err
}

func (h *localStreamRecorder) IsCurrent(context.Context, string, string) (bool, error) {
	return !h.missingCurrent, nil
}
func (h *localStreamRecorder) DeletionsEnabled() bool { return h.allowDeletions }
func (h *localStreamRecorder) RecordState(_ context.Context, state types.LocalSourceFileState) error {
	h.mu.Lock()
	h.states = append(h.states, state)
	h.mu.Unlock()
	return nil
}

func (h *localStreamRecorder) KnownStates(context.Context, string) ([]types.LocalSourceFileState, error) {
	return h.known, nil
}

// emittedDocuments returns the items that represented a document, excluding the
// skip marker and unsupported-file notices.
func (h *localStreamRecorder) emittedDocuments() []types.FetchedItem {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []types.FetchedItem
	for _, item := range h.items {
		if item.Metadata["local_unchanged"] == "true" || item.Metadata["local_unsupported"] == "true" {
			continue
		}
		out = append(out, item)
	}
	return out
}

func TestDocumentStreamReportsUnsupportedAndRepairsMissingIndexedEntry(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	require.NoError(t, os.WriteFile(filepath.Join(root, "guide.mhtml"), []byte("synthetic"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "archive.zip"), []byte("ignored"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "~$draft.pptx"), []byte("lock file"), 0o600))
	first := &localStreamRecorder{}
	cursor, err := connector.FetchStream(ctx, cfg, nil, first)
	require.NoError(t, err)
	require.Len(t, first.items, 2)
	versions := cursor.ConnectorCursor["files"].(map[string]string)
	require.Contains(t, versions, "guide.mhtml")
	require.NotContains(t, versions, "archive.zip")
	require.NotContains(t, versions, "~$draft.pptx")
	require.True(t, slices.ContainsFunc(first.states, func(state types.LocalSourceFileState) bool {
		return state.Path == "~$draft.pptx" && state.Status == "ignored" && state.Reason == "office_lock_file"
	}))
	for _, state := range first.states {
		if state.Path == "archive.zip" {
			require.Equal(t, "ignored", state.Status)
		}
	}
	second := &localStreamRecorder{missingCurrent: true}
	_, err = connector.FetchStream(ctx, cfg, cursor, second)
	require.NoError(t, err)
	for _, item := range second.items {
		if item.Title == "guide.mhtml" {
			require.NotEqual(t, "true", item.Metadata["local_unchanged"])
			return
		}
	}
	t.Fatal("missing indexed document was not retried")
}

func (h *localStreamRecorder) EmitWithOutcome(_ context.Context, item types.FetchedItem) (bool, string, error) {
	if item.ContentStream != nil {
		_, err := io.Copy(io.Discard, item.ContentStream)
		if err != nil {
			return false, "", err
		}
		item.ContentStream = nil
	}
	h.mu.Lock()
	h.items = append(h.items, item)
	h.mu.Unlock()
	if h.afterEmit != nil {
		h.afterEmit(item)
	}
	if item.IsDeleted {
		return h.allowDeletions, "", nil
	}
	if item.Metadata["error"] != "" || item.Title == h.failTitle {
		return false, "vector_index_failed", nil
	}
	return true, "", nil
}

func TestDocumentStreamContinuesWhenListedEntryDisappears(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	oldFile := filepath.Join(root, "previous.pdf")
	require.NoError(t, os.WriteFile(oldFile, []byte("old"), 0o600))
	previous, err := connector.FetchStream(ctx, cfg, nil, &localStreamRecorder{})
	require.NoError(t, err)
	require.NoError(t, os.Remove(oldFile))
	for _, name := range []string{"a.pdf", "b.pdf", "c.pdf"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(name), 0o600))
	}
	dir, err := os.Open(root)
	require.NoError(t, err)
	entries, err := dir.ReadDir(-1)
	require.NoError(t, err)
	require.NoError(t, dir.Close())
	require.Len(t, entries, 3)
	first, disappearing, last := entries[0].Name(), entries[1].Name(), entries[2].Name()
	h := &localStreamRecorder{allowDeletions: true, afterEmit: func(item types.FetchedItem) {
		if item.Title == first {
			require.NoError(t, os.Remove(filepath.Join(root, disappearing)))
		}
	}}
	cursor, err := connector.FetchStream(ctx, cfg, previous, h)
	require.NoError(t, err)
	versions := cursor.ConnectorCursor["files"].(map[string]string)
	require.Contains(t, versions, "previous.pdf")
	require.Contains(t, versions, last)
	require.NotContains(t, versions, disappearing)
	require.True(t, slices.ContainsFunc(h.states, func(state types.LocalSourceFileState) bool {
		return state.Path == disappearing && state.Status == "failed" && state.Reason == "local_changed"
	}))
	require.False(t, slices.ContainsFunc(h.items, func(item types.FetchedItem) bool { return item.IsDeleted }))
}

func (h *localStreamRecorder) Checkpoint(_ context.Context, cursor *types.SyncCursor) error {
	b, _ := json.Marshal(cursor)
	var snapshot types.SyncCursor
	if err := json.Unmarshal(b, &snapshot); err != nil {
		return err
	}
	h.mu.Lock()
	h.checkpoints = append(h.checkpoints, &snapshot)
	h.mu.Unlock()
	return nil
}

func sparseFile(t *testing.T, name string, size int64) {
	t.Helper()
	f, err := os.Create(name)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(size))
	require.NoError(t, f.Close())
}

func TestDocumentStreamContinuesPastOversizeAndSupportsMoreThan16MiB(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	t.Setenv("MAX_FILE_SIZE_MB", "20")
	require.NoError(t, os.WriteFile(filepath.Join(root, "small.pdf"), []byte("synthetic"), 0o600))
	sparseFile(t, filepath.Join(root, "large.pptx"), 16<<20+1)
	sparseFile(t, filepath.Join(root, "too-large.pptx"), 20<<20+1)
	h := &localStreamRecorder{}
	cursor, err := connector.FetchStream(ctx, cfg, nil, h)
	require.NoError(t, err)
	require.Len(t, h.items, 3)
	versions := cursor.ConnectorCursor["files"].(map[string]string)
	require.Contains(t, versions, "small.pdf")
	require.Contains(t, versions, "large.pptx")
	require.NotContains(t, versions, "too-large.pptx")
	for _, item := range h.items {
		if item.Title == "too-large.pptx" {
			require.Contains(t, item.Metadata["error"], "20 MiB")
		}
	}
	require.Len(t, h.checkpoints, 1)
}

func TestDocumentStreamPreservesDeletionBaselineUntilCompleteAndAllowed(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	t.Setenv("MAX_FILE_SIZE_MB", "1")
	oldPath := filepath.Join(root, "old.pdf")
	require.NoError(t, os.WriteFile(oldPath, []byte("old"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "keep.pdf"), []byte("keep"), 0o600))
	initial, err := connector.FetchStream(ctx, cfg, nil, &localStreamRecorder{})
	require.NoError(t, err)
	require.NoError(t, os.Remove(oldPath))
	sparseFile(t, filepath.Join(root, "bad.pptx"), 1<<20+1)
	partial := &localStreamRecorder{allowDeletions: true}
	afterPartial, err := connector.FetchStream(ctx, cfg, initial, partial)
	require.NoError(t, err)
	for _, item := range partial.items {
		require.False(t, item.IsDeleted)
	}
	require.Contains(t, afterPartial.ConnectorCursor["files"].(map[string]string), "old.pdf")
	require.NoError(t, os.Remove(filepath.Join(root, "bad.pptx")))
	blocked := &localStreamRecorder{}
	afterBlocked, err := connector.FetchStream(ctx, cfg, afterPartial, blocked)
	require.NoError(t, err)
	require.Len(t, blocked.items, 2)
	require.True(t, blocked.items[1].IsDeleted)
	require.Contains(t, afterBlocked.ConnectorCursor["files"].(map[string]string), "old.pdf")
	allowed := &localStreamRecorder{allowDeletions: true}
	afterAllowed, err := connector.FetchFullStream(ctx, cfg, afterBlocked, allowed)
	require.NoError(t, err)
	require.Len(t, allowed.items, 2)
	require.True(t, allowed.items[1].IsDeleted)
	require.NotContains(t, afterAllowed.ConnectorCursor["files"].(map[string]string), "old.pdf")
}

func TestDocumentStreamGuardsAgainstEmptyMountDeletion(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	file := filepath.Join(root, "original.pdf")
	require.NoError(t, os.WriteFile(file, []byte("original"), 0o600))
	initial, err := connector.FetchStream(ctx, cfg, nil, &localStreamRecorder{})
	require.NoError(t, err)
	require.NoError(t, os.Remove(file))
	h := &localStreamRecorder{allowDeletions: true}
	cursor, err := connector.FetchStream(ctx, cfg, initial, h)
	require.NoError(t, err)
	require.Contains(t, cursor.ConnectorCursor["files"].(map[string]string), "original.pdf")
	require.Len(t, h.items, 1)
	require.False(t, h.items[0].IsDeleted)
	require.Equal(t, "local_deletion_guard", h.items[0].Metadata["error_reason_code"])
	require.Len(t, h.states, 1)
	require.Equal(t, "pending_delete", h.states[0].Status)
	review, err := DeletionReviewFromCursor(cursor)
	require.NoError(t, err)
	require.Equal(t, []string{"original.pdf"}, review.Paths)
	cfg.SyncSource = &types.DataSourceSyncSource{ApprovedDeletionDigest: strings.Repeat("0", 64)}
	wrong := &localStreamRecorder{allowDeletions: true}
	_, err = connector.FetchStream(ctx, cfg, cursor, wrong)
	require.NoError(t, err)
	require.False(t, wrong.items[0].IsDeleted)
	cfg.SyncSource.ApprovedDeletionDigest = review.Digest
	approved := &localStreamRecorder{allowDeletions: true}
	final, err := connector.FetchStream(ctx, cfg, cursor, approved)
	require.NoError(t, err)
	require.True(t, approved.items[0].IsDeleted)
	require.Empty(t, final.ConnectorCursor["files"])
}

func TestDocumentStreamRecoversPublishedFileBeforeCheckpointAndClearsOldFailure(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	file := filepath.Join(root, "published.pdf")
	require.NoError(t, os.WriteFile(file, []byte("content"), 0o600))
	first := &localStreamRecorder{}
	_, err := connector.FetchStream(ctx, cfg, nil, first)
	require.NoError(t, err)
	require.NoError(t, os.Remove(file))
	retry := &localStreamRecorder{allowDeletions: true, known: first.states[len(first.states)-1:]}
	// A nil cursor simulates interruption after publication, before checkpoint.
	cursor, err := connector.FetchStream(ctx, cfg, nil, retry)
	require.NoError(t, err)
	require.Contains(t, cursor.ConnectorCursor["files"].(map[string]string), "published.pdf")
	require.Equal(t, "local_deletion_guard", retry.items[0].Metadata["error_reason_code"])
	processing := &localStreamRecorder{allowDeletions: true, known: first.states[:1]}
	cursor, err = connector.FetchStream(ctx, cfg, nil, processing)
	require.NoError(t, err)
	require.Contains(t, cursor.ConnectorCursor["files"].(map[string]string), "published.pdf")
	require.Equal(t, "local_deletion_guard", processing.items[0].Metadata["error_reason_code"])
	stale := &localStreamRecorder{known: []types.LocalSourceFileState{{Path: "old.zip", Status: "ignored"}}}
	_, err = connector.FetchStream(ctx, cfg, nil, stale)
	require.NoError(t, err)
	require.Len(t, stale.states, 1)
	require.Equal(t, "removed", stale.states[0].Status)
}

func TestSourceDeletionCheckRejectsReplacedPaths(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "folder", "present.pdf"), []byte("fixture"), 0o600))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	missing, err := sourcePathMissing(root, "folder/present.pdf")
	require.NoError(t, err)
	require.False(t, missing)
	missing, err = sourcePathMissing(root, "folder/missing.pdf")
	require.NoError(t, err)
	require.True(t, missing)
	if os.Symlink(t.TempDir(), filepath.Join(dir, "link")) == nil {
		missing, err = sourcePathMissing(root, "link/missing.pdf")
		require.NoError(t, err)
		require.False(t, missing)
	}
}

func TestDocumentStreamRetriesFailedChangedVersion(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	p := filepath.Join(root, "doc.pdf")
	require.NoError(t, os.WriteFile(p, []byte("old"), 0o600))
	old, err := connector.FetchStream(ctx, cfg, nil, &localStreamRecorder{})
	require.NoError(t, err)
	oldVersion := old.ConnectorCursor["files"].(map[string]string)["doc.pdf"]
	require.NoError(t, os.WriteFile(p, []byte("new content"), 0o600))
	failed := &localStreamRecorder{failTitle: "doc.pdf"}
	retained, err := connector.FetchStream(ctx, cfg, old, failed)
	require.NoError(t, err)
	require.Equal(t, oldVersion, retained.ConnectorCursor["files"].(map[string]string)["doc.pdf"])
	retry := &localStreamRecorder{}
	updated, err := connector.FetchStream(ctx, cfg, retained, retry)
	require.NoError(t, err)
	require.Len(t, retry.items, 1)
	require.NotEqual(t, oldVersion, updated.ConnectorCursor["files"].(map[string]string)["doc.pdf"])
	require.True(t, strings.HasPrefix(retry.items[0].ExternalID, "local:"))
}

type archiveFailureRecorder struct {
	*localStreamRecorder
	scheduled bool
	failed    []string
}

func (h *archiveFailureRecorder) RetainArchiveFailure(_ context.Context, p string) (bool, error) {
	if h.scheduled {
		h.failed = append(h.failed, p)
	}
	return h.scheduled, nil
}

func TestDocumentStreamCorruptArchiveRetries(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	name := "guide.pptx"
	p := filepath.Join(root, name)
	write := func(content string) {
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		stamp := time.Now().Add(-time.Hour)
		require.NoError(t, os.Chtimes(p, stamp, stamp))
	}
	write("damaged")
	first := &localStreamRecorder{failTitle: name}
	cursor, err := connector.FetchStream(ctx, cfg, nil, first)
	require.NoError(t, err)
	bad := first.states[len(first.states)-1]
	require.Equal(t, "failed", bad.Status)
	bad.Reason = archiveFailureReason(name)
	bad.SyncedVersion = "old"
	bad.HasPrevious = true
	missing := types.LocalSourceFileState{Path: "absent.pdf", Status: "indexed", SyncedVersion: "preserve"}
	for _, tc := range []struct {
		name                             string
		manual, full, transient, changed bool
	}{
		{name: "unchanged"},
		{name: "before PPTX recovery"},
		{name: "manual", manual: true},
		{name: "full", full: true},
		{name: "transient", transient: true},
		{name: "changed", changed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := bad
			if tc.name == "before PPTX recovery" {
				previous.Reason = CorruptArchive
			}
			if tc.transient {
				previous.Reason = "document_parse_failed"
			}
			if tc.changed {
				write("repaired")
			}
			h := &archiveFailureRecorder{localStreamRecorder: &localStreamRecorder{
				known: []types.LocalSourceFileState{previous, missing}, allowDeletions: true,
			}, scheduled: !tc.manual}
			run := connector.FetchStream
			if tc.full {
				run = connector.FetchFullStream
			}
			next, err := run(ctx, cfg, cursor, h)
			require.NoError(t, err)
			files := next.ConnectorCursor["files"].(map[string]string)
			if tc.name == "unchanged" {
				require.Equal(t, []string{name}, h.failed)
				require.Empty(t, h.items)
				require.Equal(t, "old", files[name])
				require.Equal(t, "preserve", files[missing.Path])
				require.Len(t, h.states, 1)
				retained := h.states[0]
				require.Equal(t, "failed", retained.Status)
				require.Equal(t, bad.SourceVersion, retained.SourceVersion)
				require.Equal(t, bad.SyncedVersion, retained.SyncedVersion)
				require.True(t, retained.HasPrevious)
				return
			}
			require.Empty(t, h.failed)
			require.NotEmpty(t, h.items)
			require.Equal(t, name, h.items[0].Title)
			require.NotEqual(t, "old", files[name])
		})
	}
}

func TestDocumentStreamConcurrentIngestBoundedAndRaceFree(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	t.Setenv("LOCAL_FOLDER_SYNC_CONCURRENCY", "3")

	names := []string{"d1.pdf", "d2.pdf", "d3.pdf", "d4.pdf", "d5.pdf", "d6.pdf"}
	for _, name := range names {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("payload-"+name), 0o600))
	}
	// Exercise the walker's ignored and unchanged paths while other files
	// finish indexing and publish their cursor entries.
	for _, name := range []string{"d2a.txt", "d3a.unsupported", "~$d4.docx"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("old"), 0o600))
	}
	info, err := os.Stat(filepath.Join(root, "d2a.txt"))
	require.NoError(t, err)

	var inFlight, maxInFlight atomic.Int32
	h := &localStreamRecorder{
		known: []types.LocalSourceFileState{{
			Selection: snapshot.Selection(cfg), Path: "d2a.txt", Status: "indexed",
			SourceSize: info.Size(), SourceModTime: info.ModTime(), SyncedVersion: "previous",
		}},
		afterEmit: func(item types.FetchedItem) {
			if item.Metadata["local_unsupported"] == "true" {
				return
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
			inFlight.Add(-1)
		},
	}

	cursor, err := connector.FetchStream(ctx, cfg, nil, h)
	require.NoError(t, err)
	versions := cursor.ConnectorCursor["files"].(map[string]string)
	for _, name := range names {
		require.Contains(t, versions, name)
	}
	require.Equal(t, "previous", versions["d2a.txt"])
	require.NotContains(t, versions, "d3a.unsupported")
	require.NotContains(t, versions, "~$d4.docx")
	require.GreaterOrEqual(t, maxInFlight.Load(), int32(2), "expected concurrent document ingestion")
	require.LessOrEqual(t, maxInFlight.Load(), int32(3), "concurrency must respect LOCAL_FOLDER_SYNC_CONCURRENCY")
}

// The walk must not read a file whose size and modification time still match
// the last indexed observation. Hashing every unchanged file is what made a
// multi-gigabyte folder take hours per round.
func TestDocumentStreamSkipsUnchangedFileWithoutReadingIt(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	path := filepath.Join(root, "unchanged.txt")
	require.NoError(t, os.WriteFile(path, []byte("stable body"), 0o600))
	info, err := os.Stat(path)
	require.NoError(t, err)
	selection := snapshot.Selection(cfg)

	// A stored observation that matches the file exactly, as the previous pass
	// would have written it.
	known := []types.LocalSourceFileState{{
		Selection: selection, Path: "unchanged.txt", Status: "indexed",
		SourceSize: info.Size(), SourceModTime: info.ModTime(), SyncedVersion: "stored-version",
	}}
	h := &localStreamRecorder{known: known}
	cursor, err := connector.FetchStream(ctx, cfg, nil, h)
	require.NoError(t, err)

	require.Empty(t, h.emittedDocuments(), "an unchanged file must not be re-emitted")
	for _, item := range h.items {
		require.Equal(t, "true", item.Metadata["local_unchanged"], "only the skip marker may appear")
	}
	versions := cursor.ConnectorCursor["files"].(map[string]string)
	require.Equal(t, "stored-version", versions["unchanged.txt"],
		"the stored version must survive the skip")
	last := h.states[len(h.states)-1]
	require.Equal(t, "indexed", last.Status)
	require.Equal(t, storedModTime(info.ModTime()), last.SourceModTime,
		"the observation keeps the file's own time at storage precision")
}

// A size or modification time that no longer matches must take the reading
// path, so a real edit is never missed.
func TestDocumentStreamReadsFileWhoseObservationIsStale(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	path := filepath.Join(root, "edited.txt")
	require.NoError(t, os.WriteFile(path, []byte("new body"), 0o600))
	info, err := os.Stat(path)
	require.NoError(t, err)
	selection := snapshot.Selection(cfg)

	cases := map[string]types.LocalSourceFileState{
		"older modification time": {
			Selection: selection, Path: "edited.txt", Status: "indexed",
			SourceSize: info.Size(), SourceModTime: info.ModTime().Add(-time.Hour), SyncedVersion: "stored-version",
		},
		"different size": {
			Selection: selection, Path: "edited.txt", Status: "indexed",
			SourceSize: info.Size() + 1, SourceModTime: info.ModTime(), SyncedVersion: "stored-version",
		},
		"no observation yet": {
			Selection: selection, Path: "edited.txt", Status: "indexed",
			SourceSize: info.Size(), SyncedVersion: "stored-version",
		},
	}
	for name, state := range cases {
		t.Run(name, func(t *testing.T) {
			h := &localStreamRecorder{known: []types.LocalSourceFileState{state}}
			_, err := connector.FetchStream(ctx, cfg, nil, h)
			require.NoError(t, err)
			require.NotEmpty(t, h.emittedDocuments(), "a stale observation must not skip the file")
		})
	}
}

// A rewrite that keeps the size but moves the modification time must be read
// again, because the stored observation no longer describes the file.
func TestDocumentStreamReadsSameSizeFileAfterRewrite(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	path := filepath.Join(root, "same-size.txt")
	require.NoError(t, os.WriteFile(path, []byte("first body"), 0o600))
	first, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("other body"), 0o600))
	later := first.ModTime().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(path, later, later))

	h := &localStreamRecorder{known: []types.LocalSourceFileState{{
		Selection: snapshot.Selection(cfg), Path: "same-size.txt", Status: "indexed",
		SourceSize: first.Size(), SourceModTime: first.ModTime(), SyncedVersion: "old",
	}}}
	_, err = connector.FetchStream(ctx, cfg, nil, h)
	require.NoError(t, err)
	require.NotEmpty(t, h.emittedDocuments(), "a rewritten file must be read again")
}

// The unchanged path must persist the file's own modification time, or the
// next pass has nothing to compare against and every round keeps hashing the
// whole file. This is the regression that made the fast path inert.
func TestDocumentStreamUnchangedPassRecordsTheModificationTime(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	path := filepath.Join(root, "steady.txt")
	require.NoError(t, os.WriteFile(path, []byte("steady body"), 0o600))
	info, err := os.Stat(path)
	require.NoError(t, err)

	// First pass: nothing known yet, so the file is read and indexed.
	first := &localStreamRecorder{}
	_, err = connector.FetchStream(ctx, cfg, nil, first)
	require.NoError(t, err)
	var indexed types.LocalSourceFileState
	for _, state := range first.states {
		if state.Path == "steady.txt" && state.Status == "indexed" {
			indexed = state
		}
	}
	require.Equal(t, storedModTime(info.ModTime()), indexed.SourceModTime,
		"the first pass must store the file's mtime at storage precision")

	// Second pass: the stored observation matches, so the file is skipped.
	second := &localStreamRecorder{known: []types.LocalSourceFileState{indexed}}
	_, err = connector.FetchStream(ctx, cfg, nil, second)
	require.NoError(t, err)
	require.Empty(t, second.emittedDocuments(), "the unchanged file must not be read again")
	for _, state := range second.states {
		if state.Path == "steady.txt" {
			require.Equal(t, storedModTime(info.ModTime()), state.SourceModTime,
				"the unchanged pass must keep the mtime, or the fast path goes inert")
		}
	}
}
