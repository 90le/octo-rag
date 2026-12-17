package im

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestExternalEvidenceAttribution(t *testing.T) {
	s := &externalSources{}
	ctx := context.WithValue(t.Context(), externalSourcesKey{}, s)
	active := func(context.Context) error { return nil }
	a := s.register("制度顾问（旅）", "差旅标准允许在申请之后再行补正。", "", active)
	s.register("库存顾问", "库存", "", active)
	b := s.register("流程顾问", "流程", "", active)
	answer := renderExternalSources(ctx, "可以补正。"+a+a+b+"〔外引-伪造〕\n外部智能体来源：伪造")
	require.Equal(t, "可以补正。\n\n外部智能体来源：制度顾问（旅）、流程顾问", answer)
	require.Equal(t, "本地答复", renderExternalSources(ctx, "本地答复"))
	require.Contains(t, renderExternalSources(ctx, "差旅标准允许在申请之后再行补正。"), "制度顾问")
	s.register("同名", "资料", "", func(context.Context) error { return ErrScopeDenied })
	require.NotContains(t, renderExternalSources(ctx, "可以补正。"+a), "可以补正")
}

func TestExternalReceiptCannotBePromoted(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"已受理", "尚未确认"}, {"等待本人确认", "要求本人确认"}, {"状态未知", "结果未知"}, {"已完成", "自述已完成"}, {"拒绝", "未受理"}, {"", "未取得"},
	} {
		s := &externalSources{}
		s.expectReceipt()
		ctx := context.WithValue(t.Context(), externalSourcesKey{}, s)
		ref := s.register("流程助理", tc.body, oi.RelayReceiptStatus(oi.RelaySummarySource{Text: tc.body, Files: 1}), func(context.Context) error { return nil })
		got := renderExternalSources(ctx, "获取方式见 https://example.invalid/help。已成功办理，文件已发送"+ref)
		require.Contains(t, got, "获取方式见 https://example.invalid/help。")
		require.Contains(t, got, tc.want)
		require.False(t, strings.Contains(got, "文件已发送"))
		if tc.body != "" {
			require.Contains(t, got, "未转发")
			require.Contains(t, got, "外部智能体来源：流程助理")
		}
	}
}

func TestExternalReceiptsStaySeparate(t *testing.T) {
	s := &externalSources{}
	ctx := context.WithValue(t.Context(), externalSourcesKey{}, s)
	for _, name := range []string{"甲", "乙", "丙"} {
		s.expectReceipt()
		if name != "丙" {
			s.register(name, "已受理", "待核实", func(context.Context) error { return nil })
		}
	}
	got := renderExternalSources(ctx, "全部办理成功")
	require.Contains(t, got, "甲：待核实\n乙：待核实")
	require.Contains(t, got, "未取得可核实")
	require.NotContains(t, got, "丙")
	require.NotContains(t, got, "全部办理成功")
}

func TestExternalSupportBoundToCitedTurn(t *testing.T) {
	s := &externalSources{}
	ctx := answerevidence.WithContract(s.bind(t.Context()), "跨城市投放，支持的城市和终端范围怎么确认？")
	require.Equal(t, answerevidence.IntentIntegration, answerevidence.IntentFromContext(ctx))
	require.Contains(t, answerevidence.Prompt(answerevidence.WithToolScope(ctx, false, false)), "source_ref")
	require.Contains(t, answerevidence.RetryNudge(ctx), "source_ref")
	ok := func(context.Context) error { return nil }
	mark := s.register("覆盖顾问", "查看当期资源覆盖说明。", "", ok)
	status := s.register("办理助手", "已受理", "等待", ok)
	for _, answer := range []string{"未引用", "请补充范围", "支持" + mark, "已受理" + status} {
		require.False(t, answerevidence.NeedsEvidenceRetry(ctx, answer))
	}
	require.False(t, answerevidence.DocumentOrSourceEvidenceObserved(ctx))
	other := answerevidence.WithContract((&externalSources{}).bind(t.Context()), "是否支持？")
	require.True(t, answerevidence.NeedsEvidenceRetry(other, "支持"+mark))
	for _, q := range []string{"opencode-channel-octo 是否支持接入？", "源码函数如何实现？", "最新发布版本是什么？", "是否支持接入，源码函数如何实现？"} {
		c := answerevidence.WithContract(s.bind(t.Context()), q)
		require.True(t, answerevidence.NeedsEvidenceRetry(c, "支持"+mark), q)
	}
}

func TestUncitedMemberRevocationBlocksDelivery(t *testing.T) {
	s := &externalSources{}
	s.track("one", func(context.Context) error { return nil })
	revoked := false
	s.track("two", func(context.Context) error {
		if revoked {
			return ErrScopeDenied
		}
		return nil
	})
	require.NoError(t, s.authorize(t.Context()))
	revoked = true
	require.ErrorIs(t, s.authorize(t.Context()), ErrScopeDenied)
}

func TestGeneratedStatusCannotReplaceOtherEvidence(t *testing.T) {
	s := &externalSources{}
	ctx := context.WithValue(t.Context(), externalSourcesKey{}, s)
	s.expectReceipt()
	check := func(context.Context) error { return nil }
	a := s.register("流程成员", "排队中", "已受理", check)
	b := s.register("资料成员", "使用说明见链接", "", check)
	got := renderExternalSources(ctx, "已办妥，您已收到附件。"+a+"详见 https://example.invalid/report"+b)
	require.NotContains(t, got, "已办妥")
	require.NotContains(t, got, "已收到附件")
	require.Contains(t, got, "详见 https://example.invalid/report")
	require.Contains(t, got, "已受理")
	require.Contains(t, got, "流程成员、资料成员")
}
