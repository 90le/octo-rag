package octo

import (
	"encoding/json"
	"fmt"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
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

// applyOutputToInput populates the factual file delivery section and surfaces
// file failures/uncertainties without overriding approval, stop, or task error.
func applyOutputToInput(input *format.ProgressCardInput, o im.OutputProgress, names []string, waiting bool) {
	if !validOutput(o) || (o.Saved == 0 && !o.SaveFailed) {
		return
	}
	fileNames := make([]string, len(names))
	copy(fileNames, names)
	input.Files = &format.ProgressFileSection{
		Saved:      o.Saved,
		Staged:     o.Staged,
		Sent:       o.Sent,
		Failed:     o.Failed,
		Uncertain:  o.Uncertain,
		SaveFailed: o.SaveFailed,
		Names:      fileNames,
	}

	active := input.State == "reasoning" || input.State == "answering"
	pending := o.Saved - o.Staged - o.Sent - o.Failed
	unknown := o.Uncertain
	if !active {
		unknown = pending
	}
	if waiting || input.StatusOverride == "有子任务等待审批或答复" || (!active && input.State != "completed") {
		return
	}
	switch {
	case o.Failed > 0:
		input.StatusOverride = fmt.Sprintf("%d 份文件未发出", o.Failed)
		input.ToneOverride = "Attention"
	case o.SaveFailed:
		input.StatusOverride = "有原件未确认保存"
		input.ToneOverride = "Warning"
	case unknown > 0:
		input.StatusOverride = fmt.Sprintf("%d 份文件发送待确认", unknown)
		input.ToneOverride = "Warning"
	case pending > 0:
		input.StatusOverride = "文件已保存，正在发送"
		input.ToneOverride = "Accent"
	case o.Staged > 0 && o.Staged == o.Saved:
		input.StatusOverride = "文件已暂存，未发送"
		input.ToneOverride = "Accent"
	}
}
