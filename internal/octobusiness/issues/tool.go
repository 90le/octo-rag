package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
)

const issuesToolDescription = "Manage and preview registered issues in this conversation using action: create, list, get, or update. " +
	"In Octo, action=create prepares a confirmation preview (or creates directly in console mode) using kind, title, description, and knowledge_base_id. " +
	"knowledge_base_id auto-defaults when only one readable knowledge base is authorized; if multiple readable knowledge bases exist, call octo_configuration or specify knowledge_base_id from the authorized list. " +
	"kind=\"suggestion\" (improvement or document deletion suggestions) and kind=\"bug\" (with steps and expected) do NOT require retrieval_status=\"no_answer\". " +
	"kind=\"missing\" requires retrieval_status=\"no_answer\" ONLY after calling search_knowledge or wiki_search and confirming no answer was found (service errors or unclear user input are not missing knowledge). " +
	"input_clarifications_needed defaults to [] when omitted; use it only for ambiguity in the user's own input. " +
	"Use confirmed facts from the user's description and quoted reply, show the preview with exact confirmation_command and cancellation_command, and resolve issue_id with action=list."

var issuesToolAllowedActions = []string{"create", "list", "get", "update"}

var issuesToolFieldNames = []string{
	"knowledge_base_id",
	"issue_id",
	"kind",
	"title",
	"description",
	"expected",
	"steps",
	"retrieval_status",
	"status",
	"note",
	"keyword",
	"from",
	"to",
	"page",
	"page_size",
}

type issuesTool struct {
	service     *Service
	parameters  json.RawMessage
	fields      map[string]json.RawMessage
	required    []string
	description string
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

// NewIssuesTool constructs a new IssuesTool instance.
func NewIssuesTool(service *Service) types.Tool {
	sharedProps := shared.KnowledgeToolPropertySchemas()
	props := make(map[string]json.RawMessage, len(issuesToolFieldNames)+2)
	for _, field := range issuesToolFieldNames {
		definition, ok := sharedProps[field]
		if !ok || len(definition) == 0 {
			panic("unknown issues tool parameter: " + field)
		}
		props[field] = definition
	}

	overrides := map[string]any{
		"action": map[string]any{
			"type": "string",
			"enum": issuesToolAllowedActions,
			"description": "Required. Must be one of: create, list, get, update. " +
				"create previews an issue using kind, title, description, and knowledge_base_id (auto-defaults when 1 readable KB exists). " +
				"bug also requires steps and expected. list queries issues. get and update require issue_id; update also requires status.",
		},
		"knowledge_base_id": map[string]any{
			"type": "string",
			"description": "Optional when only one readable knowledge base exists (auto-defaulted on create) or when filtering list. " +
				"When multiple readable knowledge bases exist on create, specify one ID from octo_configuration.",
		},
		"kind": map[string]any{
			"type": "string",
			"enum": []string{"missing", "bug", "suggestion"},
			"description": "Required for action=create (optional filter for list). " +
				"Use suggestion for improvement or deletion feedback (no retrieval_status needed); " +
				"use bug for defects (requires steps and expected, no retrieval_status needed); " +
				"use missing ONLY after calling search_knowledge or wiki_search and confirming no answer was found (requires retrieval_status=\"no_answer\").",
		},
		"description": map[string]any{
			"type":        "string",
			"description": "Required for action=create; verified issue facts from the user's message or quoted reply (never pass content).",
		},
		"retrieval_status": map[string]any{
			"type": "string",
			"enum": []string{"no_answer", "answered", "error", "not_searched"},
			"description": "Required ONLY for action=create when kind=\"missing\" (must be \"no_answer\" after calling search_knowledge or wiki_search and confirming no answer was found). " +
				"Not required for kind=\"suggestion\" or kind=\"bug\".",
		},
		"input_clarifications_needed": map[string]any{
			"type":  "array",
			"items": map[string]any{"type": "string"},
			"description": "Optional (defaults to [] when omitted). List only facts unclear in the user's own input (e.g. which product or reproduction steps), " +
				"never the missing knowledge-base answer.",
		},
	}
	for field, definition := range overrides {
		props[field], _ = json.Marshal(definition)
	}

	required := []string{"action"}
	params, _ := json.Marshal(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           props,
		"required":             required,
	})

	return &issuesTool{
		service:     service,
		parameters:  params,
		fields:      props,
		required:    required,
		description: issuesToolDescription,
	}
}

// Name returns the tool identifier.
func (t *issuesTool) Name() string { return shared.ToolIssues }

// Description returns the tool description for the model.
func (t *issuesTool) Description() string { return t.description }

// Parameters returns the JSON schema for tool arguments.
func (t *issuesTool) Parameters() json.RawMessage {
	return append(json.RawMessage(nil), t.parameters...)
}

// Execute runs the tool with the supplied arguments.
func (t *issuesTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	principal, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := decodeIssuesObject(args, t.fields); err != nil {
		return shared.ToolResult(nil, err)
	}
	var in issuesToolInput
	if err := shared.DecodeTypedArgs(args, &in); err != nil {
		return shared.ToolResult(nil, err)
	}
	if in.InputClarificationsNeeded == nil {
		in.InputClarificationsNeeded = []string{}
	}

	switch in.Action {
	case "create":
		return t.executeCreate(ctx, principal, in)
	case "get":
		return t.executeGet(ctx, in)
	case "update":
		return t.executeUpdate(ctx, in)
	case "list":
		return t.executeList(ctx, in)
	default:
		return shared.ToolResult(nil, shared.ArgumentError(
			fmt.Sprintf("unsupported octo_issues action %q; action must be one of: create, list, get, update.", in.Action),
		))
	}
}

func decodeIssuesObject(args json.RawMessage, fields map[string]json.RawMessage) error {
	var input map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(args))
	if decoder.Decode(&input) != nil || input == nil {
		return shared.ArgumentError("Supply one JSON object matching octo_issues parameters.")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return shared.ArgumentError("Supply exactly one JSON object.")
	}
	for field := range input {
		if _, ok := fields[field]; ok {
			continue
		}
		detail := "Use only octo_issues declared fields; do not supply operation, identity, or fields belonging to another tool."
		switch field {
		case "content":
			detail = "octo_issues uses description for verified issue facts, not content. Use octo_knowledge_preview for document content."
		case "missing_fields":
			detail = "octo_issues uses input_clarifications_needed (defaults to [] when omitted), not missing_fields. Use input_clarifications_needed only for ambiguity in the user's input; a missing knowledge answer is not an input clarification."
		}
		return shared.ArgumentError(detail)
	}
	var action string
	if rawAction, ok := input["action"]; !ok || json.Unmarshal(rawAction, &action) != nil || strings.TrimSpace(action) == "" {
		return shared.ArgumentError("octo_issues requires action; choose one of: create, list, get, update. Do not report this as a permission denial.")
	}
	switch action {
	case "create", "list", "get", "update":
		return nil
	default:
		return shared.ArgumentError(fmt.Sprintf("unsupported octo_issues action %q; action must be one of: create, list, get, update.", action))
	}
}

func (t *issuesTool) executeCreate(
	ctx context.Context,
	principal shared.Principal,
	in issuesToolInput,
) (*types.ToolResult, error) {
	in.KnowledgeBaseID = shared.DefaultKnowledgeTarget(shared.ToolIssues, in.Action, in.KnowledgeBaseID, principal)
	if strings.TrimSpace(in.KnowledgeBaseID) == "" {
		return t.missingKnowledgeBaseResult(ctx, principal), nil
	}
	if err := shared.ValidateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return shared.ToolResult(nil, err)
	}
	if in.Kind != "missing" && in.Kind != "bug" && in.Kind != "suggestion" {
		return shared.ToolResult(nil, shared.ArgumentError(
			"octo_issues action=create requires kind: missing, bug, or suggestion. "+
				"Use suggestion for improvement/deletion proposals (no retrieval_status needed), "+
				"bug for defects (requires steps and expected), or missing ONLY after calling search_knowledge or wiki_search and confirming no answer was found. "+
				shared.IssueFactsHint,
		))
	}
	if err := shared.RequireToolText("title", in.Title, 300, shared.IssueFactsHint); err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := shared.RequireToolText("description", in.Description, 12000, shared.IssueFactsHint); err != nil {
		return shared.ToolResult(nil, err)
	}
	if in.Kind == "bug" {
		if err := shared.RequireToolText("expected", in.Expected, 4000, shared.IssueFactsHint); err != nil {
			return shared.ToolResult(nil, err)
		}
		if err := shared.RequireToolText("steps", in.Steps, 6000, shared.IssueFactsHint); err != nil {
			return shared.ToolResult(nil, err)
		}
	}
	if in.Kind == "missing" && in.RetrievalStatus != "no_answer" {
		return shared.ToolResult(nil, shared.ArgumentError(
			`kind="missing" requires retrieval_status="no_answer" ONLY after calling search_knowledge or wiki_search and confirming no answer was found (service/retrieval errors are not knowledge gaps). For improvement or document-deletion suggestions without a search gap, use kind="suggestion" instead (which does not require retrieval_status="no_answer").`,
		))
	}
	if t.service == nil {
		return shared.ToolResult(nil, errors.New("octo_issues service is unavailable"))
	}

	issueIn := shared.IssueInput{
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
	if errors.Is(err, shared.ErrInvalid) && in.Kind == "missing" {
		if !shared.RetrievalReady(ctx) {
			return shared.ToolResult(nil, shared.ArgumentError(
				`kind="missing" requires an actual successful search (search_knowledge or wiki_search) in this turn confirming no answer was found before registering a knowledge gap; unsearched turns or retrieval/service errors cannot be registered as kind="missing". For improvement or deletion proposals, use kind="suggestion" instead.`,
			))
		}
		if !answerevidence.AllowsMissingIssue(ctx) {
			return shared.ToolResult(nil, shared.ArgumentError(
				`kind="missing" requires reading the relevant source, release, or integration evidence before confirming a knowledge gap (search-only without reading the target evidence is insufficient). For improvement or deletion proposals, use kind="suggestion" instead.`,
			))
		}
	}
	res, toolErr := shared.ToolResult(result, err)
	if toolErr != nil {
		return nil, toolErr
	}
	if err := shared.EnrichProposalResult(res, true); err != nil {
		return nil, err
	}
	return res, nil
}

func (t *issuesTool) missingKnowledgeBaseResult(ctx context.Context, principal shared.Principal) *types.ToolResult {
	if len(principal.KnowledgeBaseIDs) == 0 {
		res, _ := shared.ToolResult(nil, shared.ArgumentError(
			"knowledge_base_id is required, and no readable knowledge base is authorized in this conversation. Call octo_configuration to inspect available knowledge bases.",
		))
		return res
	}
	targets := t.readableKBTargets(ctx, principal)
	labels := make([]string, 0, len(targets))
	for _, target := range targets {
		if strings.TrimSpace(target.Name) != "" {
			labels = append(labels, fmt.Sprintf("%s (%s)", target.KnowledgeBaseID, target.Name))
		} else {
			labels = append(labels, target.KnowledgeBaseID)
		}
	}
	res, _ := shared.ToolResult(nil, shared.ArgumentError(
		"Multiple readable knowledge bases exist; call octo_configuration or specify knowledge_base_id from: "+
			strings.Join(labels, ", "),
	))
	if res != nil && res.Data != nil {
		res.Data["readable_knowledge_bases"] = targets
	}
	return res
}

func (t *issuesTool) readableKBTargets(ctx context.Context, principal shared.Principal) []shared.KnowledgeTarget {
	if len(principal.KnowledgeBaseIDs) == 0 {
		return nil
	}
	names := make(map[string]string, len(principal.KnowledgeBaseIDs))
	if t.service != nil && t.service.DB != nil {
		var rows []shared.KnowledgeTarget
		if t.service.DB.WithContext(ctx).Table("knowledge_bases").
			Select("id AS knowledge_base_id, name").
			Where("tenant_id = ? AND id IN ? AND deleted_at IS NULL", principal.TenantID, principal.KnowledgeBaseIDs).
			Order("name, id").Scan(&rows).Error == nil {
			for _, item := range rows {
				names[item.KnowledgeBaseID] = item.Name
			}
		}
	}
	targets := make([]shared.KnowledgeTarget, 0, len(principal.KnowledgeBaseIDs))
	for _, id := range principal.KnowledgeBaseIDs {
		targets = append(targets, shared.KnowledgeTarget{
			KnowledgeBaseID: id,
			Name:            names[id],
		})
	}
	return targets
}

func (t *issuesTool) executeGet(ctx context.Context, in issuesToolInput) (*types.ToolResult, error) {
	if err := shared.RequireToolText("issue_id", in.IssueID, 128, "Use octo_issues action=list to find the requested issue; do not ask the user for backend IDs."); err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := shared.ValidateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return shared.ToolResult(nil, err)
	}
	if t.service == nil {
		return shared.ToolResult(nil, errors.New("octo_issues service is unavailable"))
	}
	issue, events, err := t.service.GetIssue(ctx, in.IssueID)
	return shared.ToolResult(map[string]any{"issue": issue, "events": events}, err)
}

func (t *issuesTool) executeUpdate(ctx context.Context, in issuesToolInput) (*types.ToolResult, error) {
	if err := shared.RequireToolText("issue_id", in.IssueID, 128, "Use octo_issues action=list to find the requested issue; do not ask the user for backend IDs."); err != nil {
		return shared.ToolResult(nil, err)
	}
	if in.Status == "" {
		return shared.ToolResult(nil, shared.ArgumentError("octo_issues action=update requires status: open, inprogress, resolved, or closed."))
	}
	if in.Status != "open" && in.Status != "inprogress" && in.Status != "resolved" && in.Status != "closed" {
		return shared.ToolResult(nil, shared.ArgumentError("status must be open, inprogress, resolved, or closed."))
	}
	if len(in.Note) > 4000 {
		return shared.ToolResult(nil, shared.ArgumentError("note must be no longer than 4000 bytes."))
	}
	if err := shared.ValidateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return shared.ToolResult(nil, err)
	}
	if t.service == nil {
		return shared.ToolResult(nil, errors.New("octo_issues service is unavailable"))
	}
	result, err := t.service.UpdateIssue(ctx, in.IssueID, shared.IssueUpdate{Status: in.Status, Note: in.Note})
	return shared.ToolResult(result, err)
}

func (t *issuesTool) executeList(ctx context.Context, in issuesToolInput) (*types.ToolResult, error) {
	fromTime, toTime, err := shared.ValidateIssueFilterArgs(in.Kind, in.Status, in.Keyword, in.Page, in.PageSize, in.From, in.To)
	if err != nil {
		return shared.ToolResult(nil, err)
	}
	if err := shared.ValidateIDField("knowledge_base_id", in.KnowledgeBaseID); err != nil {
		return shared.ToolResult(nil, err)
	}
	if t.service == nil {
		return shared.ToolResult(nil, errors.New("octo_issues service is unavailable"))
	}
	f := shared.IssueFilter{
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
	return shared.ToolResult(result, err)
}
