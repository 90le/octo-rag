package octobusiness

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIssuesToolSchemaIsSelfExplanatory(t *testing.T) {
	tool := focusedToolByName(t, nil, ToolIssues)
	require.Equal(t, ToolIssues, tool.Name())
	require.Contains(t, tool.Description(), "create")
	require.Contains(t, tool.Description(), "list")
	require.Contains(t, tool.Description(), "get")
	require.Contains(t, tool.Description(), "update")
	require.Contains(t, tool.Description(), `kind="suggestion"`)
	require.Contains(t, tool.Description(), `retrieval_status="no_answer"`)

	var schema struct {
		Type                 string `json:"type"`
		AdditionalProperties bool   `json:"additionalProperties"`
		Required             []string
		Properties           map[string]struct {
			Type        string   `json:"type"`
			Enum        []string `json:"enum"`
			Description string   `json:"description"`
			Items       *struct {
				Type string `json:"type"`
			} `json:"items"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(tool.Parameters(), &schema))
	require.Equal(t, "object", schema.Type)
	require.False(t, schema.AdditionalProperties)
	require.Equal(t, []string{"action"}, schema.Required)

	require.Equal(t, []string{"create", "list", "get", "update"}, schema.Properties["action"].Enum)
	require.Equal(t, []string{"missing", "bug", "suggestion"}, schema.Properties["kind"].Enum)
	require.Equal(t, []string{"no_answer", "answered", "error", "not_searched"}, schema.Properties["retrieval_status"].Enum)
	require.Equal(t, "array", schema.Properties["input_clarifications_needed"].Type)
	require.NotNil(t, schema.Properties["input_clarifications_needed"].Items)
	require.Equal(t, "string", schema.Properties["input_clarifications_needed"].Items.Type)

	require.Contains(t, schema.Properties["retrieval_status"].Description, `kind="missing"`)
	require.Contains(t, schema.Properties["retrieval_status"].Description, `kind="suggestion"`)
	require.Contains(t, schema.Properties["kind"].Description, "search_knowledge")
	require.Contains(t, schema.Properties["input_clarifications_needed"].Description, "defaults to []")
	require.NotContains(t, schema.Properties, "content")
	require.NotContains(t, schema.Properties, "missing_fields")
	require.NotContains(t, schema.Properties, "operation")
}

func TestIssuesToolGQ19SuggestionSucceedsOnFirstCallWithoutRetrievalStatus(t *testing.T) {
	service := testService(t)
	tool := focusedToolByName(t, service, ToolIssues)

	// GQ-19: user proposes deleting an outdated competitor comparison page;
	// no search_knowledge retrieval trace or retrieval_status="no_answer" is needed.
	p := testPrincipal()
	p.ManageKnowledgeBaseIDs = nil
	p.MessageID = "msg-gq19"
	p.MessageText = "帮我登记一条建议：某产品资料中第 14 页存在需删除的旧竞品对比页"
	pCopy := p
	p.Validate = func(context.Context) (Principal, error) { return pCopy, nil }

	ctx := types.WithCaller(context.Background(), types.Caller{TenantID: p.TenantID, UserID: p.UserID, Role: types.TenantRoleViewer})
	ctx = types.WithExecutionTenant(ctx, p.TenantID)
	ctx = WithPrincipal(ctx, p)

	payload := json.RawMessage(`{
		"action": "create",
		"kind": "suggestion",
		"title": "删除某产品资料第14页旧竞品对比页",
		"description": "用户反馈某产品资料中第 14 页存在需删除的旧竞品对比页。"
	}`)
	res, err := tool.Execute(ctx, payload)
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)

	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.Output), &out))
	id, ok := out["proposal_id"].(string)
	require.True(t, ok)
	require.True(t, strings.HasPrefix(id, "OP-"))
	require.Equal(t, id, out["id"])
	require.Equal(t, "pending", out["status"])
	require.Equal(t, "kb-a", out["knowledge_base_id"])
	require.NotEmpty(t, out["expires_at"])
	require.NotEmpty(t, out["expires_at_display"])
	require.Contains(t, out["expires_at_display"], "（北京时间）")
	_, parseErr := time.Parse(time.RFC3339Nano, out["expires_at"].(string))
	require.NoError(t, parseErr)

	var stored Proposal
	require.NoError(t, service.db.Where("id = ?", id).First(&stored).Error)
	var savedPayload issueProposalPayload
	require.NoError(t, json.Unmarshal(stored.Payload, &savedPayload))
	require.Equal(t, "suggestion", savedPayload.Issue.Kind)
	require.Equal(t, "kb-a", savedPayload.Issue.KnowledgeBaseID)
	require.Equal(t, "删除某产品资料第14页旧竞品对比页", savedPayload.Issue.Title)
}

func TestIssuesToolMissingRequiresRetrievalStatusWithClearGuidance(t *testing.T) {
	service := testService(t)
	tool := focusedToolByName(t, service, ToolIssues)

	for _, status := range []string{"", "not_searched", "error", "answered"} {
		t.Run("status_"+status, func(t *testing.T) {
			raw := map[string]any{
				"action":      "create",
				"kind":        "missing",
				"title":       "采购合同付款周期",
				"description": "用户询问采购合同付款周期，但资料中未说明。",
			}
			if status != "" {
				raw["retrieval_status"] = status
			}
			payload, err := json.Marshal(raw)
			require.NoError(t, err)

			res, err := tool.Execute(principalContext(testPrincipal()), payload)
			require.NoError(t, err)
			require.False(t, res.Success)
			require.Equal(t, "invalid_arguments", res.Data["error_code"])
			require.Equal(t, true, res.Data["retryable"])
			require.NotContains(t, res.Error, ErrInvalid.Error())
			require.Contains(t, res.Error, `retrieval_status="no_answer"`)
			require.Contains(t, res.Error, "search_knowledge")
			require.Contains(t, res.Error, "wiki_search")
			require.Contains(t, res.Error, `kind="suggestion"`)
		})
	}

	t.Run("no_answer_without_search_trace_never_returns_invalid_knowledge_operation", func(t *testing.T) {
		p := testPrincipal()
		pCopy := p
		p.Validate = func(context.Context) (Principal, error) { return pCopy, nil }
		ctx := types.WithCaller(context.Background(), types.Caller{TenantID: p.TenantID, UserID: p.UserID, Role: types.TenantRoleViewer})
		ctx = types.WithExecutionTenant(ctx, p.TenantID)
		ctx = WithPrincipal(ctx, p)

		payload := json.RawMessage(`{
			"action": "create",
			"kind": "missing",
			"title": "采购合同付款周期",
			"description": "用户询问采购合同付款周期。",
			"retrieval_status": "no_answer"
		}`)
		res, err := tool.Execute(ctx, payload)
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "invalid_arguments", res.Data["error_code"])
		require.NotContains(t, res.Error, ErrInvalid.Error())
		require.Contains(t, res.Error, "search_knowledge")
		require.Contains(t, res.Error, `kind="suggestion"`)
	})
}

func TestIssuesToolKnowledgeBaseDefaultAndMultiKBGuidance(t *testing.T) {
	service := testService(t)
	tool := focusedToolByName(t, service, ToolIssues)

	t.Run("single_kb_auto_defaults", func(t *testing.T) {
		p := testPrincipal()
		p.KnowledgeBaseIDs = []string{"kb-a"}
		p.ManageKnowledgeBaseIDs = nil

		res, err := tool.Execute(principalContext(p), json.RawMessage(`{
			"action": "create",
			"kind": "suggestion",
			"title": "补充示例",
			"description": "建议补充配置示例。"
		}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
		var out Proposal
		require.NoError(t, json.Unmarshal([]byte(res.Output), &out))
		require.Equal(t, "kb-a", out.KnowledgeBaseID)
	})

	t.Run("multi_kb_omitted_returns_readable_kb_list_with_names", func(t *testing.T) {
		p := testPrincipal()
		p.KnowledgeBaseIDs = []string{"kb-a", "kb-b"}

		res, err := tool.Execute(principalContext(p), json.RawMessage(`{
			"action": "create",
			"kind": "suggestion",
			"title": "补充示例",
			"description": "建议补充配置示例。"
		}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "invalid_arguments", res.Data["error_code"])
		require.Equal(t, true, res.Data["retryable"])
		require.NotContains(t, res.Error, ErrInvalid.Error())
		require.NotContains(t, res.Error, ErrDenied.Error())
		require.Contains(t, res.Error, "Multiple readable knowledge bases exist")
		require.Contains(t, res.Error, "octo_configuration")
		require.Contains(t, res.Error, "knowledge_base_id")
		require.Contains(t, res.Error, "kb-a (Product A)")
		require.Contains(t, res.Error, "kb-b (Product B)")

		targets, ok := res.Data["readable_knowledge_bases"].([]KnowledgeTarget)
		require.True(t, ok)
		require.Equal(t, []KnowledgeTarget{
			{KnowledgeBaseID: "kb-a", Name: "Product A"},
			{KnowledgeBaseID: "kb-b", Name: "Product B"},
		}, targets)
	})

	t.Run("multi_kb_omitted_without_db_falls_back_to_ids", func(t *testing.T) {
		p := testPrincipal()
		p.KnowledgeBaseIDs = []string{"kb-a", "kb-b"}
		bareTool := focusedToolByName(t, &Service{}, ToolIssues)

		res, err := bareTool.Execute(principalContext(p), json.RawMessage(`{
			"action": "create",
			"kind": "suggestion",
			"title": "补充示例",
			"description": "建议补充配置示例。"
		}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "invalid_arguments", res.Data["error_code"])
		require.Contains(t, res.Error, "kb-a")
		require.Contains(t, res.Error, "kb-b")
		require.Contains(t, res.Error, "octo_configuration")
	})

	t.Run("no_readable_kb_returns_actionable_error", func(t *testing.T) {
		p := testPrincipal()
		p.KnowledgeBaseIDs = nil

		res, err := tool.Execute(principalContext(p), json.RawMessage(`{
			"action": "create",
			"kind": "suggestion",
			"title": "补充示例",
			"description": "建议补充配置示例。"
		}`))
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Equal(t, "invalid_arguments", res.Data["error_code"])
		require.Contains(t, res.Error, "knowledge_base_id")
		require.Contains(t, res.Error, "octo_configuration")
	})
}

func TestIssuesToolActionGuidanceAndDefaults(t *testing.T) {
	service := testService(t)
	tool := focusedToolByName(t, service, ToolIssues)
	ctx := principalContext(testPrincipal())

	for _, payload := range []string{
		`{}`,
		`{"action":""}`,
		`{"action":"delete"}`,
		`{"action":"propose"}`,
	} {
		t.Run("bad_action_"+payload, func(t *testing.T) {
			res, err := tool.Execute(ctx, json.RawMessage(payload))
			require.NoError(t, err)
			require.False(t, res.Success)
			require.Equal(t, "invalid_arguments", res.Data["error_code"])
			require.Equal(t, true, res.Data["retryable"])
			require.NotContains(t, res.Error, ErrInvalid.Error())
			require.NotContains(t, res.Error, ErrDenied.Error())
			require.Contains(t, res.Error, "create")
			require.Contains(t, res.Error, "list")
			require.Contains(t, res.Error, "get")
			require.Contains(t, res.Error, "update")
		})
	}

	t.Run("input_clarifications_needed_defaults_to_empty_and_unknown_fields_guided", func(t *testing.T) {
		contentErr, err := tool.Execute(ctx, json.RawMessage(`{"action":"create","kind":"suggestion","title":"改进提示","content":"用description"}`))
		require.NoError(t, err)
		require.False(t, contentErr.Success)
		require.Equal(t, "invalid_arguments", contentErr.Data["error_code"])
		require.Contains(t, contentErr.Error, "description")

		missingFieldsErr, err := tool.Execute(ctx, json.RawMessage(`{"action":"create","missing_fields":["product"]}`))
		require.NoError(t, err)
		require.False(t, missingFieldsErr.Success)
		require.Equal(t, "invalid_arguments", missingFieldsErr.Data["error_code"])
		require.Contains(t, missingFieldsErr.Error, "input_clarifications_needed")

		// Omitted input_clarifications_needed defaults cleanly to [] and succeeds on console create.
		p := testPrincipal()
		p.Console = true
		p.MessageID = "console-msg-1"
		created, err := tool.Execute(principalContext(p), json.RawMessage(`{
			"action": "create",
			"kind": "suggestion",
			"title": "删除过期页",
			"description": "第 14 页存在需删除的旧竞品对比页。"
		}`))
		require.NoError(t, err)
		require.True(t, created.Success, created.Error)
		var issue Issue
		require.NoError(t, json.Unmarshal([]byte(created.Output), &issue))
		require.Equal(t, "suggestion", issue.Kind)

		listed, err := tool.Execute(principalContext(p), json.RawMessage(`{"action":"list"}`))
		require.NoError(t, err)
		require.True(t, listed.Success, listed.Error)
		var page IssuePage
		require.NoError(t, json.Unmarshal([]byte(listed.Output), &page))
		require.EqualValues(t, 1, page.Total)

		got, err := tool.Execute(principalContext(p), json.RawMessage(`{"action":"get","issue_id":"`+issue.ID+`"}`))
		require.NoError(t, err)
		require.True(t, got.Success, got.Error)

		updated, err := tool.Execute(principalContext(p), json.RawMessage(`{"action":"update","issue_id":"`+issue.ID+`","status":"inprogress","note":"已排期处理"}`))
		require.NoError(t, err)
		require.True(t, updated.Success, updated.Error)
	})
}
