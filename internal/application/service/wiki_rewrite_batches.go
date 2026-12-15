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
	wikiLimitKey          = "wiki.rewrite_max_input_bytes"
	wikiLimitEnv          = "WEKNORA_WIKI_REWRITE_MAX_INPUT_BYTES"
	wikiBatchKey          = "wiki.rewrite_auto_batch"
	wikiBatchEnv          = "WEKNORA_WIKI_REWRITE_AUTO_BATCH"
	maxWikiRewriteBatches = 32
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
	part := parts[0]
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

// Only the final answer reaches reduceSlugUpdates. Retractions are applied once
// with the first successful batch. All rounds share the page's policy snapshot.
func (s *wikiIngestService) rewriteWikiPage(ctx context.Context, model chat.Chat, parts []wikiEvidence, data map[string]string) (string, error) {
	limit, auto := s.wikiPolicy(ctx)
	pending := [][]wikiEvidence{parts}
	data = maps.Clone(data)
	var answer string
	var firstLimit *wikiInputError
	completed := 0
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		group := pending[0]
		pending = pending[1:]
		if firstLimit != nil {
			wikiBatchData(data, group)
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
			if len(group) == 0 || (len(group) == 1 && !over.tokens && int64(len(group[0].body)) <= over.size-limit) {
				over.advice = "现有页面、提示词或来源上下文过长，无法继续分批，请拆分页面或调高上限。"
				return "", over
			}
			if completed+len(pending)+2 > maxWikiRewriteBatches {
				firstLimit.advice = fmt.Sprintf("自动分批需要超过 %d 批，请减少来源或调高上限。", maxWikiRewriteBatches)
				return "", firstLimit
			}
			left, right := splitWikiEvidence(group)
			if len(left) == 0 {
				over.advice = "无法进一步分批，请调高上限。"
				return "", over
			}
			pending = append([][]wikiEvidence{left, right}, pending...)
			continue
		}
		answer = result.Content
		if firstLimit == nil {
			return answer, nil
		}
		_, body := splitSummaryLine(answer)
		if strings.TrimSpace(body) == "" {
			return "", errWikiRewriteQuality
		}
		if completed > 0 && len(wikiWriteMissingRowIdentities(data["ExistingContent"], body)) > 0 {
			return "", ErrWikiWriteDroppedTableRows
		}
		data["ExistingContent"] = body
		data["HasRetractions"], data["DeletedContent"] = "", ""
		completed++
	}
	return answer, nil
}
