package types

import (
	"context"
	"strings"
)

type octoDialogueTurnKey struct{}

// WithOctoDialogueTurn records whether the current turn carries an active
// non-console Octo dialogue principal. Setting active=false explicitly clears
// any inherited parent marker for child or console turns.
func WithOctoDialogueTurn(ctx context.Context, active bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, octoDialogueTurnKey{}, active)
}

// HasOctoDialogueTurn reports whether an active non-console Octo dialogue
// principal is attached to ctx.
func HasOctoDialogueTurn(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	active, _ := ctx.Value(octoDialogueTurnKey{}).(bool)
	return active
}

// IMCurrentTurnGuidance covers scoped IM even when no business principal is attached.
const IMCurrentTurnGuidance = `<im_current_turn>
Only the current user request defines the active goal. Stored questions, answers,
memory, quoted text and past summaries (including Next Steps) are background.
Use them for a clear follow-up or reference. On a topic change do not replay
old answers, resume old actions or search for the previous subject.
For an unrelated file request without a subject, ask what it should contain,
or use neutral samples if the user explicitly requested test files.
</im_current_turn>`

// OctoDialogueGuidance also applies when the channel uses a custom system prompt.
const OctoDialogueGuidance = `<octo_knowledge_dialogue>
Answer the latest user message.
Use relevant details from their conversation and authorized sources to resolve ambiguity.
For a clear question with sufficient evidence, answer directly.
If useful facts are supported but a condition is missing, answer that part first.
Ask one focused question only if the missing condition materially changes the answer or next action.
Name relevant options from the sources and continue the original question only when the user follows up on it.
Treat a quoted reply as context, without granting authority over another person's pending action.
Distinguish incomplete input, source conflict, a complete search with no answer, and permission or retrieval failure.
For a business decision the evidence cannot settle, explain what needs verification and provide the configured contact.
For registration, gather the facts from the message, quote and authorized tools before preparing a preview.
A request alone does not establish that knowledge is missing.
Show the issue preview and its exact confirmation and cancellation commands.
Treat earlier requests to register or update a record as history unless the latest message explicitly continues them.
Never reopen those requests while answering a separate knowledge question.
A native confirmation card can be acted on without a visible user message.
Only report a preview's status when the current turn has verified it.
Report an issue ID only when the confirmation returns a committed issue.
</octo_knowledge_dialogue>`

var historicalPreviewCommands = []string{
	"确认操作",
	"确认执行",
	"确认保存",
	"确认",
	"取消操作",
	"取消",
}

// HasHistoricalPreviewCommand identifies the Octo action snapshot that must
// stay on the client. It does not reflect the current proposal status.
//
// Equivalent to: (?i)(?:确认(?:操作|执行|保存)?|取消(?:操作)?|confirm|cancel)\s+OP-[0-9a-f-]{36}
func HasHistoricalPreviewCommand(text string) bool {
	const opPrefixLen = 3
	const opBodyLen = 36
	for i := 0; i+opPrefixLen+opBodyLen <= len(text); {
		if !isASCIIFoldPrefixAt(text, i, "op-") {
			i++
			continue
		}
		if !isHistoricalOpBody(text[i+opPrefixLen : i+opPrefixLen+opBodyLen]) {
			i += opPrefixLen
			continue
		}
		wsEnd := i
		wsStart := wsEnd
		for wsStart > 0 && isHistoricalRE2Space(text[wsStart-1]) {
			wsStart--
		}
		if wsStart < wsEnd && hasHistoricalCommandSuffix(text[:wsStart]) {
			return true
		}
		i += opPrefixLen
	}
	return false
}

func isHistoricalRE2Space(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\f', '\r':
		return true
	default:
		return false
	}
}

func isHistoricalOpBody(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '-'
		if !isHex {
			return false
		}
	}
	return true
}

func hasHistoricalCommandSuffix(prefix string) bool {
	for _, cmd := range historicalPreviewCommands {
		if strings.HasSuffix(prefix, cmd) {
			return true
		}
	}
	return hasASCIIFoldSuffix(prefix, "confirm") || hasASCIIFoldSuffix(prefix, "cancel")
}

func isASCIIFoldPrefixAt(s string, idx int, lowerTarget string) bool {
	if idx+len(lowerTarget) > len(s) {
		return false
	}
	for i := 0; i < len(lowerTarget); i++ {
		c := s[idx+i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func hasASCIIFoldSuffix(s, lowerTarget string) bool {
	if len(s) < len(lowerTarget) {
		return false
	}
	return isASCIIFoldPrefixAt(s, len(s)-len(lowerTarget), lowerTarget)
}
