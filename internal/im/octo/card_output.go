package octo

import (
	"encoding/json"
	"fmt"

	"github.com/Tencent/WeKnora/internal/im"
)

const outputProgressKey = "octo_output_progress"

// ReportOutput updates the existing coalesced card without creating a new one.
func (p *progressCard) ReportOutput(change im.OutputProgress) {
	p.mu.Lock()
	next := p.output
	next.Saved += change.Saved
	next.Sent += change.Sent
	next.Failed += change.Failed
	next.Uncertain += change.Uncertain
	next.SaveFailed = next.SaveFailed || change.SaveFailed
	if change.Saved < 0 || change.Sent < 0 || change.Failed < 0 || change.Uncertain < 0 || !validOutput(next) || next == p.output {
		p.mu.Unlock()
		return
	}
	p.output = next
	p.mu.Unlock()
	p.notify()
}

func validOutput(o im.OutputProgress) bool {
	return o.Saved >= 0 && o.Saved <= 50 && o.Sent >= 0 && o.Failed >= 0 && o.Uncertain >= 0 && o.Sent <= o.Saved && o.Failed <= o.Saved && o.Uncertain <= o.Saved && o.Sent+o.Failed+o.Uncertain <= o.Saved
}

func readOutput(raw string) im.OutputProgress {
	var o im.OutputProgress
	if len(raw) > 0 && len(raw) < 256 && json.Unmarshal([]byte(raw), &o) == nil && validOutput(o) {
		return o
	}
	return im.OutputProgress{}
}

func appendOutput(data map[string]any, o im.OutputProgress) {
	if o.Saved == 0 && !o.SaveFailed {
		return
	}
	label := fmt.Sprintf("文件已保存 %d 份 · 已发送 %d 份", o.Saved, o.Sent)
	if o.Failed > 0 {
		label += fmt.Sprintf(" · 发送失败 %d 份", o.Failed)
	}
	if pending := o.Saved - o.Sent - o.Failed; pending > 0 {
		if data["state"] == "reasoning" || data["state"] == "answering" {
			if sending := pending - o.Uncertain; sending > 0 {
				label += fmt.Sprintf(" · 发送中 %d 份", sending)
			}
			pending = o.Uncertain
		}
		if pending > 0 {
			label += fmt.Sprintf(" · 发送待核实 %d 份", pending)
		}
	}
	if o.SaveFailed {
		label += " · 部分原件未确认保存"
	}
	for _, k := range []string{"progressText", "collapsedSummary", "errorMessage"} {
		if text, ok := data[k].(string); ok {
			data[k] = text + " · " + label
		}
	}
}
