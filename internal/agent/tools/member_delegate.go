package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// ToolDelegateAgent is the common parent-facing interface. Backends keep
// their original grants, receipts, cancellation and recovery semantics.
const ToolDelegateAgent = "delegate_agent"

// ExternalMember exposes only the public card and a turn-scoped reference.
type ExternalMember struct {
	Ref            string   `json:"ref"`
	Name           string   `json:"name"`
	Responsibility string   `json:"responsibility"`
	Aliases        []string `json:"aliases,omitempty"`
}

type externalDirectory interface {
	ExternalMembers() []ExternalMember
}

func (m *memberDelegate) directory() []ExternalMember {
	if d, ok := m.remote.(externalDirectory); ok {
		return d.ExternalMembers()
	}
	return nil
}

type memberDelegate struct {
	BaseTool
	registry    *ToolRegistry
	remote      types.Tool
	local       bool
	team        bool
	fixedRoster bool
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
	// Child registries have only an upward mailbox. They never acquire a
	// delegation surface, even if a caller also supplied a remote capability.
	if mailbox, ok := r.tools["send_message"].(*CollaborationTool); ok && mailbox.binding != nil && mailbox.binding.Child != nil {
		return
	}
	m := &memberDelegate{registry: r, remote: remote, local: hasLocal, team: team != nil, fixedRoster: hasLocal && len(worker.roster) > 0}
	desc := "按目标委派。list 查看本轮能力和任务状态。"
	if hasLocal {
		desc += "内部任务每次一项，assign 启动，followup 追问。assignments 填 internal:任务名 和完整 question，成员不继承对话或附件。wait 等待更新，send_message 向 target 发送 message 而不启动新轮，interrupt 请求停止。expected_run_id 可防止操作过期。"
		if m.fixedRoster {
			roles := make([]map[string]string, 0, len(worker.roster))
			for name, member := range worker.roster {
				roles = append(roles, map[string]string{"ref": "internal:" + name, "role": member.Role})
			}
			sort.Slice(roles, func(i, j int) bool { return roles[i]["ref"] < roles[j]["ref"] })
			raw, _ := json.Marshal(roles)
			desc += "仅可使用以下名单，职责仅供参考。" + string(raw)
		} else {
			desc += "新任务名用小写字母开头，限小写字母、数字和下划线，最长 48 位。可用 agent_id 选择本工作区模板，省略时继承当前执行范围。"
		}
	}
	if team != nil {
		desc += "team 委派给绑定团队。" + team.Description()
	}
	if remote != nil {
		r.RegisterDeferredTool(remote)
		// Old names still execute for recorded histories. A mixed turn offers
		// a single model-facing entry, including the local mailbox.
		if hasLocal {
			for _, name := range CollaborationToolNames {
				r.deferred[name] = true
			}
		}
		if team != nil {
			r.deferred["consult_team"] = true
		}
		desc += "外部任务使用名片 ref，list 的 external_members 是本轮外部名单，members 仅为内部任务。即使 members 为空，也按 external_members 选择。外部 ref 原样填入 assignments[].ref，禁止加 internal: 前缀或填写 agent_id。" +
			"assign 或 followup 传 assignments，追问仅一项，不与内部任务混发。办理仅按员工明确授权的原题使用 intent=request，可省略 question。附件用 read_file 预览单个引用，用 deliver_files 交付或 save_files 暂存，均传 refs。" + remote.Description()
	}
	m.BaseTool = NewBaseTool(ToolDelegateAgent, desc, m.schema())
	r.RegisterTool(m)
}

func (m *memberDelegate) schema() json.RawMessage {
	actions := []string{"list"}
	props := map[string]any{}
	if m.team {
		actions = append(actions, "team")
	}
	if m.local || m.remote != nil {
		actions = append(actions, "assign", "followup")
		fields := map[string]any{
			"ref":            map[string]any{"type": "string", "minLength": 1},
			"question":       map[string]any{"type": "string"},
			"continue_topic": map[string]any{"type": "boolean"},
		}
		required := []string{"ref"}
		limit := 1
		if m.remote != nil {
			limit = 3
			fields["ref"] = map[string]any{"type": "string", "minLength": 1, "description": "外部只填本轮 external_members 的 ref，内部才用 internal:任务名。"}
			fields["intent"] = map[string]any{"type": "string", "enum": []string{"consult", "request"}}
		} else {
			required = append(required, "question")
			fields["ref"] = map[string]any{"type": "string", "pattern": "^internal:.+"}
		}
		if m.local && !m.fixedRoster {
			fields["agent_id"] = map[string]any{"type": "string", "maxLength": 64, "description": "仅可在启动单个内部任务时指定。"}
		}
		if m.local {
			fields["step_id"] = map[string]any{
				"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$",
				"description": "可选稳定逻辑步骤 ID。跨轮次重复派发沿用同一 ID；同 ID 不同职责、输入或范围会冲突。",
			}
			fields["depends_on"] = map[string]any{
				"type": "array", "maxItems": 32, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 512},
				"description": "必要前置步骤 ID 或任务名。所有输入成功后才启动，并以受控不可信证据注入精确结论、运行 ID 和指纹；失败、取消、超时或替换时不启动。",
			}
			fields["review_of"] = map[string]any{
				"type": "array", "maxItems": 32, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 512},
				"description": "独立复核所需的输入步骤。齐备后注入精确前置结论；复核与负责人汇总分开，旧输入上的复核不能进入新稿。",
			}
		}
		batch := map[string]any{
			"type": "array", "minItems": 1, "maxItems": limit,
			"items": map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false},
		}
		if m.remote != nil {
			// Only first-time external consultations can be batched.
			if !m.local {
				fields["ref"] = map[string]any{"type": "string", "minLength": 1, "not": map[string]any{"pattern": "^internal:"}, "description": "只填本轮 external_members 的 ref。"}
			}
			batch["oneOf"] = json.RawMessage(`[
 {"maxItems":1,"items":{"anyOf":[
 {"properties":{"ref":{"pattern":"^internal:.+"}},"required":["question"]},
 {"properties":{"ref":{"not":{"pattern":"^internal:"}}},"not":{"required":["agent_id"]}}
 ]}},
 {"minItems":2,"items":{
				"properties":{"ref":{"not":{"pattern":"^internal:"}},"continue_topic":{"enum":[false]},"intent":{"enum":["consult"]}},
				"not":{"required":["agent_id"]}}}]`)
		}
		props["assignments"] = batch
	}
	if m.local {
		actions = append(actions, "wait", "send_message", "interrupt")
		for _, name := range []string{"target", "message", "expected_run_id"} {
			props[name] = map[string]any{"type": "string"}
		}
		props["timeout_ms"] = map[string]any{"type": "integer", "minimum": 1000, "maximum": 60000, "default": 30000}
	}
	if m.remote != nil {
		actions = append(actions, "cite", "read_original", "include_original", "read_file", "deliver_files", "save_files")
		props["offset"] = map[string]any{"type": "integer", "minimum": 0}
		props["refs"] = map[string]any{"type": "array", "minItems": 1, "maxItems": 32, "items": map[string]any{"type": "string"}}
	}
	props["action"] = map[string]any{"type": "string", "enum": actions}
	raw, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "additionalProperties": false})
	return raw
}

type memberOperation struct {
	Offset      *int   `json:"offset,omitempty"`
	Action      string `json:"action,omitempty"`
	Assignments []struct {
		Ref       string   `json:"ref"`
		AgentID   string   `json:"agent_id,omitempty"`
		Question  string   `json:"question"`
		Intent    string   `json:"intent,omitempty"`
		Continue  bool     `json:"continue_topic,omitempty"`
		StepID    string   `json:"step_id,omitempty"`
		DependsOn []string `json:"depends_on,omitempty"`
		ReviewOf  []string `json:"review_of,omitempty"`
	} `json:"assignments,omitempty"`
	Target   string   `json:"target,omitempty"`
	Message  string   `json:"message,omitempty"`
	Timeout  *int     `json:"timeout_ms,omitempty"`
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
	if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
		return MemberFailure("denied", "none"), nil
	}
	if op.Timeout != nil && op.Action != "wait" || op.Message != "" && op.Action != "send_message" ||
		op.Target != "" && op.Action != "send_message" && op.Action != "interrupt" ||
		op.Offset != nil && (op.Action != "read_original" || *op.Offset < 0) {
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
			// A legacy tool may return a plain error instead of a typed
			// cause. Expose only documented, non-sensitive diagnostics.
			if known := knownMemberFailure(result.Error); known != nil {
				return known, nil
			}
			return MemberFailure("unknown", "unknown"), nil
		}
		return result, err
	}
	if m.remote != nil {
		meta, ok := ToolExecFromContext(ctx)
		if !ok || meta == nil || ProductConsultationFromContext(ctx, meta.SessionID) != m.remote || m.registry.tools[ToolConsultProduct] != m.remote {
			return MemberFailure("denied", "none"), nil
		}
	}
	switch op.Action {
	case "list", "team", "wait", "interrupt", "send_message":
		if len(op.Assignments) > 0 || len(op.Refs) > 0 {
			return bad()
		}
	}
	switch op.Action {
	case "list":
		if op.Expected != "" {
			return bad()
		}
		// Preserve the legacy live internal list. External cards are separate
		// so an empty internal list never implies an empty external directory.
		info := map[string]any{"internal": m.local, "external": m.remote != nil, "team": m.team}
		if m.local {
			local, err := call("list_agents", struct{}{})
			if err != nil || local == nil || !local.Success {
				return local, err
			}
			info["members"] = json.RawMessage(local.Output)
		}
		if cards := m.directory(); cards != nil {
			info["external_members"] = cards
			info["usage"] = "members 仅显示内部任务。外部咨询用 action=assign，assignments 每项只填本轮 ref、question 和 intent=consult。不得把 ref 当作 agent_id。"
		}
		raw, err := json.Marshal(info)
		if err != nil {
			return MemberFailure("unknown", "unknown"), nil
		}
		return &types.ToolResult{Success: true, Output: string(raw)}, nil
	case "team":
		if !m.team || op.Expected != "" {
			return bad()
		}
		return call("consult_team", struct{}{})
	case "wait":
		if !m.local || !IsDelegateWait(args) {
			return bad()
		}
		return call("wait_agent", struct {
			Timeout *int `json:"timeout_ms,omitempty"`
		}{op.Timeout})
	case "interrupt", "send_message":
		name := strings.TrimPrefix(op.Target, "internal:")
		if !m.local || strings.TrimSpace(name) == "" || name == "/root" {
			return bad()
		}
		input := map[string]string{"target": name, "expected_run_id": op.Expected}
		if op.Action == "send_message" {
			if strings.TrimSpace(op.Message) == "" {
				return bad()
			}
			input["message"] = op.Message
			return call("send_message", input)
		}
		return call("interrupt_agent", input)
	case "", "assign", "followup":
		if len(op.Assignments) == 0 || len(op.Assignments) > 3 || len(op.Refs) > 0 ||
			(op.Action == "followup" && len(op.Assignments) != 1) {
			return bad()
		}
		cards := m.directory()
		for i, a := range op.Assignments {
			name, internal := strings.CutPrefix(a.Ref, "internal:")
			if cards != nil && !internal && a.AgentID != "" {
				return MemberFailure("wrong_route", "none"), nil
			}
			if internal {
				for _, card := range cards {
					if a.AgentID == card.Ref || name == card.Ref {
						return MemberFailure("wrong_route", "none"), nil
					}
				}
				if !m.local || len(op.Assignments) != 1 || name == "" || name == "/root" ||
					strings.TrimSpace(a.Question) == "" || (a.Intent != "" && a.Intent != "consult") {
					return bad()
				}
				if op.Action == "followup" || a.Continue {
					if a.AgentID != "" || a.StepID != "" || len(a.DependsOn) > 0 || len(a.ReviewOf) > 0 {
						return bad()
					}
					return call("followup_task", map[string]string{"target": name, "message": a.Question, "expected_run_id": op.Expected})
				}
				if op.Expected != "" || len(a.AgentID) > 64 || (m.fixedRoster && a.AgentID != "") {
					return bad()
				}
				input := map[string]any{"task_name": name, "message": a.Question, "agent_id": a.AgentID}
				if a.StepID != "" {
					input["step_id"] = a.StepID
				}
				if len(a.DependsOn) > 0 {
					input["depends_on"] = a.DependsOn
				}
				if len(a.ReviewOf) > 0 {
					input["review_of"] = a.ReviewOf
				}
				res, err := call("spawn_agent", input)
				if len(cards) > 0 && a.AgentID != "" && err == nil && res != nil && res.Data["code"] == "denied" && res.Data["dispatch"] == "none" {
					return memberFailure("denied", "none", "内部模板未获授权。外部名片不属于内部模板，list 的 external_members 单独列出本轮外部能力。不得绕过授权。"), nil
				}
				return res, err
			}
			if a.AgentID != "" || a.StepID != "" || len(a.DependsOn) > 0 || len(a.ReviewOf) > 0 ||
				strings.TrimSpace(a.Ref) == "" || (a.Intent != "" && a.Intent != "request" && a.Intent != "consult") ||
				(a.Continue && len(op.Assignments) > 1) {
				return bad()
			}
			if op.Action == "followup" {
				op.Assignments[i].Continue = true
			}
		}
		op.Action = "assign"
	case "cite", "read_original", "include_original", "read_file", "deliver_files", "save_files":
		if len(op.Assignments) > 0 || len(op.Refs) == 0 || len(op.Refs) > 32 {
			return bad()
		}
	default:
		return bad()
	}
	if m.remote == nil {
		return MemberFailure("denied", "none"), nil
	}
	if op.Expected != "" {
		return bad()
	}
	return call(ToolConsultProduct, op)
}

// IsDelegateWait permits only a wait action and an optional bounded timeout.
// Check duplicate keys before creating or resuming a durable wait: ordinary
// struct decoding would accept a second action and discard the first.
func IsDelegateWait(raw json.RawMessage) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	var action, timeout bool
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return false
		}
		switch key {
		case "action":
			var value string
			if action || d.Decode(&value) != nil || value != "wait" {
				return false
			}
			action = true
		case "timeout_ms":
			var value int
			if timeout || d.Decode(&value) != nil || value < 1000 || value > 60000 {
				return false
			}
			timeout = true
		default:
			return false
		}
	}
	token, err := d.Token()
	return action && err == nil && token == json.Delim('}') && d.Decode(new(any)) == io.EOF
}
