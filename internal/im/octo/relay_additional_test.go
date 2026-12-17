package octo

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestLeadAdditionalMemberUsesSeparateReceipt(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	in := f.question(t, "42", "alice", "Example 如何配置？Sample 如何使用？")
	var cards []im.ProductCapability
	in.Discover = func(c []im.ProductCapability) { cards = c }
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.False(t, handled)
	require.Len(t, cards, 2)
	if !strings.Contains(cards[0].Summary, "Example") {
		cards[0], cards[1] = cards[1], cards[0]
	}
	in.Discover = nil
	in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 如何配置？"}}
	collected := 0
	in.Review = func(_ context.Context, first string) (string, error) {
		require.Contains(t, first, "参考设置说明")
		extra := in
		extra.Reply, extra.Review = nil, nil
		extra.Collect = func(body string) error {
			require.Contains(t, body, "第二份资料")
			require.NotContains(t, body, "参考设置说明")
			collected++
			return nil
		}
		extra.PriorTargets = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 其他问题"}}
		extra.Assignments = []im.ProductAssignment{{Target: cards[1].Target, Question: "Sample 如何使用？"}}
		_, e := f.run(t, extra)
		require.ErrorIs(t, e, oi.ErrRelayDenied)
		require.EqualValues(t, 1, f.asks.Load())
		extra.PriorTargets = in.Assignments
		handled, e := f.run(t, extra)
		require.NoError(t, e)
		require.True(t, handled)
		require.Equal(t, 1, collected)
		require.Zero(t, f.replies.Load())
		_, e = f.run(t, extra)
		require.ErrorIs(t, e, oi.ErrRelayDenied)
		require.EqualValues(t, 2, f.asks.Load())
		return "参考设置说明、第二份资料", nil
	}
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
	require.Equal(t, 1, collected)
	require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, "第二份资料")
}
