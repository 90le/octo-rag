package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// ToolDelegateAgent is the common parent-facing interface. Backends keep
// their original grants, receipts, cancellation and recovery semantics.
const ToolDelegateAgent = "delegate_agent"

type memberDelegate struct {
	BaseTool
	registry *ToolRegistry
	remote   types.Tool
	local    bool
	team     bool
}

// RegisterMemberDelegation only binds tools the current entry already owns.
func (r *ToolRegistry) RegisterMemberDelegation(remote types.Tool) {
	spawn, _ := r.GetTool("spawn_agent")
	worker, hasLocal := spawn.(*CollaborationTool)
	hasLocal = hasLocal && worker.binding != nil && worker.binding.Child == nil
	team, _ := r.GetTool("consult_team")
	if remote == nil && !hasLocal && team == nil {
		return
	}
	if _, err := r.GetTool(ToolDelegateAgent); err == nil {
		return
	}
	desc := "按任务目标发现成员并委派。action=list 查看本轮可用能力。assign 或 followup 传 assignments 数组，每项提供 ref 和 question。只有员工明确要求外部成员办理时使用 intent=request，可省略 question，服务端绑定员工原题。不得更改请求、替员工增加授权或重办。"
	if hasLocal {
		desc += "内部成员用 internal:任务名，单项启动或追问。使用已有名单中的任务名，若未限定名单可自拟。wait 等待内部进展，interrupt 以 target 中的内部任务名停止。" + strings.NewReplacer("list_agents", "delegate_agent(action=list)", "spawn_agent", "delegate_agent(action=assign)", "followup_task", "delegate_agent(action=followup)").Replace(worker.Description())
	}
	if team != nil {
		desc += "action=team 委派当前任务给绑定团队。" + team.Description()
	}
	if remote != nil {
		r.RegisterDeferredTool(remote)
		// Keep legacy calls executable for previously recorded histories.
		// A mixed turn advertises only one entry for member operations.
		if hasLocal {
			for _, name := range []string{"spawn_agent", "list_agents", "followup_task", "wait_agent", "interrupt_agent"} {
				r.deferred[name] = true
			}
		}
		if team != nil {
			r.deferred["consult_team"] = true
		}
		desc += "外部成员用本轮名片 ref，assign 返回结果后可用 followup 补问。cite 用 refs 数组明确记录最终采用的 source_ref。附件用 read_file 预览一个 ref，deliver_files 交付或 save_files 暂存，均用 refs 数组。" + remote.Description()
	}
	// Do not invite the model to wait on a team or worker which is not
	// registered in this turn.
	actions := []string{"list", "assign", "followup"}
	if team != nil {
		actions = append(actions, "team")
	}
	if hasLocal {
		actions = append(actions, "wait", "interrupt")
	}
	if remote != nil {
		actions = append(actions, "cite", "read_original", "include_original", "read_file", "deliver_files", "save_files")
	}
	enum, _ := json.Marshal(actions)
	schema := json.RawMessage(`{"type":"object","properties":{
 "action":{"type":"string","enum":` + string(enum) + `},
 "assignments":{"type":"array","minItems":1,"maxItems":3,"items":{"type":"object","properties":{"ref":{"type":"string"},"question":{"type":"string"},"continue_topic":{"type":"boolean"},"intent":{"type":"string","enum":["consult","request"]}},"required":["ref"],"additionalProperties":false}},
 "offset":{"type":"integer","minimum":0},"target":{"type":"string"},"expected_run_id":{"type":"string"},"refs":{"type":"array","items":{"type":"string"}}},"additionalProperties":false}`)
	r.RegisterTool(&memberDelegate{BaseTool: NewBaseTool(ToolDelegateAgent, desc, schema), registry: r, remote: remote, local: hasLocal, team: team != nil})
}

type memberOperation struct {
	Offset      *int   `json:"offset,omitempty"`
	Action      string `json:"action,omitempty"`
	Assignments []struct {
		Ref      string `json:"ref"`
		Question string `json:"question"`
		Intent   string `json:"intent,omitempty"`
		Continue bool   `json:"continue_topic,omitempty"`
	} `json:"assignments,omitempty"`
	Target   string   `json:"target,omitempty"`
	Expected string   `json:"expected_run_id,omitempty"`
	Refs     []string `json:"refs,omitempty"`
}

func (m *memberDelegate) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var op memberOperation
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	bad := func() (*types.ToolResult, error) {
		return MemberFailure("invalid", "none"), nil
	}
	if dec.Decode(&op) != nil || dec.Decode(new(any)) != io.EOF {
		return bad()
	}
	if op.Offset != nil && op.Action != "read_original" {
		return bad()
	}
	call := func(name string, in any) (*types.ToolResult, error) {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		result, err := m.registry.ExecuteTool(ctx, name, raw)
		if err != nil && ctx.Err() == nil {
			return MemberExecutionFailure(err), nil
		}
		if result != nil && !result.Success && result.Data["code"] == nil && result.Suspend == nil && err == nil {
			if name == "consult_team" || name == ToolConsultProduct {
				return MemberFailure("unknown", "unknown"), nil
			}
			return MemberFailure("invalid", "none"), nil
		}
		return result, err
	}
	if m.remote != nil {
		meta, ok := ToolExecFromContext(ctx)
		if !ok || meta == nil || ProductConsultationFromContext(ctx, meta.SessionID) != m.remote {
			return MemberFailure("denied", "none"), nil
		}
	}
	if (op.Action == "list" || op.Action == "team" || op.Action == "wait" || op.Action == "interrupt") && (len(op.Assignments) > 0 || len(op.Refs) > 0) {
		return bad()
	}
	switch op.Action {
	case "list":
		info := m.Description()
		if m.local {
			local, err := call("list_agents", struct{}{})
			if err != nil || local == nil || !local.Success {
				return local, err
			}
			info += "\n" + local.Output
		}
		return &types.ToolResult{Success: true, Output: info}, nil
	case "team":
		if !m.team || len(op.Assignments) > 0 {
			return bad()
		}
		return call("consult_team", struct{}{})
	case "wait", "interrupt":
		if !m.local {
			return bad()
		}
		if op.Action == "wait" {
			return call("wait_agent", struct{}{})
		}
		return call("interrupt_agent", map[string]string{"target": strings.TrimPrefix(op.Target, "internal:"), "expected_run_id": op.Expected})
	case "", "assign", "followup":
		if len(op.Assignments) == 0 || len(op.Assignments) > 3 || len(op.Refs) > 0 {
			return bad()
		}
		for i, a := range op.Assignments {
			if strings.HasPrefix(a.Ref, "internal:") {
				name := strings.TrimPrefix(a.Ref, "internal:")
				if !m.local || len(op.Assignments) != 1 || name == "" || strings.TrimSpace(a.Question) == "" || a.Intent == "request" {
					return bad()
				}
				if op.Action == "followup" || a.Continue {
					return call("followup_task", map[string]string{"target": name, "message": a.Question, "expected_run_id": op.Expected})
				}
				return call("spawn_agent", map[string]string{"task_name": name, "message": a.Question})
			}
			if op.Action == "followup" {
				op.Assignments[i].Continue = true
			}
		}
		op.Action = "assign"
	case "cite", "read_original", "include_original", "read_file", "deliver_files", "save_files":
		if len(op.Assignments) > 0 || len(op.Refs) == 0 {
			return bad()
		}
	default:
		return bad()
	}
	if m.remote == nil {
		return MemberFailure("denied", "none"), nil
	}
	if op.Target != "" || op.Expected != "" {
		return bad()
	}
	return call(ToolConsultProduct, op)
}
