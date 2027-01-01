package tools

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitHubReleaseLookupIsConcurrentRead(t *testing.T) {
	if !CanRunConcurrently(ToolGitHubReleaseLookup) {
		t.Fatal("GitHub release lookup is a scoped read and should not serialize unrelated reads")
	}
}

func TestClassifyConcurrencyModes(t *testing.T) {
	doc := operations.Param{Name: "knowledge_id", In: operations.InPath, Key: "id", Type: operations.TypeString, Required: true, Description: "d"}
	cat, err := operations.NewCatalog(
		operations.Operation{
			ID: "knowledge.get", Risk: operations.RiskRead, Method: http.MethodGet, Route: "/api/v1/knowledge/:id", Summary: "get",
			Params: []operations.Param{doc},
			Result: operations.Result{Root: "data", Fields: []operations.Field{{From: "title"}}},
		},
		operations.Operation{
			ID: "knowledge.delete", Risk: operations.RiskDestructive, Method: http.MethodDelete, Route: "/api/v1/knowledge/:id", Summary: "delete",
			Params: []operations.Param{doc},
			Target: &operations.Target{Operation: "knowledge.get", Label: "title"},
		},
	)
	require.NoError(t, err)
	reg := NewToolRegistry()
	reg.RegisterTool(NewRunOperationTool(OperationsRuntime{
		Catalog: cat,
		Access:  operations.Access{Level: types.AssistantAccessConfirm},
	}))
	reg.RegisterTool(NewWriteSandboxFileTool(nil, 4096))

	// Pure reads
	mode, key := ClassifyConcurrency(ToolDataAnalysis, `{"knowledge_id":"doc://1","sql":"SELECT 1"}`, reg)
	assert.Equal(t, ConcurrencyParallel, mode)
	assert.Empty(t, key)

	mode, key = ClassifyConcurrency(ToolRunOperation, `{"operation":"knowledge.get","params":{}}`, reg)
	assert.Equal(t, ConcurrencyParallel, mode)
	assert.Empty(t, key)

	// Non-read operation fails closed to barrier
	mode, _ = ClassifyConcurrency(ToolRunOperation, `{"operation":"knowledge.delete","params":{}}`, reg)
	assert.Equal(t, ConcurrencyBarrier, mode)

	// Keyed sandbox writes normalize relative & absolute paths identically
	m1, k1 := ClassifyConcurrency(ToolWriteSandboxFile, `{"path":"output/report.py","content":"a"}`, reg)
	m2, k2 := ClassifyConcurrency(ToolEditSandboxFile, `{"path":"/workspace/output/report.py","edits":[]}`, reg)
	assert.Equal(t, ConcurrencyKeyed, m1)
	assert.Equal(t, ConcurrencyKeyed, m2)
	assert.Equal(t, "sandbox:/workspace/output/report.py", k1)
	assert.Equal(t, k1, k2)

	// Invalid or missing path fails closed to barrier
	mode, _ = ClassifyConcurrency(ToolWriteSandboxFile, `{"content":"missing path"}`, reg)
	assert.Equal(t, ConcurrencyBarrier, mode)
	mode, _ = ClassifyConcurrency(ToolWriteSandboxFile, `{invalid`, reg)
	assert.Equal(t, ConcurrencyBarrier, mode)

	// ConfirmedTool requiring confirmation fails closed to barrier
	require.NoError(t, reg.RequireConfirmation(ToolWriteSandboxFile, operations.RiskWrite, operations.Access{Level: types.AssistantAccessConfirm}, nil))
	mode, _ = ClassifyConcurrency(ToolWriteSandboxFile, `{"path":"/workspace/a.py","content":"x"}`, reg)
	assert.Equal(t, ConcurrencyBarrier, mode)

	// Keyed wiki writes normalize slug
	mode, key = ClassifyConcurrency(ToolWikiWritePage, `{"slug":" Entity/Foo "}`, nil)
	assert.Equal(t, ConcurrencyKeyed, mode)
	assert.Equal(t, "wiki:entity/foo", key)

	// Thinking and todo_write serialize only against themselves
	mode, key = ClassifyConcurrency(ToolThinking, `{"thought":"step 1"}`, nil)
	assert.Equal(t, ConcurrencyKeyed, mode)
	assert.Equal(t, "thinking", key)
	mode, key = ClassifyConcurrency(ToolTodoWrite, `{}`, nil)
	assert.Equal(t, ConcurrencyKeyed, mode)
	assert.Equal(t, "todo_write", key)

	// Barriers remain barriers
	mode, _ = ClassifyConcurrency(ToolShellExec, `{"command":"ls"}`, nil)
	assert.Equal(t, ConcurrencyBarrier, mode)
	mode, _ = ClassifyConcurrency("unknown_mcp_tool", `{}`, nil)
	assert.Equal(t, ConcurrencyBarrier, mode)
	_ = json.Valid([]byte(`{}`))
}
