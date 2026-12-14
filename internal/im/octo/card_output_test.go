package octo

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func TestOutputProgressSummary(t *testing.T) {
	for _, team := range []bool{false, true} {
		card := &progressCard{message: &im.IncomingMessage{ChatType: im.ChatTypeGroup}, updates: make(chan struct{}, 1)}
		if team {
			card.team = &teamProgress{TaskID: "0123456789ab"}
		}
		initial := card.frame("task", "answering", nil, false)
		require.NotContains(t, initial["progressText"], "文件已保存")
		card.ReportOutput(im.OutputProgress{Saved: 3})
		during := card.frame("task", "answering", nil, false)
		require.Contains(t, during["progressText"], "发送中 3 份")
		card.ReportOutput(im.OutputProgress{Sent: 1, Failed: 1, Uncertain: 1})
		card.ReportOutput(im.OutputProgress{Sent: 3})
		require.Len(t, card.updates, 1)
		require.Equal(t, 1, card.output.Sent)
		raw, err := json.Marshal(card.output)
		require.NoError(t, err)
		recovered := &progressCard{output: readOutput(string(raw)), message: card.message, team: card.team}
		final := recovered.frame("task", "completed", nil, false)
		require.Equal(t, "task", final["reasoningId"])
		require.Contains(t, final["collapsedSummary"], "文件已保存 3 份 · 已发送 1 份 · 发送失败 1 份 · 发送待核实 1 份")
		require.NotContains(t, final["collapsedSummary"], "发送中")
		require.Equal(t, im.OutputProgress{}, readOutput(`{"Saved":1,"Sent":2}`))
		require.Equal(t, im.OutputProgress{}, readOutput("not json"))
	}
}
