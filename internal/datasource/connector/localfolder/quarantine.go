package localfolder

import (
	"fmt"
	"sort"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	localBackoffFirst  = 15 * time.Minute
	localBackoffSecond = 1 * time.Hour
)

// quarantineClock returns the current UTC time; overridden in tests for deterministic backoff assertions.
var quarantineClock = func() time.Time { return time.Now().UTC() }

func preHashSourceVersion(size int64, modTime time.Time) string {
	return fmt.Sprintf("stat:%d:%d", size, modTime.UTC().UnixNano())
}

func shouldSkipQuarantined(
	qh datasource.QuarantineStreamHandler,
	entry types.LocalFileQuarantineEntry,
	now time.Time,
) bool {
	if qh == nil {
		return false
	}
	if qh.IsScheduledSync() {
		if entry.Quarantined {
			return true
		}
		return !entry.NextRetryAt.IsZero() && now.Before(entry.NextRetryAt)
	}
	if entry.Quarantined && !qh.IsForceFullSync() {
		return true
	}
	return false
}

func recordQuarantineFailureLocked(
	q map[string]types.LocalFileQuarantineEntry,
	p, sourceVersion, reason string,
	now time.Time,
) {
	if q == nil || p == "" || sourceVersion == "" {
		return
	}
	if reason == "" {
		reason = "ingest_failed"
	}
	prev, exists := q[p]
	if !exists || prev.SourceVersion != sourceVersion {
		q[p] = types.LocalFileQuarantineEntry{
			Path:          p,
			SourceVersion: sourceVersion,
			Reason:        reason,
			FailCount:     1,
			FirstFailedAt: now,
			LastFailedAt:  now,
			NextRetryAt:   now.Add(localBackoffFirst),
			Quarantined:   false,
		}
		return
	}
	prev.Path = p
	prev.Reason = reason
	prev.LastFailedAt = now
	if prev.FailCount <= 0 {
		prev.FailCount = 1
		prev.FirstFailedAt = now
		prev.NextRetryAt = now.Add(localBackoffFirst)
		prev.Quarantined = false
		q[p] = prev
		return
	}
	prev.FailCount++
	if prev.FirstFailedAt.IsZero() {
		prev.FirstFailedAt = now
	}
	switch {
	case prev.FailCount >= types.MaxLocalFileRetryBeforeQuarantine:
		prev.Quarantined = true
		prev.NextRetryAt = time.Time{}
	case prev.FailCount == 2:
		prev.Quarantined = false
		prev.NextRetryAt = now.Add(localBackoffSecond)
	default:
		prev.Quarantined = false
		prev.NextRetryAt = now.Add(localBackoffFirst)
	}
	q[p] = prev
}

func checkQuarantineEntryLocked(
	q map[string]types.LocalFileQuarantineEntry,
	p, currentVersion string,
) (types.LocalFileQuarantineEntry, bool) {
	if q == nil {
		return types.LocalFileQuarantineEntry{}, false
	}
	entry, ok := q[p]
	if !ok {
		return types.LocalFileQuarantineEntry{}, false
	}
	if entry.SourceVersion != currentVersion {
		delete(q, p)
		return types.LocalFileQuarantineEntry{}, false
	}
	return entry, true
}

func pruneQuarantineLocked(
	q map[string]types.LocalFileQuarantineEntry,
	seen map[string]bool,
	limit int,
) {
	if len(q) == 0 {
		return
	}
	if seen != nil {
		for p := range q {
			if !seen[p] {
				delete(q, p)
			}
		}
	}
	boundQuarantineLocked(q, limit)
}

func boundQuarantineLocked(q map[string]types.LocalFileQuarantineEntry, limit int) {
	if limit <= 0 || len(q) <= limit {
		return
	}
	entries := make([]types.LocalFileQuarantineEntry, 0, len(q))
	for k, v := range q {
		if v.Path == "" {
			v.Path = k
		}
		entries = append(entries, v)
	}
	isResetEntry := func(e types.LocalFileQuarantineEntry) bool {
		return e.FailCount <= 0 && !e.Quarantined
	}
	sort.Slice(entries, func(i, j int) bool {
		ri, rj := isResetEntry(entries[i]), isResetEntry(entries[j])
		if ri != rj {
			return ri
		}
		if !entries[i].LastFailedAt.Equal(entries[j].LastFailedAt) {
			return entries[i].LastFailedAt.Before(entries[j].LastFailedAt)
		}
		return entries[i].Path < entries[j].Path
	})
	excess := len(entries) - limit
	for i := 0; i < excess; i++ {
		delete(q, entries[i].Path)
	}
}
