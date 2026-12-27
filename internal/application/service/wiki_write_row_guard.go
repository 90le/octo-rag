package service

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	tableast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// ErrWikiWriteDroppedTableRows is the explicit refusal signal a machine write
// gets when the incoming body no longer carries table rows the stored page
// still has. The stored page is left untouched.
//
// It is returned for both guarded policies — see UpdatePage — and it exists
// because an unchanged `version` cannot stand in for it: UpdatePage leaves the
// version alone for a successful write that changes nothing user-visible, so
// callers that must retry a refused contribution (wiki ingest's reduce) need a
// signal of its own. See wikiWriteMissingRowIdentities.
var ErrWikiWriteDroppedTableRows = errors.New("wiki page write dropped table rows the stored page still has")

// wikiWriteGuardLogLimit caps how many example row identities a refusal names.
const wikiWriteGuardLogLimit = 5

// wikiWriteIngestRowIdentityLossLimit is the largest share of a stored page's
// distinct row identities that an ingest rewrite may stop carrying and still be
// written: it refuses only when the loss is strictly GREATER than this, so a
// rewrite that loses exactly one identity in five (0.20) goes through.
//
// Ingest needs the tolerance because its editor prompt explicitly allows
// de-duplicating rows, and a refused write keeps the contributing documents
// queued for another full Map — a legitimate de-duplication that tripped the
// guard on every batch would spend the documents' retry budget and end in the
// dead-letter lane with their additions never stored. The agent's whole-page
// writer has no such allowance; see UpdatePage.
const wikiWriteIngestRowIdentityLossLimit = 0.20

// wikiWriteEmphasisMarkers are the inline markers that change how a cell
// renders but not which entity it names, so they are ignored when comparing
// one spelling of a row against another.
var wikiWriteEmphasisMarkers = strings.NewReplacer("*", "", "_", "", "`", "")

// normalizeWikiWriteCell makes two spellings of the same cell compare equal:
// the full-width space becomes an ordinary one, emphasis/code markers are
// dropped, whitespace runs collapse, and the result is lower-cased. Formatting
// and case are the two things a model changes freely while re-emitting a page,
// so neither may read as a lost row.
func normalizeWikiWriteCell(cell string) string {
	cell = strings.ReplaceAll(cell, "\u3000", " ")
	cell = wikiWriteEmphasisMarkers.Replace(cell)
	return strings.ToLower(strings.Join(strings.Fields(cell), " "))
}

// wikiWriteHeaderWidth counts explicitly supplied GFM header cells, including
// empty ones. Escaped pipes are cell content, and outer pipes are optional.
func wikiWriteHeaderWidth(line []byte) int {
	header := strings.TrimSpace(string(line))
	width := 1
	for i := 0; i < len(header); i++ {
		if header[i] == '\\' && i+1 < len(header) {
			i++
			continue
		}
		if header[i] == '|' {
			width++
			if i == 0 {
				width--
			}
			if i == len(header)-1 {
				width--
			}
		}
	}
	return width
}

// wikiWriteTableRowIdentities lists the data-row identities of every markdown
// table in content, in file order. GFM permits optional outer pipes; parsing
// table structure also keeps headers, prose and code examples out of the guard.
// Each row still names its normalized first non-empty cell.
func wikiWriteTableRowIdentities(content string) []string {
	source := []byte(content)
	document := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(source))
	identities := make([]string, 0, 8)
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && node.Kind() == tableast.KindTable {
			// Goldmark pads short headers. Compare their actual source width
			// with the delimiter width, while preserving explicitly empty cells.
			header := node.FirstChild()
			line := source[header.Pos():]
			if end := bytes.IndexByte(line, '\n'); end >= 0 {
				line = line[:end]
			}
			if wikiWriteHeaderWidth(line) != header.ChildCount() {
				return ast.WalkSkipChildren, nil
			}
		}
		if !entering || node.Kind() != tableast.KindTableRow {
			return ast.WalkContinue, nil
		}
		for cell := node.FirstChild(); cell != nil; cell = cell.NextSibling() {
			if identity := normalizeWikiWriteCell(string(cell.Lines().Value(source))); identity != "" {
				identities = append(identities, identity)
				break
			}
		}
		return ast.WalkSkipChildren, nil
	})
	return identities
}

// wikiWriteUniqueRowIdentityCount counts the DISTINCT data-row identities in
// content — the denominator of the loss ratio. Rows that name the same entity
// in their first non-empty cell count once, however many times the page lists
// them, so a page that repeats a holder does not dilute the ratio.
func wikiWriteUniqueRowIdentityCount(content string) int {
	identities := wikiWriteTableRowIdentities(content)
	if len(identities) == 0 {
		return 0
	}
	unique := make(map[string]struct{}, len(identities))
	for _, identity := range identities {
		unique[identity] = struct{}{}
	}
	return len(unique)
}

// wikiWriteRowIdentityLossRatio is the share of the stored page's distinct row
// identities a rewrite no longer carries: missing / stored. A page with no
// identifiable rows has no ratio (0).
func wikiWriteRowIdentityLossRatio(missing, stored int) float64 {
	if stored <= 0 {
		return 0
	}
	return float64(missing) / float64(stored)
}

// wikiWriteMissingRowIdentities reports which data rows of existing are no
// longer present in rewritten, as a sorted, de-duplicated list of identities.
//
// Rows are matched by identity rather than by whole line, so re-flowing
// whitespace, bolding a name or updating a date/amount cell keeps the row
// counted as present; only a row whose subject disappeared counts as lost.
//
// Identities are compared as a SET, not as a multiset: an identity is present
// as soon as the rewrite carries it once, so merging two rows that share a
// first non-empty cell into one is not a loss, however many times the stored
// page listed them.
//
// The scope of that identity is deliberately narrow — it is only the row's
// first non-empty cell — so this reports rows that vanished, not rows that
// lost information: a rewrite that keeps the holder name but blanks, truncates
// or rewrites the other columns is NOT reported. Merging same-identity rows is
// therefore allowed without any guarantee that their remaining columns stay
// complete; the guard catches truncation, not cell-level data loss.
func wikiWriteMissingRowIdentities(existing, rewritten string) []string {
	oldIdentities := wikiWriteTableRowIdentities(existing)
	if len(oldIdentities) == 0 {
		return nil
	}
	// Set membership, not occurrence count: presence anywhere in the rewrite
	// keeps an identity alive.
	present := make(map[string]struct{}, len(oldIdentities))
	for _, identity := range wikiWriteTableRowIdentities(rewritten) {
		present[identity] = struct{}{}
	}
	missing := make([]string, 0, 4)
	reported := make(map[string]struct{}, 4)
	for _, identity := range oldIdentities {
		if _, ok := present[identity]; ok {
			continue
		}
		// The same identity can appear on several stored rows; an identity
		// that is gone is one lost identity, not one per row.
		if _, ok := reported[identity]; ok {
			continue
		}
		reported[identity] = struct{}{}
		missing = append(missing, identity)
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return missing
}

// wikiWriteDroppedRowExamples caps a missing-row list for a log line.
func wikiWriteDroppedRowExamples(missing []string) []string {
	if len(missing) > wikiWriteGuardLogLimit {
		return missing[:wikiWriteGuardLogLimit]
	}
	return missing
}

const (
	wikiTablePreserveMinDataRows = 10
	wikiTablePreserveMinBytes    = 2048
	wikiTablePreservePrefix      = "<!-- WIKI_TABLE_PRESERVE:"
	wikiTablePreserveSuffix      = " -->"
	wikiTablePreserveRuleComment = "<!-- wiki_table_preserve_rule: keep every WIKI_TABLE_PRESERVE comment verbatim on its own line in order; emit only new or updated rows in a table right below the matching comment -->"
)

type markdownSegment struct {
	text    string
	isTable bool
}

// splitMarkdownTablesAndProse splits content into alternating prose and large
// Markdown table segments using Goldmark's GFM table AST, normalizing CRLF first
// and skipping tables inside fenced/indented code blocks or blockquotes.
func splitMarkdownTablesAndProse(content string) []markdownSegment {
	return splitMarkdownTablesAndProseWithMin(content, wikiTablePreserveMinDataRows, wikiTablePreserveMinBytes)
}

func splitMarkdownTablesAndProseWithMin(content string, minDataRows, minBytes int) []markdownSegment {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if normalized == "" {
		return nil
	}
	source := []byte(normalized)
	document := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(source))

	type tableSpan struct {
		start, end int
	}
	var spans []tableSpan
	lastEnd := 0

	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node.Kind() {
		case ast.KindBlockquote, ast.KindFencedCodeBlock, ast.KindCodeBlock:
			return ast.WalkSkipChildren, nil
		case tableast.KindTable:
			header := node.FirstChild()
			if header == nil || header.Kind() != tableast.KindTableHeader {
				return ast.WalkSkipChildren, nil
			}
			headerPos := header.Pos()
			if headerPos < 0 || headerPos >= len(source) {
				return ast.WalkSkipChildren, nil
			}
			lineStart := bytes.LastIndexByte(source[:headerPos], '\n') + 1
			headerEndRel := bytes.IndexByte(source[lineStart:], '\n')
			var headerLine []byte
			if headerEndRel < 0 {
				headerLine = source[lineStart:]
			} else {
				headerLine = source[lineStart : lineStart+headerEndRel]
			}
			if wikiWriteHeaderWidth(headerLine) != header.ChildCount() {
				return ast.WalkSkipChildren, nil
			}

			var tableEnd int
			dataRows := node.ChildCount() - 1
			lastChild := node.LastChild()
			if lastChild == nil || lastChild == header {
				delimStart := lineStart + len(headerLine)
				if delimStart < len(source) && source[delimStart] == '\n' {
					delimStart++
				}
				delimEndRel := bytes.IndexByte(source[delimStart:], '\n')
				if delimEndRel < 0 {
					tableEnd = len(source)
				} else {
					tableEnd = delimStart + delimEndRel
				}
			} else {
				lastPos := lastChild.Pos()
				if lastPos < lineStart || lastPos >= len(source) {
					return ast.WalkSkipChildren, nil
				}
				lastEndRel := bytes.IndexByte(source[lastPos:], '\n')
				if lastEndRel < 0 {
					tableEnd = len(source)
				} else {
					tableEnd = lastPos + lastEndRel
				}
			}

			tableBytes := tableEnd - lineStart
			qualifies := (minDataRows > 0 && dataRows >= minDataRows) || (minBytes > 0 && tableBytes >= minBytes)
			if dataRows == 0 && minBytes == 0 {
				qualifies = false
			}
			if !qualifies || lineStart < lastEnd {
				return ast.WalkSkipChildren, nil
			}
			spans = append(spans, tableSpan{start: lineStart, end: tableEnd})
			lastEnd = tableEnd
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})

	if len(spans) == 0 {
		return []markdownSegment{{text: normalized, isTable: false}}
	}

	segments := make([]markdownSegment, 0, len(spans)*2+1)
	cursor := 0
	for _, span := range spans {
		if span.start > cursor {
			segments = append(segments, markdownSegment{text: normalized[cursor:span.start], isTable: false})
		}
		segments = append(segments, markdownSegment{text: normalized[span.start:span.end], isTable: true})
		cursor = span.end
	}
	if cursor < len(normalized) {
		segments = append(segments, markdownSegment{text: normalized[cursor:], isTable: false})
	}
	return segments
}

func newWikiTablePreserveNonce(existing, newContent string) (string, error) {
	var raw [16]byte
	for range 16 {
		if _, err := rand.Read(raw[:]); err != nil {
			return "", fmt.Errorf("generate wiki table preserve nonce: %w", err)
		}
		nonce := hex.EncodeToString(raw[:])
		markerPrefix := wikiTablePreservePrefix + nonce + ":"
		if !strings.Contains(existing, markerPrefix) && !strings.Contains(newContent, markerPrefix) {
			return nonce, nil
		}
	}
	return "", errors.New("could not allocate unique wiki table preserve nonce")
}

func wikiTablePreserveMarker(nonce string, idx int) string {
	return fmt.Sprintf("%s%s:%d%s", wikiTablePreservePrefix, nonce, idx, wikiTablePreserveSuffix)
}

func withWikiTablePreserveRule(content string) string {
	if content == "" || strings.Contains(content, wikiTablePreserveRuleComment) {
		return content
	}
	return wikiTablePreserveRuleComment + "\n\n" + content
}

func stripWikiTablePreserveRule(content string) string {
	content = strings.ReplaceAll(content, wikiTablePreserveRuleComment+"\r\n\r\n", "")
	content = strings.ReplaceAll(content, wikiTablePreserveRuleComment+"\n\n", "")
	content = strings.ReplaceAll(content, wikiTablePreserveRuleComment+"\r\n", "")
	content = strings.ReplaceAll(content, wikiTablePreserveRuleComment+"\n", "")
	return strings.ReplaceAll(content, wikiTablePreserveRuleComment, "")
}

func extractWikiTablePlaceholders(
	content, nonce string, startIdx, minDataRows, minBytes int,
) (string, []string) {
	segments := splitMarkdownTablesAndProseWithMin(content, minDataRows, minBytes)
	if len(segments) == 0 {
		return "", nil
	}
	var out strings.Builder
	var extracted []string
	for _, seg := range segments {
		if seg.isTable {
			out.WriteString(wikiTablePreserveMarker(nonce, startIdx+len(extracted)))
			extracted = append(extracted, seg.text)
		} else {
			out.WriteString(seg.text)
		}
	}
	return out.String(), extracted
}

type markdownTableRow struct {
	identity  string
	normCells []string
	rawLine   string
}

func parseMarkdownTableRows(table string) (headerLine, delimLine string, headerWidth int, rows []markdownTableRow, ok bool) {
	normalized := strings.ReplaceAll(table, "\r\n", "\n")
	normalized = strings.TrimSuffix(normalized, "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) < 2 {
		return "", "", 0, nil, false
	}
	headerWidth = wikiWriteHeaderWidth([]byte(lines[0]))
	source := []byte(normalized)
	document := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(source))

	var tableNode ast.Node
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && node.Kind() == tableast.KindTable {
			tableNode = node
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	if tableNode == nil {
		return "", "", 0, nil, false
	}
	header := tableNode.FirstChild()
	if header == nil || header.Kind() != tableast.KindTableHeader || header.ChildCount() != headerWidth {
		return "", "", 0, nil, false
	}
	for row := header.NextSibling(); row != nil; row = row.NextSibling() {
		if row.Kind() != tableast.KindTableRow {
			continue
		}
		pos := row.Pos()
		if pos < 0 || pos > len(source) {
			return "", "", 0, nil, false
		}
		lineIdx := bytes.Count(source[:pos], []byte{'\n'})
		if lineIdx < 2 || lineIdx >= len(lines) {
			return "", "", 0, nil, false
		}
		normCells := make([]string, 0, row.ChildCount())
		identity := ""
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			norm := normalizeWikiWriteCell(string(cell.Lines().Value(source)))
			if identity == "" && norm != "" {
				identity = norm
			}
			normCells = append(normCells, norm)
		}
		rows = append(rows, markdownTableRow{
			identity:  identity,
			normCells: normCells,
			rawLine:   lines[lineIdx],
		})
	}
	return lines[0], lines[1], headerWidth, rows, true
}

func mergeMarkdownTableRows(baseTable, deltaTable string) (string, bool) {
	headerLine, delimLine, baseWidth, baseRows, ok := parseMarkdownTableRows(baseTable)
	if !ok {
		return "", false
	}
	_, _, deltaWidth, deltaRows, ok := parseMarkdownTableRows(deltaTable)
	if !ok || deltaWidth != baseWidth {
		return "", false
	}
	if len(deltaRows) == 0 {
		return baseTable, true
	}

	rowIndexByIdentity := make(map[string]int, len(baseRows))
	for i, row := range baseRows {
		if row.identity != "" {
			if _, exists := rowIndexByIdentity[row.identity]; !exists {
				rowIndexByIdentity[row.identity] = i
			}
		}
	}

	for _, dRow := range deltaRows {
		if dRow.identity == "" {
			if strings.TrimSpace(dRow.rawLine) != "" {
				baseRows = append(baseRows, dRow)
			}
			continue
		}
		if idx, exists := rowIndexByIdentity[dRow.identity]; exists {
			if !slices.Equal(baseRows[idx].normCells, dRow.normCells) {
				baseRows[idx].rawLine = dRow.rawLine
				baseRows[idx].normCells = dRow.normCells
			}
			continue
		}
		rowIndexByIdentity[dRow.identity] = len(baseRows)
		baseRows = append(baseRows, dRow)
	}

	var out strings.Builder
	out.WriteString(headerLine)
	out.WriteByte('\n')
	out.WriteString(delimLine)
	for _, row := range baseRows {
		out.WriteByte('\n')
		out.WriteString(row.rawLine)
	}
	return out.String(), true
}

func validateAndRestoreWikiTablePlaceholders(
	answer, nonce string, preservedTables []string, restore bool,
) (string, []string, error) {
	if len(preservedTables) == 0 {
		return answer, nil, nil
	}
	normalized := strings.ReplaceAll(answer, "\r\n", "\n")
	markerPrefix := wikiTablePreservePrefix + nonce + ":"
	summaryLine, _ := splitSummaryLine(normalized)
	if strings.Contains(summaryLine, markerPrefix) {
		return "", nil, fmt.Errorf("%w: table preserve placeholder placed in summary line", errWikiRewriteQuality)
	}

	type placeholderMatch struct {
		idx, start, end int
	}
	var matches []placeholderMatch
	seen := make([]bool, len(preservedTables))
	searchFrom := 0
	for {
		rel := strings.Index(normalized[searchFrom:], markerPrefix)
		if rel < 0 {
			break
		}
		start := searchFrom + rel
		afterPrefix := start + len(markerPrefix)
		endRel := strings.Index(normalized[afterPrefix:], wikiTablePreserveSuffix)
		if endRel < 0 {
			return "", nil, fmt.Errorf("%w: malformed table preserve placeholder", errWikiRewriteQuality)
		}
		idxStr := normalized[afterPrefix : afterPrefix+endRel]
		idx, err := strconv.Atoi(idxStr)
		if err != nil || idx < 0 || idx >= len(preservedTables) {
			return "", nil, fmt.Errorf("%w: invalid table preserve placeholder index %q", errWikiRewriteQuality, idxStr)
		}
		if seen[idx] {
			return "", nil, fmt.Errorf("%w: duplicate table preserve placeholder %d", errWikiRewriteQuality, idx)
		}
		seen[idx] = true
		end := afterPrefix + endRel + len(wikiTablePreserveSuffix)
		matches = append(matches, placeholderMatch{idx: idx, start: start, end: end})
		searchFrom = end
	}

	if len(matches) < len(preservedTables) {
		return "", nil, fmt.Errorf(
			"%w: missing %d of %d preserved table placeholders",
			ErrWikiWriteDroppedTableRows, len(preservedTables)-len(matches), len(preservedTables),
		)
	}
	for i, m := range matches {
		if m.idx != i {
			return "", nil, fmt.Errorf(
				"%w: reordered table preserve placeholder (got %d at position %d)",
				errWikiRewriteQuality, m.idx, i,
			)
		}
	}

	updatedTables := slices.Clone(preservedTables)
	var out strings.Builder
	cursor := 0
	for i, m := range matches {
		segment := normalized[cursor:m.start]
		if restore {
			segment = trimTrailingHorizontalSpaceBeforeBlock(out.String(), segment)
		}
		out.WriteString(segment)
		nextBoundary := len(normalized)
		if i+1 < len(matches) {
			nextBoundary = matches[i+1].start
		}
		tail := normalized[m.end:nextBoundary]
		wsLen := 0
		for wsLen < len(tail) && (tail[wsLen] == ' ' || tail[wsLen] == '\t' || tail[wsLen] == '\n') {
			wsLen++
		}
		nextCursor := m.end
		if wsLen < len(tail) && strings.ContainsRune(tail[:wsLen], '\n') {
			segs := splitMarkdownTablesAndProseWithMin(tail[wsLen:], 1, 0)
			if len(segs) > 0 && segs[0].isTable {
				if merged, ok := mergeMarkdownTableRows(updatedTables[m.idx], segs[0].text); ok {
					updatedTables[m.idx] = merged
					nextCursor = m.end + wsLen + len(segs[0].text)
				}
			}
		}
		if restore {
			ensureBlankLineBeforeTable(&out)
			out.WriteString(updatedTables[m.idx])
			nextCursor = ensureBlankLineAfterTable(&out, normalized, nextCursor)
		} else {
			out.WriteString(normalized[m.start:m.end])
		}
		cursor = nextCursor
	}
	out.WriteString(normalized[cursor:])
	return out.String(), updatedTables, nil
}

func trimTrailingHorizontalSpaceBeforeBlock(prior, segment string) string {
	combined := prior + segment
	if combined == "" || strings.HasSuffix(combined, "\n") {
		return segment
	}
	return strings.TrimRight(segment, " \t")
}

func ensureBlankLineBeforeTable(out *strings.Builder) {
	s := out.String()
	if s == "" || strings.HasSuffix(s, "\n\n") {
		return
	}
	if strings.HasSuffix(s, "\n") {
		if len(s) > 1 {
			out.WriteByte('\n')
		}
		return
	}
	out.WriteString("\n\n")
}

func ensureBlankLineAfterTable(out *strings.Builder, normalized string, nextCursor int) int {
	if nextCursor >= len(normalized) {
		return nextCursor
	}
	suffix := normalized[nextCursor:]
	if strings.HasPrefix(suffix, "\n\n") {
		return nextCursor
	}
	if strings.HasPrefix(suffix, "\n") {
		if len(suffix) > 1 {
			out.WriteByte('\n')
		}
		return nextCursor
	}
	for nextCursor < len(normalized) && (normalized[nextCursor] == ' ' || normalized[nextCursor] == '\t') {
		nextCursor++
	}
	if nextCursor >= len(normalized) {
		return nextCursor
	}
	suffix = normalized[nextCursor:]
	if strings.HasPrefix(suffix, "\n\n") {
		return nextCursor
	}
	if strings.HasPrefix(suffix, "\n") {
		if len(suffix) > 1 {
			out.WriteByte('\n')
		}
		return nextCursor
	}
	out.WriteString("\n\n")
	return nextCursor
}

func mergePreservedNewTables(content string, newTables []string) string {
	if len(newTables) == 0 || content == "" {
		return content
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	for _, nt := range newTables {
		if len(wikiWriteMissingRowIdentities(nt, normalized)) == 0 {
			continue
		}
		_, _, ntWidth, ntRows, ok := parseMarkdownTableRows(nt)
		if !ok || len(ntRows) == 0 {
			continue
		}
		ntSet := make(map[string]struct{}, len(ntRows))
		for _, r := range ntRows {
			if r.identity != "" {
				ntSet[r.identity] = struct{}{}
			}
		}
		segments := splitMarkdownTablesAndProseWithMin(normalized, 1, 0)
		var out strings.Builder
		replaced := false
		for _, seg := range segments {
			if !replaced && seg.isTable {
				_, _, segWidth, segRows, segOK := parseMarkdownTableRows(seg.text)
				if segOK && segWidth == ntWidth {
					overlap := false
					for _, sr := range segRows {
						if _, exists := ntSet[sr.identity]; exists {
							overlap = true
							break
						}
					}
					if overlap {
						if merged, mergedOK := mergeMarkdownTableRows(nt, seg.text); mergedOK {
							out.WriteString(merged)
							replaced = true
							continue
						}
					}
				}
			}
			out.WriteString(seg.text)
		}
		if replaced {
			normalized = out.String()
		}
	}
	return normalized
}
