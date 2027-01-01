package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// ToolDelegateAgent is the common parent-facing interface. Backends keep
// their original grants, receipts, cancellation and recovery semantics.
const ToolDelegateAgent = "delegate_agent"

// maxInternalAssignBatch limits parallel internal assignments per call.
// External assignments track the turn's resolved ExternalMaxBatch (1..8).
const maxInternalAssignBatch = 8

// ExternalMember exposes only the public card and a turn-scoped reference.
type ExternalMember struct {
	Ref            string   `json:"ref"`
	Name           string   `json:"name"`
	Responsibility string   `json:"responsibility"`
	Aliases        []string `json:"aliases,omitempty"`
}

// UnavailableExternalMember describes an authorized external target currently in cooldown.
// It carries no callable ref or internal identifiers and cannot be dispatched.
type UnavailableExternalMember struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	RetryAfterS int64  `json:"retry_after_s"`
}

type externalDirectory interface {
	ExternalMembers() []ExternalMember
}

type externalUnavailableDirectory interface {
	UnavailableExternalMembers() []UnavailableExternalMember
}

type externalPolicyLimits interface {
	ExternalPolicyLimits() (maxBatch, maxTurnCalls int)
}

func (m *memberDelegate) directory() []ExternalMember {
	if d, ok := m.remote.(externalDirectory); ok {
		return d.ExternalMembers()
	}
	return nil
}

func (m *memberDelegate) unavailableDirectory() []UnavailableExternalMember {
	if m == nil || m.remote == nil {
		return nil
	}
	d, ok := m.remote.(externalUnavailableDirectory)
	if !ok {
		return nil
	}
	raw := d.UnavailableExternalMembers()
	if len(raw) == 0 {
		return nil
	}
	out := make([]UnavailableExternalMember, 0, len(raw))
	for _, item := range raw {
		name := SanitizeConsultationFixPath(item.Name)
		if name == "" {
			continue
		}
		status := SanitizeConsultationFixPath(item.Status)
		if status == "" {
			status = "cooldown"
		}
		retryAfter := item.RetryAfterS
		if retryAfter < 0 {
			retryAfter = 0
		}
		out = append(out, UnavailableExternalMember{
			Name:        name,
			Status:      status,
			RetryAfterS: retryAfter,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hasExternalCard(cards []ExternalMember, ref string) bool {
	for _, card := range cards {
		if card.Ref == ref {
			return true
		}
	}
	return false
}

func isUnavailableExternalRef(unavailable []UnavailableExternalMember, ref string) bool {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return false
	}
	for _, u := range unavailable {
		if strings.EqualFold(trimmed, u.Name) {
			return true
		}
	}
	return false
}

func (m *memberDelegate) externalLimits(ctx context.Context) (maxBatch, maxTurnCalls int) {
	if m != nil && m.remote != nil {
		if p, ok := m.remote.(externalPolicyLimits); ok {
			maxBatch, maxTurnCalls = p.ExternalPolicyLimits()
		}
	}
	if (maxBatch <= 0 || maxTurnCalls <= 0) && ctx != nil {
		if cfg := types.CollaborationConfigFromContext(ctx); cfg != nil {
			if maxBatch <= 0 {
				maxBatch = cfg.ExternalMaxBatch
			}
			if maxTurnCalls <= 0 {
				maxTurnCalls = cfg.ExternalMaxTurnCalls
			}
		}
	}
	if (maxBatch <= 0 || maxTurnCalls <= 0) && m != nil && m.registry != nil {
		if maxBatch <= 0 {
			maxBatch = m.registry.externalMaxBatch
		}
		if maxTurnCalls <= 0 {
			maxTurnCalls = m.registry.externalMaxTurnCalls
		}
	}
	return types.NormalizeExternalMaxBatch(maxBatch), types.NormalizeExternalMaxTurnCalls(maxTurnCalls, 0)
}

type memberDelegate struct {
	BaseTool
	registry    *ToolRegistry
	remote      types.Tool
	evidence    *delegateEvidence
	worker      *CollaborationTool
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
	var localWorker *CollaborationTool
	if hasLocal {
		localWorker = worker
	}
	m := &memberDelegate{registry: r, remote: remote, worker: localWorker, local: hasLocal, team: team != nil, fixedRoster: hasLocal && len(worker.roster) > 0}
	// Always unify the model-facing surface when delegate_agent is registered.
	// Legacy tools remain executable via ExecuteTool for recorded histories and
	// compatibility tests.
	if hasLocal {
		for _, name := range CollaborationToolNames {
			r.deferred[name] = true
		}
	}
	if team != nil {
		r.deferred["consult_team"] = true
	}
	desc := "按目标委派。list 查看能力与状态。"
	if hasLocal {
		desc += "内部：assign 最多8项并行，followup 限1项；ref=internal:任务名，填完整 question。wait 仅轮询等待。send_message 发消息，interrupt 停止。"
		if m.fixedRoster {
			roles := make([]map[string]string, 0, len(worker.roster))
			for name, member := range worker.roster {
				roles = append(roles, map[string]string{"ref": "internal:" + name, "role": member.Role})
			}
			sort.Slice(roles, func(i, j int) bool { return roles[i]["ref"] < roles[j]["ref"] })
			raw, _ := json.Marshal(roles)
			desc += "限名单：" + string(raw)
		} else {
			desc += "新名小写字母/数字/下划线(≤48)，可填 agent_id。"
		}
	}
	if team != nil {
		desc += "team 委派绑定团队。" + team.Description()
	}
	if remote != nil {
		r.RegisterDeferredTool(remote)
		ev := newDelegateEvidence(r, remote)
		m.evidence = ev
		if ev.shouldExpose() {
			r.RegisterTool(ev)
		} else {
			r.RegisterDeferredTool(ev)
		}
		effectiveMaxBatch, effectiveMaxTurnCalls := m.externalLimits(context.Background())
		desc += fmt.Sprintf("外部：ref 原样取自 list.external_members（勿加 internal: 或 agent_id），assign≤%d项，累计≤%d次，追问1项；consult 咨询，request 原样单目标办理。有证据后用 delegate_evidence。", effectiveMaxBatch, effectiveMaxTurnCalls) + remote.Description()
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
	canAssign := m.local || (m.remote != nil && len(m.directory()) > 0)
	if canAssign {
		actions = append(actions, "assign", "followup")
		fields := map[string]any{
			"ref":            map[string]any{"type": "string", "minLength": 1},
			"question":       map[string]any{"type": "string"},
			"continue_topic": map[string]any{"type": "boolean"},
		}
		required := []string{"ref"}
		effectiveMaxBatch, _ := m.externalLimits(context.Background())
		limit := effectiveMaxBatch
		if m.local && maxInternalAssignBatch > limit {
			limit = maxInternalAssignBatch
		}
		if m.remote != nil {
			if m.local {
				fields["ref"] = map[string]any{"type": "string", "minLength": 1, "description": "外部用 external_members ref，内部用 internal:名"}
			} else {
				fields["ref"] = map[string]any{"type": "string", "minLength": 1, "description": "external_members ref"}
			}
			fields["intent"] = map[string]any{"type": "string", "enum": []string{"consult", "request"}}
		} else {
			required = append(required, "question")
			fields["ref"] = map[string]any{"type": "string", "pattern": "^internal:.+"}
		}
		if m.local && !m.fixedRoster {
			fields["agent_id"] = map[string]any{"type": "string", "maxLength": 64, "description": "internal: only"}
			fields["lightweight"] = map[string]any{"type": "boolean", "description": "internal: fast read-only"}
		}
		if m.local {
			fields["step_id"] = map[string]any{
				"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$",
				"description": "internal: only",
			}
			fields["depends_on"] = map[string]any{
				"type": "array", "maxItems": 32, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 512},
				"description": "internal: only",
			}
			fields["review_of"] = map[string]any{
				"type": "array", "maxItems": 32, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 512},
				"description": "internal: only",
			}
		}
		props["assignments"] = map[string]any{
			"type": "array", "minItems": 1, "maxItems": limit,
			"items": map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false},
		}
	}
	if m.local {
		actions = append(actions, "wait", "send_message", "interrupt")
		for _, name := range []string{"target", "message", "expected_run_id"} {
			props[name] = map[string]any{"type": "string"}
		}
		props["poll_timeout_ms"] = map[string]any{
			"type": "integer", "minimum": 1000, "maximum": 60000, "default": 30000,
			"description": "wait-slice polling window (1000-60000ms, default 30000ms)",
		}
		props["timeout_ms"] = map[string]any{
			"type": "integer", "minimum": 1000, "maximum": 60000, "default": 30000,
			"description": "wait-slice polling window only (1000-60000ms, default 30000ms), NOT task lifetime",
		}
	}
	props["action"] = map[string]any{"type": "string", "enum": actions}
	raw, _ := json.Marshal(map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             []string{"action"},
		"additionalProperties": false,
	})
	return raw
}

type memberOperation struct {
	Offset      *int   `json:"offset,omitempty"`
	Action      string `json:"action,omitempty"`
	Assignments []struct {
		Ref         string   `json:"ref"`
		AgentID     string   `json:"agent_id,omitempty"`
		Question    string   `json:"question"`
		Intent      string   `json:"intent,omitempty"`
		Continue    bool     `json:"continue_topic,omitempty"`
		StepID      string   `json:"step_id,omitempty"`
		DependsOn   []string `json:"depends_on,omitempty"`
		ReviewOf    []string `json:"review_of,omitempty"`
		Lightweight bool     `json:"lightweight,omitempty"`
	} `json:"assignments,omitempty"`
	Target      string   `json:"target,omitempty"`
	Message     string   `json:"message,omitempty"`
	PollTimeout *int     `json:"poll_timeout_ms,omitempty"`
	Timeout     *int     `json:"timeout_ms,omitempty"`
	Expected    string   `json:"expected_run_id,omitempty"`
	Refs        []string `json:"refs,omitempty"`
}

func (m *memberDelegate) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var op memberOperation
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if dec.Decode(&op) != nil || dec.Decode(new(any)) != io.EOF {
		return memberValidationFailure("args", "must be a single JSON object with known fields"), nil
	}
	if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
		return MemberFailure("denied", "none"), nil
	}
	if op.PollTimeout != nil && op.Timeout != nil {
		return memberValidationFailure("poll_timeout_ms", "cannot specify both poll_timeout_ms and timeout_ms"), nil
	}
	if (op.Timeout != nil || op.PollTimeout != nil) && op.Action != "wait" {
		field := "poll_timeout_ms"
		if op.Timeout != nil {
			field = "timeout_ms"
		}
		return memberValidationFailure(field, "only allowed with action=wait"), nil
	}
	if op.Message != "" && op.Action != "send_message" {
		return memberValidationFailure("message", "only allowed with action=send_message"), nil
	}
	if op.Target != "" && op.Action != "send_message" && op.Action != "interrupt" {
		return memberValidationFailure("target", "only allowed with action=send_message or action=interrupt"), nil
	}
	if op.Offset != nil && (op.Action != "read_original" || *op.Offset < 0) {
		return memberValidationFailure("offset", "must be non-negative and only allowed with action=read_original"), nil
	}
	call := func(name string, in any) (*types.ToolResult, error) {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		result, err := m.registry.ExecuteTool(ctx, name, raw)
		if err != nil && ctx.Err() == nil {
			if result != nil && !result.Success && result.Data != nil {
				if code, _ := result.Data["code"].(string); code != "" {
					return result, nil
				}
			}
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
		if len(op.Assignments) > 0 {
			return memberValidationFailure("assignments", "not allowed for this action"), nil
		}
		if len(op.Refs) > 0 {
			return memberValidationFailure("refs", "not allowed for this action"), nil
		}
	}
	switch op.Action {
	case "list":
		if op.Expected != "" {
			return memberValidationFailure("expected_run_id", "not allowed with action=list"), nil
		}
		// Preserve the legacy live internal list. External cards are separate
		// so an empty internal list never implies an empty external directory.
		dynamicInternal := m.local && !m.fixedRoster
		info := map[string]any{
			"internal":                  m.local,
			"external":                  m.remote != nil,
			"team":                      m.team,
			"dynamic_internal_subtasks": dynamicInternal,
		}
		if m.local {
			local, err := call("list_agents", struct{}{})
			if err != nil || local == nil || !local.Success {
				return local, err
			}
			info["members"] = json.RawMessage(local.Output)
			if dynamicInternal {
				info["dynamic_internal_usage"] = fmt.Sprintf(
					"内部动态子任务已开启：members 仅显示已派发的内部任务；即使 members 为空（[]），也可直接通过 action=assign 填 ref=\"internal:<任务名>\" 与完整 question 并行委派最多 %d 项内部动态子任务。",
					maxInternalAssignBatch,
				)
			}
		}
		cards := m.directory()
		unavailable := m.unavailableDirectory()
		if m.remote == nil || len(cards) == 0 {
			meta, _ := ToolExecFromContext(ctx)
			sessionID := ""
			if meta != nil {
				sessionID = meta.SessionID
			}
			reason, hint := ProductConsultationReasonFromContext(ctx, sessionID)
			if reason == "" && m.remote == nil {
				reason = ReasonNotIMChannel
			} else if reason == "" && len(unavailable) > 0 {
				reason = ReasonTargetCooldown
			}
			if slot, ok := SanitizedUnavailableSlot(reason, hint); ok {
				info["unavailable_reason"] = slot.UnavailableReason
				if slot.FixPath != "" {
					info["fix_path"] = slot.FixPath
				}
			}
		}
		var externalCount *int
		if cards != nil || len(unavailable) > 0 {
			if cards == nil {
				cards = []ExternalMember{}
			}
			info["external_members"] = cards
			if len(cards) > 0 {
				info["usage"] = "members 仅显示内部任务。外部咨询用 action=assign，assignments 填本轮 ref、question、intent=consult；原样办理用 intent=request（单目标，可省略 question）；追问用 action=followup（continue_topic=true）。不得把 ref 当作 agent_id。有外部证据或附件后用 delegate_evidence。"
			}
			count := len(cards)
			externalCount = &count
		}
		if len(unavailable) > 0 {
			info["unavailable_members"] = unavailable
			info["unavailable_count"] = len(unavailable)
		}
		raw, err := json.Marshal(info)
		if err != nil {
			return MemberFailure("unknown", "unknown"), nil
		}
		data := map[string]any{
			"display_type": "product_consultation",
			"action":       "list",
		}
		if reason, ok := info["unavailable_reason"].(string); ok && reason != "" {
			data["unavailable_reason"] = reason
		}
		if fixPath, ok := info["fix_path"].(string); ok && fixPath != "" {
			data["fix_path"] = fixPath
		}
		if externalCount != nil {
			data["source_count"] = *externalCount
		}
		return &types.ToolResult{Success: true, Output: string(raw), Data: data}, nil
	case "team":
		if !m.team {
			return memberValidationFailure("action", "team is not enabled for this turn"), nil
		}
		if op.Expected != "" {
			return memberValidationFailure("expected_run_id", "not allowed with action=team"), nil
		}
		return call("consult_team", struct{}{})
	case "wait":
		if !m.local {
			return memberValidationFailure("action", "wait requires local collaboration"), nil
		}
		if !IsDelegateWait(args) {
			return memberValidationFailure("wait", "only action=wait and optional poll_timeout_ms/timeout_ms (1000-60000) without duplicate keys are allowed"), nil
		}
		waitTimeout := op.PollTimeout
		if waitTimeout == nil {
			waitTimeout = op.Timeout
		}
		return call("wait_agent", struct {
			Timeout *int `json:"timeout_ms,omitempty"`
		}{waitTimeout})
	case "interrupt", "send_message":
		if !m.local {
			return memberValidationFailure("action", "requires local collaboration"), nil
		}
		name := strings.TrimPrefix(op.Target, "internal:")
		if strings.TrimSpace(name) == "" || name == "/root" {
			return memberValidationFailure("target", "must be a non-empty child task name"), nil
		}
		input := map[string]string{"target": name, "expected_run_id": op.Expected}
		if op.Action == "send_message" {
			if strings.TrimSpace(op.Message) == "" {
				return memberValidationFailure("message", "must not be empty"), nil
			}
			input["message"] = op.Message
			return call("send_message", input)
		}
		return call("interrupt_agent", input)
	case "", "assign", "followup":
		if len(op.Assignments) == 0 {
			return memberValidationFailure("assignments", "must contain at least 1 item"), nil
		}
		if len(op.Refs) > 0 {
			return memberValidationFailure("refs", "not allowed with assign or followup"), nil
		}
		if op.Action == "followup" && len(op.Assignments) != 1 {
			return memberValidationFailure("assignments", "followup requires exactly 1 item"), nil
		}
		cards := m.directory()
		unavailable := m.unavailableDirectory()
		internalCount := 0
		externalCount := 0
		for _, a := range op.Assignments {
			if strings.HasPrefix(a.Ref, "internal:") {
				internalCount++
			} else {
				externalCount++
			}
		}
		if internalCount > 0 && externalCount > 0 {
			return memberValidationFailure("assignments.ref", "cannot mix internal: and external refs in one call"), nil
		}
		if internalCount > 0 {
			if len(op.Assignments) > maxInternalAssignBatch {
				return memberValidationFailure("assignments", "internal assign supports at most 8 items"), nil
			}
			if !m.local {
				return memberValidationFailure("assignments.ref", "internal delegation is not enabled for this turn"), nil
			}
			if op.Action == "followup" || op.Assignments[0].Continue {
				if len(op.Assignments) != 1 {
					return memberValidationFailure("assignments", "internal followup requires exactly 1 item"), nil
				}
				a := op.Assignments[0]
				name, _ := strings.CutPrefix(a.Ref, "internal:")
				for _, card := range cards {
					if a.AgentID == card.Ref || name == card.Ref {
						return MemberFailure("wrong_route", "none"), nil
					}
				}
				for _, u := range unavailable {
					if a.AgentID == u.Name || name == u.Name {
						return MemberFailure("wrong_route", "none"), nil
					}
				}
				if name == "" || name == "/root" {
					return memberValidationFailure("assignments.ref", "must be a valid child task name after internal:"), nil
				}
				if strings.TrimSpace(a.Question) == "" {
					return memberValidationFailure("assignments.question", "must not be empty for internal task"), nil
				}
				if a.Intent != "" && a.Intent != "consult" {
					return memberValidationFailure("assignments.intent", "internal task supports only consult or empty intent"), nil
				}
				if a.AgentID != "" || a.StepID != "" || len(a.DependsOn) > 0 || len(a.ReviewOf) > 0 || a.Lightweight {
					return memberValidationFailure("assignments", "agent_id, step_id, depends_on, review_of, and lightweight are not allowed on followup"), nil
				}
				return call("followup_task", map[string]string{"target": name, "message": a.Question, "expected_run_id": op.Expected})
			}
			if op.Expected != "" {
				return memberValidationFailure("expected_run_id", "not allowed on internal assign"), nil
			}
			if len(op.Assignments) == 1 {
				a := op.Assignments[0]
				name, _ := strings.CutPrefix(a.Ref, "internal:")
				for _, card := range cards {
					if a.AgentID == card.Ref || name == card.Ref {
						return MemberFailure("wrong_route", "none"), nil
					}
				}
				for _, u := range unavailable {
					if a.AgentID == u.Name || name == u.Name {
						return MemberFailure("wrong_route", "none"), nil
					}
				}
				if name == "" || name == "/root" {
					return memberValidationFailure("assignments.ref", "must be a valid child task name after internal:"), nil
				}
				if strings.TrimSpace(a.Question) == "" {
					return memberValidationFailure("assignments.question", "must not be empty for internal task"), nil
				}
				if a.Intent != "" && a.Intent != "consult" {
					return memberValidationFailure("assignments.intent", "internal task supports only consult or empty intent"), nil
				}
				if len(a.AgentID) > 64 {
					return memberValidationFailure("assignments.agent_id", "must be at most 64 characters"), nil
				}
				if m.fixedRoster && a.AgentID != "" {
					return memberValidationFailure("assignments.agent_id", "not allowed with a fixed roster"), nil
				}
				if m.fixedRoster && a.Lightweight {
					return memberValidationFailure("assignments.lightweight", "not allowed with a fixed roster"), nil
				}
				if a.Lightweight && a.AgentID != "" {
					return memberValidationFailure("assignments.lightweight", "cannot be combined with agent_id"), nil
				}
				input := map[string]any{"task_name": name, "message": a.Question, "agent_id": a.AgentID}
				if a.Lightweight {
					input["lightweight"] = true
				}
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
			return m.spawnInternalBatch(ctx, op, cards, unavailable)
		}
		effectiveMaxBatch, _ := m.externalLimits(ctx)
		if len(op.Assignments) > effectiveMaxBatch {
			return memberValidationFailure("assignments", fmt.Sprintf("external assign supports at most %d items", effectiveMaxBatch)), nil
		}
		_, hasDir := m.remote.(externalDirectory)
		for i, a := range op.Assignments {
			if a.AgentID != "" {
				return memberFailure("wrong_route", "none", "assignments.agent_id: external member cannot use agent_id"), nil
			}
			if a.StepID != "" || len(a.DependsOn) > 0 || len(a.ReviewOf) > 0 || a.Lightweight {
				return memberValidationFailure("assignments", "step_id, depends_on, review_of, and lightweight are only allowed for internal tasks"), nil
			}
			if strings.TrimSpace(a.Ref) == "" {
				return memberValidationFailure("assignments.ref", "must not be empty"), nil
			}
			if a.Intent != "" && a.Intent != "request" && a.Intent != "consult" {
				return memberValidationFailure("assignments.intent", "must be consult or request"), nil
			}
			if a.Continue && len(op.Assignments) > 1 {
				return memberValidationFailure("assignments.continue_topic", "only allowed on single-item external calls"), nil
			}
			if !hasExternalCard(cards, a.Ref) {
				if isUnavailableExternalRef(unavailable, a.Ref) {
					return MemberUnavailableFailure(ReasonTargetCooldown, "目标暂处于冷却中，本轮未发送，请勿以展示名称猜测引用或改投其他目标。"), nil
				}
				if hasDir {
					if len(cards) == 0 && len(unavailable) > 0 {
						return MemberUnavailableFailure(ReasonTargetCooldown, "当前授权外部目标均处于冷却中，本轮未发送，请稍后重试。"), nil
					}
					if len(cards) > 0 {
						return MemberFailure("invalid_ref", "none"), nil
					}
					meta, _ := ToolExecFromContext(ctx)
					sessionID := ""
					if meta != nil {
						sessionID = meta.SessionID
					}
					if reason, hint := ProductConsultationReasonFromContext(ctx, sessionID); reason != "" {
						return MemberUnavailableFailure(reason, hint), nil
					}
					return MemberUnavailableFailure(ReasonNoAuthorizedTargets, ""), nil
				}
			}
			if op.Action == "followup" {
				op.Assignments[i].Continue = true
			}
		}
		op.Action = "assign"
	case "cite", "read_original", "include_original", "read_file", "deliver_files", "save_files":
		if m.remote == nil {
			return MemberFailure("denied", "none"), nil
		}
		if m.evidence == nil || !m.evidence.shouldExpose() {
			return memberFailureWithNext(
				"wrong_route",
				"none",
				"证据与附件操作已拆分为 delegate_evidence，请在取得外部证据后改用 delegate_evidence 调用。",
				"请先通过 delegate_agent(action=\"assign\") 取得外部回复或附件，再使用 delegate_evidence 处理。",
			), nil
		}
		if len(op.Assignments) > 0 {
			return memberValidationFailure("assignments", "not allowed for this action"), nil
		}
		if len(op.Refs) == 0 || len(op.Refs) > 32 {
			return memberValidationFailure("refs", "must contain between 1 and 32 items"), nil
		}
	default:
		return memberValidationFailure("action", "unsupported action"), nil
	}
	if m.remote == nil {
		return MemberFailure("denied", "none"), nil
	}
	if op.Expected != "" {
		return memberValidationFailure("expected_run_id", "not allowed for external actions"), nil
	}
	res, err := call(ToolConsultProduct, op)
	if err == nil && res != nil && res.Success && m.evidence != nil && op.Action == "assign" && (res.Data == nil || res.Data["status"] != "empty") {
		m.evidence.markEvidenceReady()
	}
	return res, err
}

func (m *memberDelegate) spawnInternalBatch(ctx context.Context, op memberOperation, cards []ExternalMember, unavailable []UnavailableExternalMember) (*types.ToolResult, error) {
	w := m.worker
	if w == nil || w.binding == nil || w.resolve == nil {
		return memberFailure("denied", "none", "当前会话未启用成员解析。"), nil
	}
	b := w.binding
	ctx = b.Context(ctx)
	exec, _ := ToolExecFromContext(ctx)
	planRevision := b.PlanRevision()
	seen := make(map[string]bool, len(op.Assignments))
	reqs := make([]collaboration.SpawnRequest, 0, len(op.Assignments))
	for _, a := range op.Assignments {
		name, _ := strings.CutPrefix(a.Ref, "internal:")
		for _, card := range cards {
			if a.AgentID == card.Ref || name == card.Ref {
				return MemberFailure("wrong_route", "none"), nil
			}
		}
		for _, u := range unavailable {
			if a.AgentID == u.Name || name == u.Name {
				return MemberFailure("wrong_route", "none"), nil
			}
		}
		if name == "" || name == "/root" {
			return memberValidationFailure("assignments.ref", "must be a valid child task name after internal:"), nil
		}
		if seen[name] {
			return memberValidationFailure("assignments.ref", "duplicate internal task name in batch"), nil
		}
		seen[name] = true
		if strings.TrimSpace(a.Question) == "" {
			return memberValidationFailure("assignments.question", "must not be empty for internal task"), nil
		}
		if a.Continue {
			return memberValidationFailure("assignments.continue_topic", "not allowed in multi-item internal assign"), nil
		}
		if a.Intent != "" && a.Intent != "consult" {
			return memberValidationFailure("assignments.intent", "internal task supports only consult or empty intent"), nil
		}
		if len(a.AgentID) > 64 {
			return memberValidationFailure("assignments.agent_id", "must be at most 64 characters"), nil
		}
		if m.fixedRoster && a.AgentID != "" {
			return memberValidationFailure("assignments.agent_id", "not allowed with a fixed roster"), nil
		}
		if m.fixedRoster && a.Lightweight {
			return memberValidationFailure("assignments.lightweight", "not allowed with a fixed roster"), nil
		}
		if a.Lightweight && a.AgentID != "" {
			return memberValidationFailure("assignments.lightweight", "cannot be combined with agent_id"), nil
		}
		agentID := a.AgentID
		query := a.Question
		role := ""
		if len(w.roster) != 0 {
			member, ok := w.roster[name]
			if !ok || (a.AgentID != "" && a.AgentID != member.AgentID) {
				return memberValidationFailure("assignments.ref", "must match a configured roster task name"), nil
			}
			agentID = member.AgentID
			query = CollaborationAssignment(member, a.Question)
			role = member.Role
		}
		resolveCtx := ctx
		if a.Lightweight {
			resolveCtx = WithLightweightWorkerRequest(ctx)
		}
		snapshot, err := w.resolve(resolveCtx, name, agentID)
		if err != nil {
			res := MemberExecutionFailure(err)
			if len(cards) > 0 && agentID != "" && res != nil && res.Data["code"] == "denied" && res.Data["dispatch"] == "none" {
				return memberFailure("denied", "none", "内部模板未获授权。外部名片不属于内部模板，list 的 external_members 单独列出本轮外部能力。不得绕过授权。"), nil
			}
			return res, nil
		}
		key := ""
		if exec != nil && exec.ToolCallID != "" {
			switch {
			case a.StepID != "":
				key = "step:" + a.StepID
			case len(w.roster) != 0:
				key = "seat:" + name
			default:
				deps := append([]string(nil), a.DependsOn...)
				review := append([]string(nil), a.ReviewOf...)
				slices.Sort(deps)
				slices.Sort(review)
				if a.Lightweight {
					key = "plan:" + collaborationToolDigest("spawn_agent", "lightweight", name, agentID, query, deps, review)
				} else {
					key = "plan:" + collaborationToolDigest("spawn_agent", name, agentID, query, deps, review)
				}
			}
		}
		reqs = append(reqs, collaboration.SpawnRequest{
			Key: key, Name: name, AgentID: agentID, Config: snapshot, Query: query,
			StepID: a.StepID, Role: role, DependsOn: a.DependsOn, ReviewOf: a.ReviewOf,
			ExplicitPlan: true, ExpectedPlanRevision: &planRevision,
		})
	}
	receipts, err := b.Runtime.SpawnBatchWithReceipts(ctx, b.Scope, reqs)
	if err != nil {
		return MemberExecutionFailure(err), nil
	}
	items := make([]map[string]any, 0, len(receipts))
	for _, r := range receipts {
		items = append(items, map[string]any{
			"member_id": r.MemberID, "task_name": r.TaskName,
			"agent_path": "/root/" + r.TaskName, "step_id": r.StepID,
			"run_id": r.RunID, "status": r.Status, "reused": r.Reused,
		})
	}
	raw, err := json.Marshal(map[string]any{"receipts": items})
	if err != nil {
		return nil, err
	}
	return &types.ToolResult{Success: true, Output: string(raw)}, nil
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
		case "poll_timeout_ms", "timeout_ms":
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
