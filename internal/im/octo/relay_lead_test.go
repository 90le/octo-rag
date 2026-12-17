package octo

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func TestRelayLeadDiscoveryAndPinnedDelivery(t *testing.T) {
	for _, tc := range []string{"single", "batch", "stale", "unrelated"} {
		t.Run(tc, func(t *testing.T) {
			f := newRelayFlow(t)
			f.wantReply = "主智能体统一核实的答复"
			f.activate(t, "Example", "expert_bot")
			q := "Example 如何配置"
			if tc == "batch" {
				f.activate(t, "Sample", "second_bot")
				q += "；Sample 如何使用"
			}
			in := f.question(t, "42", "alice", q)
			in.Model = nil
			var cards []im.ProductCapability
			in.Discover = func(list []im.ProductCapability) { cards = list }
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.False(t, handled)
			require.Zero(t, f.creates.Load())
			require.Zero(t, f.asks.Load())
			require.Zero(t, f.replies.Load())
			parts := strings.Split(q, "；")
			require.Len(t, cards, len(parts))
			in.Discover = nil
			for i, part := range parts {
				require.NotEmpty(t, cards[i].Ref)
				require.NotContains(t, cards[i].Summary, cards[i].Target.BotUID)
				in.Assignments = append(in.Assignments, im.ProductAssignment{Target: cards[i].Target, Question: part})
			}
			if tc == "stale" {
				in.Assignments[0].Target.Revision++
			}
			if tc == "unrelated" {
				in.Assignments[0].Question = "unrelated request"
			}
			var evidence string
			cited := map[string]string{}
			in.Cite = func(name, body, status string, recheck func(context.Context) error) string {
				if status == "" && recheck(t.Context()) == nil {
					cited[name] = body
				}
				return "〔外引-validated〕"
			}
			in.Assess = func(context.Context, string, string) (string, error) { return "accepted", nil }
			in.Review = func(_ context.Context, body string) (string, error) {
				evidence = body
				return "主智能体统一核实的答复", nil
			}
			handled, err = f.run(t, in)
			if tc == "stale" || tc == "unrelated" {
				require.True(t, !handled || err != nil)
				require.Zero(t, f.asks.Load())
				require.Zero(t, f.replies.Load())
				return
			}
			require.NoError(t, err)
			require.True(t, handled)
			require.Contains(t, evidence, "参考设置说明")
			require.Contains(t, evidence, "source_ref")
			require.Contains(t, cited["Example"], "参考设置说明")
			if tc == "batch" {
				require.Contains(t, cited["Sample"], "第二份资料")
			}
			if tc == "batch" {
				require.Contains(t, evidence, "第二份资料")
			}
			row := inboxRow(t, f.a, in.Message.MessageID)
			require.Equal(t, "delivered", row.State)
			require.Contains(t, row.Reply, "主智能体统一核实的答复")
			require.NotContains(t, row.Reply, "参考设置说明")
			_, _ = f.run(t, in)
			require.EqualValues(t, len(parts), f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
		})
	}
}

func TestRelayLeadRebuildOnlyPreviouslyAskedClause(t *testing.T) {
	original := "Example 如何配置？Sample 如何使用？"
	part := "Example 如何配置？"
	proof := "lead:" + relayKey("plan")[:48] + ":" + relayKey(part) + ":" + strconv.Itoa(len(part))
	require.LessOrEqual(t, len(proof), 128)
	got, ok := previousLeadQuestion(original, proof)
	require.True(t, ok)
	require.Equal(t, part, got)
	for _, bad := range []string{"", "lead:" + relayKey("plan")[:48], "lead:" + relayKey("plan")[:48] + ":" + relayKey("another question")} {
		_, ok = previousLeadQuestion(original, bad)
		require.False(t, ok)
	}
	withoutMark := "甲如何配置乙如何使用"
	excerpt := "乙如何使用"
	got, ok = previousLeadQuestion(withoutMark, "lead:"+relayKey("plan")[:48]+":"+relayKey(excerpt)+":"+strconv.Itoa(len(excerpt)))
	require.True(t, ok)
	require.Equal(t, excerpt, got)
	_, ok = previousLeadQuestion("Example 如何配置？仅限本地回答", proof)
	require.False(t, ok)
}

func TestRelayLeadContinuationUsesOnlyPriorAuthorizedMember(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	for _, tc := range []struct {
		id, q, answer string
		continuing    bool
	}{
		{"42", "Example 如何配置", "参考设置说明", false},
		{"44", "还有哪些选项", "补充说明", true},
	} {
		in := f.question(t, tc.id, "alice", tc.q)
		in.Model = nil
		var cards []im.ProductCapability
		in.Discover = func(list []im.ProductCapability) { cards = list }
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.False(t, handled)
		require.Len(t, cards, 1)
		in.Discover = nil
		in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: tc.q, ContinueTopic: tc.continuing}}
		in.Assess = func(context.Context, string, string) (string, error) { return "accepted", nil }
		in.Review = func(context.Context, string) (string, error) { return tc.answer, nil }
		handled, err = f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, tc.answer)
	}
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 2, f.replies.Load())
}
