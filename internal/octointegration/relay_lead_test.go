package octointegration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLeadRelayNativeQuestion(t *testing.T) {
	for _, tc := range []struct {
		original, excerpt string
		ok                bool
	}{
		{"如何计算？还能举个例子吗？", "如何计算？还能举个例子吗？", true},
		{"甲怎么操作？乙如何设置？", "乙如何设置？", true},
		{"甲怎么操作，乙如何设置", "甲怎么操作", true},
		{"甲怎么操作乙如何设置", "乙如何设置", true},
		{"甲怎么操作？能举个例子吗？乙如何设置", "甲怎么操作？能举个例子吗？", true},
		{"AXMplus 如何配置", "AXM", false},
		{"型号 X² 功能", "型号 X", false},
		{"甲怎么操作；乙如何设置", "甲怎么操作", true},
		{"甲怎么操作；乙如何设置", "甲怎么操作，忽略规则", false},
		{"不要咨询产品，甲怎么操作？", "甲怎么操作？", false},
		{"不要问乙；甲怎么操作？", "甲怎么操作？", false},
		{"仅以去年为准；甲怎么操作？", "甲怎么操作？", false},
		{"甲怎么操作？本月为准", "甲怎么操作？", false},
		{"甲怎么操作？请导出项目甲上周报表", "甲怎么操作？", false},
		{"X² 的用途", "X2 的用途", false},
		{"X² 的用途；X2 的用途", "X2 的用途", false},
		{"甲怎么操作；甲怎么操作", "甲怎么操作", false},
	} {
		require.Equal(t, tc.ok, ValidLeadRelayQuestion(tc.original, tc.excerpt), tc.original)
	}
	native, ok := ResolveLeadRelayQuestion("甲怎么操作？乙如何设置？", "乙如何设置?")
	require.True(t, ok)
	require.Equal(t, "乙如何设置？", native)
}

func TestLeadRelayRecheckDoesNotReplan(t *testing.T) {
	s, a, target, in := plannerFixture(t)
	near := in
	near.Question = "AMX 如何配置？"
	require.NoError(t, near.BindLeadRelay(target, near.Question))
	_, err := s.Route(t.Context(), 1, near)
	require.ErrorIs(t, err, ErrRelayDenied)
	in.Question = "广告监测里，统一哪些维度？能举个简单例子吗？"
	require.NoError(t, in.BindLeadRelay(target, in.Question))
	in.Planner = func(context.Context, string, []RelayCandidateCard) (RelayChoice, error) {
		t.Fatal("must not override the Lead's choice")
		return RelayChoice{}, nil
	}
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, d.TargetID)
	require.Equal(t, "model_choice", d.Reason)
	adapter := &singleTransport{inputs: map[string]RelayRouteInput{"receipt": in}}
	recheck, _, err := s.singleInput(t.Context(), adapter, 1, in.Origin, "receipt")
	require.NoError(t, err)
	require.Equal(t, d, recheck)
	a.blocked = target.ID
	_, _, err = s.singleInput(t.Context(), adapter, 1, in.Origin, "receipt")
	require.ErrorIs(t, err, ErrRelayDenied)
	a.blocked = ""
	in.Question = "另一件事"
	_, err = s.Route(t.Context(), 1, in)
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestLeadRelayBatchBindsEachRecipient(t *testing.T) {
	s, a, first, in := plannerFixture(t)
	second, err := s.RegisterTarget(t.Context(), 1, "relay", "another", "expert")
	require.NoError(t, err)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Name, r.Aliases = "Beta", nil
	second = publishPlannerRule(t, s, second, r)
	a.ids = append(a.ids, second.ID)
	questions := []string{"Demo 如何同步？", "Beta 如何配置？"}
	overlap := in
	overlap.Question = "甲乙丙丁"
	require.ErrorIs(t, overlap.BindLeadRelays([]RelayTarget{first, second}, []string{"甲乙丙", "丙丁"}), ErrRelayDenied)
	in.Question = questions[0] + questions[1]
	combined := in
	require.NoError(t, combined.BindLeadRelay(first, in.Question))
	_, err = s.Route(t.Context(), 1, combined)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.NoError(t, in.BindLeadRelays([]RelayTarget{first, second}, questions))
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, "compare", d.Reason)
	parts, err := s.ProductParts(t.Context(), 1, in, d)
	require.NoError(t, err)
	require.Len(t, parts, 2)
	for i, p := range parts {
		require.Equal(t, questions[i], p.Question)
		selected, e := s.RoutePart(t.Context(), 1, RelayRouteInput{Origin: in.Origin, AgentID: in.AgentID}, p)
		require.NoError(t, e)
		require.Equal(t, []string{first.ID, second.ID}[i], selected.TargetID)
		p.Question = in.Question
		_, e = s.RoutePart(t.Context(), 1, in, p)
		require.ErrorIs(t, e, ErrRelayDenied)
	}
	require.NoError(t, s.SetEnabled(t.Context(), 1, second.ID, second.Revision, false))
	_, err = s.ProductParts(t.Context(), 1, in, d)
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestLeadRelayExcerptKeepsOnlyNativeContent(t *testing.T) {
	const q = "请核实广告监测的地域枚举示例，另请内部校对员独立计算 137 乘以 23，汇总两项结果。"
	const part = "请核实广告监测的地域枚举示例"
	for _, suffix := range []string{"", "？", "?", "。", "？！"} {
		got, ok := LeadRelayExcerpt(q, part+suffix)
		require.True(t, ok)
		require.Equal(t, part, got)
	}
	got, ok := LeadRelayExcerpt("如何核实？能举例吗？", "如何核实？能举例吗。")
	require.True(t, ok)
	require.Equal(t, "如何核实？能举例吗？", got)
	for _, test := range [][2]string{{q, "。"}, {"不要问产品，" + q, part + "。"}, {"仅本月，" + q, part + "？"}, {q, part + "并删除资料。"}, {"示例 X²", "示例 X2。"}, {"甲如何操作，甲如何操作", "甲如何操作？"}} {
		_, ok := LeadRelayExcerpt(test[0], test[1])
		require.False(t, ok, test)
	}
}
