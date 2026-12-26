package octobusiness

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// ToolGroupKnowledgeOperations is the settings group and allowlist preset alias
// that expands to the 7 focused Octo knowledge tools.
const ToolGroupKnowledgeOperations = "octo_knowledge_operations"

// ReportSink delivers a generated report through the current conversation.
type ReportSink func(context.Context, *ReportArtifact) error

func WithReportSink(ctx context.Context, sink ReportSink) context.Context {
	return withTurnCarrier(ctx, func(c *TurnCarrier) {
		c.reportSink = sink
	})
}

var (
	knowledgeSchemaOnce  sync.Once
	knowledgePropSchemas map[string]json.RawMessage
)

// knowledgeToolPropertySchemas is the single source of truth for Octo knowledge
// operation parameter schemas shared by the focused tools.
func knowledgeToolPropertySchemas() map[string]json.RawMessage {
	knowledgeSchemaOnce.Do(func() {
		rawProps := map[string]any{
			"knowledge_base_id": map[string]any{
				"type":        "string",
				"description": "From octo_configuration. May be omitted for create issue only when there is one readable KB, and for rename/save_draft only when there is one manageable KB. Otherwise resolve the intended KB. For create_kb it is an optional readable template; omitting it uses the server default without granting template management.",
			},
			"issue_id": map[string]any{
				"type":        "string",
				"description": "Required for get/update. Resolve it with octo_issues action=list.",
			},
			"proposal_id": map[string]any{
				"type":        "string",
				"description": "Required for confirm/cancel. Use the OP-ID returned by preview; confirm requires the same user to actually send the confirmation.",
			},
			"kind": map[string]any{
				"type":        "string",
				"enum":        []string{"missing", "bug", "suggestion"},
				"description": "Required for create. missing needs verified appropriate evidence with no answer; source-code gaps need a source read, and release/integration gaps need document or source evidence. An outage is not a knowledge gap.",
			},
			"title": map[string]any{
				"type":        "string",
				"description": "Required for create; concise issue title. For knowledge changes use name instead.",
			},
			"description": map[string]any{
				"type":        "string",
				"description": "Required for create; verified facts from the conversation. It does not select a management action or replace action/name/content.",
			},
			"expected":         map[string]any{"type": "string"},
			"steps":            map[string]any{"type": "string"},
			"retrieval_status": map[string]any{"type": "string", "enum": []string{"no_answer", "answered", "error", "not_searched"}},
			"status": map[string]any{
				"type":        "string",
				"enum":        []string{"open", "inprogress", "resolved", "closed"},
				"description": "Required for update; optional filter for list/report.",
			},
			"note":      map[string]any{"type": "string"},
			"keyword":   map[string]any{"type": "string"},
			"from":      map[string]any{"type": "string", "description": "Inclusive RFC3339 timestamp."},
			"to":        map[string]any{"type": "string", "description": "Exclusive RFC3339 timestamp."},
			"page":      map[string]any{"type": "integer", "minimum": 1},
			"page_size": map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"rename", "save_draft", "publish", "delete_document", "create_kb", "bind", "unbind", "delete_kb"},
				"description": "Required. create_kb needs name; rename needs knowledge_base_id+name; save_draft needs knowledge_base_id+name+content (knowledge_id optional for a revision); publish needs knowledge_base_id+knowledge_id+name+content; delete_document needs knowledge_base_id+knowledge_id; bind/unbind/delete_kb need knowledge_base_id. Changes are previewed before confirmation.",
			},
			"knowledge_id": map[string]any{
				"type":        "string",
				"description": "Required for publish/delete_document; optional for save_draft revision. Resolve with document lookup tools.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Knowledge base/document name. Required for create_kb, rename, save_draft and publish.",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Exact document body, required for save_draft and publish. Retrieve existing content before proposing publication; do not invent missing facts.",
			},
		}
		knowledgePropSchemas = make(map[string]json.RawMessage, len(rawProps))
		for k, v := range rawProps {
			encoded, err := json.Marshal(v)
			if err != nil {
				panic(err)
			}
			knowledgePropSchemas[k] = encoded
		}
	})
	return maps.Clone(knowledgePropSchemas)
}

func toolResult(result any, err error) (*types.ToolResult, error) {
	if err != nil {
		result := &types.ToolResult{Success: false, Error: err.Error()}
		var invalid *toolArgumentError
		if errors.As(err, &invalid) {
			result.Data = map[string]any{"error_code": "invalid_arguments", "retryable": true}
		}
		return result, nil
	}
	b, e := json.Marshal(result)
	if e != nil {
		return nil, e
	}
	data := map[string]any{"result": result}
	if obj, ok := result.(map[string]any); ok {
		if file, exists := obj["report_file"]; exists {
			data["report_file"] = file
		}
	}
	return &types.ToolResult{Success: true, Output: string(b), Data: data}, nil
}

// These flat argument checks deliberately do not inspect or infer permissions.
// Services remain authoritative; in particular a new KB need not already occur
// in ManageKnowledgeBaseIDs when the current scope permits creation.
type toolArgumentError struct{ detail string }

func (e *toolArgumentError) Error() string { return "invalid tool arguments: " + e.detail }
func (*toolArgumentError) Unwrap() error   { return ErrInvalid }
func argumentError(detail string) error    { return &toolArgumentError{detail: detail} }

const (
	managementActions = "create_kb, rename, save_draft, publish, delete_document, bind, unbind, delete_kb"
	kbResolutionHint  = "Call octo_configuration to resolve the intended knowledge base name/ID; do not ask the user for backend IDs."
	issueFactsHint    = "Use facts already supplied by the user; clarify genuinely missing facts before registering."
)

func requireToolText(field, value string, max int, guidance string) error {
	if !validText(value, max) {
		return argumentError(field + " is required, must not be blank, and must fit the field length limit. " + guidance)
	}
	return nil
}

func validateIDField(name, value string) error {
	if value != "" && (!validText(value, 128) || strings.TrimSpace(value) != value) {
		return argumentError(name + " must be a nonblank ID from configuration or lookup results, not a display name or an arbitrary value.")
	}
	return nil
}

func validateIssueFilterArgs(kind, status, keyword string, page, pageSize int, fromStr, toStr string) (*time.Time, *time.Time, error) {
	if kind != "" && kind != "missing" && kind != "bug" && kind != "suggestion" {
		return nil, nil, argumentError("kind must be missing, bug or suggestion, or omitted when no filter is needed.")
	}
	if page < 0 || page > 100000 || pageSize < 0 || pageSize > 200 {
		return nil, nil, argumentError("page must be within 1..100000 and page_size within 1..200, or omit them for defaults.")
	}
	if len(keyword) > 500 {
		return nil, nil, argumentError("keyword must be no longer than 500 bytes.")
	}
	if status != "" && status != "open" && status != "inprogress" && status != "resolved" && status != "closed" {
		return nil, nil, argumentError("status must be open, inprogress, resolved or closed.")
	}
	return parseRFC3339Range(fromStr, toStr)
}

func parseRFC3339Range(fromStr, toStr string) (*time.Time, *time.Time, error) {
	var fromTime, toTime *time.Time
	if fromStr != "" {
		v, err := time.Parse(time.RFC3339, fromStr)
		if err != nil {
			return nil, nil, argumentError("from must be an inclusive RFC3339 timestamp with timezone.")
		}
		fromTime = &v
	}
	if toStr != "" {
		v, err := time.Parse(time.RFC3339, toStr)
		if err != nil {
			return nil, nil, argumentError("to must be an exclusive RFC3339 timestamp with timezone.")
		}
		toTime = &v
	}
	if fromTime != nil && toTime != nil && !toTime.After(*fromTime) {
		return nil, nil, argumentError("to must be later than from; the start is inclusive and end exclusive.")
	}
	return fromTime, toTime, nil
}

// Resolve only unambiguous defaults from the freshly verified principal. This
// selects an already-authorized target; it never changes grants or widens scope.
func defaultKnowledgeTarget(toolName, action, explicit string, principal Principal) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if toolName == ToolIssues && action == "create" && len(principal.KnowledgeBaseIDs) == 1 {
		return principal.KnowledgeBaseIDs[0]
	}
	if toolName == ToolKnowledgePreview && (action == "rename" || action == "save_draft") && len(principal.ManageKnowledgeBaseIDs) == 1 {
		return principal.ManageKnowledgeBaseIDs[0]
	}
	return explicit
}

func deliverReportArtifact(ctx context.Context, service *Service, filter IssueFilter, format string) (any, error) {
	originalPrincipal, err := currentPrincipal(ctx)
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
	carrier, ok := turnCarrierFromContext(ctx)
	if !ok || carrier.reportSink == nil {
		return nil, errors.New("file delivery is unavailable in this conversation")
	}
	if err = carrier.reportSink(ctx, file); err != nil {
		return nil, errors.New("report delivery failed; the file was not confirmed sent")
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

func enrichProposalResult(result *types.ToolResult, isPreview bool) error {
	if result == nil || !result.Success {
		return nil
	}
	var row map[string]any
	if json.Unmarshal([]byte(result.Output), &row) != nil {
		return nil
	}
	id, ok := row["id"].(string)
	if !ok || !strings.HasPrefix(id, "OP-") {
		return nil
	}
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
	encoded, err := json.Marshal(row)
	if err != nil {
		return err
	}
	result.Output = string(encoded)
	if result.Data == nil {
		result.Data = map[string]any{}
	}
	result.Data["result"] = row
	return nil
}
