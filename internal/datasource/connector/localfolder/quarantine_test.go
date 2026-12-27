package localfolder

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type quarantinedItemCall struct {
	Path        string
	Reason      string
	Quarantined bool
}

type quarantineStreamRecorder struct {
	*localStreamRecorder
	scheduled       bool
	forceFull       bool
	quarantined     []quarantinedItemCall
	failReason      string
	onRecordQuarErr error
}

var (
	_ datasource.OutcomeStreamHandler    = (*quarantineStreamRecorder)(nil)
	_ datasource.QuarantineStreamHandler = (*quarantineStreamRecorder)(nil)
)

func (h *quarantineStreamRecorder) IsScheduledSync() bool { return h.scheduled }
func (h *quarantineStreamRecorder) IsForceFullSync() bool { return h.forceFull }

func (h *quarantineStreamRecorder) RecordQuarantinedItem(
	_ context.Context,
	itemPath, reason string,
	quarantined bool,
) error {
	if h.onRecordQuarErr != nil {
		return h.onRecordQuarErr
	}
	h.mu.Lock()
	h.quarantined = append(h.quarantined, quarantinedItemCall{
		Path:        itemPath,
		Reason:      reason,
		Quarantined: quarantined,
	})
	h.mu.Unlock()
	return nil
}

func (h *quarantineStreamRecorder) EmitWithOutcome(ctx context.Context, item types.FetchedItem) (bool, string, error) {
	accepted, reason, err := h.localStreamRecorder.EmitWithOutcome(ctx, item)
	if err != nil {
		return accepted, reason, err
	}
	if !accepted && h.failReason != "" && item.Metadata["error_reason_code"] == "" {
		return false, h.failReason, nil
	}
	return accepted, reason, nil
}

// latestStates mirrors RecordFileState upsert semantics (one row per path).
func (h *quarantineStreamRecorder) latestStates() []types.LocalSourceFileState {
	h.mu.Lock()
	defer h.mu.Unlock()
	byPath := make(map[string]types.LocalSourceFileState, len(h.states))
	for _, s := range h.states {
		byPath[s.Path] = s
	}
	out := make([]types.LocalSourceFileState, 0, len(byPath))
	for _, s := range byPath {
		out = append(out, s)
	}
	return out
}

func withFixedQuarantineClock(t *testing.T, initial time.Time) *time.Time {
	t.Helper()
	now := initial.UTC()
	prev := quarantineClock
	quarantineClock = func() time.Time { return now }
	t.Cleanup(func() { quarantineClock = prev })
	return &now
}

func TestQuarantineBackoffProgressionAndScheduledSkipping(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"

	now := withFixedQuarantineClock(t, time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	require.NoError(t, os.WriteFile(filepath.Join(root, "healthy.txt"), []byte("healthy"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "broken.pdf"), []byte("broken-v1"), 0o600))

	// Run 1 (t0): broken.pdf fails -> FailCount=1, NextRetryAt=t0+15m, Quarantined=false.
	h1 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "broken.pdf"},
		scheduled:           true,
		failReason:          "document_parse_failed",
	}
	cursor, err := connector.FetchStream(ctx, cfg, nil, h1)
	require.NoError(t, err)
	require.Empty(t, h1.quarantined)

	q1 := types.ParseLocalQuarantine(cursor)
	require.Len(t, q1, 1)
	entry1 := q1["broken.pdf"]
	require.Equal(t, 1, entry1.FailCount)
	require.False(t, entry1.Quarantined)
	require.Equal(t, "document_parse_failed", entry1.Reason)
	require.Equal(t, (*now).Add(15*time.Minute), entry1.NextRetryAt)

	// Run 2 (t0+5m, scheduled): in active backoff -> skipped via RecordQuarantinedItem without re-uploading.
	*now = (*now).Add(5 * time.Minute)
	h2 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "broken.pdf", known: h1.latestStates()},
		scheduled:           true,
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, h2)
	require.NoError(t, err)
	require.Empty(t, h2.emittedDocuments(), "backed-off file must not be re-emitted")
	require.Equal(t, []quarantinedItemCall{{
		Path: "broken.pdf", Reason: "document_parse_failed", Quarantined: false,
	}}, h2.quarantined)
	for _, item := range h2.items {
		require.NotEqual(t, "broken.pdf", item.Title, "must not emit local_unchanged or error item for backed-off file")
	}

	// Run 3 (t0+16m, scheduled): backoff elapsed -> retried -> fails -> FailCount=2, NextRetryAt=now+1h.
	*now = (*now).Add(11 * time.Minute)
	h3 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "broken.pdf", known: h2.latestStates()},
		scheduled:           true,
		failReason:          "document_parse_failed",
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, h3)
	require.NoError(t, err)
	require.Empty(t, h3.quarantined)
	require.Len(t, h3.emittedDocuments(), 1)
	require.Equal(t, "broken.pdf", h3.emittedDocuments()[0].Title)

	q3 := types.ParseLocalQuarantine(cursor)
	require.Equal(t, 2, q3["broken.pdf"].FailCount)
	require.False(t, q3["broken.pdf"].Quarantined)
	require.Equal(t, (*now).Add(1*time.Hour), q3["broken.pdf"].NextRetryAt)

	// Run 4 (t0+46m, scheduled): in 1h backoff -> skipped via RecordQuarantinedItem.
	*now = (*now).Add(30 * time.Minute)
	h4 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "broken.pdf", known: h3.latestStates()},
		scheduled:           true,
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, h4)
	require.NoError(t, err)
	require.Empty(t, h4.emittedDocuments())
	require.Equal(t, []quarantinedItemCall{{
		Path: "broken.pdf", Reason: "document_parse_failed", Quarantined: false,
	}}, h4.quarantined)

	// Run 5 (t0+1h17m, scheduled): 1h backoff elapsed -> 3rd failure -> Quarantined=true.
	*now = (*now).Add(31 * time.Minute)
	h5 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "broken.pdf", known: h4.latestStates()},
		scheduled:           true,
		failReason:          "document_parse_failed",
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, h5)
	require.NoError(t, err)
	q5 := types.ParseLocalQuarantine(cursor)
	require.Equal(t, 3, q5["broken.pdf"].FailCount)
	require.True(t, q5["broken.pdf"].Quarantined)
	require.True(t, q5["broken.pdf"].NextRetryAt.IsZero())

	// Run 6 (t0+24h, scheduled incremental AND scheduled SyncModeFull): stays quarantined, no re-upload.
	*now = (*now).Add(24 * time.Hour)
	for _, fullScheduled := range []bool{false, true} {
		h6 := &quarantineStreamRecorder{
			localStreamRecorder: &localStreamRecorder{failTitle: "broken.pdf", known: h5.latestStates()},
			scheduled:           true,
			forceFull:           fullScheduled,
		}
		var next *types.SyncCursor
		if fullScheduled {
			next, err = connector.FetchFullStream(ctx, cfg, cursor, h6)
		} else {
			next, err = connector.FetchStream(ctx, cfg, cursor, h6)
		}
		require.NoError(t, err)
		cursor = next
		if fullScheduled {
			docs := h6.emittedDocuments()
			require.Len(t, docs, 1)
			require.Equal(t, "healthy.txt", docs[0].Title)
		} else {
			require.Empty(t, h6.emittedDocuments())
		}
		require.Equal(t, []quarantinedItemCall{{
			Path: "broken.pdf", Reason: "document_parse_failed", Quarantined: true,
		}}, h6.quarantined)
	}
}

func TestQuarantinePreservesSeenAndAllowsDeletionReconciliationAndGuard(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	now := withFixedQuarantineClock(t, time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))

	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("keep_%02d.txt", i)
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(name), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "to_delete.txt"), []byte("del"), 0o600))

	// Initial healthy index of 21 files + broken file that was previously indexed at old version.
	require.NoError(t, os.WriteFile(filepath.Join(root, "broken.pdf"), []byte("healthy-old"), 0o600))
	base, err := connector.FetchStream(ctx, cfg, nil, &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{},
		scheduled:           true,
	})
	require.NoError(t, err)

	// Now overwrite broken.pdf with corrupt bytes and drive it into quarantine.
	require.NoError(t, os.WriteFile(filepath.Join(root, "broken.pdf"), []byte("corrupt-bytes"), 0o600))
	cursor := base
	for i := 0; i < 3; i++ {
		*now = (*now).Add(2 * time.Hour)
		hFail := &quarantineStreamRecorder{
			localStreamRecorder: &localStreamRecorder{failTitle: "broken.pdf"},
			scheduled:           true,
			failReason:          "document_parse_failed",
		}
		cursor, err = connector.FetchStream(ctx, cfg, cursor, hFail)
		require.NoError(t, err)
	}
	require.True(t, types.ParseLocalQuarantine(cursor)["broken.pdf"].Quarantined)

	// Delete to_delete.txt while broken.pdf is quarantined: complete must stay true,
	// so to_delete.txt is deleted and broken.pdf is preserved in seen & files.
	require.NoError(t, os.Remove(filepath.Join(root, "to_delete.txt")))
	hDel := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{allowDeletions: true},
		scheduled:           true,
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, hDel)
	require.NoError(t, err)
	require.Equal(t, []quarantinedItemCall{{
		Path: "broken.pdf", Reason: "document_parse_failed", Quarantined: true,
	}}, hDel.quarantined)
	require.True(t, slices.ContainsFunc(hDel.items, func(it types.FetchedItem) bool {
		return it.IsDeleted && it.Title == "to_delete.txt"
	}), "missing file must still be deleted while another file is quarantined")
	require.False(t, slices.ContainsFunc(hDel.items, func(it types.FetchedItem) bool {
		return it.IsDeleted && it.Title == "broken.pdf"
	}), "quarantined file must remain in seen and never be deleted")
	files := cursor.ConnectorCursor["files"].(map[string]string)
	require.NotContains(t, files, "to_delete.txt")
	require.Contains(t, files, "broken.pdf")

	// Mass disappearance (>=20 and >=50% missing): deletion_guard still fires cleanly even when broken.pdf is quarantined.
	expectedMissing := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("keep_%02d.txt", i)
		expectedMissing = append(expectedMissing, name)
		require.NoError(t, os.Remove(filepath.Join(root, name)))
	}
	hGuard := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{allowDeletions: true},
		scheduled:           true,
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, hGuard)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(hGuard.items, func(it types.FetchedItem) bool {
		return it.Metadata["error_reason_code"] == "local_deletion_guard"
	}), "quarantined file must not suppress local_deletion_guard")
	review, err := DeletionReviewFromCursor(cursor)
	require.NoError(t, err)
	require.ElementsMatch(t, expectedMissing, review.Paths)
}

func TestQuarantineDiskVersionInvalidationAndPreHashFailures(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	t.Setenv("MAX_FILE_SIZE_MB", "1")
	now := withFixedQuarantineClock(t, time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC))

	// Pre-hash failure: oversize file -> "stat:<size>:<mtime_ns>".
	oversizePath := filepath.Join(root, "oversize.pptx")
	sparseFile(t, oversizePath, 1<<20+1)

	var cursor *types.SyncCursor
	for i := 0; i < 3; i++ {
		*now = (*now).Add(2 * time.Hour)
		h := &quarantineStreamRecorder{
			localStreamRecorder: &localStreamRecorder{},
			scheduled:           true,
		}
		var err error
		cursor, err = connector.FetchStream(ctx, cfg, cursor, h)
		require.NoError(t, err)
	}
	entry := types.ParseLocalQuarantine(cursor)["oversize.pptx"]
	require.True(t, entry.Quarantined)
	require.Equal(t, "local_size", entry.Reason)
	require.Contains(t, entry.SourceVersion, "stat:")

	// Scheduled run skips oversize.pptx without Failed++.
	*now = (*now).Add(1 * time.Hour)
	hSkip := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{},
		scheduled:           true,
	}
	cursor, err := connector.FetchStream(ctx, cfg, cursor, hSkip)
	require.NoError(t, err)
	require.Empty(t, hSkip.items)
	require.Equal(t, []quarantinedItemCall{{
		Path: "oversize.pptx", Reason: "local_size", Quarantined: true,
	}}, hSkip.quarantined)

	// Replace with valid content -> stat version changes -> quarantine automatically cleared.
	require.NoError(t, os.WriteFile(oversizePath, []byte("fixed-small-content"), 0o600))
	hFixed := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{},
		scheduled:           true,
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, hFixed)
	require.NoError(t, err)
	require.Empty(t, hFixed.quarantined)
	require.Len(t, hFixed.emittedDocuments(), 1)
	require.Empty(t, types.ParseLocalQuarantine(cursor))
}

func TestQuarantineManualSyncForceFullAndUnquarantineReset(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	now := withFixedQuarantineClock(t, time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC))

	require.NoError(t, os.WriteFile(filepath.Join(root, "backoff.pdf"), []byte("backoff"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "quarantined.pdf"), []byte("quarantined"), 0o600))

	// Put quarantined.pdf into quarantine (3 failures), and backoff.pdf into active 15m backoff (1 failure).
	h1 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "quarantined.pdf"},
		scheduled:           true,
		failReason:          "document_parse_failed",
	}
	cursor, err := connector.FetchStream(ctx, cfg, nil, h1)
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		*now = (*now).Add(2 * time.Hour)
		hNext := &quarantineStreamRecorder{
			localStreamRecorder: &localStreamRecorder{failTitle: "quarantined.pdf"},
			scheduled:           true,
			failReason:          "document_parse_failed",
		}
		cursor, err = connector.FetchStream(ctx, cfg, cursor, hNext)
		require.NoError(t, err)
	}
	// Now fail backoff.pdf once by rewriting it so it enters 15m backoff.
	require.NoError(t, os.WriteFile(filepath.Join(root, "backoff.pdf"), []byte("backoff-fail"), 0o600))
	hBackoff := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "backoff.pdf"},
		scheduled:           true,
		failReason:          "vector_index_failed",
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, hBackoff)
	require.NoError(t, err)
	require.False(t, types.ParseLocalQuarantine(cursor)["backoff.pdf"].Quarantined)
	require.True(t, types.ParseLocalQuarantine(cursor)["quarantined.pdf"].Quarantined)

	// Manual non-ForceFull sync within 15m backoff: retries backoff.pdf (now succeeds), keeps quarantined.pdf skipped.
	*now = (*now).Add(2 * time.Minute)
	hManual := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{},
		scheduled:           false,
		forceFull:           false,
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, hManual)
	require.NoError(t, err)
	require.Equal(t, []quarantinedItemCall{{
		Path: "quarantined.pdf", Reason: "document_parse_failed", Quarantined: true,
	}}, hManual.quarantined)
	require.Len(t, hManual.emittedDocuments(), 1)
	require.Equal(t, "backoff.pdf", hManual.emittedDocuments()[0].Title)
	require.NotContains(t, types.ParseLocalQuarantine(cursor), "backoff.pdf")

	// Manual ForceFull sync: retries quarantined.pdf and clears quarantine on success.
	hForce := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{},
		scheduled:           false,
		forceFull:           true,
	}
	cursor, err = connector.FetchFullStream(ctx, cfg, cursor, hForce)
	require.NoError(t, err)
	require.Empty(t, hForce.quarantined)
	require.Len(t, hForce.emittedDocuments(), 2)
	require.Empty(t, types.ParseLocalQuarantine(cursor))

	// Unquarantine reset contract: FailCount=0, Quarantined=false, NextRetryAt=zero allows scheduled retry.
	require.NoError(t, os.WriteFile(filepath.Join(root, "quarantined.pdf"), []byte("still-bad"), 0o600))
	for i := 0; i < 3; i++ {
		*now = (*now).Add(2 * time.Hour)
		cursor, err = connector.FetchStream(ctx, cfg, cursor, &quarantineStreamRecorder{
			localStreamRecorder: &localStreamRecorder{failTitle: "quarantined.pdf"},
			scheduled:           true,
			failReason:          "document_parse_failed",
		})
		require.NoError(t, err)
	}
	qMap := types.ParseLocalQuarantine(cursor)
	qEntry := qMap["quarantined.pdf"]
	qEntry.Quarantined = false
	qEntry.FailCount = 0
	qEntry.NextRetryAt = time.Time{}
	qMap["quarantined.pdf"] = qEntry
	types.SetLocalQuarantine(cursor, qMap)

	hRetryAfterReset := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{},
		scheduled:           true,
	}
	cursor, err = connector.FetchStream(ctx, cfg, cursor, hRetryAfterReset)
	require.NoError(t, err)
	require.Empty(t, hRetryAfterReset.quarantined)
	require.Len(t, hRetryAfterReset.emittedDocuments(), 1)
	require.Equal(t, "quarantined.pdf", hRetryAfterReset.emittedDocuments()[0].Title)
	require.Empty(t, types.ParseLocalQuarantine(cursor))
}

func TestCheckpointPreservesQuarantineAndDeletionReview(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	withFixedQuarantineClock(t, time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC))

	// Create 22 files so periodic checkpoint(false) triggers mid-walk (>= 20 items).
	for i := 0; i < 22; i++ {
		name := fmt.Sprintf("doc_%02d.txt", i)
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(name), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "bad_00.txt"), []byte("bad"), 0o600))

	h1 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "bad_00.txt"},
		scheduled:           true,
		failReason:          "document_parse_failed",
	}
	cursor, err := connector.FetchStream(ctx, cfg, nil, h1)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(h1.checkpoints), 2, "expected mid-walk and final checkpoints")
	finalQ := types.ParseLocalQuarantine(cursor)
	require.Contains(t, finalQ, "bad_00.txt")

	// Seed a deletion_review on cursor and run another multi-file walk failing a new file;
	// verify mid-walk checkpoint preserves both quarantine and deletion_review.
	cursor.ConnectorCursor["deletion_review"] = DeletionReview{
		Digest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Paths:  []string{"deleted_before.txt"},
	}
	for i := 0; i < 21; i++ {
		name := fmt.Sprintf("doc_%02d.txt", i)
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(name+"-v2"), 0o600))
	}
	h2 := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{failTitle: "doc_20.txt"},
		scheduled:           true,
		failReason:          "vector_index_failed",
	}
	cursor2, err := connector.FetchStream(ctx, cfg, cursor, h2)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(h2.checkpoints), 2)
	midCheckpoint := h2.checkpoints[0]
	require.Contains(t, types.ParseLocalQuarantine(midCheckpoint), "bad_00.txt")
	review, err := DeletionReviewFromCursor(midCheckpoint)
	require.NoError(t, err)
	require.Equal(t, []string{"deleted_before.txt"}, review.Paths)

	// Because complete==false (bad_00.txt / doc_20.txt failed), deletion_review also survives on cursor2.
	review2, err := DeletionReviewFromCursor(cursor2)
	require.NoError(t, err)
	require.Equal(t, []string{"deleted_before.txt"}, review2.Paths)
	require.Contains(t, types.ParseLocalQuarantine(cursor2), "doc_20.txt")
}

func TestQuarantineBoundedEvictionPrunesMissingBeforeOldest(t *testing.T) {
	base := time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC)
	q := make(map[string]types.LocalFileQuarantineEntry, 510)
	seen := make(map[string]bool, 505)

	// 5 missing entries (newer LastFailedAt) + 505 existing entries (0..504).
	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("missing_%02d.pdf", i)
		q[p] = types.LocalFileQuarantineEntry{
			Path:         p,
			LastFailedAt: base.Add(10 * time.Hour),
		}
	}
	for i := 0; i < 505; i++ {
		p := fmt.Sprintf("present_%03d.pdf", i)
		seen[p] = true
		q[p] = types.LocalFileQuarantineEntry{
			Path:         p,
			LastFailedAt: base.Add(time.Duration(i) * time.Minute),
		}
	}

	pruneQuarantineLocked(q, seen, types.MaxLocalQuarantineEntries)
	require.Len(t, q, types.MaxLocalQuarantineEntries)

	// All 5 missing entries must be pruned first.
	for i := 0; i < 5; i++ {
		require.NotContains(t, q, fmt.Sprintf("missing_%02d.pdf", i))
	}
	// Oldest 5 existing entries (000..004) must be evicted; 005..504 must remain.
	for i := 0; i < 5; i++ {
		require.NotContains(t, q, fmt.Sprintf("present_%03d.pdf", i))
	}
	for i := 5; i < 505; i++ {
		require.Contains(t, q, fmt.Sprintf("present_%03d.pdf", i))
	}
}

func TestParseAndSetLocalQuarantineSSOTRoundTrip(t *testing.T) {
	require.Empty(t, types.ParseLocalQuarantine(nil))

	cursor := &types.SyncCursor{LastSyncTime: time.Now().UTC()}
	now := time.Date(2026, 12, 27, 21, 0, 0, 0, time.UTC)
	entries := map[string]types.LocalFileQuarantineEntry{
		"a/b.pdf": {
			Path:          "a/b.pdf",
			SourceVersion: "deadbeef",
			Reason:        "document_parse_failed",
			FailCount:     3,
			FirstFailedAt: now.Add(-2 * time.Hour),
			LastFailedAt:  now,
			Quarantined:   true,
		},
	}
	types.SetLocalQuarantine(cursor, entries)
	// Mutating caller map must not affect cursor.
	entries["a/b.pdf"] = types.LocalFileQuarantineEntry{FailCount: 99}

	raw, err := cursor.ToJSON()
	require.NoError(t, err)
	var decoded types.SyncCursor
	require.NoError(t, json.Unmarshal(raw, &decoded))

	parsed := types.ParseLocalQuarantine(&decoded)
	require.Len(t, parsed, 1)
	require.Equal(t, 3, parsed["a/b.pdf"].FailCount)
	require.True(t, parsed["a/b.pdf"].Quarantined)
	require.Equal(t, "document_parse_failed", parsed["a/b.pdf"].Reason)

	// Clearing with empty map removes the key cleanly.
	types.SetLocalQuarantine(&decoded, nil)
	require.NotContains(t, decoded.ConnectorCursor, types.LocalQuarantineCursorKey)
	require.Empty(t, types.ParseLocalQuarantine(&decoded))
}

func TestQuarantineMigratesLegacyCorruptArchiveFromKnownStates(t *testing.T) {
	ctx, root, cfg, connector := localFixture(t)
	cfg.Settings["mode"] = "documents"
	now := withFixedQuarantineClock(t, time.Date(2026, 12, 27, 22, 0, 0, 0, time.UTC))

	name := "legacy_corrupt.pptx"
	require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("corrupt-archive-bytes"), 0o600))

	// First run with legacy recorder (no QuarantineStreamHandler) captures the file's
	// SourceVersion and failed state; strip SyncCursor["quarantine"] to simulate a
	// pre-W5 persisted cursor.
	first := &localStreamRecorder{failTitle: name}
	legacyCursor, err := connector.FetchStream(ctx, cfg, nil, first)
	require.NoError(t, err)
	types.SetLocalQuarantine(legacyCursor, nil)
	require.Empty(t, types.ParseLocalQuarantine(legacyCursor))
	legacyState := first.states[len(first.states)-1]
	require.Equal(t, "failed", legacyState.Status)
	legacyState.Reason = archiveFailureReason(name)
	legacyState.SyncedVersion = "prior-healthy-version"
	legacyState.HasPrevious = true

	// Scheduled incremental sync with QuarantineStreamHandler and NO prior
	// SyncCursor["quarantine"] must immediately migrate the legacy CorruptArchive
	// state into persistent quarantine without re-uploading or failing the run.
	hSched := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{
			known: []types.LocalSourceFileState{legacyState},
		},
		scheduled: true,
	}
	migratedCursor, err := connector.FetchStream(ctx, cfg, legacyCursor, hSched)
	require.NoError(t, err)
	require.Empty(t, hSched.emittedDocuments())
	require.Equal(t, []quarantinedItemCall{{
		Path:        name,
		Reason:      archiveFailureReason(name),
		Quarantined: true,
	}}, hSched.quarantined)

	qMap := types.ParseLocalQuarantine(migratedCursor)
	require.Len(t, qMap, 1)
	entry := qMap[name]
	require.True(t, entry.Quarantined)
	require.Equal(t, types.MaxLocalFileRetryBeforeQuarantine, entry.FailCount)
	require.Equal(t, legacyState.SourceVersion, entry.SourceVersion)
	require.Equal(t, archiveFailureReason(name), entry.Reason)
	require.Equal(t, *now, entry.FirstFailedAt)
	require.Equal(t, *now, entry.LastFailedAt)

	// Manual (non-ForceFull) sync against the legacy known state before migration
	// (no SyncCursor["quarantine"]) must retry normally rather than migrating.
	hManual := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{
			known: []types.LocalSourceFileState{legacyState},
		},
		scheduled: false,
	}
	manualCursor, err := connector.FetchStream(ctx, cfg, legacyCursor, hManual)
	require.NoError(t, err)
	require.Empty(t, hManual.quarantined)
	require.Len(t, hManual.emittedDocuments(), 1)
	require.Equal(t, name, hManual.emittedDocuments()[0].Title)
	require.Empty(t, types.ParseLocalQuarantine(manualCursor))

	// Manual ForceFull sync against migrated quarantine must also retry normally.
	hForce := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{
			known: []types.LocalSourceFileState{legacyState},
		},
		scheduled: false,
		forceFull: true,
	}
	forceCursor, err := connector.FetchFullStream(ctx, cfg, migratedCursor, hForce)
	require.NoError(t, err)
	require.Empty(t, hForce.quarantined)
	require.Len(t, hForce.emittedDocuments(), 1)
	require.Equal(t, name, hForce.emittedDocuments()[0].Title)
	require.Empty(t, types.ParseLocalQuarantine(forceCursor))

	// Regression: KnownStates still has CorruptArchive ("failed"), while
	// SyncCursor["quarantine"] holds a reset marker (FailCount=0, Quarantined=false,
	// NextRetryAt=zero, SourceVersion preserved). Scheduled incremental sync must
	// bypass legacy CorruptArchive auto-migration and genuinely retry the file.
	resetCursor := &types.SyncCursor{ConnectorCursor: map[string]interface{}{
		"selection": legacyCursor.ConnectorCursor["selection"],
		"files":     map[string]string{},
	}}
	types.SetLocalQuarantine(resetCursor, map[string]types.LocalFileQuarantineEntry{
		name: {
			Path:          name,
			SourceVersion: legacyState.SourceVersion,
			Reason:        "",
			FailCount:     0,
			NextRetryAt:   time.Time{},
			Quarantined:   false,
		},
	})
	hRetryReset := &quarantineStreamRecorder{
		localStreamRecorder: &localStreamRecorder{
			known: []types.LocalSourceFileState{legacyState},
		},
		scheduled: true,
	}
	afterResetRetry, err := connector.FetchStream(ctx, cfg, resetCursor, hRetryReset)
	require.NoError(t, err)
	require.Empty(t, hRetryReset.quarantined)
	require.Len(t, hRetryReset.emittedDocuments(), 1)
	require.Equal(t, name, hRetryReset.emittedDocuments()[0].Title)
	require.Empty(t, types.ParseLocalQuarantine(afterResetRetry))
}

func TestQuarantineBoundedEvictionPrefersResetMarkersBeforeActiveEntries(t *testing.T) {
	base := time.Date(2026, 12, 27, 23, 0, 0, 0, time.UTC)
	q := make(map[string]types.LocalFileQuarantineEntry, 505)
	seen := make(map[string]bool, 505)

	// 5 reset markers with newer LastFailedAt + 500 active quarantined entries with older LastFailedAt.
	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("reset_%02d.pdf", i)
		seen[p] = true
		q[p] = types.LocalFileQuarantineEntry{
			Path:         p,
			FailCount:    0,
			Quarantined:  false,
			LastFailedAt: base.Add(10 * time.Hour),
		}
	}
	for i := 0; i < 500; i++ {
		p := fmt.Sprintf("active_%03d.pdf", i)
		seen[p] = true
		q[p] = types.LocalFileQuarantineEntry{
			Path:         p,
			FailCount:    3,
			Quarantined:  true,
			LastFailedAt: base.Add(time.Duration(i) * time.Minute),
		}
	}

	pruneQuarantineLocked(q, seen, types.MaxLocalQuarantineEntries)
	require.Len(t, q, types.MaxLocalQuarantineEntries)
	for i := 0; i < 5; i++ {
		require.NotContains(t, q, fmt.Sprintf("reset_%02d.pdf", i))
	}
	for i := 0; i < 500; i++ {
		require.Contains(t, q, fmt.Sprintf("active_%03d.pdf", i))
	}
}
