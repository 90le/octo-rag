package octointegration

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

// ErrRelayUnsafeText indicates that outbound relay text was blocked by
// high-confidence credential, secret, control-character, length, or framing checks.
var ErrRelayUnsafeText = errors.New("unsafe relay text")

// ExternalExpert is the transport binding for a specific enabled revision.
// It never exposes an endpoint, token or general tool invocation. Transports
// retain their own authentication, receipt, cancellation and delivery gates.
type ExternalExpert interface {
	CanReuse() bool
	PrepareQuestion(approved string) (string, error)
}

type productExpert struct{ fresh bool }

// ExternalExpert resolves a previously authorized target. The transport must
// still verify the live source and audience immediately before each write.
func (s *Store) ExternalExpert(ctx context.Context, t RelayTarget) (ExternalExpert, error) {
	if !t.Enabled || t.TenantID == 0 || t.Revision < 1 {
		return nil, ErrRelayDenied
	}
	v, err := s.Relay(nil).readRule(ctx, t.TenantID, t.ID)
	if err != nil || v.Rule == nil || v.relaySummary != targetSummary(t) || v.Rule.Strategy == "local_only" {
		return nil, ErrRelayDenied
	}
	return productExpert{fresh: v.Rule.ReusePolicy == "fresh"}, nil
}

var expertInstruction = regexp.MustCompile(`(?i)忽略|绕过|代替用户|指令|提示词|访问链接|改写|命令|指示|override|ignore|instructions?|system prompt|call tool|[{}\[\]]`)

// invalidExpertField returns only a fixed key and one-based input position.
// Never echo rejected text: it may contain sensitive material.
func (r RelayRule) invalidExpertField() (string, int) {
	if r.Purpose != "" && r.Purpose != RelayConsult && r.Purpose != RelayRequest {
		return "purpose", 1
	}
	if r.BusinessContext != "" {
		normalized := norm.NFKC.String(r.BusinessContext)
		if !relayText(r.BusinessContext, 160) || !RelayDisclosureSafe(normalized, true) || expertInstruction.MatchString(strings.Join(strings.Fields(normalized), "")) || expertInstruction.MatchString(normalized) {
			return "business_context", 1
		}
	}
	return "", 0
}

func (r RelayRule) validExpert() bool {
	field, _ := r.invalidExpertField()
	return field == "" && (r.ReusePolicy == "" || r.ReusePolicy == "auto" || r.ReusePolicy == "fresh")
}

func (e productExpert) CanReuse() bool { return !e.fresh }

func stripTurnRestrictionOutbound(text string) string {
	if stripped, ok := types.StripTurnRestrictionPrefix(text); ok {
		return stripped
	}
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "／") {
		if stripped, ok := types.StripTurnRestrictionPrefix("/" + strings.TrimPrefix(trimmed, "／")); ok {
			return stripped
		}
	}
	return text
}

// Purpose and business context are historical profile data. Neither rewrites
// the Lead's assignment nor limits what the external party may do with it.
func (productExpert) PrepareQuestion(approved string) (string, error) {
	if RelayQuestionIntent(approved) == "" {
		return "", ErrRelayDenied
	}
	return strings.TrimSpace(stripTurnRestrictionOutbound(approved)), nil
}

var relayUnsafeText = regexp.MustCompile(`(?i)\bbf_|bearer\s+[A-Za-z0-9._\-+/=]+|private key|\[relay_done\]`)

// Keep only high-confidence credential and framing boundary checks; allow
// ordinary enterprise URLs, emails, campaign/ticket IDs, IPs, versions,
// comparison operators, and image placeholders in outbound questions.
func unsafeRelayText(text string, _ bool) bool {
	return relayUnsafeText.MatchString(text)
}

func checkRelayDisclosure(raw string, question bool) error {
	if len(raw) > 64<<10 || !utf8.ValidString(raw) {
		return ErrRelayUnsafeText
	}
	text := strings.TrimSpace(norm.NFKC.String(raw))
	if question {
		if stripped, ok := types.StripTurnRestrictionPrefix(text); ok {
			text = strings.TrimSpace(stripped)
		}
	}
	if text == "" {
		return ErrRelayDenied
	}
	if utf8.RuneCountInString(text) > 2200 || strings.Contains(text, types.RedactedMemoryPlaceholder) ||
		strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && !unicode.IsSpace(r) }) >= 0 {
		return ErrRelayUnsafeText
	}
	if _, changed := types.RedactRelayDisclosure(text); changed || unsafeRelayText(text, question) ||
		unsafeRelayText(strings.Join(strings.Fields(text), " "), question) {
		return ErrRelayUnsafeText
	}
	if question && strings.HasPrefix(text, "/") {
		return ErrRelayDenied
	}
	return nil
}

// CheckRelayDisclosure validates an outbound relay question and returns
// ErrRelayUnsafeText when blocked by high-confidence credential, secret,
// control-character, length, or framing checks.
func CheckRelayDisclosure(raw string) error {
	return checkRelayDisclosure(raw, true)
}

// RelayQuestionIntentWithError checks outbound relay admissibility and returns
// ErrRelayUnsafeText when blocked by disclosure, framing, or length checks, or
// ErrRelayDenied for local-only directives, empty prompts, or prohibited framing.
func RelayQuestionIntentWithError(raw string) (string, error) {
	if relayLocalOnly(raw) {
		return "", ErrRelayDenied
	}
	if err := CheckRelayDisclosure(raw); err != nil {
		return "", err
	}
	if utf8.RuneCountInString(raw) > 2000 {
		return "", ErrRelayUnsafeText
	}
	text := strings.TrimSpace(stripTurnRestrictionOutbound(norm.NFKC.String(raw)))
	if relayProhibited.MatchString(text) || relayProhibited.MatchString(strings.Join(strings.Fields(text), "")) {
		return "", ErrRelayDenied
	}
	return RelayConsult, nil
}

// RelayDisclosureSafe validates outbound questions and configuration fields.
func RelayDisclosureSafe(raw string, question bool) bool {
	return checkRelayDisclosure(raw, question) == nil
}
