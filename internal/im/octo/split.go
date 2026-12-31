package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

const (
	// octoSegmentTargetRunes keeps each message comfortable to read in chat and
	// safely below octo-server's LargePayloadThreshold (10 KiB) even for dense
	// 3-byte CJK text plus quote/mention overhead.
	octoSegmentTargetRunes = 1800
	// octoHardMaxContentRunes stays strictly below octo-server's
	// TextContentMaxRunes (4000) so "...[消息过大]" truncation never triggers.
	octoHardMaxContentRunes = 3500
	// octoHardMaxPayloadBytes stays strictly below octo-server's
	// LargePayloadThreshold (10 * 1024 = 10,240 bytes) so reply enrichment is
	// preserved and TruncatedPayload is never triggered.
	octoHardMaxPayloadBytes = 9 * 1024
	// octoMaxInlineSegments is the overflow threshold N: replies requiring more
	// than 5 segments (~9,000+ runes) convert to a .md attachment when allowed.
	octoMaxInlineSegments = 5
	// octoQuotePayloadCompactBytes compacts oversized embedded reply.payload
	// previews so a huge user question never starves the reply byte budget.
	octoQuotePayloadCompactBytes = 1500
	// octoQuotePreviewMaxRunes caps the preview text in a compacted reply quote.
	octoQuotePreviewMaxRunes = 300
	// octoOverflowLeadPreviewRunes bounds the opening excerpt shown in the
	// lead-in text message accompanying an overflow .md attachment.
	octoOverflowLeadPreviewRunes = 500
	// octoDefaultSegmentDelay throttles consecutive multi-segment sends to
	// avoid octo-server Bot UID rate-limit (HTTP 429) bursts.
	octoDefaultSegmentDelay = 150 * time.Millisecond
)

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

// compactOriginalQuotePayload returns the original message payload for reply
// quoting. Normal-sized payloads are kept verbatim; oversized payloads are
// compacted to a bounded preview so every reply segment stays under 10 KiB.
func compactOriginalQuotePayload(raw string) map[string]json.RawMessage {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var original map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &original) != nil || len(original) == 0 {
		return nil
	}
	if len(raw) <= octoQuotePayloadCompactBytes {
		return original
	}
	var parsed wire.Payload
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return nil
	}
	if text := strings.TrimSpace(parsed.Text()); text != "" {
		preview := truncateOctoRunes(text, octoQuotePreviewMaxRunes)
		if utf8.RuneCountInString(text) > octoQuotePreviewMaxRunes {
			preview += "…"
		}
		encoded, err := json.Marshal(preview)
		if err == nil {
			return map[string]json.RawMessage{
				"type":    json.RawMessage("1"),
				"content": encoded,
			}
		}
	}
	msgType := parsed.Type
	if msgType <= 0 {
		msgType = 1
	}
	out := map[string]json.RawMessage{
		"type": json.RawMessage(fmt.Sprintf("%d", msgType)),
	}
	if name := strings.TrimSpace(parsed.Name); name != "" {
		if encoded, err := json.Marshal(truncateOctoRunes(name, 120)); err == nil {
			out["name"] = encoded
		}
	}
	if _, hasName := out["name"]; !hasName {
		out["content"] = json.RawMessage(`"[引用消息]"`)
	}
	return out
}

func truncateOctoRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func encodedPayloadBytes(payload map[string]any) int {
	raw, err := json.Marshal(payload)
	if err != nil {
		return octoHardMaxPayloadBytes + 1
	}
	return len(raw)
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

type octoSplitOptions struct {
	TargetRunes     int
	MaxRunes        int
	MaxPayloadBytes int
	// BuildPayload constructs the exact outgoing payload for segment index
	// (0-based) so byte and rune budgets account for @mention, reply quotes,
	// and JSON escaping. If nil, defaults to {"type": 1, "content": text}.
	BuildPayload func(segIndex int, text string) map[string]any
	// ProtectedTokens are literal substrings (such as "@联系人") that should
	// not be cut through when splitting a long line.
	ProtectedTokens []string
}

func (o octoSplitOptions) normalized() octoSplitOptions {
	if o.TargetRunes <= 0 {
		o.TargetRunes = octoSegmentTargetRunes
	}
	if o.MaxRunes <= 0 || o.MaxRunes > octoHardMaxContentRunes {
		o.MaxRunes = octoHardMaxContentRunes
	}
	if o.TargetRunes > o.MaxRunes {
		o.TargetRunes = o.MaxRunes
	}
	if o.MaxPayloadBytes <= 0 || o.MaxPayloadBytes > octoHardMaxPayloadBytes {
		o.MaxPayloadBytes = octoHardMaxPayloadBytes
	}
	if o.BuildPayload == nil {
		o.BuildPayload = func(_ int, text string) map[string]any {
			return map[string]any{"type": 1, "content": text}
		}
	}
	return o
}

func (o octoSplitOptions) fits(segIndex int, text string) bool {
	if utf8.RuneCountInString(text) > o.TargetRunes {
		return false
	}
	payload := o.BuildPayload(segIndex, text)
	if content, ok := payload["content"].(string); ok {
		if utf8.RuneCountInString(content) > o.MaxRunes {
			return false
		}
	}
	return encodedPayloadBytes(payload) <= o.MaxPayloadBytes
}

// SplitOctoMessage splits long Markdown/text content into tidy segments that
// stay under Octo's rune and serialized JSON payload limits, preserving
// paragraphs, tables, and fenced code blocks across segment boundaries.
func SplitOctoMessage(text string, maxRunes int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	target := maxRunes
	if target <= 0 {
		target = octoSegmentTargetRunes
	}
	if target > octoHardMaxContentRunes {
		target = octoHardMaxContentRunes
	}
	return splitOctoSegments(text, octoSplitOptions{
		TargetRunes:     target,
		MaxRunes:        octoHardMaxContentRunes,
		MaxPayloadBytes: octoHardMaxPayloadBytes,
	})
}

type mdBlockKind int

const (
	mdBlockParagraph mdBlockKind = iota
	mdBlockCode
	mdBlockTable
)

type mdBlock struct {
	kind        mdBlockKind
	raw         string
	fence       string // closing fence marker for code blocks (e.g. "```" or "~~~")
	opener      string // full opening fence line for code blocks (e.g. "```go")
	codeLines   []string
	tableHeader string   // first two lines (header + separator) for Markdown tables
	tableRows   []string // data rows after the separator
}

func parseMarkdownBlocks(text string) []mdBlock {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var blocks []mdBlock
	var para []string

	flushPara := func() {
		if len(para) == 0 {
			return
		}
		joined := strings.TrimRight(strings.Join(para, "\n"), " \t")
		if strings.TrimSpace(joined) != "" {
			blocks = append(blocks, mdBlock{kind: mdBlockParagraph, raw: joined})
		}
		para = para[:0]
	}

	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			flushPara()
			i++
			continue
		}
		if fenceChar, fenceLen, ok := parseFenceOpen(trimmed); ok {
			flushPara()
			opener := strings.TrimRight(line, " \t")
			fence := strings.Repeat(string(fenceChar), fenceLen)
			var body []string
			i++
			for i < len(lines) {
				if isFenceClose(strings.TrimSpace(lines[i]), fenceChar, fenceLen) {
					i++
					break
				}
				body = append(body, lines[i])
				i++
			}
			raw := opener + "\n" + strings.Join(body, "\n") + "\n" + fence
			if len(body) == 0 {
				raw = opener + "\n" + fence
			}
			blocks = append(blocks, mdBlock{
				kind:      mdBlockCode,
				raw:       raw,
				fence:     fence,
				opener:    opener,
				codeLines: body,
			})
			continue
		}
		if i+1 < len(lines) && isTableHeaderPair(lines[i], lines[i+1]) {
			flushPara()
			header := lines[i] + "\n" + lines[i+1]
			var rows []string
			i += 2
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if t == "" || !strings.Contains(t, "|") {
					break
				}
				rows = append(rows, lines[i])
				i++
			}
			raw := header
			if len(rows) > 0 {
				raw += "\n" + strings.Join(rows, "\n")
			}
			blocks = append(blocks, mdBlock{
				kind:        mdBlockTable,
				raw:         raw,
				tableHeader: header,
				tableRows:   rows,
			})
			continue
		}
		para = append(para, line)
		i++
	}
	flushPara()
	return blocks
}

func parseFenceOpen(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// Per CommonMark, backtick fence info strings cannot contain backticks.
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

func isFenceClose(trimmed string, ch byte, minLen int) bool {
	if len(trimmed) < minLen {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func isTableHeaderPair(headerLine, sepLine string) bool {
	if !strings.Contains(headerLine, "|") {
		return false
	}
	sep := strings.TrimSpace(sepLine)
	if !strings.Contains(sep, "|") || !strings.Contains(sep, "-") {
		return false
	}
	for _, r := range sep {
		switch r {
		case '|', '-', ':', ' ', '\t':
		default:
			return false
		}
	}
	return true
}

// splitOctoSegments splits text into one or more segments guaranteed to satisfy
// both rune and serialized JSON payload limits. Short messages that already fit
// in segment 0 are returned verbatim as a single-element slice.
func splitOctoSegments(text string, opts octoSplitOptions) []string {
	opts = opts.normalized()
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if opts.fits(0, text) {
		return []string{text}
	}

	blocks := parseMarkdownBlocks(text)
	if len(blocks) == 0 {
		return splitOversizedLine(text, 0, opts)
	}

	var segments []string
	cur := ""

	flush := func() {
		if strings.TrimSpace(cur) != "" {
			segments = append(segments, cur)
		}
		cur = ""
	}

	for _, blk := range blocks {
		segIdx := len(segments)
		if cur == "" {
			if opts.fits(segIdx, blk.raw) {
				cur = blk.raw
				continue
			}
		} else {
			joined := cur + "\n\n" + blk.raw
			if opts.fits(segIdx, joined) {
				cur = joined
				continue
			}
			// If a short intro paragraph precedes an oversized paragraph block,
			// split them together instead of emitting an orphaned tiny bubble.
			if blk.kind == mdBlockParagraph && !opts.fits(segIdx+1, blk.raw) {
				pieces := splitOversizedParagraphBlock(joined, segIdx, opts)
				cur = ""
				for i, piece := range pieces {
					if strings.TrimSpace(piece) == "" {
						continue
					}
					if i == len(pieces)-1 {
						cur = piece
					} else {
						segments = append(segments, piece)
					}
				}
				continue
			}
			flush()
			segIdx = len(segments)
			if opts.fits(segIdx, blk.raw) {
				cur = blk.raw
				continue
			}
		}

		// Oversized single block: split according to Markdown block kind.
		var pieces []string
		switch blk.kind {
		case mdBlockCode:
			pieces = splitOversizedCodeBlock(blk, segIdx, opts)
		case mdBlockTable:
			pieces = splitOversizedTableBlock(blk, segIdx, opts)
		default:
			pieces = splitOversizedParagraphBlock(blk.raw, segIdx, opts)
		}
		for i, piece := range pieces {
			if strings.TrimSpace(piece) == "" {
				continue
			}
			if i == len(pieces)-1 {
				cur = piece
			} else {
				segments = append(segments, piece)
			}
		}
	}
	flush()
	if len(segments) == 0 {
		return []string{text}
	}
	return segments
}

func splitOversizedCodeBlock(blk mdBlock, startIdx int, opts octoSplitOptions) []string {
	wrap := func(body string) string {
		if body == "" {
			return blk.opener + "\n" + blk.fence
		}
		return blk.opener + "\n" + body + "\n" + blk.fence
	}
	// If the fence wrapper itself cannot leave safe room for content (e.g. a
	// pathological multi-thousand-character info string), degrade to plain
	// paragraph/line splitting so original text is preserved under hard caps.
	overheadRunes := utf8.RuneCountInString(blk.opener) + 1 + 1 + utf8.RuneCountInString(blk.fence)
	if overheadRunes+16 > opts.TargetRunes || !opts.fits(startIdx, wrap("x")) {
		return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
	}
	if len(blk.codeLines) == 0 {
		empty := wrap("")
		if opts.fits(startIdx, empty) {
			return []string{empty}
		}
		return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
	}

	var parts []string
	cur := ""
	segIdx := startIdx

	flush := func() {
		if cur != "" {
			parts = append(parts, wrap(cur))
			cur = ""
			segIdx++
		}
	}

	for _, line := range blk.codeLines {
		cand := line
		if cur != "" {
			cand = cur + "\n" + line
		}
		if opts.fits(segIdx, wrap(cand)) {
			cur = cand
			continue
		}
		if cur != "" {
			flush()
			if opts.fits(segIdx, wrap(line)) {
				cur = line
				continue
			}
		}
		// Single ultra-long line inside a fenced code block.
		if !opts.fits(segIdx, wrap("x")) {
			return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
		}
		wrappedOpts := opts
		wrappedOpts.BuildPayload = func(i int, s string) map[string]any {
			return opts.BuildPayload(i, wrap(s))
		}
		wrappedOpts.TargetRunes = opts.TargetRunes - overheadRunes
		lineParts := splitOversizedLine(line, segIdx, wrappedOpts)
		for _, lp := range lineParts {
			wrapped := wrap(lp)
			if !opts.fits(segIdx, wrapped) {
				// Defensive fallback: never emit an oversized fenced piece.
				plain := splitOversizedLine(wrapped, segIdx, opts)
				parts = append(parts, plain...)
				segIdx += len(plain)
				continue
			}
			parts = append(parts, wrapped)
			segIdx++
		}
	}
	flush()
	if len(parts) == 0 {
		return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
	}
	return parts
}

func splitOversizedTableBlock(blk mdBlock, startIdx int, opts octoSplitOptions) []string {
	// If the table header + separator alone does not fit, degrade the entire
	// table to plain paragraph/line splitting so header & all rows stay intact.
	if len(blk.tableRows) == 0 || !opts.fits(startIdx, blk.tableHeader) {
		return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
	}
	var parts []string
	segIdx := startIdx
	cur := blk.tableHeader
	hasRow := false

	flush := func() {
		if hasRow {
			parts = append(parts, cur)
			segIdx++
		}
		cur = blk.tableHeader
		hasRow = false
	}

	for _, row := range blk.tableRows {
		cand := cur + "\n" + row
		if opts.fits(segIdx, cand) {
			cur = cand
			hasRow = true
			continue
		}
		if hasRow {
			flush()
			cand = blk.tableHeader + "\n" + row
			if opts.fits(segIdx, cand) {
				cur = cand
				hasRow = true
				continue
			}
		}
		// Header + single row exceeds budget: emit header first if not yet emitted,
		// then split the oversized row cleanly without ever dropping the header.
		if len(parts) == 0 && !hasRow {
			if !opts.fits(segIdx, blk.tableHeader) {
				return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
			}
			parts = append(parts, blk.tableHeader)
			segIdx++
		}
		rowParts := splitOversizedLine(row, segIdx, opts)
		for _, rp := range rowParts {
			parts = append(parts, rp)
			segIdx++
		}
		cur = blk.tableHeader
		hasRow = false
	}
	flush()
	if len(parts) == 0 {
		return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
	}
	return parts
}

func splitOversizedParagraphBlock(raw string, startIdx int, opts octoSplitOptions) []string {
	lines := strings.Split(raw, "\n")
	var parts []string
	cur := ""
	segIdx := startIdx

	flush := func() {
		if strings.TrimSpace(cur) != "" {
			parts = append(parts, cur)
			segIdx++
		}
		cur = ""
	}

	for _, line := range lines {
		cand := line
		if cur != "" {
			cand = cur + "\n" + line
		}
		if opts.fits(segIdx, cand) {
			cur = cand
			continue
		}
		if cur != "" {
			flush()
			if opts.fits(segIdx, line) {
				cur = line
				continue
			}
		}
		lineParts := splitOversizedLine(line, segIdx, opts)
		for i, lp := range lineParts {
			if strings.TrimSpace(lp) == "" {
				continue
			}
			if i == len(lineParts)-1 {
				cur = lp
			} else {
				parts = append(parts, lp)
				segIdx++
			}
		}
	}
	flush()
	return parts
}

type byteRange struct{ start, end int }

func findProtectedRanges(s string, tokens []string) []byteRange {
	if len(tokens) == 0 || s == "" {
		return nil
	}
	var ranges []byteRange
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		offset := 0
		for offset < len(s) {
			idx := strings.Index(s[offset:], tok)
			if idx < 0 {
				break
			}
			start := offset + idx
			ranges = append(ranges, byteRange{start: start, end: start + len(tok)})
			offset = start + len(tok)
		}
	}
	return ranges
}

func adjustForProtected(cut int, ranges []byteRange) int {
	for _, r := range ranges {
		if cut > r.start && cut < r.end {
			if r.start > 0 {
				return r.start
			}
			return cut
		}
	}
	return cut
}

// splitOversizedLine splits a single long line using binary search over a
// bounded prefix of UTF-8 rune offsets so work stays O(N) and every emitted
// piece strictly satisfies opts.fits(segIdx, s), preferring sentence
// punctuation or whitespace boundaries while keeping protected tokens intact.
func splitOversizedLine(line string, startIdx int, opts octoSplitOptions) []string {
	var parts []string
	rest := line
	segIdx := startIdx

	maxTokBytes := 0
	for _, tok := range opts.ProtectedTokens {
		if len(tok) > maxTokBytes {
			maxTokBytes = len(tok)
		}
	}

	for len(rest) > 0 {
		// O(1) length guard avoids scanning a huge remaining tail on every iteration.
		if len(rest) <= opts.MaxPayloadBytes && opts.fits(segIdx, rest) {
			parts = append(parts, rest)
			break
		}
		// Only scan at most TargetRunes+1 runes per iteration (strict O(N) total).
		maxWindowRunes := opts.TargetRunes
		if maxWindowRunes <= 0 {
			maxWindowRunes = octoSegmentTargetRunes
		}
		offsets := make([]int, 0, maxWindowRunes+2)
		windowEnd := len(rest)
		for idx := range rest {
			if len(offsets) > maxWindowRunes {
				windowEnd = idx
				break
			}
			offsets = append(offsets, idx)
		}
		offsets = append(offsets, windowEnd)

		// Binary search largest rune index best >= 1 where rest[:offsets[best]] fits.
		// Start at best = 0 so a 1-rune prefix that still violates fits() is detected.
		lo, hi := 1, len(offsets)-1
		best := 0
		for lo <= hi {
			mid := (lo + hi) / 2
			if opts.fits(segIdx, rest[:offsets[mid]]) {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}

		var cut int
		if best > 0 {
			maxCut := offsets[best]
			scanEnd := min(len(rest), windowEnd+maxTokBytes)
			protected := findProtectedRanges(rest[:scanEnd], opts.ProtectedTokens)
			cut = chooseNaturalCut(rest, maxCut, protected)
			if cut <= 0 || cut > maxCut {
				cut = maxCut
			}
		} else {
			// Degenerate overhead where even 1 rune exceeds budget: advance 1 rune
			// to guarantee termination without infinite loops.
			_, cut = utf8.DecodeRuneInString(rest)
		}

		piece := strings.TrimRight(rest[:cut], " \t")
		if piece == "" {
			piece = rest[:cut]
		}
		parts = append(parts, piece)
		rest = strings.TrimLeft(rest[cut:], " \t")
		segIdx++
	}
	return parts
}

func chooseNaturalCut(s string, maxCut int, protected []byteRange) int {
	if maxCut >= len(s) {
		return len(s)
	}
	minCut := maxCut / 2
	// 1. Sentence boundary (CJK or ASCII punctuation followed by space/end).
	bestSentence := -1
	for i, r := range s[:maxCut] {
		next := i + utf8.RuneLen(r)
		if next < minCut {
			continue
		}
		switch r {
		case '。', '！', '？', '；':
			bestSentence = next
		case '.', '!', '?', ';':
			if next == len(s) || s[next] == ' ' || s[next] == '\t' {
				bestSentence = next
			}
		}
	}
	if bestSentence > 0 {
		adj := adjustForProtected(bestSentence, protected)
		if adj >= minCut {
			return adj
		}
	}
	// 2. Whitespace boundary.
	for i := maxCut - 1; i >= minCut; i-- {
		if s[i] == ' ' || s[i] == '\t' {
			adj := adjustForProtected(i+1, protected)
			if adj > 0 {
				return adj
			}
		}
	}
	// 3. Hard cut at rune boundary, respecting protected tokens.
	return adjustForProtected(maxCut, protected)
}

func overflowMarkdownFilename(prefix, content string) string {
	sum := sha256.Sum256([]byte(content))
	if strings.TrimSpace(prefix) == "" {
		prefix = "reply"
	}
	return fmt.Sprintf("%s-%s.md", prefix, hex.EncodeToString(sum[:4]))
}

// buildOverflowLeadIn creates a concise single-segment summary message that
// accompanies an overflow .md attachment so the user immediately sees the
// opening context plus the exact delivered attachment name. Only the leading
// window is passed into Markdown splitting to avoid splitting the full body.
func buildOverflowLeadIn(fullText, deliveredName string, opts octoSplitOptions) string {
	opts = opts.normalized()
	totalRunes := utf8.RuneCountInString(strings.TrimSpace(fullText))
	footer := fmt.Sprintf("\n\n---\n完整内容共约 %d 字，已作为附件 `%s` 发送，请点击附件查看或下载全文。", totalRunes, deliveredName)

	trimmed := strings.TrimSpace(fullText)
	previewTarget := octoOverflowLeadPreviewRunes
	if opts.TargetRunes-utf8.RuneCountInString(footer)-32 < previewTarget {
		previewTarget = opts.TargetRunes - utf8.RuneCountInString(footer) - 32
	}
	if previewTarget < 80 {
		return strings.TrimPrefix(footer, "\n\n---\n")
	}

	// Bound the text fed into splitOctoSegments to avoid splitting the entire
	// document when only segment 0 is needed.
	headSample := truncateOctoRunes(trimmed, previewTarget+400)
	previewOpts := opts
	previewOpts.TargetRunes = previewTarget
	previewOpts.BuildPayload = func(i int, s string) map[string]any {
		return opts.BuildPayload(i, s+footer)
	}
	parts := splitOctoSegments(headSample, previewOpts)
	if len(parts) == 0 {
		return strings.TrimPrefix(footer, "\n\n---\n")
	}
	candidate := strings.TrimSpace(parts[0]) + footer
	if opts.fits(0, candidate) {
		return candidate
	}
	return strings.TrimPrefix(footer, "\n\n---\n")
}
