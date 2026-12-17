package im

import (
	"context"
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
	for _, status := range []string{"已受理", "等待本人确认", "状态未知", "已完成", "拒绝", ""} {
		s := &externalSources{}
		s.expectReceipt()
		ctx := context.WithValue(t.Context(), externalSourcesKey{}, s)
		text := status
		if status != "" {
			text += "\n获取方式见 https://example.invalid/help。"
		}
		ref := s.register("流程助理", text, oi.RelayReceiptText(oi.RelaySummarySource{Text: text, Files: 1}), func(context.Context) error { return nil })
		got := renderExternalSources(ctx, "请求成功，文件已送到您的收件箱。"+ref)
		require.NotContains(t, got, "文件已送到")
		if status != "" {
			require.Contains(t, got, text)
			require.Contains(t, got, "未独立核实")
			require.Contains(t, got, "外部智能体来源：流程助理")
		} else {
			require.Contains(t, got, "未取得")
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

func TestBusinessSupportAndCitedTurn(t *testing.T) {
	s := &externalSources{}
	ctx := context.WithValue(t.Context(), externalSourcesKey{}, s)
	ctx = answerevidence.WithContract(ctx, "支持哪些城市？如何接入？")
	require.False(t, answerevidence.NeedsEvidenceRetry(ctx, "当前覆盖三个城市。"))
	ok := func(context.Context) error { return nil }
	mark := s.register("覆盖顾问", "当期资源覆盖说明", "", ok)
	s.register("其他人", "无关材料", "", ok)
	require.Error(t, s.cite([]string{"伪造"}))
	require.NoError(t, s.cite([]string{mark}))
	require.Equal(t, "请查阅资源范围。\n\n外部智能体来源：覆盖顾问", renderExternalSources(ctx, "请查阅资源范围。"))
	other := &externalSources{}
	require.Error(t, other.cite([]string{mark}))
	for _, q := range []string{"opencode-channel-octo 是否支持接入？", "源码函数如何实现？", "最新发布版本是什么？"} {
		c := answerevidence.WithContract(t.Context(), q)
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
	b := s.register("资料成员", "详见 https://example.invalid/report", "", check)
	got := renderExternalSources(ctx, "已办妥，您已收到附件。"+a+"\n\n详见 https://example.invalid/report"+b)
	require.NotContains(t, got, "已办妥")
	require.NotContains(t, got, "已收到附件")
	require.Contains(t, got, "详见 https://example.invalid/report")
	require.Contains(t, got, "已受理")
	require.Contains(t, got, "流程成员、资料成员")
}

func TestExternalReceiptPreservesParaphrasedContext(t *testing.T) {
	s := &externalSources{}
	ctx := context.WithValue(t.Context(), externalSourcesKey{}, s)
	check := func(context.Context) error { return nil }
	a := s.register("流程", "已受理", "受理，未确认完成", check)
	b := s.register("说明", "下载路径为报表中心", "", check)
	got := renderExternalSources(ctx, "交付成功"+a+"\n\n请到报表页取件。"+b)
	require.Contains(t, got, "请到报表页取件。")
	require.Contains(t, got, "受理，未确认完成")
	require.NotContains(t, got, "交付成功")
	require.NotContains(t, got, "外引-")
}
