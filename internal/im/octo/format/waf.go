package format

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime"
	"strings"
	"sync"
	"time"
)

const (
	httpStatusBadRequest = 400
	httpStatusForbidden  = 403

	defaultWafFallbackCooldown = 10 * time.Minute
)

// CardRenderMode describes the active degradation tier for auxiliary Octo cards.
// Transitions are strictly monotonic downward under WAF/validation errors:
// compact -> display -> typing.
type CardRenderMode string

// CardMode is an alias for CardRenderMode for concise callers.
type CardMode = CardRenderMode

// Supported card render modes for WafFallbackState.
const (
	// CardModeCompact renders template-ref interactive progress cards.
	CardModeCompact CardRenderMode = "compact"
	// CardModeDisplay renders octo/v1 AdaptiveCard 1.5 display fallback cards.
	CardModeDisplay CardRenderMode = "display"
	// CardModeTyping skips card messages and relies on ephemeral typing state.
	CardModeTyping CardRenderMode = "typing"
)

// WafErrorLike exposes structured HTTP status metadata for pure WAF
// classification without coupling package format to net/http.
type WafErrorLike interface {
	HTTPStatus() int
	HTTPContentType() string
	OfficialErrorCode() string
	HasHTMLBody() bool
}

// WafFallbackDecision describes the pure state transition decision for an error.
type WafFallbackDecision struct {
	NextMode CardRenderMode
	Degraded bool
	Reason   string
}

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
	ignore400  func(error) bool
}

// NewWafFallbackState creates a state machine starting in compact card mode.
func NewWafFallbackState() *WafFallbackState {
	return &WafFallbackState{
		mode:     CardModeCompact,
		cooldown: defaultWafFallbackCooldown,
		now:      time.Now,
	}
}

// NewWafFallbackStateWithOptions creates a state machine with custom cooldown,
// clock, and optional 400-exclusion predicate.
func NewWafFallbackStateWithOptions(
	cooldown time.Duration,
	now func() time.Time,
	ignore400 func(error) bool,
) *WafFallbackState {
	if cooldown <= 0 {
		cooldown = defaultWafFallbackCooldown
	}
	if now == nil {
		now = time.Now
	}
	return &WafFallbackState{
		mode:      CardModeCompact,
		cooldown:  cooldown,
		now:       now,
		ignore400: ignore400,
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

// EvaluateWafTransition computes the next card render mode for attemptedMode
// and err without mutating any state.
func EvaluateWafTransition(
	currentMode, attemptedMode CardRenderMode,
	err error,
	ignore400 func(error) bool,
) WafFallbackDecision {
	if currentMode == "" {
		currentMode = CardModeCompact
	}
	// Hard security boundary: official Octo business 403 errors MUST fail closed.
	if IsOfficialBusiness403(err) {
		return WafFallbackDecision{NextMode: currentMode}
	}
	if IsWafBlockSignal(err) {
		switch attemptedMode {
		case CardModeCompact:
			if currentMode == CardModeCompact {
				return WafFallbackDecision{NextMode: CardModeDisplay, Degraded: true, Reason: "waf_403_compact"}
			}
		case CardModeDisplay:
			if currentMode != CardModeTyping {
				return WafFallbackDecision{NextMode: CardModeTyping, Degraded: true, Reason: "waf_403_display"}
			}
		}
		return WafFallbackDecision{NextMode: currentMode}
	}
	if attemptedMode == CardModeCompact && IsCompactCardValidation400(err) && (ignore400 == nil || !ignore400(err)) {
		if currentMode == CardModeCompact {
			return WafFallbackDecision{NextMode: CardModeDisplay, Degraded: true, Reason: "compact_400"}
		}
	}
	return WafFallbackDecision{NextMode: currentMode}
}

// RecordFailureDecision inspects an API error returned for attemptedMode and
// returns the full WafFallbackDecision.
func (w *WafFallbackState) RecordFailureDecision(attemptedMode CardRenderMode, err error) WafFallbackDecision {
	if w == nil {
		return WafFallbackDecision{NextMode: CardModeCompact}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mode == "" {
		w.mode = CardModeCompact
	}
	decision := EvaluateWafTransition(w.mode, attemptedMode, err, w.ignore400)
	if decision.Degraded {
		w.mode = decision.NextMode
		w.reason = decision.Reason
		w.degradedAt = w.currentTime()
	}
	return decision
}

// RecordFailure inspects an API error returned for attemptedMode and degrades
// the state only when the error is a verified WAF block or compact-card 400
// validation failure. Official business 403 errors never trigger fallback.
func (w *WafFallbackState) RecordFailure(attemptedMode CardRenderMode, err error) (CardRenderMode, bool) {
	d := w.RecordFailureDecision(attemptedMode, err)
	return d.NextMode, d.Degraded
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

// IsOfficialErrorCode reports whether code matches Octo's official structured
// business/platform error namespaces (`err.shared.*` or `err.server.*`).
func IsOfficialErrorCode(code string) bool {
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

func asWafError(err error) (WafErrorLike, bool) {
	var target WafErrorLike
	if err == nil || !errors.As(err, &target) || target == nil {
		return nil, false
	}
	return target, true
}

// IsOfficialBusiness403 returns true for HTTP 403 responses carrying an
// official Octo JSON error code (`err.shared.*` / `err.server.*`). Such errors
// represent real authorization or business rejections and MUST ALWAYS fail closed.
func IsOfficialBusiness403(err error) bool {
	status, ok := asWafError(err)
	if !ok || status.HTTPStatus() != httpStatusForbidden {
		return false
	}
	return IsOfficialErrorCode(status.OfficialErrorCode())
}

// IsWafBlockSignal returns true ONLY for HTTP 403 responses that are clearly
// non-official/HTML WAF blocks (HTML body, text/html content type, or non-JSON
// proxy/WAF block without an official error code). Official JSON 403 errors
// and unrecognized JSON 403 errors always return false (fail closed).
func IsWafBlockSignal(err error) bool {
	status, ok := asWafError(err)
	if !ok || status.HTTPStatus() != httpStatusForbidden {
		return false
	}
	if IsOfficialErrorCode(status.OfficialErrorCode()) {
		return false
	}
	if status.HasHTMLBody() || IsHTMLContentType(status.HTTPContentType()) {
		return true
	}
	return !IsJSONContentType(status.HTTPContentType())
}

// IsCompactCardValidation400 returns true for HTTP 400 card validation errors
// on compact template-ref payloads (excluding file_type_unsupported and
// query_failed official codes).
func IsCompactCardValidation400(err error) bool {
	status, ok := asWafError(err)
	if !ok || status.HTTPStatus() != httpStatusBadRequest {
		return false
	}
	switch status.OfficialErrorCode() {
	case "err.server.bot_api.file_type_unsupported", "err.server.bot_api.query_failed":
		return false
	}
	return true
}

// IsJSONContentType reports whether raw declares a JSON MIME type.
func IsJSONContentType(raw string) bool {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// IsHTMLContentType reports whether raw declares an HTML MIME type.
func IsHTMLContentType(raw string) bool {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	return mediaType == "text/html" || mediaType == "application/xhtml+xml"
}

// LooksLikeHTML inspects up to the first 512 bytes of body for HTML tags.
func LooksLikeHTML(body []byte) bool {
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

// ExtractOfficialErrorCode parses only validated official error codes
// (`err.shared.*` / `err.server.*`) and optional inner http_status from a
// bounded JSON error response without retaining any message or body text.
func ExtractOfficialErrorCode(body []byte) (string, int) {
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
	if IsOfficialErrorCode(envelope.Error.Code) {
		return envelope.Error.Code, envelope.Error.Status
	}
	if IsOfficialErrorCode(envelope.Code) {
		return envelope.Code, 0
	}
	return "", 0
}
