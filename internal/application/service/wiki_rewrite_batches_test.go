package service

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestWikiGenerationSettings(t *testing.T) {
	ctx := context.WithValue(t.Context(), types.UserIDContextKey, "system-admin")
	settings := &systemSettingService{repo: &registrationSettingRepo{}, cache: make(map[string]*types.SystemSetting)}
	svc := &wikiIngestService{settings: settings}
	t.Setenv(wikiLimitEnv, "524288")
	t.Setenv(wikiBatchEnv, "")
	limit, auto := svc.wikiPolicy(ctx)
	require.EqualValues(t, 524288, limit)
	require.True(t, auto)
	for _, invalid := range []any{-1, 1.25, 2147483648.0} {
		_, err := settings.Update(ctx, wikiLimitKey, invalid)
		require.Error(t, err)
	}
	_, err := settings.Update(ctx, wikiLimitKey, 0)
	require.NoError(t, err)
	limit, _ = svc.wikiPolicy(ctx)
	require.Zero(t, limit)
	_, err = settings.Update(ctx, wikiBatchKey, false)
	require.NoError(t, err)
	_, auto = svc.wikiPolicy(ctx)
	require.False(t, auto)
}

func TestWikiModelBudget(t *testing.T) {
	require.Equal(t, wikiTokenBudget{input: 21300, output: 8192, fallback: true}, wikiModelBudget(nil))
	m := &types.Model{Parameters: types.ModelParameters{ContextWindow: 8000}}
	require.Equal(t, wikiTokenBudget{input: 5200, output: 2000}, wikiModelBudget(m))
	m.Parameters.ContextWindow = 200000
	m.Parameters.MaxOutputTokens = 4096
	require.Equal(t, wikiTokenBudget{input: 175904, output: 4096}, wikiModelBudget(m))
	msgs := []chat.Message{{Role: "system", Content: "系统"}, {Role: "user", Content: "正文"}}
	b := wikiTokenBudget{output: 1, input: wikiEstimator().EstimateMessages(msgs)}
	require.NoError(t, b.check(msgs, 12, false))
	require.ErrorIs(t, b.check(msgs, 11, false), errWikiInputLimit)
	err := b.check(append(msgs, chat.Message{Role: "assistant", Content: "前文"}), 0, true)
	require.ErrorIs(t, err, errWikiInputLimit)
	require.Contains(t, wikiStopReason(err), "续写")
	require.Contains(t, wikiStopReason(err), "Token")

	// Constrain the actual provider option as well as the preflight estimate.
	t.Setenv(wikiLimitEnv, "0")
	model := &templateCaptureChatModel{response: "SUMMARY: Test\n# Test"}
	svc := &wikiIngestService{}
	_, err = svc.rewriteWikiPage(t.Context(), &wikiBudgetChat{model, wikiModelBudget(m)}, nil, modifyTemplateData())
	require.NoError(t, err)
	require.Equal(t, 4096, model.options.MaxTokens)
}

func TestWikiRewriteBatches(t *testing.T) {
	svc := &wikiIngestService{}
	data := modifyTemplateData()
	parts := []wikiEvidence{
		{header: "<document>甲", body: strings.Repeat("第一份材料。", 600), context: "甲摘要"},
		{header: "<document>乙", body: strings.Repeat("第二份材料。", 600), context: "乙摘要"},
	}
	wikiBatchData(data, parts)
	t.Setenv(wikiLimitEnv, "0")
	t.Setenv(wikiBatchEnv, "true")
	first := &types.ChatResponse{Content: "SUMMARY: A\n# 第一批"}
	last := &types.ChatResponse{Content: "SUMMARY: B\n# 第二批"}
	probe := &scriptedTemplateChatModel{responses: []*types.ChatResponse{first}}
	_, err := svc.rewriteWikiPage(t.Context(), probe, parts, data)
	require.NoError(t, err)
	require.Len(t, probe.calls, 1)
	var size int
	for _, m := range probe.calls[0] {
		size += len(m.Content)
	}
	capBytes := size - 1000
	t.Setenv(wikiLimitEnv, strconv.Itoa(capBytes))
	model := &scriptedTemplateChatModel{responses: []*types.ChatResponse{first, last}}
	answer, err := svc.rewriteWikiPage(t.Context(), model, parts, data)
	require.NoError(t, err)
	require.Equal(t, last.Content, answer)
	require.Len(t, model.calls, 2)
	require.Contains(t, model.calls[0][1].Content, "甲摘要")
	require.NotContains(t, model.calls[0][1].Content, "乙摘要")
	require.Contains(t, model.calls[1][1].Content, "# 第一批")
	require.Contains(t, model.calls[1][1].Content, "乙摘要")
	for _, msgs := range model.calls {
		require.NoError(t, (wikiTokenBudget{}).check(msgs, int64(capBytes), false))
	}
	require.Equal(t, "(New page)", data["ExistingContent"])

	failed := &scriptedTemplateChatModel{responses: []*types.ChatResponse{first, {Content: ""}}}
	answer, err = svc.rewriteWikiPage(t.Context(), failed, parts, data)
	require.Error(t, err)
	require.Empty(t, answer)

	t.Setenv(wikiLimitEnv, "0")
	tokens := wikiEstimator().EstimateMessages(probe.calls[0])
	model = &scriptedTemplateChatModel{responses: []*types.ChatResponse{first, last}}
	_, err = svc.rewriteWikiPage(t.Context(), &wikiBudgetChat{model, wikiTokenBudget{input: tokens - 1, output: 1000}}, parts, data)
	require.NoError(t, err)
	require.Len(t, model.calls, 2)

	t.Setenv(wikiBatchEnv, "false")
	t.Setenv(wikiLimitEnv, "100")
	blocked := &scriptedTemplateChatModel{}
	_, err = svc.rewriteWikiPage(t.Context(), blocked, parts, data)
	require.ErrorIs(t, err, errWikiInputLimit)
	require.Contains(t, wikiStopReason(err), "100 字节")
	require.Empty(t, blocked.calls)
	t.Setenv(wikiBatchEnv, "true")
	_, err = svc.rewriteWikiPage(t.Context(), blocked, parts, data)
	require.Contains(t, wikiStopReason(err), "无法继续分批")
	require.Empty(t, blocked.calls)
}

func TestWikiSplitEvidenceUTF8(t *testing.T) {
	for _, body := range []string{"中英a🙂", "甲\n乙\n丙", "🤝a"} {
		a, b := splitWikiEvidence([]wikiEvidence{{body: body}})
		require.True(t, utf8.ValidString(a[0].body) && utf8.ValidString(b[0].body))
		require.Equal(t, body, a[0].body+b[0].body)
	}
}
