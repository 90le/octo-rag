package im

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestExternalEvidenceAttribution(t *testing.T) {
	s := &externalSources{}
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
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
		ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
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
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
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
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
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
	for _, q := range []string{"opencode-channel-octo 是否支持接入？", "cmd/api.go 源码函数如何实现？", "https://github.com/example/app 最新发布版本是什么？"} {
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
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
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
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
	check := func(context.Context) error { return nil }
	a := s.register("流程", "已受理", "受理，未确认完成", check)
	b := s.register("说明", "下载路径为报表中心", "", check)
	got := renderExternalSources(ctx, "交付成功"+a+"\n\n请到报表页取件。"+b)
	require.Contains(t, got, "请到报表页取件。")
	require.Contains(t, got, "受理，未确认完成")
	require.NotContains(t, got, "交付成功")
	require.NotContains(t, got, "外引-")
}

func TestReceiptAdoptionDoesNotAuthorizeDraft(t *testing.T) {
	s := &externalSources{}
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
	ok := func(context.Context) error { return nil }
	s.expectReceipt()
	a := s.register("流程", "待确认", "待确认", ok)
	info := s.register("资料", "申请需准备项目编号与说明材料。", "", ok)
	require.NoError(t, s.cite([]string{a, info}))
	got := renderExternalSources(ctx, "所有业务均已成功。"+a+"\n其他申请也都已办妥。\n\n文件已发送，申请需准备项目编号与说明材料。")
	require.NotContains(t, got, "均已成功")
	require.NotContains(t, got, "已办妥")
	require.NotContains(t, got, "文件已发送")
	require.Contains(t, got, "申请需准备项目编号与说明材料。")
	require.Contains(t, got, "流程：待确认")
}

func TestReceiptLocalKnowledgeIsBoundToCurrentScope(t *testing.T) {
	s := &externalSources{}
	s.expectReceipt()
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
	principal := octobusiness.Principal{TenantID: 1, UserID: "user", ChannelID: "group", KnowledgeBaseIDs: []string{"kb"}}
	fresh := principal
	principal.Validate = func(context.Context) (octobusiness.Principal, error) { return fresh, nil }
	ctx = withTestOctoPorts(octobusiness.WithPrincipal(ctx, principal), nil, nil)
	ref := &types.SearchResult{ID: "fragment", KnowledgeBaseID: "kb", KnowledgeID: "doc", Content: "材料清单：申请表、回执编号。"}
	hidden := &types.SearchResult{ID: "stale", KnowledgeBaseID: "other", KnowledgeID: "doc2", Content: "其他材料。"}
	got := renderExternalSources(ctx, "办理已完成。\n材料清单：申请表、回执编号。\n请留存编号。<kb chunk_id=\"fragment\"/>\n虚构结果。<kb chunk_id=\"missing\"/>\n其他材料。\n越权。<kb chunk_id=\"stale\"/>", ref, hidden)
	require.Contains(t, got, ref.Content)
	fresh.KnowledgeBaseIDs = nil
	require.NotContains(t, renderExternalSources(ctx, ref.Content, ref), ref.Content)
	require.Contains(t, got, "请留存编号。")
	require.Contains(t, got, "未取得可核实")
	for _, bad := range []string{"办理已完成", "虚构结果", "越权", "其他材料"} {
		require.NotContains(t, got, bad)
	}
}

func TestExternalSameNameUsesVerifiedMember(t *testing.T) {
	s := &externalSources{}
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
	check := func(context.Context) error { return nil }
	const body = "这次核实的两份说明具有相同内容。"
	a := s.register("顾问", body, "", check, "unique-first")
	b := s.register("顾问", body, "", check, "unique-second")
	require.NotEqual(t, a, b)
	require.Equal(t, a, s.register("顾问", body, "", check, "unique-first"))
	require.Equal(t, body+"\n\n外部智能体来源：顾问", renderExternalSources(ctx, body+b))
	require.Equal(t, body+"\n\n外部智能体来源：顾问、顾问（2）", renderExternalSources(ctx, body+a+b))
}

func TestOriginalMemberEvidencePagesAndDelivery(t *testing.T) {
	s := &externalSources{}
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
	active := true
	check := func(context.Context) error {
		if !active {
			return ErrScopeDenied
		}
		return nil
	}
	original := strings.Repeat("一、核实统计日期与时区。🌍\n", 2300) + "|键|单位|\n|---|---|\n|cost|元|\n例外：跨日按当地时间。\n[来源](https://example.org/a?b=2&c=3)"
	a := s.register("口径", original, "", check)
	b := s.register("项目", "只在第二来源出现", "", check)
	status := s.register("办理", "状态", "已提交", check)
	var reconstructed strings.Builder
	for offset := 0; offset < 50000; {
		raw, err := s.originalEvidence(ctx, []string{a}, &offset, false)
		require.NoError(t, err)
		var page struct {
			Text string
			Next int `json:"next_offset"`
			Done bool
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &page))
		require.Greater(t, page.Next, offset)
		reconstructed.WriteString(page.Text)
		if page.Done {
			break
		}
		offset = page.Next
	}
	require.True(t, original == reconstructed.String())
	for _, refs := range [][]string{{a, "unknown"}, {a, a}, {status}} {
		_, err := s.originalEvidence(ctx, refs, nil, true)
		require.Error(t, err)
	}
	require.Empty(t, s.originals)
	_, err := s.originalEvidence(ctx, []string{a, b}, nil, true)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.NotContains(t, renderExternalSources(ctx, "正文"), original)
	active = false
	_, err = s.originalEvidence(ctx, []string{a}, nil, false)
	require.Error(t, err)
	require.NotContains(t, renderExternalSources(ctx, "答复"), original)
}

func TestIncludeOriginalPreservesExactBodyAndAttribution(t *testing.T) {
	s := &externalSources{}
	ctx := withIMTurnState(t.Context(), func(st *imTurnState) { st.externalSources = s })
	active := true
	check := func(context.Context) error {
		if !active {
			return ErrScopeDenied
		}
		return nil
	}
	text := "|字段|口径|\n|---|---|\n|price|含税|\n公式 a = b / c\n[原始说明](https://example.org/x?x=1&y=2)"
	a := s.register("甲", text, "", check)
	s.register("乙", "未要求附上的材料", "", check)
	require.Equal(t, "一句话。\n\n外部智能体来源：甲", renderExternalSources(ctx, "一句话。"+a))
	_, err := s.originalEvidence(ctx, []string{a}, nil, true)
	require.NoError(t, err)
	require.Equal(t, "参见原文。\n\n甲（原文）\n"+text+"\n\n外部智能体来源：甲", renderExternalSources(ctx, "参见原文。"))
	require.Equal(t, 1, strings.Count(renderExternalSources(ctx, text+a), text))
	active = false
	require.NotContains(t, renderExternalSources(ctx, "参见原文。"), text)
}
