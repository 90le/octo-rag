package tools

import (
	"encoding/json"
	"errors"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// MemberFailure keeps the model-visible error and structured result in sync.
// dispatch describes the current attempt, not the outcome of the business
// operation. An uncertain write is never permission to retry.
func MemberFailure(code, dispatch string) *types.ToolResult {
	var next string
	switch code {
	case "invalid":
		next = "检查本轮成员引用、操作和参数，修正后再调用。"
	case "denied":
		next = "当前授权不可用。不要换身份或改写请求绕过权限。"
	case "clarify":
		next = "请员工单独确认完整办理请求及全部条件，不要截句或改成咨询后重发。"
	case "budget":
		next = "任务额度已用尽，请用已取得的材料总结并说明缺口。"
	case "busy":
		next = "并发槽已满，等待当前成员完成后再提交未发出的任务。"
	case "waiting":
		next = "请求正在处理中，等待原任务，勿重复提交。"
	case "duplicate":
		next = "已登记相同请求，请使用原任务的结果，不要重复提交。"
	case "closed":
		next = "本轮委派已结束，不再追加任务。"
	case "no_answer":
		next = "暂无可用外部答复，请说明未核实部分，不重复发问。"
	default:
		code = "unknown"
		dispatch = "unknown"
		next = "结果未确认，请核对原任务，不要重新执行。"
	}
	data := map[string]any{"code": code, "dispatch": dispatch, "retryable": dispatch == "none" && (code == "invalid" || code == "busy"), "next": next}
	raw, _ := json.Marshal(data)
	return &types.ToolResult{Error: string(raw), Data: data}
}

// MemberExecutionFailure does not reflect private errors into prompts.
func MemberExecutionFailure(err error) *types.ToolResult {
	switch {
	case errors.Is(err, collaboration.ErrBudgetExceeded):
		return MemberFailure("budget", "none")
	case errors.Is(err, collaboration.ErrConcurrencyBusy):
		return MemberFailure("busy", "none")
	case errors.Is(err, collaboration.ErrConflict):
		return MemberFailure("duplicate", "none")
	case errors.Is(err, collaboration.ErrScope):
		return MemberFailure("denied", "none")
	default:
		return MemberFailure("unknown", "unknown")
	}
}
