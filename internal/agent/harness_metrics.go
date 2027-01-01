package agent

import (
	"context"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

const cacheHitRateDropAlertThreshold = 40.0

// harnessMetrics tracks per-turn Agent Harness latency, concurrency, and
// KV prefix-cache stability metrics without storing any prompt text or secrets.
type harnessMetrics struct {
	mu                    sync.Mutex
	llmDurationMs         int64
	toolDurationMs        int64
	compactionDurationMs  int64
	compactionCount       int
	toolRounds            int
	parallelToolRounds    int
	lastPrefixFingerprint string
	pendingPrefixReason   string
	prefixChanges         int
	lastCacheHitRate      float64
	hasLastCacheHitRate   bool
	cacheDriftEvents      int
}

// harnessMetricsSnapshot is an immutable 6-dimension summary emitted at turn end.
type harnessMetricsSnapshot struct {
	TotalDurationMs      int64
	LLMDurationMs        int64
	ToolDurationMs       int64
	CompactionDurationMs int64
	CompactionCount      int
	ToolRounds           int
	ParallelToolRounds   int
	PrefixChanges        int
	CacheDriftEvents     int
	AvgCacheHitRate      float64
}

func (m *harnessMetrics) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.llmDurationMs = 0
	m.toolDurationMs = 0
	m.compactionDurationMs = 0
	m.compactionCount = 0
	m.toolRounds = 0
	m.parallelToolRounds = 0
	m.lastPrefixFingerprint = ""
	m.pendingPrefixReason = ""
	m.prefixChanges = 0
	m.lastCacheHitRate = 0
	m.hasLastCacheHitRate = false
	m.cacheDriftEvents = 0
}

func (m *harnessMetrics) recordLLMDuration(d time.Duration) {
	if d <= 0 {
		return
	}
	m.mu.Lock()
	m.llmDurationMs += d.Milliseconds()
	m.mu.Unlock()
}

func (m *harnessMetrics) recordToolRound(d time.Duration) {
	m.mu.Lock()
	m.toolRounds++
	if d > 0 {
		m.toolDurationMs += d.Milliseconds()
	}
	m.mu.Unlock()
}

func (m *harnessMetrics) recordParallelRound() {
	m.mu.Lock()
	m.parallelToolRounds++
	m.mu.Unlock()
}

func (m *harnessMetrics) recordCompaction(d time.Duration) {
	m.mu.Lock()
	m.compactionCount++
	if d > 0 {
		m.compactionDurationMs += d.Milliseconds()
	}
	m.mu.Unlock()
}

func (m *harnessMetrics) markPrefixChangeReason(reason string) {
	if reason == "" {
		return
	}
	m.mu.Lock()
	m.pendingPrefixReason = reason
	m.mu.Unlock()
}

func (m *harnessMetrics) observePrefixFingerprint(ctx context.Context, fp string) {
	if fp == "" {
		return
	}
	m.mu.Lock()
	prev := m.lastPrefixFingerprint
	reason := m.pendingPrefixReason
	m.lastPrefixFingerprint = fp
	m.pendingPrefixReason = ""
	changed := prev != "" && prev != fp
	if changed {
		m.prefixChanges++
		m.cacheDriftEvents++
	}
	m.mu.Unlock()

	if changed {
		if reason == "" {
			reason = "unexpected_prefix_mutation"
		}
		logger.Warnf(ctx, "[Agent][CacheDrift] prev_fp=%s curr_fp=%s reason=%s",
			shortPrefixFingerprint(prev), shortPrefixFingerprint(fp), reason)
	}
}

func (m *harnessMetrics) observeCacheHitRate(ctx context.Context, round int, usage types.TokenUsage) {
	if usage.PromptTokens <= 0 || usage.CacheStatus == types.PromptCacheStatusUnsupported {
		return
	}
	rate := usage.PromptCacheHitRate()
	m.mu.Lock()
	prevRate := m.lastCacheHitRate
	hasPrev := m.hasLastCacheHitRate
	m.lastCacheHitRate = rate
	m.hasLastCacheHitRate = true
	prefixChanges := m.prefixChanges
	dropped := hasPrev && prevRate-rate > cacheHitRateDropAlertThreshold
	if dropped {
		m.cacheDriftEvents++
	}
	m.mu.Unlock()

	if dropped {
		logger.Warnf(ctx, "[Agent][CacheDrift] round=%d cache_hit_rate_drop=%.1f%%->%.1f%% prefix_changes=%d",
			round, prevRate, rate, prefixChanges)
	}
}

func (m *harnessMetrics) snapshot(state *types.AgentState, totalDuration time.Duration) harnessMetricsSnapshot {
	m.mu.Lock()
	snap := harnessMetricsSnapshot{
		TotalDurationMs:      totalDuration.Milliseconds(),
		LLMDurationMs:        m.llmDurationMs,
		ToolDurationMs:       m.toolDurationMs,
		CompactionDurationMs: m.compactionDurationMs,
		CompactionCount:      m.compactionCount,
		ToolRounds:           m.toolRounds,
		ParallelToolRounds:   m.parallelToolRounds,
		PrefixChanges:        m.prefixChanges,
		CacheDriftEvents:     m.cacheDriftEvents,
	}
	m.mu.Unlock()
	if state != nil {
		snap.AvgCacheHitRate = state.TurnUsage.PromptCacheHitRate()
	}
	return snap
}

func shortPrefixFingerprint(fp string) string {
	if len(fp) <= 12 {
		return fp
	}
	return fp[:12]
}
