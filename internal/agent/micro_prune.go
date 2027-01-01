package agent

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
)

const (
	// microPruneWatermarkPercent triggers one-shot batch folding of stale tool
	// outputs at 65% of the compaction threshold, well before blocking L2 LLM
	// compaction fires.
	microPruneWatermarkPercent = 65
	// microPruneMinContentBytes leaves short tool results untouched.
	microPruneMinContentBytes = 2048
	// microPruneKeepRecentRounds protects the newest assistant rounds and their
	// tool results so active reasoning always sees full observations.
	microPruneKeepRecentRounds = 2
	// microPruneMinNewMessages enforces a cooldown between proactive batch
	// prunes so consecutive rounds remain append-only and preserve KV prefix cache.
	microPruneMinNewMessages = 6
	// microPrunePreviewRunes preserves the opening lines (including evidence
	// headers) inside the folded stub.
	microPrunePreviewRunes = 240
	// microPruneMarkerPrefix tags already-folded stubs so they are never
	// rewritten again on later passes.
	microPruneMarkerPrefix = "[Compacted stale tool output"
)

// microPruneContext performs zero-latency L1 batch folding of stale large tool
// outputs outside the recent-round window. It runs only in batches at the
// configured watermark (never mutating history every round) so subsequent rounds
// stay append-only and keep KV prefix caches warm.
//
// When currentTokens is already at or above the L2 compaction threshold, only
// tool outputs carrying a lossless re-read handle (ResultHandle) are folded so
// unbacked multi-turn histories still compact cleanly via L2.
func (e *AgentEngine) microPruneContext(
	ctx context.Context,
	messages []chat.Message,
	round, currentTokens, protectedTokens int,
) ([]chat.Message, int, bool) {
	if e.compactor == nil || len(messages) == 0 {
		return messages, currentTokens, false
	}
	settings := e.compactor.Settings()
	threshold := settings.Threshold()
	if !settings.Enabled || threshold <= 0 {
		return messages, currentTokens, false
	}
	watermark := (threshold * microPruneWatermarkPercent) / 100
	if currentTokens < watermark {
		return messages, currentTokens, false
	}

	atCompactionThreshold := settings.NeedsCompaction(currentTokens)
	if !atCompactionThreshold && e.lastPrunedMsgCount > 0 &&
		len(messages)-e.lastPrunedMsgCount < microPruneMinNewMessages {
		return messages, currentTokens, false
	}

	pruned, foldedCount, savedBytes := microPruneMessages(messages, atCompactionThreshold)
	if foldedCount == 0 {
		return messages, currentTokens, false
	}

	afterTokens := e.tokenEstimator.EstimateMessages(pruned) + protectedTokens
	if afterTokens >= currentTokens {
		return messages, currentTokens, false
	}

	e.lastPrunedMsgCount = len(pruned)
	e.contextRewrites++
	logger.Infof(ctx, "[Agent][Round-%d] L1 micro-pruned %d stale tool outputs (saved=%d bytes, est_tokens=%d->%d)",
		round, foldedCount, savedBytes, currentTokens, afterTokens)
	common.PipelineInfo(ctx, "Agent", "context_micro_pruned", map[string]interface{}{
		"round":         round,
		"folded_count":  foldedCount,
		"saved_bytes":   savedBytes,
		"tokens_before": currentTokens,
		"tokens_after":  afterTokens,
	})
	return pruned, afterTokens, true
}

// microPruneMessages returns a copied slice with eligible stale tool messages
// folded into concise previews. When requireHandle is true, only tool messages
// with a non-empty ResultHandle (re-readable via read_file) are folded.
func microPruneMessages(messages []chat.Message, requireHandle bool) ([]chat.Message, int, int) {
	protectedFrom := microPruneProtectedTailStart(messages, microPruneKeepRecentRounds)
	if protectedFrom <= 1 {
		return messages, 0, 0
	}

	var out []chat.Message
	folded := 0
	savedBytes := 0

	for i := 1; i < protectedFrom; i++ {
		msg := messages[i]
		if !isMicroPruneEligible(msg, requireHandle) {
			continue
		}
		stub := buildMicroPruneStub(msg)
		if len(stub) >= len(msg.Content) {
			continue
		}
		if out == nil {
			out = make([]chat.Message, len(messages))
			copy(out, messages)
		}
		savedBytes += len(msg.Content) - len(stub)
		out[i].Content = stub
		folded++
	}
	if folded == 0 {
		return messages, 0, 0
	}
	return out, folded, savedBytes
}

func microPruneProtectedTailStart(messages []chat.Message, keepAssistantRounds int) int {
	if keepAssistantRounds <= 0 {
		return len(messages)
	}
	seen := 0
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "assistant" {
			seen++
			if seen >= keepAssistantRounds {
				return i
			}
		}
	}
	return 0
}

func isMicroPruneEligible(msg chat.Message, requireHandle bool) bool {
	if msg.Role != "tool" {
		return false
	}
	if len(msg.Content) <= microPruneMinContentBytes || len(msg.MultiContent) > 0 {
		return false
	}
	if msg.Kind == compaction.MemberResultKind || msg.Kind == chat.MessageKindCompactionSummary {
		return false
	}
	if msg.Name == agenttools.ToolDiscoverMCPTools {
		return false
	}
	if strings.HasPrefix(msg.Content, microPruneMarkerPrefix) {
		return false
	}
	if requireHandle && strings.TrimSpace(msg.ResultHandle) == "" {
		return false
	}
	return true
}

func buildMicroPruneStub(msg chat.Message) string {
	preview := trimPreviewRunes(msg.Content, microPrunePreviewRunes)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s: tool=%s original_bytes=%d", microPruneMarkerPrefix, msg.Name, len(msg.Content))
	if handle := strings.TrimSpace(msg.ResultHandle); handle != "" {
		fmt.Fprintf(&sb, " reread_handle=%s", handle)
	}
	sb.WriteString("]\n")
	sb.WriteString(preview)
	if handle := strings.TrimSpace(msg.ResultHandle); handle != "" {
		fmt.Fprintf(&sb, "\n[Omitted %d bytes. Use read_file path=%s if exact details are needed.]",
			len(msg.Content)-len(preview), handle)
	} else {
		fmt.Fprintf(&sb, "\n[Omitted %d bytes of earlier tool output to preserve context budget.]",
			len(msg.Content)-len(preview))
	}
	return sb.String()
}

func trimPreviewRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimRight(s[:i], " \t") + "…"
		}
		count++
	}
	return s
}
