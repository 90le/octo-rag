package octo

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestRelayEvidenceJointReplay(t *testing.T) {
	f := newRelayFlow(t)
	f.firstAnswer = "依据不足"
	f.wantReply = "依据不足"
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	in := f.question(t, "42", "alice", "Example 如何配置；Sample 如何使用")
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	reply := inboxRow(t, f.a, in.Message.MessageID).Reply
	require.Contains(t, reply, "依据不足")
	require.Contains(t, reply, "第二份资料")
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

func TestRelayEvidenceLeadDecision(t *testing.T) {
	for _, tc := range []struct {
		name, body, follow string
		asks               int32
	}{
		{"no classifier", "依据不足，详见 <https://example.invalid/reference>，联系 desk@example.invalid。", "", 1},
		{"requested", "请核对旧版配置", "Example 的旧版适用范围是什么？", 2},
		{"repeated", "请核对旧版配置", "Example 如何配置？", 1},
		{"action", "请核对旧版配置", "请删除 Example 记录", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelayFlow(t)
			f.firstAnswer = tc.body
			f.activate(t, "Example", "expert_bot")
			f.wantReply = "已核实结果"
			in := f.question(t, "42", "alice", "Example 如何配置")
			in.Model = nil
			var cards []im.ProductCapability
			in.Discover = func(v []im.ProductCapability) { cards = v }
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.False(t, handled)
			require.Len(t, cards, 1)
			in.Discover = nil
			in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 如何配置"}}
			in.Cite = func(string, string, string, func(context.Context) error) string { return "〔外引-test〕" }
			offered := 0
			in.OfferFollowup = func(ctx context.Context, raw string, ask func(context.Context, string) error) error {
				offered++
				var src []struct {
					Text string
					Ref  string `json:"source_ref"`
				}
				require.NoError(t, json.Unmarshal([]byte(raw), &src))
				require.Len(t, src, 1)
				require.Equal(t, tc.body, src[0].Text)
				require.Equal(t, "〔外引-test〕", src[0].Ref)
				if tc.follow == "" {
					return nil
				}
				e := ask(ctx, tc.follow)
				if tc.asks == 1 {
					require.ErrorIs(t, e, oi.ErrRelayDenied)
					return nil
				}
				require.NoError(t, e)
				e = ask(ctx, "Example 还有其他范围吗？")
				require.ErrorIs(t, e, oi.ErrRelayDenied)
				return nil
			}
			in.Review = func(_ context.Context, body string) (string, error) {
				if tc.asks == 2 {
					require.Contains(t, body, "参考设置说明")
				}
				return f.wantReply, nil
			}
			handled, err = f.run(t, in)
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, 1, offered)
			require.Equal(t, tc.asks, f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
			_, _ = f.run(t, in)
			require.Equal(t, tc.asks, f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
			var claims []relayClaim
			require.NoError(t, f.a.db.Find(&claims).Error)
			for _, c := range claims {
				require.False(t, strings.Contains(c.Child+c.Receipt, "配置"))
			}
		})
	}
}
