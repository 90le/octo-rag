package octobusiness

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/Tencent/WeKnora/internal/octobusiness/delivery"
	"github.com/Tencent/WeKnora/internal/octobusiness/issues"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
)

const knowledgePreviewDescription = "Preview a knowledge change; action is required. To create a library " +
	"use action=create_kb and name. An optional creation template needs read permission, not management " +
	"permission; the server's preview decides current creation authorization. Do not infer denial from " +
	"an empty manageable list. rename/save_draft may default the KB only when exactly one is manageable. " +
	"Resolve library targets with octo_configuration; use octo_knowledge_documents list/get to find saved " +
	"drafts and retrieve their exact title/body before publish or revision. For save_draft only, use workspace_path " +
	"and optional workspace_revision instead of copying content. This always creates a new draft; omit knowledge_id. " +
	"Show the file, digest and exact text confirmation command. Drafts are intentionally absent " +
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
		name:        ToolKnowledgePreview,
		description: knowledgePreviewDescription,
		fields:      []string{"action", "knowledge_base_id", "knowledge_id", "name", "content"},
		required:    []string{"action"},
		overrides: map[string]any{
			"workspace_path":     map[string]any{"type": "string", "description": "Only for save_draft creating a new unpublished draft. Omit knowledge_id. Project-relative text file, up to 200000 UTF-8 bytes. Defaults name to its filename stem. Replaces inline content."},
			"workspace_revision": map[string]any{"type": "string", "description": "Optional exact project revision for workspace_path, limited to 16000 characters for full preview. Omit for the current file."},
			"action": map[string]any{
				"type": "string",
				"enum": []string{
					"create_kb", "rename", "save_draft", "publish",
					"delete_document", "bind", "unbind", "delete_kb",
				},
				"description": "Required. create_kb: name (template KB optional/readable); rename: name; " +
					"save_draft: name+content or workspace_path; publish: knowledge_id+name+content; " +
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

// NewTools exposes the 7 focused model-facing tools backed directly by
// Service methods with shared principal validation, authorization,
// idempotency, schema SSOT and confirmation handling.
func NewTools(service *Service) []types.Tool {
	var docsSvc *delivery.Service
	var issuesSvc *issues.Service
	if service != nil {
		service.ensureInit()
		docsSvc = service.deliverySvc
		issuesSvc = service.issuesSvc
	}
	sharedProps := shared.KnowledgeToolPropertySchemas()
	out := make([]types.Tool, 0, len(focusedToolSpecs)+2)
	out = append(out, delivery.NewKnowledgeDocumentsTool(docsSvc), issues.NewIssuesTool(issuesSvc))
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
			service:     service,
		})
	}
	return out
}

type focusedTool struct {
	name, description string
	parameters        json.RawMessage
	fields            map[string]json.RawMessage
	required          []string
	service           *Service
}

// Name returns the tool identifier.
func (t *focusedTool) Name() string { return t.name }

// Description returns the tool description for the model.
func (t *focusedTool) Description() string { return t.description }

// Parameters returns the JSON schema for tool arguments.
func (t *focusedTool) Parameters() json.RawMessage {
	return append(json.RawMessage(nil), t.parameters...)
}

type contactsToolInput struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
}

type knowledgePreviewInput struct {
	WorkspacePath     string `json:"workspace_path"`
	WorkspaceRevision string `json:"workspace_revision"`
	Action            string `json:"action"`
	KnowledgeBaseID   string `json:"knowledge_base_id"`
	KnowledgeID       string `json:"knowledge_id"`
	Name              string `json:"name"`
	Content           string `json:"content"`
}

type knowledgeConfirmInput struct {
	ProposalID string `json:"proposal_id"`
	Decision   string `json:"decision"`
}

type reportToolInput struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Kind            string `json:"kind"`
	Status          string `json:"status"`
	Keyword         string `json:"keyword"`
	From            string `json:"from"`
	To              string `json:"to"`
	Page            int    `json:"page"`
	PageSize        int    `json:"page_size"`
	Format          string `json:"format"`
}

func decodeFocusedObject(
	args json.RawMessage,
	toolName string,
	fields map[string]json.RawMessage,
	required []string,
) error {
	var input map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(args))
	if decoder.Decode(&input) != nil || input == nil {
		return shared.ArgumentError("Supply one JSON object matching this focused tool's parameters.")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return shared.ArgumentError("Supply exactly one JSON object.")
	}
	for field := range input {
		if toolName == ToolKnowledgePreview && (field == "workspace_path" || field == "workspace_revision") {
			var action, path string
			if json.Unmarshal(input["action"], &action) != nil || action != "save_draft" ||
				json.Unmarshal(input["workspace_path"], &path) != nil || strings.TrimSpace(path) == "" {
				return shared.ArgumentError("workspace_path and optional workspace_revision are only for save_draft. Supply a nonblank project path.")
			}
		}
		if _, ok := fields[field]; !ok {
			detail := "Use only this focused tool's declared fields; do not supply operation, identity or fields belonging to another tool."
			if toolName == ToolKnowledgePreview && field == "scope_id" {
				detail = "Remove scope_id: the server uses the current verified conversation. " +
					"If the user requested a different scope, explain that it cannot be changed from here."
			}
			return shared.ArgumentError(detail)
		}
	}
	for _, field := range required {
		var value string
		if json.Unmarshal(input[field], &value) != nil || strings.TrimSpace(value) == "" {
			if toolName == ToolKnowledgePreview && field == "action" {
				return shared.ArgumentError("octo_knowledge_preview requires action (for example action=create_kb with name). Use the values described in this tool's parameters; do not report this as a permission denial.")
			}
			return shared.ArgumentError(toolName + " requires " + field + ". Use the values described in this tool's parameters; do not report this as a permission denial.")
		}
	}
	return nil
}

// Execute runs the tool with the supplied arguments.
func (t *focusedTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	principal, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := decodeFocusedObject(args, t.name, t.fields, t.required); err != nil {
		return shared.ToolResult(nil, err)
	}
	switch t.name {
	case ToolConfiguration:
		result, execErr := t.service.Configuration(ctx)
		return shared.ToolResult(result, execErr)
	case ToolContacts:
		return t.executeContacts(ctx, args)
	case ToolKnowledgePreview:
		return t.executeKnowledgePreview(ctx, principal, args)
	case ToolKnowledgeConfirm:
		return t.executeKnowledgeConfirm(ctx, args)
	case ToolReport:
		return t.executeReport(ctx, args)
	default:
		return shared.ToolResult(nil, ErrInvalid)
	}
}

func (t *focusedTool) executeContacts(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var in contactsToolInput
	if err := shared.DecodeTypedArgs(args, &in); err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := shared.ValidateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return shared.ToolResult(nil, err)
	}
	result, err := t.service.Contacts(ctx, in.KnowledgeBaseID)
	return shared.ToolResult(result, err)
}

func (t *focusedTool) executeKnowledgePreview(
	ctx context.Context,
	principal Principal,
	args json.RawMessage,
) (*types.ToolResult, error) {
	var in knowledgePreviewInput
	if err := shared.DecodeTypedArgs(args, &in); err != nil {
		return shared.ToolResult(nil, err)
	}
	in.KnowledgeBaseID = shared.DefaultKnowledgeTarget(ToolKnowledgePreview, in.Action, in.KnowledgeBaseID, principal)
	switch in.Action {
	case "create_kb", "rename", "save_draft", "publish", "delete_document", "bind", "unbind", "delete_kb":
	default:
		return shared.ToolResult(nil, shared.ArgumentError("octo_knowledge_preview requires action. Choose one of: "+shared.ManagementActions+". To create a knowledge base send action=create_kb and name. Resolve IDs using octo_configuration, not by asking the user for internal fields."))
	}
	if in.Action != "create_kb" {
		if err := shared.RequireToolText("knowledge_base_id", in.KnowledgeBaseID, 128, shared.KBResolutionHint); err != nil {
			return shared.ToolResult(nil, err)
		}
	}
	inline := in.Action == "publish" || (in.Action == "save_draft" && in.WorkspacePath == "")
	if in.Action == "create_kb" || in.Action == "rename" || inline {
		if err := shared.RequireToolText("name", in.Name, 300, "Use the knowledge base or document name from the user's intent; name is separate from an issue title."); err != nil {
			return shared.ToolResult(nil, err)
		}
	}
	if inline {
		if err := shared.RequireToolText("content", in.Content, 200000, "Use the exact document content. Retrieve existing content before publication; clarify missing material instead of inventing it."); err != nil {
			return shared.ToolResult(nil, err)
		}
	}
	if in.Action == "publish" || in.Action == "delete_document" {
		if err := shared.RequireToolText("knowledge_id", in.KnowledgeID, 128, "Resolve the intended document using octo_knowledge_documents; do not ask the user for backend IDs."); err != nil {
			return shared.ToolResult(nil, err)
		}
	}
	if err := shared.ValidateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := shared.ValidateIDField("knowledge_id", in.KnowledgeID); err != nil {
		return shared.ToolResult(nil, err)
	}
	result, err := t.service.Propose(ctx, ManagementInput{
		WorkspacePath:     in.WorkspacePath,
		WorkspaceRevision: in.WorkspaceRevision,
		Action:            in.Action,
		KnowledgeBaseID:   in.KnowledgeBaseID,
		KnowledgeID:       in.KnowledgeID,
		Name:              in.Name,
		Content:           in.Content,
	})
	res, toolErr := shared.ToolResult(result, err)
	if toolErr != nil {
		return nil, toolErr
	}
	if err := shared.EnrichProposalResult(res, true); err != nil {
		return nil, err
	}
	return res, nil
}

func (t *focusedTool) executeKnowledgeConfirm(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var in knowledgeConfirmInput
	if err := shared.DecodeTypedArgs(args, &in); err != nil {
		return shared.ToolResult(nil, err)
	}
	if in.Decision != "confirm" && in.Decision != "cancel" {
		return shared.ToolResult(nil, shared.ArgumentError("decision must be confirm or cancel, matching the same user's actual decision."))
	}
	if err := shared.RequireToolText("proposal_id", in.ProposalID, 128, "Use the OP-ID returned by octo_knowledge_preview. Confirmation must come from the same user's actual message in this conversation."); err != nil {
		return shared.ToolResult(nil, err)
	}
	result, err := t.service.Confirm(ctx, in.ProposalID, in.Decision == "cancel")
	res, toolErr := shared.ToolResult(result, err)
	if toolErr != nil {
		return nil, toolErr
	}
	if err := shared.EnrichProposalResult(res, false); err != nil {
		return nil, err
	}
	return res, nil
}

func (t *focusedTool) executeReport(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var in reportToolInput
	if err := shared.DecodeTypedArgs(args, &in); err != nil {
		return shared.ToolResult(nil, err)
	}
	if in.Format != "" && in.Format != "text" && in.Format != "markdown" && in.Format != "html" && in.Format != "csv" {
		return shared.ToolResult(nil, shared.ArgumentError("format must be text, markdown, html or csv."))
	}
	fromTime, toTime, err := shared.ValidateIssueFilterArgs(in.Kind, in.Status, in.Keyword, in.Page, in.PageSize, in.From, in.To)
	if err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := shared.ValidateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return shared.ToolResult(nil, err)
	}
	f := IssueFilter{
		KnowledgeBaseID: in.KnowledgeBaseID,
		Kind:            in.Kind,
		Status:          in.Status,
		Keyword:         in.Keyword,
		From:            fromTime,
		To:              toTime,
		Page:            in.Page,
		PageSize:        in.PageSize,
	}
	result, err := deliverReportArtifact(ctx, t.service, f, in.Format)
	return shared.ToolResult(result, err)
}

func deliverReportArtifact(ctx context.Context, service *Service, filter IssueFilter, format string) (any, error) {
	originalPrincipal, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	ctx = WithReportAuthority(ctx, originalPrincipal)
	report, err := service.Report(ctx, filter)
	if err == nil {
		err = ValidateReportAuthority(ctx)
	}
	if err != nil {
		return nil, err
	}
	if format == "" || format == "text" {
		return report, nil
	}
	file, err := ReportFile(report, format)
	if err != nil {
		return nil, err
	}
	carrier, ok := shared.TurnCarrierFromContext(ctx)
	if !ok || carrier.ReportSink == nil {
		return nil, shared.ErrInvalid
	}
	if err = carrier.ReportSink(ctx, file); err != nil {
		return nil, shared.ErrConflict
	}
	return map[string]any{
		"counts":    report.Counts,
		"total":     report.Total,
		"truncated": report.Truncated,
		"scope":     report.Scope,
		"from":      report.From,
		"to":        report.To,
		"notice":    report.Notice,
		"file_name": file.Name,
		"delivered": true,
	}, nil
}
