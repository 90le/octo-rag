package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// MemberFailure keeps the model-visible error and structured result in sync.
// dispatch describes the current attempt, not the outcome of the business
// operation. An uncertain write is never permission to retry.
func MemberFailure(code, dispatch string) *types.ToolResult {
	return memberFailure(code, dispatch, "")
}

// MemberFailureWithGuidance reports a structured member/consultation failure
// with explicit public reason and next-step guidance.
func MemberFailureWithGuidance(code, dispatch, reason, next string) *types.ToolResult {
	return memberFailureWithNext(code, dispatch, reason, next)
}

// memberValidationFailure reports a fixed public field/action validation hint
// without ever echoing untrusted caller values.
func memberValidationFailure(field, reason string) *types.ToolResult {
	if field != "" && reason != "" {
		return memberFailure("invalid", "none", field+": "+reason)
	}
	if field != "" {
		return memberFailure("invalid", "none", field)
	}
	return memberFailure("invalid", "none", reason)
}

// detail is always a fixed public hint, never an error from the provider.
func memberFailure(code, dispatch, detail string) *types.ToolResult {
	return memberFailureWithNext(code, dispatch, detail, "")
}

// MemberUnavailableFailure reports a blocked or unavailable member/capability
// using the unified sanitized unavailable_reason + fix_path slot backed by
// allowedConsultationReasons (zero target or credential leakage).
func MemberUnavailableFailure(reasonCode, fixPath string) *types.ToolResult {
	slot, ok := SanitizedUnavailableSlot(reasonCode, fixPath)
	if !ok {
		slot = UnavailableSlot{
			UnavailableReason: ReasonNoAuthorizedTargets,
			FixPath:           SanitizeConsultationFixPath(fixPath),
		}
	}
	if slot.FixPath == "" {
		slot.FixPath = "目标不在本轮可用外部名单中，未发送。用 list 核对最新名片，勿猜测引用或改投其他目标。"
	}
	data := map[string]any{
		"code":               "unavailable",
		"dispatch":           "none",
		"retryable":          false,
		"next":               slot.FixPath,
		"unavailable_reason": slot.UnavailableReason,
		"fix_path":           slot.FixPath,
	}
	raw, _ := json.Marshal(data)
	return &types.ToolResult{Error: string(raw), Data: data}
}

func memberFailureWithNext(code, dispatch, detail, nextOverride string) *types.ToolResult {
	var next string
	switch code {
	case "invalid":
		next = "检查本轮成员引用、操作和参数，修正后再调用。"
	case "invalid_ref":
		next = "目标引用编号不在本轮可用清单中，请调用 list 核对最新 ext_* 编号后重试，勿猜测或编造引用。"
	case "wrong_route":
		next = "内部和外部参数混用，未发送。用 list 核对 external_members，外部目标只传本轮 ref，不加 internal:，不填 agent_id。保留原意和办理条件，目标不明确时先询问。"
	case "unavailable":
		next = "目标不在本轮可用外部名单中，未发送。用 list 核对最新名片，勿猜测引用或改投其他目标。"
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
		next = "请先查看最新任务状态并核对原结果，不要重复提交。"
	case "closed":
		next = "本轮委派已结束，不再追加任务。"
	case "timeout":
		next = "等待超时，请核对原任务的状态，未确认结果前不要重发。"
	case "no_answer":
		next = "暂无可用外部答复，请说明未核实部分，不重复发问。"
	case "delivery_failed":
		next = "外部已确认收题，但未能取回或核实答复，请先查看任务记录，不要重复发问。"
	default:
		code = "unknown"
		dispatch = "unknown"
		next = "结果未确认，请核对原任务，不要重新执行。"
	}
	if strings.TrimSpace(nextOverride) != "" {
		next = strings.TrimSpace(nextOverride)
	}
	data := map[string]any{"code": code, "dispatch": dispatch, "retryable": dispatch == "none" && (code == "invalid" || code == "invalid_ref" || code == "busy" || code == "wrong_route"), "next": next}
	if detail != "" {
		data["reason"] = detail
	}
	if code == "unavailable" {
		data["unavailable_reason"] = ReasonNoAuthorizedTargets
		data["fix_path"] = next
	}
	raw, _ := json.Marshal(data)
	return &types.ToolResult{Error: string(raw), Data: data}
}

// MemberExecutionFailure does not reflect private errors into prompts.
func MemberExecutionFailure(err error) *types.ToolResult {
	switch {
	case errors.Is(err, collaboration.ErrModelBudget):
		return memberFailure("budget", "none", "本轮共享模型调用额度已用尽。")
	case errors.Is(err, collaboration.ErrHistoryLimit):
		return memberFailure("budget", "none", "协作历史已达上限。")
	case errors.Is(err, collaboration.ErrClosed):
		return MemberFailure("closed", "none")
	case errors.Is(err, context.DeadlineExceeded):
		return MemberFailure("timeout", "unknown")
	case errors.Is(err, context.Canceled):
		return memberFailure("closed", "unknown", "操作已取消，已提交的工作可能仍在执行。")
	case errors.Is(err, collaboration.ErrInvalidControl):
		return memberFailure("invalid", "none", "控制指令不适用于当前任务。")
	case errors.Is(err, collaboration.ErrBudgetExceeded):
		return MemberFailure("budget", "none")
	case errors.Is(err, collaboration.ErrConcurrencyBusy):
		return MemberFailure("busy", "none")
	case errors.Is(err, collaboration.ErrConflict):
		return memberFailure("duplicate", "none", "协作状态、任务标识或轮次已变更。")
	case errors.Is(err, collaboration.ErrScope):
		return MemberFailure("denied", "none")
	default:
		if err != nil {
			if known := knownMemberFailure(err.Error()); known != nil {
				return known
			}
		}
		return MemberFailure("unknown", "unknown")
	}
}

// Some legacy collaboration operations return fixed errors without a
// sentinel. Exact matches avoid reflecting identifiers, payloads or a
// wrapped database/provider error into a model prompt or tool trace.
func knownMemberFailure(message string) *types.ToolResult {
	switch message {
	case "invalid task name, request id or task (maximum 16000 bytes)":
		return memberFailure("invalid", "none", "请检查任务名、请求标识和任务内容，内容最多 16000 字节。")
	case "message is empty or too large", "invalid message":
		return memberFailure("invalid", "none", "消息不能为空或超过 16000 字节。")
	case "unknown child agent in this collaboration":
		return memberFailure("invalid", "none", "未找到目标成员，请先查看本轮任务列表。")
	case "task name already exists":
		return memberFailure("duplicate", "none", "任务名已被占用，请先查看原任务。")
	case "maximum 16 child agents per task", "maximum 8 turns per child":
		return memberFailure("budget", "none", "已达到成员数量或追问轮次上限。")
	case "collaboration input budget exhausted", "message budget exhausted":
		return memberFailure("budget", "none", "协作消息额度已用尽。")
	case "child is stopping; wait for its terminal state":
		return memberFailure("waiting", "none", "目标成员正在停止。")
	case "execution outcome is uncertain; create a new task only after checking its effects":
		return memberFailure("unknown", "unknown", "目标成员的上次执行结果未确认。")
	case "only same-workspace reasoning agents without management privileges may be delegated":
		return memberFailure("denied", "none", "仅可委派同工作区且无管理权限的推理型专家。")
	case "selected resource is outside the delegated scope or no longer available":
		return memberFailure("denied", "none", "所选资源超出委派授权范围或已不可用。")
	case "delegated template identity changed":
		return memberFailure("denied", "none", "委派专家模板身份已变更，请开启新轮次。")
	case "delegated template permissions changed; start a newly authorized turn":
		return memberFailure("denied", "none", "委派专家模板权限已变更，请开启新轮次。")
	case "only child agents can address /root":
		return memberFailure("denied", "none", "仅子任务可向主入口 /root 发送消息。")
	case "expected 1 to 16 child agents":
		return memberFailure("invalid", "none", "单批内部任务数量须在 1 到 16 之间。")
	case "IM execution scope denied":
		return MemberFailure("denied", "none")
	}
	lower := strings.ToLower(message)
	for _, needle := range []string{
		"sqlite_busy",
		"database is locked",
		"serialization failure",
		"could not serialize access",
		"deadlock detected",
		"cas contention",
	} {
		if strings.Contains(lower, needle) {
			return memberFailure("busy", "none", "存储并发繁忙，请稍后重试。")
		}
	}
	return nil
}
