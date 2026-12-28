package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	relayWaitProgressKey = "octo_progress_relay"
	progressCreateKey    = "octo_progress_creation"
)

// Reserve before contacting the platform. A lost acknowledgement may leave
// the task without an editable card, never with a second creation attempt.
func (p *progressCard) reserveProgressCard(ctx context.Context) bool {
	for range 4 {
		var row Inbox
		var source im.IncomingMessage
		if p.adapter.inboxQuery(ctx, p.message.MessageID).Take(&row).Error != nil ||
			row.State != "processing" || json.Unmarshal([]byte(row.Input), &source) != nil ||
			source.MessageID != p.message.MessageID || !p.adapter.sameTeamConversation(&source, p.message) ||
			source.Extra[progressCreateKey] != "" || source.Extra["octo_progress_message_id"] != "" ||
			source.Extra["octo_progress_closed"] == "true" || len(p.finish) != 0 {
			return false
		}
		if source.Extra == nil {
			source.Extra = make(map[string]string)
		}
		source.Extra[progressCreateKey] = "reserved"
		raw, err := json.Marshal(source)
		if err != nil {
			return false
		}
		ok, err := p.adapter.updateInboxSnapshot(ctx, row.MessageID, row, map[string]any{"input": string(raw)})
		if err != nil {
			return false
		}
		if ok {
			return ctx.Err() == nil && len(p.finish) == 0
		}
	}
	return false
}

func waitStage(phase string) int {
	switch phase {
	case "remind":
		return 1
	case "choose":
		return 2
	case "continue":
		return 3
	case "summarize":
		return 4
	case "partial", "stop", "unknown":
		return 5
	}
	return 0
}

func validProductWait(v im.ProductWaitProgress) bool {
	return waitStage(v.Phase) > 0 && !v.CollectBy.IsZero() && v.Total > 0 && v.Total <= types.MaxExternalMaxBatch &&
		v.Received >= 0 && v.Received <= v.Total
}

func readProductWait(raw string) im.ProductWaitProgress {
	var view im.ProductWaitProgress
	if len(raw) > 0 && len(raw) < 512 && json.Unmarshal([]byte(raw), &view) == nil && validProductWait(view) {
		return view
	}
	return im.ProductWaitProgress{}
}

func (p *progressCard) ReportProductWait(next im.ProductWaitProgress) {
	if !validProductWait(next) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	next.Direct = p.message != nil && p.message.ChatType == im.ChatTypeDirect
	if prev := p.product; prev == next || waitStage(prev.Phase) == 5 ||
		waitStage(next.Phase) < waitStage(prev.Phase) || next.Received < prev.Received ||
		(prev.Total > 0 && (next.Total != prev.Total || next.CollectBy.After(prev.CollectBy))) {
		return
	}
	p.product = next
	p.notify()
}

// Only fixed role names and counts appear here. Never serialize targets,
// snippets or a token. Leave the existing approval and file summaries intact.
func appendProductWait(data map[string]any, v im.ProductWaitProgress, pending bool) {
	if !validProductWait(v) || pending || data["statusLabel"] == "有子任务等待审批或答复" {
		return
	}
	heading, detail := "", ""
	tone := "Accent"
	active := data["state"] == "reasoning" || data["state"] == "answering"
	switch {
	case data["state"] == "stopped" || v.Phase == "stop":
		heading, detail, tone = "已停止等待", "对方执行状态未知，请先核对原请求。", "Warning"
	case data["state"] == "error" && v.Phase == "unknown":
		heading, detail, tone = "投递待确认", "尚未核实原答复是否送达，请勿重复提交。", "Warning"
		data["errorTitle"], data["errorMessage"] = heading, detail
	case data["state"] == "completed":
		heading, detail, tone = "已回复", "请查看原提问下的答复。", "Good"
		if v.Phase == "partial" || v.Received < v.Total {
			heading, detail, tone = "已部分回复", "部分产品结果未能核实，请查看原提问下的答复。", "Warning"
		}
	case !active:
		return
	case v.Phase == "summarize" || v.Phase == "partial" || v.Received == v.Total:
		heading, detail = "正在汇总", fmt.Sprintf("已收到 %d/%d 路结果，正在核对原提问。", v.Received, v.Total)
	case v.Phase == "unknown":
		heading, detail, tone = "投递待确认", "正在核实原答复的送达状态。", "Warning"
	default:
		heading = "正在等待产品助手"
		detail = fmt.Sprintf("已收到 %d/%d 路结果 · 收答截止 %s", v.Received, v.Total, v.CollectBy.In(time.Local).Format("15:04:05 UTC-07:00"))
		switch v.Phase {
		case "continue":
			detail += " · 继续等待原请求"
		case "choose":
			tone = "Warning"
			if v.Direct {
				detail += " · 请引用原提问，回复「继续」「先答」或「停止」"
			} else {
				detail += " · 发起人可引用原提问，@我回复「继续」「先答」或「停止」"
			}
		}
	}
	data["statusLabel"], data["statusTone"], data["collapsedSummary"] = heading, tone, detail
	if active {
		data["progressText"] = detail
	}
}
