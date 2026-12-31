// Package format provides pure, I/O-free formatting, Markdown segmentation,
// rich-media composition, WAF fallback classification, and progress frame
// fingerprinting primitives for the Octo IM adapter.
package format

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// SegmentTargetRunes keeps each message comfortable to read in chat and
	// safely below octo-server's LargePayloadThreshold (10 KiB) even for dense
	// 3-byte CJK text plus quote/mention overhead.
	SegmentTargetRunes = 1800
	// HardMaxContentRunes stays strictly below octo-server's
	// TextContentMaxRunes (4000) so "...[消息过大]" truncation never triggers.
	HardMaxContentRunes = 3500
	// HardMaxPayloadBytes stays strictly below octo-server's
	// LargePayloadThreshold (10 * 1024 = 10,240 bytes) so reply enrichment is
	// preserved and TruncatedPayload is never triggered.
	HardMaxPayloadBytes = 9 * 1024
	// MaxInlineSegments is the overflow threshold N: replies requiring more
	// than 5 segments (~9,000+ runes) convert to a .md attachment when allowed.
	MaxInlineSegments = 5
	// QuotePayloadCompactBytes compacts oversized embedded reply.payload
	// previews so a huge user question never starves the reply byte budget.
	QuotePayloadCompactBytes = 1500
	// QuotePreviewMaxRunes caps the preview text in a compacted reply quote.
	QuotePreviewMaxRunes = 300
	// OverflowLeadPreviewRunes bounds the opening excerpt shown in the
	// lead-in text message accompanying an overflow .md attachment.
	OverflowLeadPreviewRunes = 500
)

type rawQuotePayload struct {
	Type    int             `json:"type"`
	Content json.RawMessage `json:"content"`
	Plain   string          `json:"plain"`
	Name    string          `json:"name"`
}

func (p rawQuotePayload) text() string {
	if p.Type == 14 {
		if strings.TrimSpace(p.Plain) != "" {
			return p.Plain
		}
		var blocks []json.RawMessage
		if json.Unmarshal(p.Content, &blocks) == nil {
			var b strings.Builder
			for _, raw := range blocks {
				var block struct {
					Type string          `json:"type"`
					Text json.RawMessage `json:"text"`
				}
				if json.Unmarshal(raw, &block) != nil {
					continue
				}
				switch block.Type {
				case "text":
					var text string
					if json.Unmarshal(block.Text, &text) == nil {
						b.WriteString(text)
					}
				case "image":
					b.WriteString("[图片]")
				}
			}
			return b.String()
		}
		var text string
		_ = json.Unmarshal(p.Content, &text)
		return text
	}
	var text string
	_ = json.Unmarshal(p.Content, &text)
	return text
}

// CompactQuotePayload returns the original message payload for reply quoting.
// Normal-sized payloads are kept verbatim; oversized payloads are compacted to
// a bounded preview so every reply segment stays under 10 KiB.
func CompactQuotePayload(raw string) map[string]json.RawMessage {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var original map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &original) != nil || len(original) == 0 {
		return nil
	}
	if len(raw) <= QuotePayloadCompactBytes {
		return original
	}
	var parsed rawQuotePayload
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return nil
	}
	if text := strings.TrimSpace(parsed.text()); text != "" {
		preview := TruncateRunes(text, QuotePreviewMaxRunes)
		if utf8.RuneCountInString(text) > QuotePreviewMaxRunes {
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
		if encoded, err := json.Marshal(TruncateRunes(name, 120)); err == nil {
			out["name"] = encoded
		}
	}
	if _, hasName := out["name"]; !hasName {
		out["content"] = json.RawMessage(`"[引用消息]"`)
	}
	return out
}

// TruncateRunes returns the prefix of s containing at most maxRunes Unicode runes.
func TruncateRunes(s string, maxRunes int) string {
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

// EncodedPayloadBytes returns the serialized JSON byte size of payload, or a
// sentinel exceeding HardMaxPayloadBytes if marshaling fails.
func EncodedPayloadBytes(payload map[string]any) int {
	raw, err := json.Marshal(payload)
	if err != nil {
		return HardMaxPayloadBytes + 1
	}
	return len(raw)
}

// SplitOptions configures rune and JSON byte budgets for Markdown splitting.
type SplitOptions struct {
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

// Normalized returns a copy of o with defaults and hard caps applied.
func (o SplitOptions) Normalized() SplitOptions {
	if o.TargetRunes <= 0 {
		o.TargetRunes = SegmentTargetRunes
	}
	if o.MaxRunes <= 0 || o.MaxRunes > HardMaxContentRunes {
		o.MaxRunes = HardMaxContentRunes
	}
	if o.TargetRunes > o.MaxRunes {
		o.TargetRunes = o.MaxRunes
	}
	if o.MaxPayloadBytes <= 0 || o.MaxPayloadBytes > HardMaxPayloadBytes {
		o.MaxPayloadBytes = HardMaxPayloadBytes
	}
	if o.BuildPayload == nil {
		o.BuildPayload = func(_ int, text string) map[string]any {
			return map[string]any{"type": 1, "content": text}
		}
	}
	return o
}

// Fits reports whether text stays within both rune and serialized JSON payload
// limits for the given 0-based segment index.
func (o SplitOptions) Fits(segIndex int, text string) bool {
	if utf8.RuneCountInString(text) > o.TargetRunes {
		return false
	}
	payload := o.BuildPayload(segIndex, text)
	if content, ok := payload["content"].(string); ok {
		if utf8.RuneCountInString(content) > o.MaxRunes {
			return false
		}
	}
	return EncodedPayloadBytes(payload) <= o.MaxPayloadBytes
}

// SplitMessage splits long Markdown/text content into tidy segments that stay
// under Octo's rune and serialized JSON payload limits, preserving paragraphs,
// tables, and fenced code blocks across segment boundaries.
func SplitMessage(text string, maxRunes int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	target := maxRunes
	if target <= 0 {
		target = SegmentTargetRunes
	}
	if target > HardMaxContentRunes {
		target = HardMaxContentRunes
	}
	return SplitSegments(text, SplitOptions{
		TargetRunes:     target,
		MaxRunes:        HardMaxContentRunes,
		MaxPayloadBytes: HardMaxPayloadBytes,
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
	fence       string
	opener      string
	codeLines   []string
	tableHeader string
	tableRows   []string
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

// SplitSegments splits text into one or more segments guaranteed to satisfy
// both rune and serialized JSON payload limits. Short messages that already fit
// in segment 0 are returned verbatim as a single-element slice.
func SplitSegments(text string, opts SplitOptions) []string {
	opts = opts.Normalized()
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if opts.Fits(0, text) {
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
			if opts.Fits(segIdx, blk.raw) {
				cur = blk.raw
				continue
			}
		} else {
			joined := cur + "\n\n" + blk.raw
			if opts.Fits(segIdx, joined) {
				cur = joined
				continue
			}
			if blk.kind == mdBlockParagraph && !opts.Fits(segIdx+1, blk.raw) {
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
			if opts.Fits(segIdx, blk.raw) {
				cur = blk.raw
				continue
			}
		}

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

func splitOversizedCodeBlock(blk mdBlock, startIdx int, opts SplitOptions) []string {
	wrap := func(body string) string {
		if body == "" {
			return blk.opener + "\n" + blk.fence
		}
		return blk.opener + "\n" + body + "\n" + blk.fence
	}
	overheadRunes := utf8.RuneCountInString(blk.opener) + 1 + 1 + utf8.RuneCountInString(blk.fence)
	if overheadRunes+16 > opts.TargetRunes || !opts.Fits(startIdx, wrap("x")) {
		return splitOversizedParagraphBlock(blk.raw, startIdx, opts)
	}
	if len(blk.codeLines) == 0 {
		empty := wrap("")
		if opts.Fits(startIdx, empty) {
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
		if opts.Fits(segIdx, wrap(cand)) {
			cur = cand
			continue
		}
		if cur != "" {
			flush()
			if opts.Fits(segIdx, wrap(line)) {
				cur = line
				continue
			}
		}
		if !opts.Fits(segIdx, wrap("x")) {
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
			if !opts.Fits(segIdx, wrapped) {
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

func splitOversizedTableBlock(blk mdBlock, startIdx int, opts SplitOptions) []string {
	if len(blk.tableRows) == 0 || !opts.Fits(startIdx, blk.tableHeader) {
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
		if opts.Fits(segIdx, cand) {
			cur = cand
			hasRow = true
			continue
		}
		if hasRow {
			flush()
			cand = blk.tableHeader + "\n" + row
			if opts.Fits(segIdx, cand) {
				cur = cand
				hasRow = true
				continue
			}
		}
		if len(parts) == 0 && !hasRow {
			if !opts.Fits(segIdx, blk.tableHeader) {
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

func splitOversizedParagraphBlock(raw string, startIdx int, opts SplitOptions) []string {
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
		if opts.Fits(segIdx, cand) {
			cur = cand
			continue
		}
		if cur != "" {
			flush()
			if opts.Fits(segIdx, line) {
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

func splitOversizedLine(line string, startIdx int, opts SplitOptions) []string {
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
		if len(rest) <= opts.MaxPayloadBytes && opts.Fits(segIdx, rest) {
			parts = append(parts, rest)
			break
		}
		maxWindowRunes := opts.TargetRunes
		if maxWindowRunes <= 0 {
			maxWindowRunes = SegmentTargetRunes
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

		lo, hi := 1, len(offsets)-1
		best := 0
		for lo <= hi {
			mid := (lo + hi) / 2
			if opts.Fits(segIdx, rest[:offsets[mid]]) {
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
	for i := maxCut - 1; i >= minCut; i-- {
		if s[i] == ' ' || s[i] == '\t' {
			adj := adjustForProtected(i+1, protected)
			if adj > 0 {
				return adj
			}
		}
	}
	return adjustForProtected(maxCut, protected)
}

// OverflowMarkdownFilename computes a deterministic .md attachment filename
// derived from prefix and the SHA-256 prefix of content.
func OverflowMarkdownFilename(prefix, content string) string {
	sum := sha256.Sum256([]byte(content))
	if strings.TrimSpace(prefix) == "" {
		prefix = "reply"
	}
	return fmt.Sprintf("%s-%s.md", prefix, hex.EncodeToString(sum[:4]))
}

// BuildOverflowLeadIn creates a concise single-segment summary message that
// accompanies an overflow .md attachment so the user immediately sees the
// opening context plus the exact delivered attachment name.
func BuildOverflowLeadIn(fullText, deliveredName string, opts SplitOptions) string {
	opts = opts.Normalized()
	totalRunes := utf8.RuneCountInString(strings.TrimSpace(fullText))
	footer := fmt.Sprintf("\n\n---\n完整内容共约 %d 字，已作为附件 `%s` 发送，请点击附件查看或下载全文。", totalRunes, deliveredName)

	trimmed := strings.TrimSpace(fullText)
	previewTarget := OverflowLeadPreviewRunes
	if opts.TargetRunes-utf8.RuneCountInString(footer)-32 < previewTarget {
		previewTarget = opts.TargetRunes - utf8.RuneCountInString(footer) - 32
	}
	if previewTarget < 80 {
		return strings.TrimPrefix(footer, "\n\n---\n")
	}

	headSample := TruncateRunes(trimmed, previewTarget+400)
	previewOpts := opts
	previewOpts.TargetRunes = previewTarget
	previewOpts.BuildPayload = func(i int, s string) map[string]any {
		return opts.BuildPayload(i, s+footer)
	}
	parts := SplitSegments(headSample, previewOpts)
	if len(parts) == 0 {
		return strings.TrimPrefix(footer, "\n\n---\n")
	}
	candidate := strings.TrimSpace(parts[0]) + footer
	if opts.Fits(0, candidate) {
		return candidate
	}
	return strings.TrimPrefix(footer, "\n\n---\n")
}
