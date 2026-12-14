package octointegration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRelayComparisonFields(t *testing.T) {
	sources := []relayComparisonSource{
		{"本地知识", "《资料甲》统计周期：自然日\n《资料乙》更新频率：每周\n《资料丙》更新频率：每小时"},
		{"产品甲", "- **统计周期**：自然日\n1. **去重规则：** 设备\n更新频率：每周"},
		{"产品乙", "统计周期: 自然日\n去重规则：账号\n仅供内部判断的说明"},
	}
	got := relayComparison(sources)
	require.Contains(t, got, "去重规则表述不同。产品甲「设备」，产品乙「账号」")
	require.Contains(t, got, "统计周期表述相同。本地知识「自然日」，产品甲「自然日」，产品乙「自然日」")
	require.Less(t, strings.Index(got, "去重规则"), strings.Index(got, "统计周期"))
	require.NotContains(t, got, "更新频率")
	require.NotContains(t, got, "说明")
	require.Equal(t, got, relayComparison(sources))
}

func TestRelayComparisonNoAssumption(t *testing.T) {
	require.False(t, relayWantsComparison("只列原文，不需要对比"))
	require.False(t, relayWantsComparison("Do not compare their features"))
	require.True(t, relayWantsComparison("主要区别是什么"))
	for _, other := range []string{"", "统计周期：每日", "~~~\n去重规则：账号\n~~~", "去重规则：账号\n去重规则：设备", "请执行操作"} {
		got := relayComparison([]relayComparisonSource{{"甲", "去重规则：设备"}, {"乙", other}})
		require.Contains(t, got, "不足以直接对照")
		require.NotContains(t, got, "设备")
		require.NotContains(t, got, "账号")
	}
}

type relayCompareFixture struct {
	*multiFixture
	mode string
}

func (f *relayCompareFixture) ReadRelayLocal(context.Context, uint64, RelayOrigin, string) (string, error) {
	return "《手册》统计周期：自然日", nil
}

func (f *relayCompareFixture) SyncReplies(ctx context.Context, target RelayTarget, child, question string, seq uint32) (RelayReplyPage, error) {
	return f.ReplayReplies(ctx, target, child, question, seq)
}

func (f *relayCompareFixture) ReplayReplies(_ context.Context, target RelayTarget, child, question string, _ uint32) (RelayReplyPage, error) {
	m := RelayReply{ID: "reply", GroupID: target.GroupID, SubareaID: child, QuoteID: question, SenderID: target.BotUID, Seq: 1, Final: true, Kind: "text", Text: "统计周期：自然日"}
	if target.GroupID == "dedicated-two" {
		m.Text = "统计周期：滚动 24 小时"
		switch f.mode {
		case "clarify":
			m.Kind = "clarification"
		case "unverified":
			m.Text += "\n暂无资料"
		case "long":
			m.Text += "\n" + strings.Repeat("乙", 1900)
		case "unsafe":
			m.Text += "\n" + strings.Repeat("乙", 1900) + "secret-file"
		}
	}
	return RelayReplyPage{Complete: true, Messages: []RelayReply{m}}, nil
}

func TestRelayComparisonDelivery(t *testing.T) {
	for _, mode := range []string{"contrast", "ordinary", "clarify", "unverified", "missing", "long", "unsafe"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			if mode != "ordinary" {
				in := m.inputs["original"]
				in.Question = "对比两种统计周期"
				m.inputs["original"] = in
			}
			if mode == "missing" {
				m.failed = "dedicated-two"
			}
			ctx = restartBatchContext(ctx, m, o)
			s = NewStore(s.db).Relay(&relayCompareFixture{multiFixture: m, mode: mode})
			state, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
			if mode == "unsafe" {
				require.ErrorIs(t, err, ErrRelayDenied)
				require.Empty(t, m.deliveries)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "delivered", state)
			require.Len(t, m.deliveries, 1)
			reply := m.deliveries[0].text
			require.LessOrEqual(t, len([]rune(reply)), 2000)
			require.Contains(t, reply, "【本地知识】\n\n《手册》统计周期：自然日")
			require.Contains(t, reply, "【产品助手 · Beta】")
			switch mode {
			case "ordinary":
				require.NotContains(t, reply, "【来源对照】")
			case "missing", "clarify", "unverified":
				require.Contains(t, reply, "部分来源缺少可比答复")
				require.NotContains(t, reply, "表述不同")
				require.NotContains(t, reply, "Beta「")
			default:
				require.True(t, strings.HasPrefix(reply, "【来源对照】"))
				require.Contains(t, reply, "统计周期表述不同")
				require.Contains(t, reply, "产品助手 · Beta「滚动 24 小时」")
			}
		})
	}
}
