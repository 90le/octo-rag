package octo

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func TestOutputProgressSummary(t *testing.T) {
	t.Parallel()
	for _, team := range []bool{false, true} {
		card := &progressCard{message: &im.IncomingMessage{ChatType: im.ChatTypeGroup}, updates: make(chan struct{}, 1)}
		if team {
			card.team = &teamProgress{TaskID: "0123456789ab"}
		}
		initial := card.frame("task", "answering", nil, false)
		require.NotContains(t, initial["progressText"], "原件已保存")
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
		require.Contains(t, final["collapsedSummary"], "原件已保存 3 份 · 平台已确认 1 份 · 发送失败 1 份 · 发送待核实 1 份")
		require.Equal(t, "1 份文件未发出", final["statusLabel"])
		require.NotContains(t, final["collapsedSummary"], "发送中")
		require.Equal(t, im.OutputProgress{}, readOutput(`{"Saved":1,"Sent":2}`))
		require.Equal(t, im.OutputProgress{}, readOutput("not json"))
	}
}

func TestOutputStatusPriority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state   string
		waiting bool
		o       im.OutputProgress
		want    string
	}{
		{"answering", false, im.OutputProgress{Saved: 1}, "文件已保存，正在发送"},
		{"completed", false, im.OutputProgress{Saved: 2, Sent: 1}, "1 份文件发送待确认"},
		{"answering", false, im.OutputProgress{Saved: 2, Uncertain: 1}, "1 份文件发送待确认"},
		{"completed", false, im.OutputProgress{SaveFailed: true}, "有原件未确认保存"},
		{"completed", false, im.OutputProgress{Saved: 2, Sent: 2}, "原状态"},
		{"completed", true, im.OutputProgress{Saved: 1, Failed: 1}, "原状态"},
		{"stopped", false, im.OutputProgress{Saved: 1}, "原状态"},
		{"error", false, im.OutputProgress{Saved: 1}, "原状态"},
	} {
		data := map[string]any{"state": tc.state, "statusLabel": "原状态", "collapsedSummary": strings.Repeat("文", 160), "errorMessage": strings.Repeat("文", 121)}
		appendOutput(data, tc.o, tc.waiting)
		require.Equal(t, tc.want, data["statusLabel"])
		require.Len(t, []rune(data["collapsedSummary"].(string)), 160)
		require.Len(t, []rune(data["errorMessage"].(string)), 121)
		require.NotContains(t, data["collapsedSummary"], "已收到")
	}
}

func TestOutputStagedIsNotPendingDelivery(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"reasoning", "answering", "completed"} {
		data := map[string]any{"state": state, "statusLabel": "原状态", "collapsedSummary": "进度"}
		appendOutput(data, readOutput(`{"Saved":3,"Staged":3}`), false)
		require.Equal(t, "文件已暂存，未发送", data["statusLabel"])
		require.Contains(t, data["collapsedSummary"], "已暂存 3 份原件")
		require.NotContains(t, data["collapsedSummary"], "发送中")
		require.NotContains(t, data["collapsedSummary"], "发送待核实")
	}
	for _, raw := range []string{`{"Saved":1,"Staged":-1}`, `{"Saved":1,"Staged":2}`, `{"Saved":1,"Staged":1,"Sent":1}`} {
		require.Equal(t, im.OutputProgress{}, readOutput(raw))
	}
	data := map[string]any{"state": "completed", "collapsedSummary": "进度"}
	appendOutput(data, im.OutputProgress{Saved: 3, Staged: 1, Sent: 1}, false)
	require.Equal(t, "1 份文件发送待确认", data["statusLabel"])
}
