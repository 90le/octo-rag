package im

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestTurnNarrowingNaturalLanguageDoesNotTriggerRegexBlocks(t *testing.T) {
	for _, q := range []string{
		"请比较多份报告",
		"仅本地，比较多份报告",
		"关闭内部协作但可以咨询产品",
		"不要多智能体",
		"只由你回答，不要问其他人",
		"不要多智能体，但可以咨询产品",
		"禁止对外咨询",
		"Example 如何配置，不要把这个问题转给产品助手",
		"Example 如何配置，别转问其他人",
		"请勿将上述问题发送到外部群",
		"不要把报告做成长图，可以咨询产品",
		"不要使用多智能体，Example 是什么",
		"do not use multiple agents",
		"别忘了把最新口径同步一下",
		"特别说明一下外部产品的限制",
		"请帮我看下 /local 这个目录怎么配置",
		"/localize 请勿误拦截",
		"/help",
	} {
		t.Run(q, func(t *testing.T) {
			ch, msg, agent := octoTeamFixture()
			msg.Content = "stale message"
			msg.Extra[OctoQuestionTextKey] = q
			in := ProductRelayTurnBase{Channel: ch, Message: msg, AgentPolicy: &types.CollaborationConfig{Mode: types.CollaborationModeRequired}}
			require.True(t, in.AllowsProductInquiry(), "NL string must not block external inquiry: %q", q)
			require.Equal(t, types.CollaborationModeRequired, in.JointPolicy().Mode, "NL string must not disable internal team: %q", q)
			agent.Config.Collaboration = in.AgentPolicy
			require.NotNil(t, octoPlanForTest(ch, msg, agent, []string{"one", "two"}), "NL string must not cancel collaboration plan: %q", q)
		})
	}
}

func TestTurnNarrowingSlashCommandsAndStructuredFlags(t *testing.T) {
	for _, tc := range []struct {
		name               string
		q                  string
		flags              types.TurnRestrictions
		internal, external bool
	}{
		{name: "slash local", q: "/local 请查一下当前知识库", internal: true, external: true},
		{name: "slash solo", q: "  /solo 自己回答这个问题", internal: true, external: true},
		{name: "slash no-external", q: "/no-external 请在内部对比两个方案", internal: false, external: true},
		{name: "slash no-internal", q: "/no-internal 帮我问一下外部产品", internal: true, external: false},
		{name: "structured no-internal", q: "请咨询外部产品", flags: types.TurnRestrictions{NoInternal: true}, internal: true, external: false},
		{name: "structured no-external", q: "请在内部对比方案", flags: types.TurnRestrictions{NoExternal: true}, internal: false, external: true},
		{name: "structured both", q: "正常问题", flags: types.TurnRestrictions{NoInternal: true, NoExternal: true}, internal: true, external: true},
		{name: "slash plus structured", q: "/no-external 对比方案", flags: types.TurnRestrictions{NoInternal: true}, internal: true, external: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, msg, agent := octoTeamFixture()
			msg.Content = "stale message"
			msg.Extra[OctoQuestionTextKey] = tc.q
			in := ProductRelayTurnBase{
				Channel:          ch,
				Message:          msg,
				AgentPolicy:      &types.CollaborationConfig{Mode: types.CollaborationModeRequired},
				TurnRestrictions: tc.flags,
			}
			require.Equal(t, !tc.external, in.AllowsProductInquiry())
			require.Equal(t, tc.internal, in.JointPolicy().Mode == types.CollaborationModeOff)
			if tc.flags == (types.TurnRestrictions{}) {
				agent.Config.Collaboration = in.AgentPolicy
				plan := octoPlanForTest(ch, msg, agent, []string{"one", "two"})
				if tc.internal {
					require.Nil(t, plan)
				} else {
					require.NotNil(t, plan)
				}
			}
			limits := turnRestrictionsWithFlags(tc.q, false, tc.flags.NoInternal, tc.flags.NoExternal)
			require.Equal(t, tc.internal, limits.noInternal)
			require.Equal(t, tc.external, limits.noExternal)
		})
	}

	localOnlyLimits := turnRestrictionsWithFlags("正常业务提问", true, false, false)
	require.True(t, localOnlyLimits.noInternal)
	require.True(t, localOnlyLimits.noExternal)

	// Inline turn-restriction slash prefixes with a question must fall through LooksLikeCommand to QA.
	for _, cmd := range []string{"/local 请查一下当前知识库", "/local@bot 请查一下当前知识库", "/solo 对比方案", "/no-external 请在内部对比", "/no-internal@bot 帮我问一下外部"} {
		require.False(t, LooksLikeCommand(cmd), "inline restriction prefix must fall through to QA: %q", cmd)
	}
	require.True(t, LooksLikeCommand("/unknown"))
	require.True(t, LooksLikeCommand("/local"))
	require.True(t, LooksLikeCommand("/local@bot"))
}
