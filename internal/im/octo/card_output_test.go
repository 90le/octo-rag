package octo

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/stretchr/testify/require"
)

func TestOutputProgressSummary(t *testing.T) {
	t.Parallel()
	for _, team := range []bool{false, true} {
		card := &progressCard{message: &im.IncomingMessage{ChatType: im.ChatTypeGroup}, updates: make(chan struct{}, 1)}
		if team {
			card.team = &teamProgress{TaskID: "0123456789ab"}
		}
		initial, ok := card.renderCard(CardModeCompact, "task", "answering", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		initRaw, _ := json.Marshal(initial.Payload)
		require.NotContains(t, string(initRaw), "原件已保存")

		card.ReportOutput(im.OutputProgress{Saved: 3})
		card.ReportDeliveredFile("/workspace/output/report.pdf")
		during, ok := card.renderCard(CardModeCompact, "task", "answering", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		duringRaw, _ := json.Marshal(during.Payload)
		require.Contains(t, string(duringRaw), "发送中 3 份")
		require.Contains(t, string(duringRaw), "report.pdf")
		require.NotContains(t, string(duringRaw), "/workspace/output/")

		card.ReportOutput(im.OutputProgress{Sent: 1, Failed: 1, Uncertain: 1})
		card.ReportOutput(im.OutputProgress{Sent: 3})
		require.Len(t, card.updates, 1)
		require.Equal(t, 1, card.output.Sent)
		raw, err := json.Marshal(card.output)
		require.NoError(t, err)
		recovered := &progressCard{output: readOutput(string(raw)), message: card.message, team: card.team}
		final, ok := recovered.renderCard(CardModeCompact, "task", "completed", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		finalRaw, _ := json.Marshal(final.Payload)
		require.Contains(t, string(finalRaw), "原件已保存 3 份 · 平台已确认 1 份 · 发送失败 1 份 · 发送待核实 1 份")
		require.Equal(t, "1 份文件未发出", final.StatusLabel)
		require.NotContains(t, string(finalRaw), "发送中")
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
		input := format.ProgressCardInput{State: tc.state, StatusOverride: "原状态"}
		applyOutputToInput(&input, tc.o, nil, tc.waiting)
		require.Equal(t, tc.want, input.StatusOverride)
	}
}

func TestOutputStagedIsNotPendingDelivery(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"reasoning", "answering", "completed"} {
		input := format.ProgressCardInput{Mode: CardModeCompact, State: state, StatusOverride: "原状态"}
		applyOutputToInput(&input, readOutput(`{"Saved":3,"Staged":3}`), nil, false)
		res := format.RenderProgressCard(input)
		raw, _ := json.Marshal(res.Payload)
		require.Equal(t, "文件已暂存，未发送", res.StatusLabel)
		require.Contains(t, string(raw), "已暂存 3 份原件")
		require.NotContains(t, string(raw), "发送中")
		require.NotContains(t, string(raw), "发送待核实")
	}
	for _, raw := range []string{`{"Saved":1,"Staged":-1}`, `{"Saved":1,"Staged":2}`, `{"Saved":1,"Staged":1,"Sent":1}`} {
		require.Equal(t, im.OutputProgress{}, readOutput(raw))
	}
	input := format.ProgressCardInput{State: "completed"}
	applyOutputToInput(&input, im.OutputProgress{Saved: 3, Staged: 1, Sent: 1}, nil, false)
	require.Equal(t, "1 份文件发送待确认", input.StatusOverride)
}
