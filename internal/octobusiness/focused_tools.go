package octobusiness

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"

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

// NewTools exposes the 7 focused model-facing tools backed directly by
// Service methods with shared principal validation, authorization,
// idempotency, schema SSOT and confirmation handling.
func NewTools(service *Service) []types.Tool {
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

func (t *focusedTool) Name() string        { return t.name }
func (t *focusedTool) Description() string { return t.description }
func (t *focusedTool) Parameters() json.RawMessage {
	return append(json.RawMessage(nil), t.parameters...)
}

type contactsToolInput struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
}

type issuesToolInput struct {
	Action                    string   `json:"action"`
	KnowledgeBaseID           string   `json:"knowledge_base_id"`
	IssueID                   string   `json:"issue_id"`
	Kind                      string   `json:"kind"`
	Title                     string   `json:"title"`
	Description               string   `json:"description"`
	Expected                  string   `json:"expected"`
	Steps                     string   `json:"steps"`
	InputClarificationsNeeded []string `json:"input_clarifications_needed"`
	RetrievalStatus           string   `json:"retrieval_status"`
	Status                    string   `json:"status"`
	Note                      string   `json:"note"`
	Keyword                   string   `json:"keyword"`
	From                      string   `json:"from"`
	To                        string   `json:"to"`
	Page                      int      `json:"page"`
	PageSize                  int      `json:"page_size"`
}

type knowledgePreviewInput struct {
	Action          string `json:"action"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	KnowledgeID     string `json:"knowledge_id"`
	Name            string `json:"name"`
	Content         string `json:"content"`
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
		return argumentError("Supply one JSON object matching this focused tool's parameters.")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return argumentError("Supply exactly one JSON object.")
	}
	for field := range input {
		if _, ok := fields[field]; !ok {
			detail := "Use only this focused tool's declared fields; do not supply operation, identity or fields belonging to another tool."
			if toolName == ToolKnowledgePreview && field == "scope_id" {
				detail = "Remove scope_id: the server uses the current verified conversation. " +
					"If the user requested a different scope, explain that it cannot be changed from here."
			}
			if toolName == ToolIssues && field == "content" {
				detail = "octo_issues uses description for verified issue facts, not content. Use octo_knowledge_preview for document content."
			}
			if toolName == ToolIssues && field == "missing_fields" {
				detail = "Use input_clarifications_needed only for ambiguity in the user's input. A missing knowledge answer is not an input clarification."
			}
			return argumentError(detail)
		}
	}
	for _, field := range required {
		var value string
		if json.Unmarshal(input[field], &value) != nil || strings.TrimSpace(value) == "" {
			if toolName == ToolKnowledgePreview && field == "action" {
				return argumentError("octo_knowledge_preview requires action (for example action=create_kb with name). Use the values described in this tool's parameters; do not report this as a permission denial.")
			}
			return argumentError(toolName + " requires " + field + ". Use the values described in this tool's parameters; do not report this as a permission denial.")
		}
	}
	return nil
}

func decodeTypedArgs(args json.RawMessage, dst any) error {
	if err := json.Unmarshal(args, dst); err != nil {
		return argumentError("Use one JSON object with the declared parameter types and fields. Correct the tool arguments instead of reporting a permission denial.")
	}
	return nil
}

func (t *focusedTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	principal, err := currentPrincipal(ctx)
	if err != nil {
		return toolResult(nil, err)
	}
	if err := decodeFocusedObject(args, t.name, t.fields, t.required); err != nil {
		return toolResult(nil, err)
	}
	switch t.name {
	case ToolConfiguration:
		result, execErr := t.service.Configuration(ctx)
		return toolResult(result, execErr)
	case ToolContacts:
		return t.executeContacts(ctx, args)
	case ToolIssues:
		return t.executeIssues(ctx, principal, args)
	case ToolKnowledgePreview:
		return t.executeKnowledgePreview(ctx, principal, args)
	case ToolKnowledgeConfirm:
		return t.executeKnowledgeConfirm(ctx, args)
	case ToolReport:
		return t.executeReport(ctx, args)
	default:
		return toolResult(nil, ErrInvalid)
	}
}

func (t *focusedTool) executeContacts(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var in contactsToolInput
	if err := decodeTypedArgs(args, &in); err != nil {
		return toolResult(nil, err)
	}
	if err := validateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return toolResult(nil, err)
	}
	result, err := t.service.Contacts(ctx, in.KnowledgeBaseID)
	return toolResult(result, err)
}

func (t *focusedTool) executeIssues(
	ctx context.Context,
	principal Principal,
	args json.RawMessage,
) (*types.ToolResult, error) {
	var in issuesToolInput
	if err := decodeTypedArgs(args, &in); err != nil {
		return toolResult(nil, err)
	}
	switch in.Action {
	case "create":
		in.KnowledgeBaseID = defaultKnowledgeTarget(ToolIssues, in.Action, in.KnowledgeBaseID, principal)
		if err := requireToolText("knowledge_base_id", in.KnowledgeBaseID, 128, kbResolutionHint); err != nil {
			return toolResult(nil, err)
		}
		if err := validateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
			return toolResult(nil, err)
		}
		if in.Kind != "missing" && in.Kind != "bug" && in.Kind != "suggestion" {
			return toolResult(nil, argumentError("octo_issues action=create requires kind: missing, bug or suggestion. "+issueFactsHint))
		}
		if err := requireToolText("title", in.Title, 300, issueFactsHint); err != nil {
			return toolResult(nil, err)
		}
		if err := requireToolText("description", in.Description, 12000, issueFactsHint); err != nil {
			return toolResult(nil, err)
		}
		if in.Kind == "bug" {
			if err := requireToolText("expected", in.Expected, 4000, issueFactsHint); err != nil {
				return toolResult(nil, err)
			}
			if err := requireToolText("steps", in.Steps, 6000, issueFactsHint); err != nil {
				return toolResult(nil, err)
			}
		}
		if in.Kind == "missing" && in.RetrievalStatus != "no_answer" {
			return toolResult(nil, argumentError("A missing-knowledge issue requires retrieval_status=no_answer after an actual successful search without an answer. Search first; service failures are not knowledge gaps."))
		}
		issueIn := IssueInput{
			Kind:            in.Kind,
			KnowledgeBaseID: in.KnowledgeBaseID,
			Title:           in.Title,
			Description:     in.Description,
			Expected:        in.Expected,
			Steps:           in.Steps,
			MissingFields:   in.InputClarificationsNeeded,
			RetrievalStatus: in.RetrievalStatus,
		}
		var result any
		var err error
		if principal.Console {
			result, err = t.service.CreateIssue(ctx, issueIn)
		} else {
			result, err = t.service.ProposeIssue(ctx, issueIn)
		}
		res, toolErr := toolResult(result, err)
		if toolErr != nil {
			return nil, toolErr
		}
		if err := enrichProposalResult(res, true); err != nil {
			return nil, err
		}
		return res, nil
	case "get":
		if err := requireToolText("issue_id", in.IssueID, 128, "Use octo_issues action=list to find the requested issue; do not ask the user for backend IDs."); err != nil {
			return toolResult(nil, err)
		}
		if err := validateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
			return toolResult(nil, err)
		}
		issue, events, err := t.service.GetIssue(ctx, in.IssueID)
		return toolResult(map[string]any{"issue": issue, "events": events}, err)
	case "update":
		if err := requireToolText("issue_id", in.IssueID, 128, "Use octo_issues action=list to find the requested issue; do not ask the user for backend IDs."); err != nil {
			return toolResult(nil, err)
		}
		if in.Status == "" {
			return toolResult(nil, argumentError("octo_issues action=update requires status: open, inprogress, resolved or closed."))
		}
		if in.Status != "open" && in.Status != "inprogress" && in.Status != "resolved" && in.Status != "closed" {
			return toolResult(nil, argumentError("status must be open, inprogress, resolved or closed."))
		}
		if len(in.Note) > 4000 {
			return toolResult(nil, argumentError("note must be no longer than 4000 bytes."))
		}
		if err := validateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
			return toolResult(nil, err)
		}
		result, err := t.service.UpdateIssue(ctx, in.IssueID, IssueUpdate{Status: in.Status, Note: in.Note})
		return toolResult(result, err)
	case "list":
		fromTime, toTime, err := validateIssueFilterArgs(in.Kind, in.Status, in.Keyword, in.Page, in.PageSize, in.From, in.To)
		if err != nil {
			return toolResult(nil, err)
		}
		if err := validateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
			return toolResult(nil, err)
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
		result, err := t.service.ListIssues(ctx, f)
		return toolResult(result, err)
	default:
		return toolResult(nil, argumentError("octo_issues action must be create, list, get or update."))
	}
}

func (t *focusedTool) executeKnowledgePreview(
	ctx context.Context,
	principal Principal,
	args json.RawMessage,
) (*types.ToolResult, error) {
	var in knowledgePreviewInput
	if err := decodeTypedArgs(args, &in); err != nil {
		return toolResult(nil, err)
	}
	in.KnowledgeBaseID = defaultKnowledgeTarget(ToolKnowledgePreview, in.Action, in.KnowledgeBaseID, principal)
	switch in.Action {
	case "create_kb", "rename", "save_draft", "publish", "delete_document", "bind", "unbind", "delete_kb":
	default:
		return toolResult(nil, argumentError("octo_knowledge_preview requires action. Choose one of: "+managementActions+". To create a knowledge base send action=create_kb and name. Resolve IDs using octo_configuration, not by asking the user for internal fields."))
	}
	if in.Action != "create_kb" {
		if err := requireToolText("knowledge_base_id", in.KnowledgeBaseID, 128, kbResolutionHint); err != nil {
			return toolResult(nil, err)
		}
	}
	if in.Action == "create_kb" || in.Action == "rename" || in.Action == "save_draft" || in.Action == "publish" {
		if err := requireToolText("name", in.Name, 300, "Use the knowledge base or document name from the user's intent; name is separate from an issue title."); err != nil {
			return toolResult(nil, err)
		}
	}
	if in.Action == "save_draft" || in.Action == "publish" {
		if err := requireToolText("content", in.Content, 200000, "Use the exact document content. Retrieve existing content before publication; clarify missing material instead of inventing it."); err != nil {
			return toolResult(nil, err)
		}
	}
	if in.Action == "publish" || in.Action == "delete_document" {
		if err := requireToolText("knowledge_id", in.KnowledgeID, 128, "Resolve the intended document using octo_knowledge_documents; do not ask the user for backend IDs."); err != nil {
			return toolResult(nil, err)
		}
	}
	if err := validateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return toolResult(nil, err)
	}
	if err := validateIDField("knowledge_id", in.KnowledgeID); err != nil {
		return toolResult(nil, err)
	}
	result, err := t.service.Propose(ctx, ManagementInput{
		Action:          in.Action,
		KnowledgeBaseID: in.KnowledgeBaseID,
		KnowledgeID:     in.KnowledgeID,
		Name:            in.Name,
		Content:         in.Content,
	})
	res, toolErr := toolResult(result, err)
	if toolErr != nil {
		return nil, toolErr
	}
	if err := enrichProposalResult(res, true); err != nil {
		return nil, err
	}
	return res, nil
}

func (t *focusedTool) executeKnowledgeConfirm(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var in knowledgeConfirmInput
	if err := decodeTypedArgs(args, &in); err != nil {
		return toolResult(nil, err)
	}
	if in.Decision != "confirm" && in.Decision != "cancel" {
		return toolResult(nil, argumentError("decision must be confirm or cancel, matching the same user's actual decision."))
	}
	if err := requireToolText("proposal_id", in.ProposalID, 128, "Use the OP-ID returned by octo_knowledge_preview. Confirmation must come from the same user's actual message in this conversation."); err != nil {
		return toolResult(nil, err)
	}
	result, err := t.service.Confirm(ctx, in.ProposalID, in.Decision == "cancel")
	res, toolErr := toolResult(result, err)
	if toolErr != nil {
		return nil, toolErr
	}
	if err := enrichProposalResult(res, false); err != nil {
		return nil, err
	}
	return res, nil
}

func (t *focusedTool) executeReport(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var in reportToolInput
	if err := decodeTypedArgs(args, &in); err != nil {
		return toolResult(nil, err)
	}
	if in.Format != "" && in.Format != "text" && in.Format != "markdown" && in.Format != "html" && in.Format != "csv" {
		return toolResult(nil, argumentError("format must be text, markdown, html or csv."))
	}
	fromTime, toTime, err := validateIssueFilterArgs(in.Kind, in.Status, in.Keyword, in.Page, in.PageSize, in.From, in.To)
	if err != nil {
		return toolResult(nil, err)
	}
	if err := validateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return toolResult(nil, err)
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
	return toolResult(result, err)
}
