package octo

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelayEvidenceJointReplay(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	f := newRelayFlow(t)
	f.firstAnswer = "依据不足，详见 <https://example.invalid/reference>，联系 desk@example.invalid。"
	f.activate(t, "Example", "expert_bot")
	in := selectCutoverLead(t, f, f.question(t, "42", "alice", "Example 如何配置"))
	in.Cite = func(string, string, string, func(context.Context) error, ...string) string {
		return "〔外引-test〕"
	}
	in.Review = func(_ context.Context, raw string) (string, error) {
		var src []struct {
			Text string
			Ref  string `json:"source_ref"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &src))
		require.Len(t, src, 1)
		require.Equal(t, f.firstAnswer, src[0].Text)
		require.Equal(t, "〔外引-test〕", src[0].Ref)
		return "参考设置说明", nil
	}
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 1, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}
