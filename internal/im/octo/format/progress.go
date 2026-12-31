package format

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// ProgressFrameFingerprint computes a 64-char SHA-256 hex digest over the
// canonical semantic fields of a progress card frame, keeping hour-scale
// deduplication O(1) in memory and immune to timer-only drift.
func ProgressFrameFingerprint(data map[string]any) string {
	key, _ := json.Marshal([]any{
		data["state"], data["title"], data["statusLabel"], data["statusTone"],
		data["progressText"], data["phases"], data["errorTitle"], data["errorMessage"],
	})
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

// ProgressDisplayCardPayload renders a clean AdaptiveCard 1.5 (octo/v1) display
// fallback card from an already-sanitized public progressData map. It never
// includes raw chain-of-thought, tool arguments, retrieved snippets, or
// internal hostnames.
func ProgressDisplayCardPayload(data map[string]any) map[string]any {
	title, _ := data["title"].(string)
	if strings.TrimSpace(title) == "" {
		title = "处理进度"
	}
	statusLabel, _ := data["statusLabel"].(string)
	if strings.TrimSpace(statusLabel) == "" {
		statusLabel = "处理中"
	}
	detail, _ := data["progressText"].(string)
	if strings.TrimSpace(detail) == "" {
		detail, _ = data["collapsedSummary"].(string)
	}
	timer, _ := data["timerText"].(string)
	errorMessage, _ := data["errorMessage"].(string)

	blocks := []any{
		map[string]any{"type": "TextBlock", "text": title, "weight": "Bolder", "wrap": true},
		map[string]any{"type": "TextBlock", "text": statusLabel, "wrap": true, "spacing": "Small"},
	}
	if detail != "" {
		blocks = append(blocks, map[string]any{
			"type": "TextBlock", "text": detail, "wrap": true, "spacing": "Small", "isSubtle": true,
		})
	}
	if errorMessage != "" && errorMessage != detail {
		blocks = append(blocks, map[string]any{
			"type": "TextBlock", "text": errorMessage, "wrap": true, "spacing": "Small",
		})
	}
	if phases, ok := data["phases"].([]any); ok && len(phases) > 0 {
		limit := min(len(phases), 6)
		for _, rawPhase := range phases[:limit] {
			phase, ok := rawPhase.(map[string]any)
			if !ok {
				continue
			}
			thought, _ := phase["thought"].(string)
			thought = strings.TrimSpace(thought)
			if thought == "" {
				continue
			}
			blocks = append(blocks, map[string]any{
				"type": "TextBlock", "text": "• " + thought, "wrap": true, "spacing": "Small",
			})
		}
	}
	if timer != "" && !strings.Contains(detail, timer) {
		blocks = append(blocks, map[string]any{
			"type": "TextBlock", "text": timer, "wrap": true, "spacing": "Small", "isSubtle": true,
		})
	}
	return map[string]any{
		"type":         17,
		"profile":      "octo/v1",
		"card_version": "1.5",
		"card": map[string]any{
			"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
			"type":    "AdaptiveCard",
			"version": "1.5",
			"body":    blocks,
		},
	}
}
