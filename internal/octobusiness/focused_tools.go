package octobusiness

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

const (
	ToolConfiguration      = "octo_configuration"
	ToolContacts           = "octo_contacts"
	ToolIssues             = "octo_issues"
	ToolKnowledgePreview   = "octo_knowledge_preview"
	ToolKnowledgeConfirm   = "octo_knowledge_confirm"
	ToolKnowledgeDocuments = "octo_knowledge_documents"
	ToolReport             = "octo_report"
)

const issueDescription = "Review feedback and manage registered issues in this conversation. " +
	"In Octo, create previews an issue. Prepare one when the user requests or accepts registration. " +
	"Use confirmed facts from the user's description and quoted reply. Ask only for facts that change the issue. " +
	"Show the preview and the exact confirmation_command and cancellation_command. " +
	"A missing issue requires a completed relevant search with no answer. " +
	"A service error or unresolved input is not a missing issue. Resolve issue IDs with list."

const knowledgePreviewDescription = "Preview a knowledge change; action is required. To create a library " +
	"use action=create_kb and name. An optional creation template needs read permission, not management " +
	"permission; the server's preview decides current creation authorization. Do not infer denial from " +
	"an empty manageable list. rename/save_draft may default the KB only when exactly one is manageable. " +
	"Resolve library targets with octo_configuration; use octo_knowledge_documents list/get to find saved " +
	"drafts and retrieve their exact title/body before publish or revision. Drafts are intentionally absent " +
	"from public RAG, not missing knowledge. Return the exact preview and proposal_id. Put " +
	"confirmation_command and cancellation_command verbatim together as concise backup instructions; " +
	"never shorten them because their OP-ID is required. An Octo confirmation card may also be offered; " +
	"display expires_at_display exactly as returned, and explain that the card or latest reply contains " +
	"the current operation status because the written preview is a snapshot. " +
	"only the same user in the same conversation can use it. No change is executed until an authorized " +
	"explicit confirmation. The current conversation determines the target scope; never invent or supply " +
	"scope_id. If the user explicitly wants a different scope, explain it cannot be changed from here " +
	"and do not propose a change to the current scope. Never publish automatically."

// FocusedToolNames returns the 7 canonical focused tool names backed by the
// ToolGroupKnowledgeOperations settings group.
func FocusedToolNames() []string {
	return []string{
		ToolConfiguration,
		ToolContacts,
		ToolIssues,
		ToolKnowledgePreview,
		ToolKnowledgeConfirm,
		ToolKnowledgeDocuments,
		ToolReport,
	}
}

type focusedToolSpec struct {
	name        string
	description string
	fields      []string
	required    []string
	overrides   map[string]any
}

var focusedToolSpecs = []focusedToolSpec{
	{
		name:        ToolConfiguration,
		description: "Read the current verified Octo scope, readable/manageable knowledge bases and creation capability. Takes no arguments. Use the returned IDs to resolve the user's target; never ask users for backend IDs. An empty manageable list alone does not decide creation permission.",
		required:    []string{},
	},
	{
		name:        ToolContacts,
		description: "Find responsible contacts for the currently authorized knowledge bases. Optional knowledge_base_id narrows the result. Display returned native contacts; do not notify or message them.",
		fields:      []string{"knowledge_base_id"},
		required:    []string{},
	},
	{
		name:        ToolIssues,
		description: issueDescription,
		fields: []string{
			"knowledge_base_id", "issue_id", "kind", "title", "description", "expected", "steps",
			"retrieval_status", "status", "note", "keyword", "from", "to", "page", "page_size",
		},
		required: []string{"action"},
		overrides: map[string]any{
			"action": map[string]any{
				"type": "string", "enum": []string{"create", "list", "get", "update"},
				"description": "create previews an issue using kind, title, description and knowledge_base_id " +
					"(defaults for one readable KB). A bug also needs steps and expected behavior. " +
					"get/update require issue_id. update also needs status.",
			},
			"input_clarifications_needed": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Only facts unclear in the user's own input, e.g. which product or reproduction steps. NOT the unknown answer. A clear question such as asking the price has no input ambiguity even when no price exists in the knowledge base; use [] and record the missing answer as kind=missing after verified retrieval.",
			},
		},
	},
	{
		name:        ToolKnowledgePreview,
		description: knowledgePreviewDescription,
		fields:      []string{"action", "knowledge_base_id", "knowledge_id", "name", "content"},
		required:    []string{"action"},
		overrides: map[string]any{
			"action": map[string]any{
				"type": "string",
				"enum": []string{
					"create_kb", "rename", "save_draft", "publish",
					"delete_document", "bind", "unbind", "delete_kb",
				},
				"description": "Required. create_kb: name (template KB optional/readable); rename: name; " +
					"save_draft: name+content; publish: knowledge_id+name+content; " +
					"delete_document: knowledge_id. All except create_kb need an authorized target KB; " +
					"rename/save_draft can default only the sole manageable KB. " +
					"bind/unbind/delete_kb need an explicit resolved knowledge_base_id.",
			},
		},
	},
	{
		name: ToolKnowledgeConfirm,
		description: "Confirm or cancel a previously returned knowledge preview only after the same user " +
			"sends the exact confirmation_command or cancellation_command returned by the server in " +
			"this conversation. The command includes its OP-ID. A bare confirmation such as 确认创建 " +
			"is incomplete, not a permission denial: show the exact server command. Never confirm on " +
			"behalf of the user; the existing server authorization and replay guards remain authoritative.",
		fields:   []string{"proposal_id"},
		required: []string{"proposal_id", "decision"},
		overrides: map[string]any{
			"decision": map[string]any{"type": "string", "enum": []string{"confirm", "cancel"}, "description": "The same user's explicit decision for this proposal."},
		},
	},
	{
		name:        ToolReport,
		description: "Summarize registered issues in the currently authorized scope and requested period. Optional format is text, markdown, html or csv; choose a file format only when requested. Preserve scope, period, truncation and counting limitations. A report counts recorded issues, not every question or overall answer rate. Only claim file delivery when the tool confirms it.",
		fields:      []string{"knowledge_base_id", "kind", "status", "keyword", "from", "to", "page", "page_size"},
		required:    []string{},
		overrides: map[string]any{
			"format": map[string]any{"type": "string", "enum": []string{"text", "markdown", "html", "csv"}, "description": "Omit for text. Use html, csv or markdown for an explicitly requested report file."},
		},
	},
}

// NewTools exposes focused model-facing signatures while reusing the same
// principal validation, authorization, idempotency, schema SSOT and confirmation
// executor. octo_knowledge_operations remains the settings group and legacy entry point.
func NewTools(service *Service) []types.Tool {
	legacy := NewTool(service)
	sharedProps := knowledgeToolPropertySchemas()
	out := make([]types.Tool, 0, len(focusedToolSpecs)+1)
	out = append(out, newKnowledgeDocumentsTool(service))
	for _, spec := range focusedToolSpecs {
		required := spec.required
		if required == nil {
			required = []string{}
		}
		props := map[string]json.RawMessage{}
		for _, field := range spec.fields {
			definition, ok := sharedProps[field]
			if !ok || len(definition) == 0 {
				panic("unknown focused tool parameter: " + field)
			}
			props[field] = definition
		}
		for field, definition := range spec.overrides {
			props[field], _ = json.Marshal(definition)
		}
		params, _ := json.Marshal(map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties":           props,
			"required":             required,
		})
		out = append(out, &focusedTool{
			name:        spec.name,
			description: spec.description,
			parameters:  params,
			fields:      props,
			required:    required,
			legacy:      legacy,
		})
	}
	return out
}

type focusedTool struct {
	name, description string
	parameters        json.RawMessage
	fields            map[string]json.RawMessage
	required          []string
	legacy            *Tool
}

func (t *focusedTool) Name() string        { return t.name }
func (t *focusedTool) Description() string { return t.description }
func (t *focusedTool) Parameters() json.RawMessage {
	return append(json.RawMessage(nil), t.parameters...)
}

func (t *focusedTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	if _, err := currentPrincipal(ctx); err != nil {
		return toolResult(nil, err)
	}
	var input map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(args))
	if decoder.Decode(&input) != nil || input == nil {
		return toolResult(nil, argumentError("Supply one JSON object matching this focused tool's parameters."))
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return toolResult(nil, argumentError("Supply exactly one JSON object."))
	}
	for field := range input {
		if _, ok := t.fields[field]; !ok {
			detail := "Use only this focused tool's declared fields; do not supply operation, identity or fields belonging to another tool."
			if t.name == ToolKnowledgePreview && field == "scope_id" {
				detail = "Remove scope_id: the server uses the current verified conversation. " +
					"If the user requested a different scope, explain that it cannot be changed from here."
			}
			if t.name == ToolIssues && field == "content" {
				detail = "octo_issues uses description for verified issue facts, not content. Use octo_knowledge_preview for document content."
			}
			if t.name == ToolIssues && field == "missing_fields" {
				detail = "Use input_clarifications_needed only for ambiguity in the user's input. A missing knowledge answer is not an input clarification."
			}
			return toolResult(nil, argumentError(detail))
		}
	}
	for _, field := range t.required {
		var value string
		if json.Unmarshal(input[field], &value) != nil || strings.TrimSpace(value) == "" {
			return toolResult(nil, argumentError(t.name+" requires "+field+". Use the values described in this tool's parameters; do not report this as a permission denial."))
		}
	}
	operation := ""
	switch t.name {
	case ToolConfiguration:
		operation = "configuration"
	case ToolContacts:
		operation = "contacts"
	case ToolIssues:
		var action string
		_ = json.Unmarshal(input["action"], &action)
		operation = map[string]string{"create": "create_issue", "list": "list_issues", "get": "get_issue", "update": "update_issue"}[action]
		if operation == "" {
			return toolResult(nil, argumentError("octo_issues action must be create, list, get or update."))
		}
		delete(input, "action")
		if value, ok := input["input_clarifications_needed"]; ok {
			input["missing_fields"] = value
			delete(input, "input_clarifications_needed")
		}
	case ToolKnowledgePreview:
		operation = "propose"
	case ToolKnowledgeConfirm:
		var decision string
		_ = json.Unmarshal(input["decision"], &decision)
		if decision != "confirm" && decision != "cancel" {
			return toolResult(nil, argumentError("decision must be confirm or cancel, matching the same user's actual decision."))
		}
		operation = decision
		delete(input, "decision")
	case ToolReport:
		operation = "report"
		if value, ok := input["format"]; ok {
			input["report_format"] = value
			delete(input, "format")
		}
	}
	input["operation"], _ = json.Marshal(operation)
	payload, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	result, err := t.legacy.Execute(ctx, payload)
	isPreview := t.name == ToolKnowledgePreview || operation == "create_issue"
	if err == nil && result != nil && result.Success && (isPreview || t.name == ToolKnowledgeConfirm) {
		var row map[string]any
		if json.Unmarshal([]byte(result.Output), &row) == nil {
			if id, ok := row["id"].(string); ok && strings.HasPrefix(id, "OP-") {
				row["proposal_id"] = id
				if isPreview {
					if expiry, ok := row["expires_at"].(string); ok {
						if at, parseErr := time.Parse(time.RFC3339Nano, expiry); parseErr == nil {
							local := at.In(time.FixedZone("北京时间", 8*60*60))
							row["expires_at"] = local.Format(time.RFC3339Nano)
							row["expires_at_display"] = local.Format("2006-01-02 15:04:05") + "（北京时间）"
						}
					}
				}
				encoded, e := json.Marshal(row)
				if e != nil {
					return nil, e
				}
				result.Output = string(encoded)
				if result.Data == nil {
					result.Data = map[string]any{}
				}
				result.Data["result"] = row
			}
		}
	}
	return result, err
}
