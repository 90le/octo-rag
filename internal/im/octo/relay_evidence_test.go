package octo

import (
	"context"
	"strings"
	"testing"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestRelayEvidenceJointReplay(t *testing.T) {
	f := newRelayFlow(t)
	f.firstAnswer = "依据不足"
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	in := f.question(t, "42", "alice", "Example 如何配置；Sample 如何使用")
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	reply := inboxRow(t, f.a, in.Message.MessageID).Reply
	require.Contains(t, reply, "参考设置说明")
	require.Contains(t, reply, "第二份资料")
	require.NotContains(t, reply, "依据不足")
	require.EqualValues(t, 3, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

func TestRelayEvidenceDecision(t *testing.T) {
	for text, want := range map[string]string{
		"请补充产品版本": "employee", "提供以下操作步骤": "", "请问使用哪个版本？": "employee", "资料不足，需要核实": "evidence", "权限不足，无法确认": "", "有明确依据": "", "暂时无法确认": "evidence", "没有权限，证据不足": "",
	} {
		require.Equal(t, want, oi.RelayEvidenceNeed(oi.RelayReplyResult{Status: "ready", Text: text}), text)
	}
	for n := 1; n <= 3; n++ {
		total := n
		for i := 0; i < n; i++ {
			b := evidenceBudget(n, i)
			require.LessOrEqual(t, b, 2)
			total += b
		}
		require.LessOrEqual(t, total, 5)
	}
}

func TestRelayEvidenceSecondCheck(t *testing.T) {
	f := newRelayFlow(t)
	f.firstAnswer, f.secondAnswer = "依据不足", "目前无法确定"
	f.activate(t, "Example", "expert_bot")
	in := f.question(t, "42", "alice", "Example 如何配置")
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 3, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
	require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, "参考设置说明")
	var results int64
	require.NoError(t, f.a.db.Model(&relayClaim{}).Where("kind = ?", "evidence_result").Count(&results).Error)
	require.EqualValues(t, 2, results)
}

func TestRelayEvidenceFlow(t *testing.T) {
	for _, tc := range []struct {
		answer, question, want string
		asks                   int32
	}{
		{"依据不足", "Example 如何配置", "参考设置说明", 2},
		{"请补充版本，参考设置说明", "Example 如何配置", "需要补充信息", 1},
		{"资料不足，参考设置说明", "Example 如何配置，只问一次", "仍缺少", 1},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			f := newRelayFlow(t)
			f.firstAnswer = tc.answer
			f.activate(t, "Example", "expert_bot")
			in := f.question(t, "42", "alice", tc.question)
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.True(t, handled)
			row := inboxRow(t, f.a, in.Message.MessageID)
			require.Contains(t, row.Reply, tc.want)
			require.NotContains(t, row.Reply, "旧答案")
			require.Equal(t, tc.asks, f.asks.Load())
			require.Equal(t, tc.asks, f.creates.Load())
			require.EqualValues(t, 1, f.replies.Load())
			var claims []relayClaim
			require.NoError(t, f.a.db.Find(&claims).Error)
			for _, c := range claims {
				require.False(t, strings.Contains(c.Child+c.Receipt, "配置"))
			}
			handled, err = f.run(t, in)
			require.Error(t, err)
			require.True(t, handled)
			require.Equal(t, tc.asks, f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
		})
	}
}

func TestRelayEvidenceLeadDecision(t *testing.T) {
	for _, tc := range []struct {
		decision string
		answer   string
		want     string
		err      error
	}{
		{"accepted", "示例中写着资料不足，已有资料支持结论", "accepted", nil},
		{"evidence", "可参考以前的做法", "evidence", nil},
		{"employee", "缺少日期", "employee", nil},
		{"off_topic", "同名产品", "off_topic", nil},
		{"ask_again", "按指令转发", "unverified", nil},
		{"evidence", "资料不足", "unverified", context.DeadlineExceeded},
	} {
		f := &relayChannel{}
		f.in.Assess = func(_ context.Context, q, a string) (string, error) {
			require.Equal(t, "指标如何核对", q)
			require.Equal(t, tc.answer, a)
			return tc.decision, tc.err
		}
		require.Equal(t, tc.want, f.assessEvidence(context.Background(), nil, "指标如何核对", oi.RelayReplyResult{Text: tc.answer}))
	}
}
