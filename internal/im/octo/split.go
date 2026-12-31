package octo

import (
	"context"
	"encoding/json"
	"time"
	"unicode/utf16"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

const (
	// octoSegmentTargetRunes keeps each message comfortable to read in chat and
	// safely below octo-server's LargePayloadThreshold (10 KiB) even for dense
	// 3-byte CJK text plus quote/mention overhead.
	octoSegmentTargetRunes = format.SegmentTargetRunes
	// octoHardMaxContentRunes stays strictly below octo-server's
	// TextContentMaxRunes (4000) so "...[消息过大]" truncation never triggers.
	octoHardMaxContentRunes = format.HardMaxContentRunes
	// octoHardMaxPayloadBytes stays strictly below octo-server's
	// LargePayloadThreshold (10 * 1024 = 10,240 bytes) so reply enrichment is
	// preserved and TruncatedPayload is never triggered.
	octoHardMaxPayloadBytes = format.HardMaxPayloadBytes
	// octoMaxInlineSegments is the overflow threshold N: replies requiring more
	// than 5 segments (~9,000+ runes) convert to a .md attachment when allowed.
	octoMaxInlineSegments = format.MaxInlineSegments
	// octoQuotePreviewMaxRunes caps the preview text in a compacted reply quote.
	octoQuotePreviewMaxRunes = format.QuotePreviewMaxRunes
	// octoDefaultSegmentDelay throttles consecutive multi-segment sends to
	// avoid octo-server Bot UID rate-limit (HTTP 429) bursts.
	octoDefaultSegmentDelay = 150 * time.Millisecond
)

type octoSplitOptions = format.SplitOptions

func (a *Adapter) setSegmentDelayForTest(d time.Duration) {
	if a == nil {
		return
	}
	a.segmentDelayOverride = &d
}

func (a *Adapter) sleepSegmentDelay(ctx context.Context) error {
	d := octoDefaultSegmentDelay
	if a != nil && a.segmentDelayOverride != nil {
		d = *a.segmentDelayOverride
	}
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func compactOriginalQuotePayload(raw string) map[string]json.RawMessage {
	return format.CompactQuotePayload(raw)
}

func truncateOctoRunes(s string, maxRunes int) string {
	return format.TruncateRunes(s, maxRunes)
}

func encodedPayloadBytes(payload map[string]any) int {
	return format.EncodedPayloadBytes(payload)
}

func nativeReplyPayload(in *im.IncomingMessage, kind int, text string) (map[string]any, string) {
	return nativeReplyPayloadWithOptions(in, kind, text, true)
}

func buildReplyQuoteObject(in *im.IncomingMessage, original map[string]json.RawMessage) map[string]any {
	if in == nil || in.Extra["octo_card_event_key"] != "" || !wire.DecimalID(in.Extra["octo_message_id"]) {
		return nil
	}
	quote := map[string]any{
		"message_id": in.Extra["octo_message_id"],
		"from_uid":   in.UserID,
		"from_name":  in.UserName,
	}
	if len(original) > 0 {
		quote["payload"] = original
	}
	return quote
}

// nativeReplyPayloadWithOptions builds an Octo type=1 text payload. When
// includeMention is true in groups/subareas, it prepends @UserName and attaches
// the questioner's mention entity. Native reply quoting is attached whenever a
// user-authored original message ID exists (segments 1..N all quote the origin).
func nativeReplyPayloadWithOptions(
	in *im.IncomingMessage,
	kind int,
	text string,
	includeMention bool,
) (map[string]any, string) {
	var original map[string]json.RawMessage
	if in != nil && in.Extra["octo_card_event_key"] == "" {
		original = compactOriginalQuotePayload(in.Extra["octo_original_payload"])
	}
	return nativeReplyPayloadWithQuote(in, kind, text, includeMention, original)
}

func nativeReplyPayloadWithQuote(
	in *im.IncomingMessage,
	kind int,
	text string,
	includeMention bool,
	original map[string]json.RawMessage,
) (map[string]any, string) {
	if in != nil && in.PrivateOriginalReply() {
		return map[string]any{"type": 1, "content": im.PrivateOriginalNotice}, im.PrivateOriginalNotice
	}
	payload := map[string]any{"type": 1}
	if includeMention && kind != 1 && in != nil {
		label := "@" + in.UserName
		if in.UserName == "" {
			label = "@" + in.UserID
		}
		text = label + " " + text
		entity := wire.Entity{UID: in.UserID, Length: len(utf16.Encode([]rune(label)))}
		payload["mention"] = map[string]any{"uids": []string{in.UserID}, "entities": []wire.Entity{entity}}
	}
	payload["content"] = text
	if quote := buildReplyQuoteObject(in, original); quote != nil {
		payload["reply"] = quote
	}
	return payload, text
}

// precomputedReplyBuilder caches the parsed/compacted original quote payload so
// repeated fits() probes during binary search do not re-parse JSON.
func precomputedReplyBuilder(in *im.IncomingMessage, kind int, mentionFirstOnly bool) func(int, string) map[string]any {
	var original map[string]json.RawMessage
	if in != nil && in.Extra["octo_card_event_key"] == "" {
		original = compactOriginalQuotePayload(in.Extra["octo_original_payload"])
	}
	return func(segIndex int, text string) map[string]any {
		includeMention := !mentionFirstOnly || segIndex == 0
		p, _ := nativeReplyPayloadWithQuote(in, kind, text, includeMention, original)
		return p
	}
}

// SplitOctoMessage splits long Markdown/text content into tidy segments that
// stay under Octo's rune and serialized JSON payload limits, preserving
// paragraphs, tables, and fenced code blocks across segment boundaries.
func SplitOctoMessage(text string, maxRunes int) []string {
	return format.SplitMessage(text, maxRunes)
}

func splitOctoSegments(text string, opts octoSplitOptions) []string {
	return format.SplitSegments(text, opts)
}

func overflowMarkdownFilename(prefix, content string) string {
	return format.OverflowMarkdownFilename(prefix, content)
}

func buildOverflowLeadIn(fullText, deliveredName string, opts octoSplitOptions) string {
	return format.BuildOverflowLeadIn(fullText, deliveredName, opts)
}
