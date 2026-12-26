package octointegration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/executionguard"
	"github.com/Tencent/WeKnora/internal/agent/relayplanner"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type relayChatBackend interface{ chat.Chat }

type relayReviewModel struct {
	relayChatBackend
	t        *testing.T
	result   string
	question string
	input    *string
	budget   *int
}

func (m relayReviewModel) Chat(_ context.Context, msgs []chat.Message, opts *chat.ChatOptions) (*types.ChatResponse, error) {
	if m.budget != nil {
		*m.budget = opts.MaxCompletionTokens
	}
	require.Len(m.t, msgs, 2)
	require.True(m.t, opts.Isolated)
	require.NotContains(m.t, msgs[0].Content, "覆盖人数")
	require.Contains(m.t, msgs[1].Content, m.question)
	if m.input != nil {
		*m.input = msgs[1].Content
	}
	require.NotContains(m.t, msgs[1].Content, "file-secret")
	return &types.ChatResponse{Content: m.result}, nil
}

func TestRelayReviewRequiresAttributableEvidence(t *testing.T) {
	one, err := relayAnswerSource("产品甲", "甲的周期", RelayReplyResult{Status: "ready", Text: "按自然月去重", Files: []string{"file-secret"}})
	require.NoError(t, err)
	require.Equal(t, []string{"file-secret"}, one.FileMessageIDs)
	two := RelaySummarySource{DisplayName: "产品乙", Text: "按自然日去重"}
	sources := []RelaySummarySource{one, two}
	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{`{"answer":"统计周期不同且人群可能重叠，不能直接相加。","support":[{"source":1,"quote":"自然月"},{"source":2,"quote":"自然日"}],"gap":"去重范围"}`, true},
		{`{"answer":"已发送文件","support":[{"source":1,"quote":"自然月"},{"source":2,"quote":"自然日"}]}`, false},
		{`{"answer":"相加为 123","support":[{"source":1,"quote":"自然月"},{"source":2,"quote":"自然日"}]}`, false},
		{`{"answer":"已核对","support":[{"source":1,"quote":"自然日"},{"source":2,"quote":"自然月"}]}`, false},
		{`{"answer":"已核对","support":[{"source":1,"quote":"自然月"}]}`, false},
	} {
		answer, partial, err := SynthesizeRelayAnswer(t.Context(), relayReviewModel{t: t, result: tc.raw, question: "两种覆盖人数能相加吗？"}, "两种覆盖人数能相加吗？", sources)
		require.NoError(t, err)
		require.True(t, partial)
		if tc.ok {
			require.Contains(t, answer, "不能直接相加")
			require.Contains(t, answer, "产品甲、产品乙")
			require.Contains(t, answer, "未转发")
		} else {
			require.Contains(t, answer, "暂时无法核实")
		}
	}
}

type countingRelayModel struct {
	relayChatBackend
	calls int
}

func (m *countingRelayModel) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	m.calls++
	return &types.ChatResponse{Content: `{"answer":"不该调用模型","support":[{"source":1,"quote":"目录查询"}]}`}, nil
}

func TestRelayAnswerHonorsModelCallGuard(t *testing.T) {
	denied := errors.New("task model authority lost")
	ctx := executionguard.WithModelCallGuard(t.Context(), func(context.Context) error {
		return denied
	})
	model := &countingRelayModel{}
	answer, partial, err := SynthesizeRelayAnswer(ctx, model, "这份材料能给客户看吗？",
		[]RelaySummarySource{{DisplayName: "资料助手", Text: "可在目录查询。"}})
	require.ErrorIs(t, err, denied)
	require.Empty(t, answer)
	require.False(t, partial)
	require.Zero(t, model.calls, "a guarded relay synthesis must not reach the model")
}

func TestRelayReviewActionDoesNotClaimReceipt(t *testing.T) {
	for _, text := range []string{"已受理", "等待本人确认", "已导出", "结果未知", "权限不足", "状态 X-9 见 <https://example.invalid/report>"} {
		answer, partial, err := SynthesizeRelayAnswer(t.Context(), nil, "帮我导出项目甲上周报表", []RelaySummarySource{{DisplayName: "产品甲", Intent: RelayRequest, Text: text, Files: 1}})
		require.NoError(t, err)
		require.True(t, partial)
		require.Contains(t, answer, text)
		require.Contains(t, answer, "未独立核实")
		require.Contains(t, answer, "未转发")
	}
}

func TestRelayReviewDisplayNameIsOnlyAttribution(t *testing.T) {
	const question = "这份材料能给客户看吗？"
	var first string
	for _, name := range []string{"资料助手", "合规小组"} {
		var input string
		model := relayReviewModel{t: t, question: question, input: &input, result: `{"answer":"查询入口不能证明材料可对外使用。","support":[{"source":1,"quote":"目录查询"}],"gap":"对外授权"}`}
		answer, partial, err := SynthesizeRelayAnswer(t.Context(), model, question, []RelaySummarySource{{DisplayName: name, Text: "可在目录查询。"}})
		require.NoError(t, err)
		require.True(t, partial)
		require.NotContains(t, input, name)
		require.Contains(t, input, `"local":false`)
		require.Contains(t, answer, "对外授权")
		require.Contains(t, answer, name)
		if first == "" {
			first = input
		} else {
			require.Equal(t, first, input)
		}
	}
}

func TestRelayReviewUnrelatedOrInvalidMaterial(t *testing.T) {
	const question = "这份材料能给客户看吗？"
	const response = `{"answer":"","support":[],"gap":""}`
	src := RelaySummarySource{DisplayName: "资料助手", Text: "查询年度报表请查看统计目录。"}
	var input string
	m := relayReviewModel{t: t, result: response, question: question, input: &input}
	answer, partial, err := SynthesizeRelayAnswer(t.Context(), m, question, []RelaySummarySource{src})
	require.NoError(t, err)
	require.True(t, partial)
	require.Contains(t, answer, "未能回答当前问题")
	require.NotContains(t, answer, "年度报表")
	require.NotEmpty(t, input)
	for _, body := range []string{"https://example.invalid", "报告【版本】", "联系方式：help@example.invalid", "```"} {
		src.Text = body
		input = ""
		_, _, err = SynthesizeRelayAnswer(t.Context(), m, question, []RelaySummarySource{src})
		require.NoError(t, err)
		require.Contains(t, input, body)
	}
	for _, bad := range []string{"\x00", "\xff"} {
		src.Text = bad
		input = ""
		_, _, err = SynthesizeRelayAnswer(t.Context(), m, question, []RelaySummarySource{src})
		require.ErrorIs(t, err, ErrRelayDenied)
		require.Empty(t, input)
	}
}

func TestRecoveredLeadAttributesOnlyAdoptedReceipts(t *testing.T) {
	sources := []RelaySummarySource{{External: true, DisplayName: "甲", Text: "可以按周统计"}, {External: true, DisplayName: "乙", Text: "暂无相关信息"}}
	model := relayReviewModel{t: t, question: "举例", result: `{"answer":"可以按周统计。虚构示例为第 1 周 123 次。","support":[{"source":1}],"gap":""}`}
	answer, partial, err := SynthesizeRelayAnswer(t.Context(), model, "举例", sources)
	require.NoError(t, err)
	require.False(t, partial)
	require.Contains(t, answer, "123")
	require.Contains(t, answer, "外部智能体来源：甲")
	require.NotContains(t, answer, "乙")
	model.result = `{"answer":"无效来源","support":[{"source":3}]}`
	answer, partial, err = SynthesizeRelayAnswer(t.Context(), model, "举例", sources)
	require.NoError(t, err)
	require.True(t, partial)
	require.NotContains(t, answer, "无效来源")
}

func TestRecoveredAnswerUsesAgentCompletionBudget(t *testing.T) {
	var budget int
	model := relayReviewModel{t: t, question: "步骤", result: `{"answer":"见步骤","support":[{"source":1}]}`, budget: &budget}
	_, _, err := SynthesizeRelayAnswer(t.Context(), model, "步骤", []RelaySummarySource{{External: true, DisplayName: "专家", Text: "完整步骤"}})
	require.NoError(t, err)
	require.Equal(t, types.DefaultSmartReasoningMaxCompletionTokens, budget)
}

func TestRecoveredAnswerKeepsLongSelectedOriginal(t *testing.T) {
	var budget int
	body := strings.Repeat("步骤与字段。", 5500) + "[文档](https://example.org/a)"
	sources := []RelaySummarySource{{External: true, DisplayName: "甲", Text: body}, {External: true, DisplayName: "乙", Text: "未选中的材料"}}
	stub := relayReviewModel{t: t, question: "查看原文", budget: &budget, result: `{"answer":"原文如下","original":true,"support":[{"source":1}]}`}
	m := &relayplanner.EntryChat{EntryBackend: stub, Completion: 80000, Window: 1000000}
	answer, partial, err := SynthesizeRelayAnswer(t.Context(), m, "查看原文", sources)
	require.NoError(t, err)
	require.False(t, partial)
	require.Equal(t, 80000, budget)
	require.True(t, strings.Contains(answer, body))
	require.NotContains(t, answer, "未选中的材料")
	require.Contains(t, answer, "外部智能体来源：甲")
	m.Window = 4096
	budget = 0
	_, partial, err = SynthesizeRelayAnswer(t.Context(), m, "查看原文", sources)
	require.NoError(t, err)
	require.True(t, partial)
	require.Zero(t, budget)
}

func TestSynthesizeRelayAnswerSupports32Sources(t *testing.T) {
	sources := make([]RelaySummarySource, types.MaxExternalMaxTurnCalls)
	for i := range sources {
		sources[i] = RelaySummarySource{
			External:    true,
			DisplayName: fmt.Sprintf("专家%d", i+1),
			Text:        fmt.Sprintf("结论%d", i+1),
		}
	}
	model := relayReviewModel{t: t, question: "汇总", result: `{"answer":"已汇总","support":[{"source":1},{"source":32}],"gap":""}`}
	answer, partial, err := SynthesizeRelayAnswer(t.Context(), model, "汇总", sources)
	require.NoError(t, err)
	require.False(t, partial)
	require.Contains(t, answer, "专家1")
	require.Contains(t, answer, "专家32")

	// 33 sources exceed MaxExternalMaxTurnCalls (32) and fail closed.
	over := append(sources, RelaySummarySource{External: true, DisplayName: "专家33", Text: "结论33"})
	_, _, err = SynthesizeRelayAnswer(t.Context(), model, "汇总", over)
	require.ErrorIs(t, err, ErrRelayDenied)
}
