package octo

import (
	"errors"

	"github.com/Tencent/WeKnora/internal/im/octo/format"
)

// CardRenderMode describes the active degradation tier for auxiliary Octo cards.
type CardRenderMode = format.CardRenderMode

// Supported card render modes for WafFallbackState.
const (
	// CardModeCompact renders Compact AdaptiveCard 1.5 progress cards with Action.ToggleVisibility.
	CardModeCompact = format.CardModeCompact
	// CardModeDisplay renders flat octo/v1 AdaptiveCard 1.5 display fallback cards.
	CardModeDisplay = format.CardModeDisplay
	// CardModeTyping skips card messages and relies on ephemeral typing state.
	CardModeTyping = format.CardModeTyping
)

// WafFallbackState tracks elastic card degradation (`compact -> display -> typing`)
// when an intermediate WAF blocks card payloads or rejects compact template-ref
// syntax. Official Octo business 403 errors (`err.shared.*` / `err.server.*`)
// MUST NEVER trigger fallback and always fail closed.
type WafFallbackState = format.WafFallbackState

// NewWafFallbackState creates a state machine starting in compact card mode.
func NewWafFallbackState() *WafFallbackState {
	return format.NewWafFallbackStateWithOptions(0, nil, func(err error) bool {
		return errors.Is(err, errUnsupportedFileType) || errors.Is(err, errRelayQueryFailed)
	})
}

func isOfficialBusiness403(err error) bool {
	return format.IsOfficialBusiness403(err)
}

func isWafBlockSignal(err error) bool {
	return format.IsWafBlockSignal(err)
}

func isCompactCardValidation400(err error) bool {
	if errors.Is(err, errUnsupportedFileType) || errors.Is(err, errRelayQueryFailed) {
		return false
	}
	return format.IsCompactCardValidation400(err)
}

func progressDisplayCardPayload(data map[string]any) map[string]any {
	return format.ProgressDisplayCardPayload(data)
}
