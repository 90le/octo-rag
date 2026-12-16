package im

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestTurnNarrowing(t *testing.T) {
	for _, tc := range []struct {
		q                  string
		internal, external bool
	}{
		{"请比较多份报告", false, false},
		{"仅本地，比较多份报告", false, true},
		{"关闭内部协作但可以咨询产品", true, false},
		{"不要多智能体", true, true},
		{"不要多智能体，示例“但可以咨询产品”", true, true},
		{"只由你回答，不要问其他人", true, true},
		{"不要多智能体，但可以咨询产品", true, false},
		{"不要多智能体，但可以咨询产品。仅本地", true, true},
		{"禁止对外咨询", false, true},
		{"Example 如何配置，不要把这个问题转给产品助手", false, true},
		{"Example 如何配置，别转问其他人", false, true},
		{"请勿将上述问题发送到外部群", false, true},
		{"不要把报告做成长图，可以咨询产品", false, false},
		{"不要使用多智能体，Example 是什么", true, true},
		{"do not use multiple agents", true, true},
	} {
		t.Run(tc.q, func(t *testing.T) {
			ch, msg, agent := octoTeamFixture()
			msg.Content = "stale message"
			msg.Extra[OctoQuestionTextKey] = tc.q
			in := ProductRelayInput{Channel: ch, Message: msg, AgentPolicy: &types.CollaborationConfig{Mode: types.CollaborationModeRequired}}
			require.Equal(t, !tc.external, in.AllowsProductInquiry())
			require.Equal(t, tc.internal, in.JointPolicy().Mode == types.CollaborationModeOff)
			agent.Config.Collaboration = in.AgentPolicy
			if tc.internal {
				require.Nil(t, octoPlanForTest(ch, msg, agent, []string{"one", "two"}))
			}
		})
	}
}
