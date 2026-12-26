package octobusiness

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestToolMissingOrInvalidActionIsRecoverableWithoutManagement(t *testing.T) {
	called := false
	s := &Service{Management: func(context.Context, Principal, ManagementInput, bool) (map[string]any, error) {
		called = true
		return nil, ErrDenied
	}}
	tool := focusedToolByName(t, s, ToolKnowledgePreview)
	for _, payload := range []string{
		`{"name":"New product"}`,
		`{"action":"create","name":"New product"}`,
	} {
		result, err := tool.Execute(principalContext(testPrincipal()), json.RawMessage(payload))
		require.NoError(t, err)
		require.False(t, result.Success)
		require.Equal(t, "invalid_arguments", result.Data["error_code"])
		require.Equal(t, true, result.Data["retryable"])
		require.Contains(t, result.Error, "requires action")
		require.Contains(t, result.Error, "action=create_kb")
		require.NotContains(t, result.Error, ErrDenied.Error())
		require.False(t, called, "missing action must not be delegated as an authorization request")
	}
}

func TestToolRequiredArgumentsFailBeforeServiceDispatch(t *testing.T) {
	s := &Service{} // Any accidental service dispatch would hit missing dependencies.
	principal := testPrincipal()
	principal.KnowledgeBaseIDs = []string{"kb-a", "kb-b"}
	principal.ManageKnowledgeBaseIDs = []string{"kb-a", "kb-b"}
	for _, tc := range []struct{ tool, payload, field string }{
		{ToolIssues, `{}`, "action"},
		{ToolIssues, `{"action":"create","kind":"suggestion","title":"A","description":"B"}`, "knowledge_base_id"},
		{ToolIssues, `{"action":"create","knowledge_base_id":"kb-a","title":"A","description":"B"}`, "kind"},
		{ToolIssues, `{"action":"create","knowledge_base_id":"kb-a","kind":"suggestion","description":"B"}`, "title"},
		{ToolIssues, `{"action":"create","knowledge_base_id":"kb-a","kind":"bug","title":"A","description":"B","expected":"Works"}`, "steps"},
		{ToolIssues, `{"action":"get"}`, "issue_id"},
		{ToolIssues, `{"action":"update","issue_id":"known-issue"}`, "status"},
		{ToolIssues, `{"action":"update","issue_id":"known-issue","status":"done"}`, "status"},
		{ToolKnowledgePreview, `{"action":"create_kb"}`, "name"},
		{ToolKnowledgePreview, `{"action":"rename","name":"New name"}`, "knowledge_base_id"},
		{ToolKnowledgePreview, `{"action":"save_draft","knowledge_base_id":"kb-a","name":"Draft"}`, "content"},
		{ToolKnowledgePreview, `{"action":"publish","knowledge_base_id":"kb-a","name":"Doc","content":"Exact document"}`, "knowledge_id"},
		{ToolKnowledgeConfirm, `{"decision":"confirm"}`, "proposal_id"},
		{ToolKnowledgeConfirm, `{"decision":"cancel"}`, "proposal_id"},
		{ToolReport, `{"format":"pdf"}`, "format"},
		{ToolReport, `{"from":"2026-09-20T10:00:00Z","to":"2026-09-19T10:00:00Z"}`, "to must be later"},
		{ToolReport, `{"from":"yesterday"}`, "from must be"},
	} {
		t.Run(tc.tool+tc.field+tc.payload, func(t *testing.T) {
			result, err := focusedToolByName(t, s, tc.tool).Execute(principalContext(principal), json.RawMessage(tc.payload))
			require.NoError(t, err)
			require.False(t, result.Success)
			require.Equal(t, "invalid_arguments", result.Data["error_code"])
			require.Contains(t, result.Error, tc.field)
			require.NotContains(t, result.Error, ErrDenied.Error())
		})
	}
}

func TestToolRejectsExtraJSONAndKeepsTrustedAdmissionFirst(t *testing.T) {
	result, err := focusedToolByName(t, &Service{}, ToolConfiguration).Execute(principalContext(testPrincipal()), json.RawMessage(`{} {}`))
	require.NoError(t, err)
	require.Contains(t, result.Error, "exactly one JSON object")
	result, err = focusedToolByName(t, &Service{}, ToolKnowledgePreview).Execute(context.Background(), json.RawMessage(`{"name":"New"}`))
	require.NoError(t, err)
	require.Equal(t, ErrDenied.Error(), result.Error)
	require.Nil(t, result.Data, "unauthorized callers do not receive recoverable-argument treatment")
}

func TestToolCorrectCreationStillDelegatesAuthorization(t *testing.T) {
	s := testService(t)
	p := testPrincipal()
	p.ManageKnowledgeBaseIDs = nil
	p.CanManageScope = true
	called := 0
	allowCreation := true
	s.Management = func(_ context.Context, actor Principal, in ManagementInput, preview bool) (map[string]any, error) {
		called++
		require.Empty(t, actor.ManageKnowledgeBaseIDs)
		require.Equal(t, "create_kb", in.Action)
		require.Empty(t, in.KnowledgeBaseID, "creation may select the current authorized template")
		require.True(t, preview, "preview must never execute a write callback")
		if !actor.CanManageScope || !allowCreation {
			return nil, ErrDenied
		}
		return map[string]any{"action": in.Action, "name": in.Name, "notice": "preview only"}, nil
	}
	tool := focusedToolByName(t, s, ToolKnowledgePreview)
	payload := json.RawMessage(`{"action":"create_kb","name":"New product"}`)
	result, err := tool.Execute(principalContext(p), payload)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Equal(t, 1, called)
	var proposal Proposal
	require.NoError(t, json.Unmarshal([]byte(result.Output), &proposal))
	require.Equal(t, "pending", proposal.Status)
	require.True(t, strings.HasPrefix(proposal.ID, "OP-"))
	allowCreation = false
	result, err = tool.Execute(principalContext(p), payload)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, ErrDenied.Error(), result.Error)
	require.Nil(t, result.Data, "real authorization failures must remain real failures")
}

func TestToolSchemaDescribesFlatCreationRecipe(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		}
		Required []string
	}
	tool := focusedToolByName(t, nil, ToolKnowledgePreview)
	require.NoError(t, json.Unmarshal(tool.Parameters(), &schema))
	require.Equal(t, []string{"action"}, schema.Required)
	require.Contains(t, schema.Properties["action"].Description, "create_kb: name")
	require.Contains(t, tool.Description(), "action=create_kb")
	var configSchema struct {
		Required []string
	}
	require.NoError(t, json.Unmarshal(focusedToolByName(t, nil, ToolConfiguration).Parameters(), &configSchema))
	require.Empty(t, configSchema.Required, "do not make action mandatory for read-only configuration")
}

func TestToolSingleReadableKnowledgeBaseDefaultsForIssue(t *testing.T) {
	s := testService(t)
	principal := testPrincipal()
	principal.ManageKnowledgeBaseIDs = nil
	result, err := focusedToolByName(t, s, ToolIssues).Execute(principalContext(principal), json.RawMessage(`{"action":"create","kind":"missing","title":"采购付款周期","description":"已成功检索但资料未说明实际付款周期。","retrieval_status":"no_answer"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	var preview Proposal
	require.NoError(t, json.Unmarshal([]byte(result.Output), &preview))
	require.Equal(t, "kb-a", preview.KnowledgeBaseID)
	require.Equal(t, "pending", preview.Status)
	require.Empty(t, principal.ManageKnowledgeBaseIDs)
}

func TestToolDefaultsSelectOnlyTheExactEligibleSet(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tool     string
		action   string
		read     []string
		manage   []string
		explicit string
		expected string
	}{
		{name: "issue uses one readable", tool: ToolIssues, action: "create", read: []string{"read"}, manage: []string{"managed"}, expected: "read"},
		{name: "rename uses one manageable", tool: ToolKnowledgePreview, action: "rename", read: []string{"read"}, manage: []string{"managed"}, expected: "managed"},
		{name: "draft uses one manageable", tool: ToolKnowledgePreview, action: "save_draft", read: []string{"read"}, manage: []string{"managed"}, expected: "managed"},
		{name: "multiple readable stays unresolved", tool: ToolIssues, action: "create", read: []string{"one", "two"}},
		{name: "multiple manageable stays unresolved", tool: ToolKnowledgePreview, action: "rename", manage: []string{"one", "two"}},
		{name: "read does not grant rename", tool: ToolKnowledgePreview, action: "rename", read: []string{"read"}},
		{name: "management does not grant issue read", tool: ToolIssues, action: "create", manage: []string{"managed"}},
		{name: "explicit foreign target is not rewritten", tool: ToolIssues, action: "create", read: []string{"read"}, explicit: "foreign", expected: "foreign"},
		{name: "new KB template remains optional", tool: ToolKnowledgePreview, action: "create_kb", read: []string{"one", "two"}},
		{name: "destructive target never inferred", tool: ToolKnowledgePreview, action: "delete_kb", manage: []string{"managed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			principal := testPrincipal()
			principal.KnowledgeBaseIDs = tc.read
			principal.ManageKnowledgeBaseIDs = tc.manage
			got := defaultKnowledgeTarget(tc.tool, tc.action, tc.explicit, principal)
			require.Equal(t, tc.expected, got)
			require.Equal(t, tc.read, principal.KnowledgeBaseIDs)
			require.Equal(t, tc.manage, principal.ManageKnowledgeBaseIDs)
		})
	}
}
