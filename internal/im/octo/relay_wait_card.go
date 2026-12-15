package octo

import (
	"fmt"
	"time"
)

type relayWaitFrame struct {
	cutoff           time.Time
	completed, total int
	choices          bool
}

func (p *progressCard) ReportRelayWait(cutoff time.Time, completed, total int, choices bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if total < 1 || completed < 0 || completed >= total || !cutoff.After(time.Now()) {
		return
	}
	if n := len(p.history); n > 0 && p.history[n-1] == "answer" {
		return
	}
	p.relayWait = relayWaitFrame{cutoff, completed, total, choices}
	p.notify()
}

func (p *progressCard) applyRelayWait(data map[string]any, now time.Time) {
	p.mu.Lock()
	w := p.relayWait
	p.mu.Unlock()
	if !now.Before(w.cutoff) || (data["state"] != "reasoning" && data["state"] != "answering") {
		return
	}
	remaining := (w.cutoff.Sub(now) + time.Second - 1) / time.Second
	detail := fmt.Sprintf("已取得 %d/%d 项结果，还可等待 %d 秒（北京时间 %s 截止收答）", w.completed, w.total, remaining, w.cutoff.In(time.FixedZone("UTC+8", 8*60*60)).Format("15:04:05"))
	if w.choices {
		detail += "。发起人可引用原提问回复「继续等到收答截止」「用已有结果回答」或「停止」"
	}
	data["statusLabel"] = "等待产品助手答复"
	data["collapsedSummary"], data["progressText"] = detail, detail
}
