package octointegration

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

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

var relayUnsafeText = regexp.MustCompile(`(?i)@|://|www\.|(?:\d{1,3}\.){3}\d{1,3}|bf_|bearer\s|private key|\[relay_done\]|\[图片\]|[<>]`)

var relayDigitRun = regexp.MustCompile(`(?:\d[ -]?){7,}\d`)

var relayISODateCompact = regexp.MustCompile(`^(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])$`)

var relayBareHost = regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b`)

var relayAddressSuffix = regexp.MustCompile(`^(?:[/\\]|[:#?][a-zA-Z0-9_])`)

func hasUnsafeDigitRun(text string) bool {
	for _, match := range relayDigitRun.FindAllString(text, -1) {
		if relayISODateCompact.MatchString(match) {
			continue
		}
		return true
	}
	return false
}

// A filename in delivery instructions must not hide the external directory.
// Exempt only plain file labels. Check protocols, credentials, and other
// addresses separately on the complete text.
func unsafeRelayText(text string, question bool) bool {
	if relayUnsafeText.MatchString(text) || hasUnsafeDigitRun(text) {
		return true
	}
	for _, span := range relayBareHost.FindAllStringIndex(text, -1) {
		if !question {
			return true
		}
		_, suffix, _ := strings.Cut(text[span[0]:span[1]], ".")
		switch strings.ToLower(suffix) {
		case "txt", "csv", "tsv", "json", "jsonl", "pdf", "docx", "doc", "xls", "xlsx", "ppt", "pptx", "png", "jpg", "jpeg", "webp",
			"md", "yaml", "yml", "sql", "log", "go", "py", "js", "ts", "zip":
		default:
			return true
		}
		if relayAddressSuffix.MatchString(text[span[1]:]) {
			return true
		}
	}
	return false
}

// RelayDisclosureSafe validates outbound questions and configuration fields.
func RelayDisclosureSafe(raw string, question bool) bool {
	if len(raw) > 64<<10 || !utf8.ValidString(raw) {
		return false
	}
	text := strings.TrimSpace(norm.NFKC.String(raw))
	if question {
		if stripped, ok := types.StripTurnRestrictionPrefix(text); ok {
			text = strings.TrimSpace(stripped)
		}
	}
	if text == "" || utf8.RuneCountInString(text) > 2200 || strings.Contains(text, types.RedactedMemoryPlaceholder) ||
		strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && !unicode.IsSpace(r) }) >= 0 {
		return false
	}
	if _, changed := types.RedactRelayDisclosure(text); changed || unsafeRelayText(text, question) ||
		unsafeRelayText(strings.Join(strings.Fields(text), " "), question) {
		return false
	}
	if question {
		return !strings.HasPrefix(text, "/")
	}
	return true
}
