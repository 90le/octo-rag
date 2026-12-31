package octo

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
)

func TestProgressFinalIsCollapsedAndKeepsSafeObservedSteps(t *testing.T) {
	t.Parallel()
	data := progressData(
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
		true,
		4*time.Second,
	)
	if data["traceExpanded"] != false || data["traceCollapsed"] != true || data["statusLabel"] != "等待发起人确认" || data["statusTone"] != "Warning" {
		t.Fatalf("wrong terminal state: %#v", data)
	}
	raw, _ := json.Marshal(data)
	for _, expected := range []string{"核对当前区域配置", "准备知识变更预览", "请查看确认卡", "用时 4 秒"} {
		if !strings.Contains(string(raw), expected) {
			t.Fatalf("missing real progress %q", expected)
		}
	}
	if strings.Contains(string(raw), "untrusted secret") {
		t.Fatal("unrecognized data leaked into progress card")
	}
	if len(data["phases"].([]any)) != 3 {
		t.Fatal("steps were repeated or unrecognized data was displayed")
	}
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
	if len(history) != 6 || history[0] != "earlier" || history[len(history)-1] != "answer" {
		t.Fatalf("unbounded or misleading history: %v", history)
	}
}

func TestProgressRetryCoalescesOnlyTheSameFailedInvocation(t *testing.T) {
	t.Parallel()
	p := &progressCard{updates: make(chan struct{}, 1)}
	for _, stage := range []string{
		"configuration", "configuration:done", "preview", "preview:failed", "preview:retry", "preview:done", "answer",
	} {
		p.Report(stage)
	}
	history := p.progressHistory()
	if got := strings.Join(history, ","); got != "configuration:done,preview:retried,answer" {
		t.Fatalf("retry was not summarized: %s", got)
	}
	raw, _ := json.Marshal(progressData("fixture", "completed", history, true, time.Second))
	if !strings.Contains(string(raw), "重试后") || strings.Contains(string(raw), "步骤未成功") ||
		strings.Contains(string(raw), "正在整理答复") {
		t.Fatalf("successful retry has a misleading display: %s", raw)
	}
	var multiple []string
	for _, stage := range []string{"knowledge", "knowledge:done", "knowledge", "knowledge:done"} {
		multiple = compactProgressStage(multiple, stage)
	}
	if len(multiple) != 2 {
		t.Fatalf("distinct successful calls were merged: %v", multiple)
	}
	again := compactProgressStage([]string{"knowledge:failed"}, "knowledge")
	if len(again) != 2 || again[1] != "knowledge" {
		t.Fatalf("a new call was mistaken for a retry: %v", again)
	}
}

func TestProgressUsesSafeActionsAndObservedResults(t *testing.T) {
	t.Parallel()
	for stage, label := range map[string]string{
		"sandbox": "准备独立工作区", "attachment": "读取本轮附件", "relay": "等待产品助手答复",
		"shell": "在工作区执行任务", "shell_async": "提交后台任务", "save": "保存文件原件",
	} {
		history := []string{"knowledge:done", stage, "knowledge:secret", "shell:"}
		d := progressData("id", "reasoning", history, false, 8*time.Second)
		if d["traceCollapsed"] != true || d["statusLabel"] != "正在"+label ||
			!strings.Contains(d["collapsedSummary"].(string), "已检索当前可用的知识库") {
			t.Fatalf("wrong status for %s: %v", stage, d)
		}
		later := progressData("id", "reasoning", history, false, 18*time.Second)
		if progressFrameKey(d) != progressFrameKey(later) {
			t.Fatal("elapsed time triggered another edit")
		}
	}
	d := progressData("id", "completed", []string{"shell_async:done", "answer"}, false, time.Second)
	if !strings.Contains(d["collapsedSummary"].(string), "后台任务已提交") {
		t.Fatalf("background submission lost: %v", d)
	}
	d = progressData("id", "completed", []string{"sandbox:failed", "answer"}, false, time.Second)
	if d["statusTone"] != "Warning" || !strings.Contains(d["collapsedSummary"].(string), "未成功") {
		t.Fatalf("reply masked a failure: %v", d)
	}
}

func TestProgressParentHistoryRespectsToolPolicy(t *testing.T) {
	t.Parallel()
	p := &progressCard{team: &teamProgress{}, updates: make(chan struct{}, 1)}
	p.Report("shell")
	p.team.ShowTools = true
	p.Report("knowledge")
	p.team.ShowTools = false
	p.Report("documents")
	p.Report("answer")
	if got := strings.Join(p.progressHistory(), ","); got != "knowledge,answer" {
		t.Fatalf("wrong parent stages: %s", got)
	}
}

func TestProgressQuietReminderPreservesAlerts(t *testing.T) {
	t.Parallel()
	data := progressData("id", "reasoning", []string{"shell"}, false, time.Minute)
	if markProgressQuiet(data, 44*time.Second) || !markProgressQuiet(data, 45*time.Second) ||
		!strings.Contains(data["collapsedSummary"].(string), "暂无新进度") ||
		!strings.Contains(data["statusLabel"].(string), "上次更新") {
		t.Fatal("unchanged stage must be described as a previous observation")
	}
	for _, tone := range []string{"Warning", "Attention", "Good"} {
		data["statusTone"] = tone
		if markProgressQuiet(data, time.Minute) {
			t.Fatalf("overwrote %s", tone)
		}
	}
}

func TestProgressCancellationPreservesQueuedDeliveryResult(t *testing.T) {
	t.Parallel()
	for _, result := range []im.ProcessingResult{im.ProcessingCompleted, im.ProcessingStopped, im.ProcessingFailed} {
		p := &progressCard{finish: make(chan im.ProcessingResult, 1)}
		p.Finish(result)
		if got, want := p.resultAfterCancellation(), progressResultState(result); got != want {
			t.Fatalf("queued result %q became %q, want %q", result, got, want)
		}
	}
	p := &progressCard{finish: make(chan im.ProcessingResult, 1)}
	if got := p.resultAfterCancellation(); got != "error" {
		t.Fatalf("cancellation without a result became %q", got)
	}
}
