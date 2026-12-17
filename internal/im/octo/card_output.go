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
	next.Staged += change.Staged
	next.Sent += change.Sent
	next.Failed += change.Failed
	next.Uncertain += change.Uncertain
	next.SaveFailed = next.SaveFailed || change.SaveFailed
	if change.Staged < 0 || change.Staged > change.Saved || change.Saved < 0 || change.Sent < 0 || change.Failed < 0 || change.Uncertain < 0 || !validOutput(next) || next == p.output {
		p.mu.Unlock()
		return
	}
	p.output = next
	p.mu.Unlock()
	p.notify()
}

func validOutput(o im.OutputProgress) bool {
	return o.Staged >= 0 && o.Staged <= o.Saved && o.Saved >= 0 && o.Saved <= 50 && o.Sent >= 0 && o.Failed >= 0 && o.Uncertain >= 0 && o.Sent <= o.Saved && o.Failed <= o.Saved && o.Uncertain <= o.Saved && o.Sent+o.Failed+o.Uncertain <= o.Saved-o.Staged
}

func readOutput(raw string) im.OutputProgress {
	var o im.OutputProgress
	if len(raw) > 0 && len(raw) < 256 && json.Unmarshal([]byte(raw), &o) == nil && validOutput(o) {
		return o
	}
	return im.OutputProgress{}
}

// Surface file issues without overriding approval, task failure or stop.
func appendOutput(data map[string]any, o im.OutputProgress, waiting bool) {
	if !validOutput(o) || (o.Saved == 0 && !o.SaveFailed) {
		return
	}
	active := data["state"] == "reasoning" || data["state"] == "answering"
	pending := o.Saved - o.Staged - o.Sent - o.Failed
	unknown := o.Uncertain
	if !active {
		unknown = pending
	}
	label := fmt.Sprintf("原件已保存 %d 份 · 平台已确认 %d 份", o.Saved, o.Sent)
	if o.Staged > 0 {
		if o.Staged == o.Saved {
			label = fmt.Sprintf("已暂存 %d 份原件 · 按要求未发送", o.Staged)
		} else {
			label += fmt.Sprintf(" · 仅暂存 %d 份", o.Staged)
		}
	}
	if o.Failed > 0 {
		label += fmt.Sprintf(" · 发送失败 %d 份", o.Failed)
	}
	if unknown > 0 {
		label += fmt.Sprintf(" · 发送待核实 %d 份", unknown)
	}
	if sending := pending - unknown; sending > 0 {
		label += fmt.Sprintf(" · 发送中 %d 份", sending)
	}
	if o.SaveFailed {
		if o.Saved == 0 {
			label = "原件保存未确认，未发送附件"
		} else {
			label += " · 部分原件保存未确认"
		}
	}

	if !waiting && (active || data["state"] == "completed") {
		original, _ := data["statusLabel"].(string)
		switch {
		case o.Failed > 0:
			data["statusLabel"], data["statusTone"] = fmt.Sprintf("%d 份文件未发出", o.Failed), "Attention"
		case o.SaveFailed:
			data["statusLabel"], data["statusTone"] = "有原件未确认保存", "Warning"
		case unknown > 0:
			data["statusLabel"], data["statusTone"] = fmt.Sprintf("%d 份文件发送待确认", unknown), "Warning"
		case pending > 0:
			data["statusLabel"], data["statusTone"] = "文件已保存，正在发送", "Accent"
		case o.Staged > 0 && o.Staged == o.Saved:
			data["statusLabel"], data["statusTone"] = "文件已暂存，未发送", "Accent"
		}
		if !active && original != "" && original != data["statusLabel"] {
			label = original + " · " + label
		}
	}
	for _, k := range []string{"progressText", "collapsedSummary", "errorMessage"} {
		if text, ok := data[k].(string); ok {
			limit := 160
			if k == "errorMessage" {
				limit = 121
			}
			summary := []rune(label + " · " + text)
			if len(summary) > limit {
				summary = append(summary[:limit-1], '…')
			}
			data[k] = string(summary)
		}
	}
}
