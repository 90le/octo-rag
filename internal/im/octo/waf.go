package octo

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

// CardRenderMode describes the active degradation tier for auxiliary Octo cards.
// Transitions are strictly monotonic downward under WAF/validation errors:
// compact -> display -> typing.
type CardRenderMode string

// Supported card render modes for WafFallbackState.
const (
	// CardModeCompact renders template-ref interactive progress cards.
	CardModeCompact CardRenderMode = "compact"
	// CardModeDisplay renders octo/v1 AdaptiveCard 1.5 display fallback cards.
	CardModeDisplay CardRenderMode = "display"
	// CardModeTyping skips card messages and relies on ephemeral typing state.
	CardModeTyping CardRenderMode = "typing"

	defaultWafFallbackCooldown = 10 * time.Minute
)

// WafFallbackState tracks elastic card degradation (`compact -> display -> typing`)
// when an intermediate WAF blocks card payloads or rejects compact template-ref
// syntax. Official Octo business 403 errors (`err.shared.*` / `err.server.*`)
// MUST NEVER trigger fallback and always fail closed.
type WafFallbackState struct {
	mu         sync.Mutex
	mode       CardRenderMode
	reason     string
	degradedAt time.Time
	cooldown   time.Duration
	now        func() time.Time
}

// NewWafFallbackState creates a state machine starting in compact card mode.
func NewWafFallbackState() *WafFallbackState {
	return &WafFallbackState{
		mode:     CardModeCompact,
		cooldown: defaultWafFallbackCooldown,
		now:      time.Now,
	}
}

func (w *WafFallbackState) currentTime() time.Time {
	if w != nil && w.now != nil {
		return w.now()
	}
	return time.Now()
}

// Mode returns the current active card render mode.
func (w *WafFallbackState) Mode() CardRenderMode {
	if w == nil {
		return CardModeCompact
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mode == "" {
		w.mode = CardModeCompact
	}
	if w.mode != CardModeCompact && w.cooldown > 0 && !w.degradedAt.IsZero() &&
		w.currentTime().Sub(w.degradedAt) >= w.cooldown {
		w.mode = CardModeCompact
		w.reason = ""
		w.degradedAt = time.Time{}
	}
	return w.mode
}

// RecordFailure inspects an API error returned for attemptedMode and degrades
// the state only when the error is a verified WAF block or compact-card 400
// validation failure. Official business 403 errors never trigger fallback.
func (w *WafFallbackState) RecordFailure(attemptedMode CardRenderMode, err error) (CardRenderMode, bool) {
	if w == nil {
		return CardModeCompact, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mode == "" {
		w.mode = CardModeCompact
	}
	// Hard security boundary: official Octo business 403 errors MUST fail closed.
	if isOfficialBusiness403(err) {
		return w.mode, false
	}
	if isWafBlockSignal(err) {
		switch attemptedMode {
		case CardModeCompact:
			if w.mode == CardModeCompact {
				w.mode = CardModeDisplay
				w.reason = "waf_403_compact"
				w.degradedAt = w.currentTime()
				return w.mode, true
			}
		case CardModeDisplay:
			if w.mode != CardModeTyping {
				w.mode = CardModeTyping
				w.reason = "waf_403_display"
				w.degradedAt = w.currentTime()
				return w.mode, true
			}
		}
		return w.mode, false
	}
	if attemptedMode == CardModeCompact && isCompactCardValidation400(err) {
		if w.mode == CardModeCompact {
			w.mode = CardModeDisplay
			w.reason = "compact_400"
			w.degradedAt = w.currentTime()
			return w.mode, true
		}
	}
	return w.mode, false
}

// RecordSuccess acknowledges a successful card render at the given mode.
func (w *WafFallbackState) RecordSuccess(mode CardRenderMode) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mode == "" {
		w.mode = CardModeCompact
	}
	if mode == CardModeCompact && w.mode == CardModeCompact {
		w.reason = ""
		w.degradedAt = time.Time{}
	}
}

// Snapshot returns a safe diagnostic view (no raw response bodies or hostnames).
func (w *WafFallbackState) Snapshot() (CardRenderMode, string, time.Time) {
	if w == nil {
		return CardModeCompact, "", time.Time{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	mode := w.mode
	if mode == "" {
		mode = CardModeCompact
	}
	return mode, w.reason, w.degradedAt
}

// Reset restores compact card mode.
func (w *WafFallbackState) Reset() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.mode = CardModeCompact
	w.reason = ""
	w.degradedAt = time.Time{}
}

// isOfficialErrorCode reports whether code matches Octo's official structured
// business/platform error namespaces (`err.shared.*` or `err.server.*`).
func isOfficialErrorCode(code string) bool {
	if len(code) == 0 || len(code) > 128 {
		return false
	}
	if !strings.HasPrefix(code, "err.shared.") && !strings.HasPrefix(code, "err.server.") {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// isOfficialBusiness403 returns true for HTTP 403 responses carrying an
// official Octo JSON error code (`err.shared.*` / `err.server.*`). Such errors
// represent real authorization or business rejections and MUST ALWAYS fail closed.
func isOfficialBusiness403(err error) bool {
	var status *apiStatusError
	if !errors.As(err, &status) || status == nil || status.Status != http.StatusForbidden {
		return false
	}
	return isOfficialErrorCode(status.OfficialCode)
}

// isWafBlockSignal returns true ONLY for HTTP 403 responses that are clearly
// non-official/HTML WAF blocks (HTML body, text/html content type, or non-JSON
// proxy/WAF block without an official error code). Official JSON 403 errors
// and unrecognized JSON 403 errors always return false (fail closed).
func isWafBlockSignal(err error) bool {
	var status *apiStatusError
	if !errors.As(err, &status) || status == nil || status.Status != http.StatusForbidden {
		return false
	}
	if isOfficialErrorCode(status.OfficialCode) {
		return false
	}
	if status.BodyIsHTML || isHTMLContentType(status.ContentType) {
		return true
	}
	return !isJSONContentType(status.ContentType)
}

// isCompactCardValidation400 returns true for HTTP 400 card validation errors
// on compact template-ref payloads (excluding unrelated file/query errors).
func isCompactCardValidation400(err error) bool {
	var status *apiStatusError
	if !errors.As(err, &status) || status == nil || status.Status != http.StatusBadRequest {
		return false
	}
	if errors.Is(err, errUnsupportedFileType) || errors.Is(err, errRelayQueryFailed) {
		return false
	}
	return true
}

func isJSONContentType(raw string) bool {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

func isHTMLContentType(raw string) bool {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	return mediaType == "text/html" || mediaType == "application/xhtml+xml"
}

func looksLikeHTML(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	if len(body) > 512 {
		body = body[:512]
	}
	trimmed := bytes.TrimSpace(body)
	lower := bytes.ToLower(trimmed)
	return bytes.HasPrefix(lower, []byte("<!doctype html")) ||
		bytes.HasPrefix(lower, []byte("<html")) ||
		bytes.HasPrefix(lower, []byte("<head")) ||
		bytes.HasPrefix(lower, []byte("<body")) ||
		bytes.Contains(lower, []byte("<title")) ||
		bytes.Contains(lower, []byte("</html>"))
}

// extractOfficialErrorCode parses only validated official error codes
// (`err.shared.*` / `err.server.*`) and optional inner http_status from a
// bounded JSON error response without retaining any message or body text.
func extractOfficialErrorCode(body []byte) (string, int) {
	if len(body) == 0 {
		return "", 0
	}
	var envelope struct {
		Code  string `json:"code"`
		Error struct {
			Code   string `json:"code"`
			Status int    `json:"http_status"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return "", 0
	}
	if isOfficialErrorCode(envelope.Error.Code) {
		return envelope.Error.Code, envelope.Error.Status
	}
	if isOfficialErrorCode(envelope.Code) {
		return envelope.Code, 0
	}
	return "", 0
}

// progressDisplayCardPayload renders a clean AdaptiveCard 1.5 (octo/v1) display
// fallback card from the already-sanitized public progressData map. It NEVER
// includes raw chain-of-thought, tool arguments, retrieved snippets, or
// internal hostnames.
func progressDisplayCardPayload(data map[string]any) map[string]any {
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
