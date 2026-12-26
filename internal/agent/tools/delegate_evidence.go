package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"sync/atomic"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// ToolDelegateEvidence handles turn-scoped external evidence and attachment
// actions separately from core delegation so delegate_agent stays compact.
const ToolDelegateEvidence = "delegate_evidence"

type externalEvidenceState interface {
	HasExternalEvidence() bool
}

type delegateEvidence struct {
	BaseTool
	registry     *ToolRegistry
	remote       types.Tool
	seenEvidence atomic.Bool
}

func newDelegateEvidence(r *ToolRegistry, remote types.Tool) *delegateEvidence {
	desc := "处理本轮已返回的外部证据或附件（委派/查询成员请用 delegate_agent）。cite 登记采用的 source_ref；include_original 一次性附上原文；read_original 传单个 refs 和 offset 分页续读（done=true 停止）；read_file 预览单个附件；deliver_files 交付或 save_files 暂存附件。"
	schema := json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["cite","read_original","include_original","read_file","deliver_files","save_files"]},"refs":{"type":"array","minItems":1,"maxItems":32,"items":{"type":"string"}},"offset":{"type":"integer","minimum":0,"description":"read_original only"}},"required":["action","refs"],"additionalProperties":false}`)
	return &delegateEvidence{
		BaseTool: NewBaseTool(ToolDelegateEvidence, desc, schema),
		registry: r,
		remote:   remote,
	}
}

func (e *delegateEvidence) markEvidenceReady() {
	e.seenEvidence.Store(true)
}

func (e *delegateEvidence) shouldExpose() bool {
	if e == nil || e.remote == nil {
		return false
	}
	if state, ok := e.remote.(externalEvidenceState); ok && state.HasExternalEvidence() {
		return true
	}
	return e.seenEvidence.Load()
}

// RefreshDelegateEvidence exposes delegate_evidence in the model-facing tool
// list once external evidence or file offers exist on the current turn.
func (r *ToolRegistry) RefreshDelegateEvidence() bool {
	if r == nil {
		return false
	}
	raw, ok := r.tools[ToolDelegateEvidence]
	if !ok {
		return false
	}
	ev, ok := raw.(*delegateEvidence)
	if !ok || !r.deferred[ToolDelegateEvidence] || !ev.shouldExpose() {
		return false
	}
	r.deferred[ToolDelegateEvidence] = false
	return true
}

func isDelegateEvidenceAction(action string) bool {
	switch action {
	case "cite", "read_original", "include_original", "read_file", "deliver_files", "save_files":
		return true
	default:
		return false
	}
}

func isDelegateAgentRouteActionName(action string) bool {
	switch action {
	case "list", "assign", "followup", "wait", "team", "send_message", "interrupt":
		return true
	default:
		return false
	}
}

func (e *delegateEvidence) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var rawObj map[string]json.RawMessage
	probeDec := json.NewDecoder(bytes.NewReader(args))
	if probeDec.Decode(&rawObj) != nil || rawObj == nil || probeDec.Decode(new(any)) != io.EOF {
		return memberValidationFailure("args", "must be a single JSON object with known fields"), nil
	}
	var action string
	if rawAction, ok := rawObj["action"]; ok {
		_ = json.Unmarshal(rawAction, &action)
	}
	if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
		return MemberFailure("denied", "none"), nil
	}
	meta, ok := ToolExecFromContext(ctx)
	if !ok || meta == nil || e.remote == nil || ProductConsultationFromContext(ctx, meta.SessionID) != e.remote || e.registry.tools[ToolConsultProduct] != e.remote {
		return MemberFailure("denied", "none"), nil
	}
	if isDelegateAgentRouteActionName(action) {
		return memberFailureWithNext(
			"wrong_route",
			"none",
			"委派与成员查询操作属于 delegate_agent，请改用 delegate_agent 调用。",
			"请改用 delegate_agent 执行 list、assign、followup 或 wait 等委派操作。",
		), nil
	}
	var op struct {
		Action string   `json:"action"`
		Refs   []string `json:"refs"`
		Offset *int     `json:"offset,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if dec.Decode(&op) != nil || dec.Decode(new(any)) != io.EOF {
		return memberValidationFailure("args", "must be a single JSON object with known fields"), nil
	}
	if !isDelegateEvidenceAction(op.Action) {
		return memberValidationFailure("action", "unsupported evidence action"), nil
	}
	if !e.shouldExpose() {
		return memberFailureWithNext(
			"wrong_route",
			"none",
			"本轮尚未取得外部证据或附件，请先用 delegate_agent 委派外部成员后再调用 delegate_evidence。",
			"请先通过 delegate_agent(action=\"assign\") 取得外部回复或附件，再使用 delegate_evidence。",
		), nil
	}
	if len(op.Refs) == 0 || len(op.Refs) > 32 {
		return memberValidationFailure("refs", "must contain between 1 and 32 items"), nil
	}
	if op.Offset != nil && (op.Action != "read_original" || *op.Offset < 0) {
		return memberValidationFailure("offset", "must be non-negative and only allowed with action=read_original"), nil
	}
	raw, err := json.Marshal(op)
	if err != nil {
		return nil, err
	}
	result, err := e.registry.ExecuteTool(ctx, ToolConsultProduct, raw)
	if err != nil && ctx.Err() == nil {
		if result != nil && !result.Success && result.Data != nil {
			if code, _ := result.Data["code"].(string); code != "" {
				return result, nil
			}
		}
		return MemberExecutionFailure(err), nil
	}
	if result != nil && !result.Success && result.Data["code"] == nil && result.Suspend == nil && err == nil {
		if known := knownMemberFailure(result.Error); known != nil {
			return known, nil
		}
		return MemberFailure("unknown", "unknown"), nil
	}
	return result, err
}
