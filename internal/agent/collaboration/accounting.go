package collaboration

import (
	"math"
	"sync"

	"github.com/Tencent/WeKnora/internal/types"
)

// StandaloneMeter uses the same projection without creating a durable team.
// It stores only counters, never messages, prompts, prices or model identifiers.
type StandaloneMeter struct {
	mu   sync.Mutex
	view types.CollaborationUsage
}

// Observe adds a single provider attempt at completion (including failures).
func (m *StandaloneMeter) Observe(summary, retry bool, usage *types.TokenUsage) {
	a := ModelAttempt{Purpose: "business", Retry: retry}
	if summary {
		a.Purpose = "summary"
	}
	settleAttempt(&a, usage)
	m.mu.Lock()
	defer m.mu.Unlock()
	recordAttempt(&m.view, &a)
}

// Snapshot returns a detached copy for a checkpoint or the current turn.
func (m *StandaloneMeter) Snapshot() *types.CollaborationUsage {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.view.Total.Calls == 0 {
		return nil
	}
	v := m.view
	return &v
}

// Restore starts a new turn or resumes a trusted internal checkpoint.
func (m *StandaloneMeter) Restore(saved *types.CollaborationUsage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.view = types.CollaborationUsage{}
	if saved != nil {
		m.view = *saved
	}
}

type cacheCounters struct {
	Read, Write, Miss int
	Unsupported       bool
}

func cacheReport(u *types.TokenUsage) *cacheCounters {
	if u.CacheStatus == types.PromptCacheStatusUnsupported {
		return &cacheCounters{Unsupported: true}
	}
	read := u.CacheReadTokens
	if read == 0 {
		read = u.CachedTokens
	}
	if !u.CacheReported && read <= 0 && u.CacheStatus != types.PromptCacheStatusMiss {
		return nil
	}
	for _, n := range []int{read, u.CacheWriteTokens, u.CacheMissTokens} {
		if n < 0 || n > u.PromptTokens {
			return nil
		}
	}
	return &cacheCounters{Read: read, Write: u.CacheWriteTokens, Miss: u.CacheMissTokens}
}

func countAttempt(sum *types.AttemptTotals, a *ModelAttempt) {
	sum.Calls++
	if !a.Finished {
		sum.Pending++
		return
	}
	u := a.Usage
	if u == nil || u.TotalTokens <= 0 || int64(u.TotalTokens) > math.MaxInt64-sum.TotalTokens {
		sum.Unknown++
		return
	}
	sum.TotalTokens += int64(u.TotalTokens)
	sum.PromptTokens += int64(u.PromptTokens)
	sum.CompletionTokens += int64(u.CompletionTokens)
	if u.TotalTokens != u.PromptTokens+u.CompletionTokens {
		sum.Unsplit++
	}
	if c := a.Cache; c != nil {
		if c.Unsupported {
			sum.CacheUnsupported++
			return
		}
		sum.CacheReported++
		sum.CacheReadTokens += int64(c.Read)
		sum.CacheWriteTokens += int64(c.Write)
		sum.CacheMissTokens += int64(c.Miss)
	}
}

func recordAttempt(view *types.CollaborationUsage, a *ModelAttempt) {
	bucket := &view.Legacy
	switch a.Purpose {
	case "business":
		bucket = &view.Business
	case "summary":
		bucket = &view.Summary
	}
	countAttempt(bucket, a)
	countAttempt(&view.Total, a)
	if a.Retry {
		countAttempt(&view.Retry, a)
	}
}

func (g *Group) settledUsage() types.CollaborationUsage {
	if g.SettledBreakdown != nil {
		return *g.SettledBreakdown
	}
	// Old channel totals include reservations for unknown usage. Never
	// present them as measured tokens.
	n := int64(g.ModelSettled.Calls)
	legacy := types.AttemptTotals{Calls: n, Unknown: n}
	return types.CollaborationUsage{Legacy: legacy, Total: legacy}
}

func (g *Group) foldAttempt(a *ModelAttempt) {
	v := g.settledUsage()
	recordAttempt(&v, a)
	g.SettledBreakdown = &v
}

// OwnerUsage projects only counters. Callers verify live ownership before
// returning these details. Existing task totals are never added a second time.
func (g *Group) OwnerUsage() *types.CollaborationUsage {
	v := g.settledUsage()
	if _, attempts := g.modelLedger(); attempts != nil {
		for i := range *attempts {
			recordAttempt(&v, &(*attempts)[i])
		}
	}
	if v.Total.Calls == 0 {
		return nil
	}
	return &v
}
