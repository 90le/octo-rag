package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/models/chat"
)

const (
	wikiLimitKey              = "wiki.rewrite_max_input_bytes"
	wikiLimitEnv              = "WEKNORA_WIKI_REWRITE_MAX_INPUT_BYTES"
	wikiBatchKey              = "wiki.rewrite_auto_batch"
	wikiBatchEnv              = "WEKNORA_WIKI_REWRITE_AUTO_BATCH"
	maxWikiRewriteBatches     = 32
	maxWikiSplitDepth         = 6
	maxWikiEvidenceChunkBytes = 16384
	wikiProseTruncatedMarker  = "\n\n... [prose truncated due to input budget] ...\n\n"
)

func (s *wikiIngestService) wikiPolicy(ctx context.Context) (int64, bool) {
	if s.settings == nil {
		limit, _ := strconv.ParseInt(strings.TrimSpace(os.Getenv(wikiLimitEnv)), 10, 64)
		batch, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(wikiBatchEnv)))
		if err != nil {
			batch = true
		}
		return limit, batch
	}
	return s.settings.GetInt(ctx, wikiLimitKey, wikiLimitEnv, 0), s.settings.GetBool(ctx, wikiBatchKey, wikiBatchEnv, true)
}

type wikiInputError struct {
	size, limit      int64
	tokens, fallback bool
	continuation     bool
	advice           string
}

func (e *wikiInputError) Error() string {
	if e.tokens {
		return e.message()
	}
	return fmt.Sprintf("%s: %d bytes, %s (%d)", errWikiInputLimit, e.size, wikiLimitEnv, e.limit)
}
func (e *wikiInputError) Unwrap() error { return errWikiInputLimit }
func (e *wikiInputError) message() string {
	advice := e.advice
	if e.continuation {
		advice = "续写前文过长，请拆分页面或调高上限。"
	}
	if advice == "" {
		advice = "请联系管理员在「Wiki 生成设置」中开启自动分批或调高上限。"
	}
	if e.tokens {
		note := ""
		if e.fallback {
			note = "模型窗口未知，按 32768 Token 估算。"
		}
		return fmt.Sprintf("Wiki 改写输入约 %d Token，超过可用额度 %d Token。%s%s本次未保存。", e.size, e.limit, note, strings.ReplaceAll(advice, "调高上限", "选用更大上下文窗口的模型"))
	}
	return fmt.Sprintf("Wiki 改写输入为 %d 字节，超过上限 %d 字节。%s本次未保存。", e.size, e.limit, advice)
}

func (b wikiTokenBudget) check(messages []chat.Message, limit int64, continuation bool) error {
	var size int64
	for _, m := range messages {
		size += int64(len(m.Content))
	}
	if limit > 0 && size > limit {
		return &wikiInputError{size: size, limit: limit, continuation: continuation}
	}
	if b.output > 0 {
		count := int(size) + len(messages)*4 + 3
		if est := wikiEstimator(); est != nil {
			count = est.EstimateMessages(messages)
		}
		if count > b.input {
			return &wikiInputError{size: int64(count), limit: int64(b.input), tokens: true, fallback: b.fallback, continuation: continuation}
		}
	}
	return nil
}

type wikiEvidence struct{ header, body, context string }

func (e wikiEvidence) render() string { return e.header + e.body + "\n</content>\n</document>\n\n" }

// Split the original evidence, never the rendered prompt or a model response.
func splitWikiEvidence(parts []wikiEvidence) ([]wikiEvidence, []wikiEvidence) {
	if len(parts) > 1 {
		mid := len(parts) / 2
		return parts[:mid], parts[mid:]
	}
	if len(parts) == 0 {
		return nil, nil
	}
	part := parts[0]
	segments := splitMarkdownTablesAndProse(part.body)
	if len(segments) > 1 {
		totalBytes := 0
		for _, seg := range segments {
			totalBytes += len(seg.text)
		}
		target := totalBytes / 2
		bestIdx := -1
		bestDiff := totalBytes + 1
		prefix := 0
		for i := 0; i < len(segments)-1; i++ {
			prefix += len(segments[i].text)
			diff := prefix - target
			if diff < 0 {
				diff = -diff
			}
			if diff < bestDiff {
				bestDiff = diff
				bestIdx = i + 1
			}
		}
		if bestIdx > 0 && bestIdx < len(segments) {
			var leftBuf, rightBuf strings.Builder
			for _, seg := range segments[:bestIdx] {
				leftBuf.WriteString(seg.text)
			}
			for _, seg := range segments[bestIdx:] {
				rightBuf.WriteString(seg.text)
			}
			left, right := part, part
			left.body, right.body = leftBuf.String(), rightBuf.String()
			return []wikiEvidence{left}, []wikiEvidence{right}
		}
	}
	if len(segments) == 1 && !segments[0].isTable {
		tableSegs := splitMarkdownTablesAndProseWithMin(part.body, 2, 0)
		if len(tableSegs) > 1 {
			segments = tableSegs
		} else if len(tableSegs) == 1 && tableSegs[0].isTable {
			segments = tableSegs
		}
	}
	if len(segments) == 1 && segments[0].isTable {
		if leftTable, rightTable, ok := splitLargeMarkdownTable(segments[0].text); ok {
			left, right := part, part
			left.body, right.body = leftTable, rightTable
			return []wikiEvidence{left}, []wikiEvidence{right}
		}
	}
	mid := len(part.body) / 2
	for mid > 0 && !utf8.RuneStart(part.body[mid]) {
		mid--
	}
	if mid == 0 {
		_, mid = utf8.DecodeRuneInString(part.body)
	}
	if mid >= len(part.body) {
		return nil, nil
	}
	if line := strings.LastIndexByte(part.body[:mid], '\n'); line >= mid/2 {
		mid = line + 1
	}
	left, right := part, part
	left.body, right.body = part.body[:mid], part.body[mid:]
	return []wikiEvidence{left}, []wikiEvidence{right}
}

func splitLargeMarkdownTable(table string) (string, string, bool) {
	headerLine, delimLine, _, rows, ok := parseMarkdownTableRows(table)
	if !ok || len(rows) < 2 {
		return "", "", false
	}
	mid := len(rows) / 2
	var totalBytes int
	for _, r := range rows {
		totalBytes += len(r.rawLine) + 1
	}
	target := totalBytes / 2
	acc := 0
	for i := 0; i < len(rows)-1; i++ {
		acc += len(rows[i].rawLine) + 1
		if acc >= target {
			mid = i + 1
			break
		}
	}
	if mid <= 0 {
		mid = 1
	}
	if mid >= len(rows) {
		mid = len(rows) - 1
	}
	build := func(slice []markdownTableRow) string {
		var b strings.Builder
		b.WriteString(headerLine)
		b.WriteByte('\n')
		b.WriteString(delimLine)
		for _, r := range slice {
			b.WriteByte('\n')
			b.WriteString(r.rawLine)
		}
		return b.String()
	}
	return build(rows[:mid]), build(rows[mid:]), true
}

func canSplitSingleWikiEvidence(part wikiEvidence) bool {
	if len(part.body) > maxWikiEvidenceChunkBytes {
		return true
	}
	segs := splitMarkdownTablesAndProseWithMin(part.body, 2, 0)
	if len(segs) > 1 {
		return true
	}
	if len(segs) == 1 && segs[0].isTable {
		_, _, _, rows, ok := parseMarkdownTableRows(segs[0].text)
		return ok && len(rows) >= 2
	}
	return false
}

func isShrinkableProseSegment(seg markdownSegment) bool {
	return !seg.isTable &&
		strings.TrimSpace(seg.text) != "" &&
		len(seg.text) > len(wikiProseTruncatedMarker)
}

func truncateWikiEvidenceProse(parts []wikiEvidence, over *wikiInputError) ([]wikiEvidence, bool) {
	if len(parts) == 0 || over == nil {
		return nil, false
	}
	type partSegments struct {
		part wikiEvidence
		segs []markdownSegment
	}
	parsed := make([]partSegments, len(parts))
	totalProse := 0
	for i, part := range parts {
		segs := splitMarkdownTablesAndProse(part.body)
		for _, seg := range segs {
			if isShrinkableProseSegment(seg) {
				totalProse += len(seg.text)
			}
		}
		parsed[i] = partSegments{part: part, segs: segs}
	}
	if totalProse == 0 {
		return nil, false
	}

	var targetDrop int
	if !over.tokens {
		excess := over.size - over.limit
		if int64(totalProse) <= excess {
			return nil, false
		}
		targetDrop = int(excess) + 256
	} else {
		ratio := float64(over.limit) / float64(max(1, over.size))
		dropFrac := 1.0 - ratio*0.85
		if dropFrac < 0.25 {
			dropFrac = 0.25
		}
		if dropFrac > 1.0 {
			dropFrac = 1.0
		}
		targetDrop = max(int(over.size-over.limit)*4, int(float64(totalProse)*dropFrac))
	}
	if targetDrop > totalProse {
		targetDrop = totalProse
	}

	newProse := 0
	out := make([]wikiEvidence, len(parsed))
	for i, item := range parsed {
		var body strings.Builder
		for segIdx, seg := range item.segs {
			if !isShrinkableProseSegment(seg) {
				body.WriteString(seg.text)
				continue
			}
			segLen := len(seg.text)
			segDrop := (segLen*targetDrop + totalProse - 1) / totalProse
			if segDrop > segLen {
				segDrop = segLen
			}
			keepLen := segLen - segDrop
			var updated string
			if keepLen <= len(wikiProseTruncatedMarker) {
				updated = wikiProseTruncatedMarker
			} else {
				cut := keepLen - len(wikiProseTruncatedMarker)
				for cut > 0 && !utf8.RuneStart(seg.text[cut]) {
					cut--
				}
				if line := strings.LastIndexByte(seg.text[:cut], '\n'); line > 0 && line >= cut-256 {
					cut = line
				}
				if cut == 0 {
					updated = wikiProseTruncatedMarker
				} else {
					updated = seg.text[:cut] + wikiProseTruncatedMarker
				}
			}
			if segIdx > 0 && item.segs[segIdx-1].isTable && !strings.HasPrefix(updated, "\n\n") {
				if strings.HasPrefix(updated, "\n") {
					updated = "\n" + updated
				} else {
					updated = "\n\n" + updated
				}
			}
			if segIdx+1 < len(item.segs) && item.segs[segIdx+1].isTable && !strings.HasSuffix(updated, "\n\n") {
				if strings.HasSuffix(updated, "\n") {
					updated += "\n"
				} else {
					updated += "\n\n"
				}
			}
			if len(updated) >= segLen {
				updated = seg.text
			}
			newProse += len(updated)
			body.WriteString(updated)
		}
		item.part.body = body.String()
		out[i] = item.part
	}
	if newProse >= totalProse {
		return nil, false
	}
	return out, true
}

func wikiBatchData(data map[string]string, parts []wikiEvidence) {
	var sources, body strings.Builder
	seen := map[string]bool{}
	for _, part := range parts {
		if !seen[part.context] {
			sources.WriteString(part.context)
			seen[part.context] = true
		}
		body.WriteString(part.render())
	}
	data["SharedSourceContexts"], data["NewContent"] = sources.String(), body.String()
}

type wikiEvidenceBatch struct {
	parts       []wikiEvidence
	depth       int
	truncations int
}

// Only the final answer reaches reduceSlugUpdates. Retractions are applied once
// with the first successful batch. All rounds share the page's policy snapshot.
func (s *wikiIngestService) rewriteWikiPage(ctx context.Context, model chat.Chat, parts []wikiEvidence, data map[string]string) (string, error) {
	limit, auto := s.wikiPolicy(ctx)
	pending := []wikiEvidenceBatch{{parts: parts}}
	data = maps.Clone(data)

	nonce, nonceErr := newWikiTablePreserveNonce(data["ExistingContent"], data["NewContent"])
	if nonceErr != nil {
		return "", nonceErr
	}
	var newLargeTables []string
	if data["HasAdditions"] != "" && data["HasRetractions"] == "" {
		if len(parts) > 0 {
			for _, part := range parts {
				for _, seg := range splitMarkdownTablesAndProse(part.body) {
					if seg.isTable {
						newLargeTables = append(newLargeTables, seg.text)
					}
				}
			}
		} else {
			for _, seg := range splitMarkdownTablesAndProse(data["NewContent"]) {
				if seg.isTable {
					newLargeTables = append(newLargeTables, seg.text)
				}
			}
		}
	}
	var preservedTables []string
	if data["HasRetractions"] == "" && data["ExistingContent"] != "" && data["ExistingContent"] != "(New page)" {
		minRows, minBytes := wikiTablePreserveMinDataRows, wikiTablePreserveMinBytes
		if hasWikiCorrection(ctx) {
			minRows, minBytes = 1, 0
		}
		var encodedExisting string
		encodedExisting, preservedTables = extractWikiTablePlaceholders(
			data["ExistingContent"], nonce, 0, minRows, minBytes,
		)
		if len(preservedTables) > 0 {
			data["ExistingContent"] = withWikiTablePreserveRule(encodedExisting)
		}
	}

	var answer string
	var firstLimit *wikiInputError
	completed := 0
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		current := pending[0]
		pending = pending[1:]
		if firstLimit != nil {
			wikiBatchData(data, current.parts)
		}
		result, err := s.generateWikiTemplate(ctx, model, agent.WikiPageModifyUserPrompt, data, limit)
		if err != nil {
			var over *wikiInputError
			if !auto || !errors.As(err, &over) || over.continuation {
				return "", err
			}
			if firstLimit == nil {
				firstLimit = over
			}
			atFloor := len(current.parts) == 0 ||
				(len(current.parts) == 1 && (current.depth >= maxWikiSplitDepth || !canSplitSingleWikiEvidence(current.parts[0])))
			atBatchCap := completed+len(pending)+2 > maxWikiRewriteBatches
			if !atFloor && !atBatchCap {
				left, right := splitWikiEvidence(current.parts)
				if len(left) > 0 {
					pending = append([]wikiEvidenceBatch{
						{parts: left, depth: current.depth + 1},
						{parts: right, depth: current.depth + 1},
					}, pending...)
					continue
				}
			}
			if current.truncations < 3 {
				if truncated, ok := truncateWikiEvidenceProse(current.parts, over); ok {
					current.parts = truncated
					current.truncations++
					pending = append([]wikiEvidenceBatch{current}, pending...)
					continue
				}
			}
			if atBatchCap {
				firstLimit.advice = fmt.Sprintf("自动分批需要超过 %d 批，请减少来源或调高上限。", maxWikiRewriteBatches)
				return "", firstLimit
			}
			over.advice = "现有页面、提示词或来源上下文过长，无法继续分批，请拆分页面或调高上限。"
			return "", over
		}
		answer = stripWikiTablePreserveRule(result.Content)
		if firstLimit != nil {
			_, body := splitSummaryLine(answer)
			if strings.TrimSpace(body) == "" {
				return "", errWikiRewriteQuality
			}
		}
		isFinal := firstLimit == nil || len(pending) == 0
		if len(preservedTables) > 0 {
			var mergedTables []string
			answer, mergedTables, err = validateAndRestoreWikiTablePlaceholders(answer, nonce, preservedTables, isFinal)
			if err != nil {
				return "", err
			}
			preservedTables = mergedTables
		}
		if firstLimit == nil {
			if len(newLargeTables) > 0 {
				answer = mergePreservedNewTables(answer, newLargeTables)
			}
			return answer, nil
		}
		_, body := splitSummaryLine(answer)
		if completed > 0 {
			if missing := wikiWriteMissingRowIdentities(data["ExistingContent"], body); len(missing) > 0 {
				stored := wikiWriteUniqueRowIdentityCount(data["ExistingContent"])
				if wikiWriteRowIdentityLossRatio(len(missing), stored) > wikiWriteIngestRowIdentityLossLimit {
					return "", ErrWikiWriteDroppedTableRows
				}
			}
		}
		if len(pending) == 0 {
			if len(newLargeTables) > 0 {
				answer = mergePreservedNewTables(answer, newLargeTables)
			}
			return answer, nil
		}
		if data["HasRetractions"] == "" {
			var newlyExtracted []string
			body, newlyExtracted = extractWikiTablePlaceholders(
				body, nonce, len(preservedTables), wikiTablePreserveMinDataRows, wikiTablePreserveMinBytes,
			)
			preservedTables = append(preservedTables, newlyExtracted...)
		}
		if len(preservedTables) > 0 {
			body = withWikiTablePreserveRule(body)
		}
		data["ExistingContent"] = body
		data["HasRetractions"], data["DeletedContent"] = "", ""
		completed++
	}
	return answer, nil
}
