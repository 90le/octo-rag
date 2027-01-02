package octo

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/stretchr/testify/require"
)

func TestProgressFinalIsCollapsedAndKeepsSafeObservedSteps(t *testing.T) {
	t.Parallel()
	p := &progressCard{started: time.Now().Add(-4 * time.Second)}
	res, ok := p.renderCard(
		CardModeCompact,
		"fixture",
		"completed",
		[]string{
			"configuration",
			"configuration:done",
			"preview",
			"preview:done",
			"answer",
			"untrusted secret",
		},
		true, false, false, false, false,
		format.DefaultProgressMaxPayloadBytes, 0,
	)
	require.True(t, ok)
	require.Equal(t, "等待发起人确认", res.StatusLabel)
	require.Equal(t, "Warning", res.StatusTone)
	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)
	require.Contains(t, text, `"id":"p_details","isVisible":false`)
	for _, expected := range []string{"核对区域配置", "准备知识变更预览", "请查看确认卡", "已用时 4 秒"} {
		require.Contains(t, text, expected)
	}
	require.NotContains(t, text, "untrusted secret")
}

func TestProgressHistoryIsBoundedAndMarksOmittedSteps(t *testing.T) {
	t.Parallel()
	p := &progressCard{updates: make(chan struct{}, 1)}
	for _, stage := range []string{
		"configuration", "configuration:done", "knowledge", "knowledge:done", "documents", "documents:done",
		"source", "contacts", "issues", "answer",
	} {
		p.Report(stage)
	}
	history := p.progressHistory()
	require.Len(t, history, 6)
	require.Equal(t, "earlier", history[0])
	require.Equal(t, "answer", history[len(history)-1])
}

func TestProgressRetryCoalescesOnlyTheSameFailedInvocation(t *testing.T) {
	t.Parallel()
	p := &progressCard{updates: make(chan struct{}, 1), started: time.Now().Add(-time.Second)}
	for _, stage := range []string{
		"configuration", "configuration:done", "preview", "preview:failed", "preview:retry", "preview:done", "answer",
	} {
		p.Report(stage)
	}
	history := p.progressHistory()
	require.Equal(t, "configuration:done,preview:retried,answer", strings.Join(history, ","))
	res, ok := p.renderCard(CardModeCompact, "fixture", "completed", history, true, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	require.Contains(t, string(raw), "重试后")
	require.NotContains(t, string(raw), "步骤未成功")
	require.NotContains(t, string(raw), "正在生成回复")

	var multiple []string
	for _, stage := range []string{"knowledge", "knowledge:done", "knowledge", "knowledge:done"} {
		multiple = compactProgressStage(multiple, stage)
	}
	require.Len(t, multiple, 2)
	again := compactProgressStage([]string{"knowledge:failed"}, "knowledge")
	require.Len(t, again, 2)
	require.Equal(t, "knowledge", again[1])
}

func TestProgressUsesSafeActionsAndObservedResults(t *testing.T) {
	t.Parallel()
	for stage, label := range map[string]string{
		"sandbox":     "准备独立工作区",
		"attachment":  "读取本轮附件",
		"relay":       "等待外部助手答复",
		"shell":       "运行沙箱命令",
		"shell_async": "提交后台任务",
		"save":        "交付文件",
	} {
		history := []string{"knowledge:done", stage, "knowledge:secret", "shell:"}
		pEarly := &progressCard{started: time.Now().Add(-8 * time.Second)}
		d, ok := pEarly.renderCard(CardModeCompact, "id", "reasoning", history, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		require.Equal(t, "正在"+label, d.StatusLabel)
		raw, err := json.Marshal(d.Payload)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"id":"p_details","isVisible":false`)
		require.NotContains(t, string(raw), "secret")

		pLater := &progressCard{started: time.Now().Add(-18 * time.Second)}
		later, ok := pLater.renderCard(CardModeCompact, "id", "reasoning", history, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		require.Equal(t, d.Fingerprint, later.Fingerprint, "elapsed time must not trigger another edit")
	}
	p := &progressCard{started: time.Now().Add(-time.Second)}
	d, ok := p.renderCard(CardModeCompact, "id", "completed", []string{"shell_async:done", "answer"}, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	raw, _ := json.Marshal(d.Payload)
	require.Contains(t, string(raw), "提交后台任务")

	dFail, ok := p.renderCard(CardModeCompact, "id", "completed", []string{"sandbox:failed", "answer"}, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.Equal(t, "Warning", dFail.StatusTone)
	require.Contains(t, dFail.StatusLabel, "未成功")

	// Eager sandbox pre-flight ("sandbox:done") must NOT inflate user-facing tool count
	// or render a fake "工具执行 · 准备独立工作区" section on simple direct replies.
	dPing, ok := p.renderCard(CardModeCompact, "id", "completed", []string{"sandbox:done", "answer"}, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	pingRaw, err := json.Marshal(dPing.Payload)
	require.NoError(t, err)
	pingText := string(pingRaw)
	require.Contains(t, pingText, "✓ 已完成")
	require.NotContains(t, pingText, "1 次工具")
	require.NotContains(t, pingText, "工具执行")
	require.NotContains(t, pingText, "准备独立工作区")
	require.NotContains(t, pingText, "Action.ToggleVisibility")
}

func TestProgressParentHistoryRespectsToolPolicy(t *testing.T) {
	t.Parallel()
	p := &progressCard{team: &teamProgress{}, updates: make(chan struct{}, 1)}
	p.Report("shell")
	p.ReportToolStart("c0", "shell_exec")
	p.team.ShowTools = true
	p.Report("knowledge")
	p.ReportToolStart("c1", "search_knowledge")
	p.team.ShowTools = false
	p.Report("documents")
	p.ReportToolStart("c2", "read_document")
	p.Report("answer")
	require.Equal(t, "knowledge,answer", strings.Join(p.progressHistory(), ","))
	p.mu.Lock()
	require.Len(t, p.toolCalls, 1)
	require.Equal(t, "search_knowledge", p.toolCalls[0].toolName)
	p.mu.Unlock()
}

func TestProgressQuietReminderPreservesAlerts(t *testing.T) {
	t.Parallel()
	p := &progressCard{started: time.Now().Add(-time.Minute)}
	quiet, ok := p.renderCard(CardModeCompact, "id", "reasoning", []string{"shell"}, false, false, false, false, true, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.Contains(t, quiet.StatusLabel, "上次更新")
	require.Contains(t, quiet.Plain, "暂无新进度")
	require.Equal(t, "Warning", quiet.StatusTone)

	// Quiet reminder must never overwrite Warning/Attention/Good alerts.
	for _, tc := range []struct {
		state string
		tone  string
	}{
		{"completed", "Good"},
		{"error", "Attention"},
	} {
		res, ok := p.renderCard(CardModeCompact, "id", tc.state, []string{"shell"}, false, false, false, false, true, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		require.Equal(t, tc.tone, res.StatusTone)
		require.NotContains(t, res.StatusLabel, "上次更新")
	}
}

func TestProgressCancellationPreservesQueuedDeliveryResult(t *testing.T) {
	t.Parallel()
	for _, result := range []im.ProcessingResult{im.ProcessingCompleted, im.ProcessingStopped, im.ProcessingFailed} {
		p := &progressCard{finish: make(chan im.ProcessingResult, 1)}
		p.Finish(result)
		require.Equal(t, progressResultState(result), p.resultAfterCancellation())
	}
	p := &progressCard{finish: make(chan im.ProcessingResult, 1)}
	require.Equal(t, "error", p.resultAfterCancellation())
}
