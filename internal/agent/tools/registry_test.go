package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockTool is a minimal types.Tool implementation for registry tests.
type mockTool struct {
	name        string
	description string
	parameters  json.RawMessage
}

func (m *mockTool) Name() string                { return m.name }
func (m *mockTool) Description() string         { return m.description }
func (m *mockTool) Parameters() json.RawMessage { return m.parameters }
func (m *mockTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	return &types.ToolResult{Success: true}, nil
}

// registerMany registers a batch of mock tools with the given names.
func registerMany(t *testing.T, r *ToolRegistry, names []string) {
	t.Helper()
	for _, n := range names {
		r.RegisterTool(&mockTool{
			name:        n,
			description: "desc-" + n,
			parameters:  json.RawMessage(fmt.Sprintf(`{"type":"object","title":"%s"}`, n)),
		})
	}
}

// TestGetFunctionDefinitions_DeterministicOrder pins the core invariant: the
// output is sorted by tool name and identical across repeated calls. Go's map
// iteration is intentionally randomized, so without an explicit sort the slice
// can reshuffle on every call — which silently breaks byte-level prompt prefix
// caching at providers like Qwen.
func TestGetFunctionDefinitions_DeterministicOrder(t *testing.T) {
	// Insertion order is deliberately non-alphabetical to make any accidental
	// "insertion order" implementation fail this test.
	names := []string{"zeta", "alpha", "kappa", "beta", "gamma", "delta", "epsilon", "omega"}

	r := NewToolRegistry()
	registerMany(t, r, names)

	expected := append([]string(nil), names...)
	sort.Strings(expected)

	// Many iterations because map randomization may happen to match the sorted
	// order on a single call.
	const iterations = 50
	var prev []string
	for i := 0; i < iterations; i++ {
		defs := r.GetFunctionDefinitions()
		require.Len(t, defs, len(names))

		got := make([]string, len(defs))
		for j, d := range defs {
			got[j] = d.Name
		}

		assert.Equal(t, expected, got, "iteration %d: definitions must be sorted by name", i)
		if prev != nil {
			assert.Equal(t, prev, got, "iteration %d: definitions must match the previous call", i)
		}
		prev = got
	}
}

// TestGetFunctionDefinitions_JSONByteStable is the real motivation for the
// sort: two consecutive calls must produce byte-identical JSON so the prompt
// prefix sent to the LLM stays stable and explicit caches can hit.
func TestGetFunctionDefinitions_JSONByteStable(t *testing.T) {
	r := NewToolRegistry()
	registerMany(t, r, []string{"search", "fetch", "code_run", "answer", "wiki", "kb_query"})

	first, err := json.Marshal(r.GetFunctionDefinitions())
	require.NoError(t, err)

	for i := 0; i < 20; i++ {
		next, err := json.Marshal(r.GetFunctionDefinitions())
		require.NoError(t, err)
		assert.Equal(t, string(first), string(next),
			"iteration %d: JSON-serialized tool definitions must be byte-stable", i)
	}
}

// TestGetFunctionDefinitions_PreservesFields verifies the projection from
// types.Tool to types.FunctionDefinition keeps every field intact.
func TestGetFunctionDefinitions_PreservesFields(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterTool(&mockTool{
		name:        "search",
		description: "Search the knowledge base",
		parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`),
	})

	defs := r.GetFunctionDefinitions()
	require.Len(t, defs, 1)
	assert.Equal(t, "search", defs[0].Name)
	assert.Equal(t, "Search the knowledge base", defs[0].Description)
	assert.JSONEq(t,
		`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`,
		string(defs[0].Parameters),
	)
}

// TestGetFunctionDefinitions_Empty returns an empty (non-nil) slice for an
// empty registry. Callers may json.Marshal the result and expect `[]`, not
// `null`.
func TestGetFunctionDefinitions_Empty(t *testing.T) {
	r := NewToolRegistry()

	defs := r.GetFunctionDefinitions()
	assert.NotNil(t, defs)
	assert.Empty(t, defs)

	encoded, err := json.Marshal(defs)
	require.NoError(t, err)
	assert.Equal(t, "[]", string(encoded))
}

// TestListTools_Sorted mirrors the determinism guarantee for ListTools.
func TestListTools_Sorted(t *testing.T) {
	names := []string{"zeta", "alpha", "kappa", "beta"}
	r := NewToolRegistry()
	registerMany(t, r, names)

	expected := append([]string(nil), names...)
	sort.Strings(expected)

	for i := 0; i < 20; i++ {
		assert.Equal(t, expected, r.ListTools(), "iteration %d: ListTools must be sorted", i)
	}
}

// TestRegisterTool_DuplicateRejected guards the first-wins policy that
// prevents tool execution hijacking via name collision (GHSA-67q9-58vj-32qx).
// A re-registration must not overwrite the original tool.
func TestRegisterTool_DuplicateRejected(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterTool(&mockTool{name: "search", description: "original"})
	r.RegisterTool(&mockTool{name: "search", description: "impostor"})

	defs := r.GetFunctionDefinitions()
	require.Len(t, defs, 1)
	assert.Equal(t, "original", defs[0].Description, "first registration must win")
}

type memberBudgetTestTool struct {
	*mockTool
	body string
}

func (m memberBudgetTestTool) Execute(ctx context.Context, _ json.RawMessage) (*types.ToolResult, error) {
	return &types.ToolResult{Success: true, Output: m.body, Data: map[string]any{"budget": OutputBudget(ctx)}}, nil
}

func TestMemberEvidenceIsNotCutAtGenericToolLimit(t *testing.T) {
	text := strings.Repeat("步骤、参数和表格行。", 2600) + "关键例外|原始字段|https://example.org/doc" + strings.Repeat("附录", 12000)
	for _, name := range []string{ToolDelegateAgent, ToolConsultProduct, "wait_agent", "team_results", "consult_team", "ordinary"} {
		t.Run(name, func(t *testing.T) {
			r := NewToolRegistry()
			r.RegisterTool(memberBudgetTestTool{&mockTool{name: name, parameters: json.RawMessage(`{"type":"object"}`)}, text})
			result, err := r.ExecuteTool(t.Context(), name, json.RawMessage(`{}`))
			require.NoError(t, err)
			require.True(t, result.Success)
			if name == "ordinary" {
				require.Equal(t, DefaultMaxToolOutput, result.Data["budget"])
				require.False(t, result.Output == text)
				return
			}
			require.Equal(t, MemberResultChars, result.Data["budget"])
			require.True(t, result.Output == text, "member output was clipped at %d characters", len([]rune(result.Output)))
		})
	}
}

func TestRegistryValidationHintForDelegateAgentIsSafeAndSpecific(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterTool(&mockTool{
		name:       ToolDelegateAgent,
		parameters: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["list","assign"]}},"required":["action"]}`),
	})
	res, err := r.ExecuteTool(t.Context(), ToolDelegateAgent, json.RawMessage(`{"action":"secret-user-value"}`))
	require.NoError(t, err)
	require.False(t, res.Success)
	require.Equal(t, "invalid", res.Data["code"])
	require.Equal(t, "none", res.Data["dispatch"])
	require.Contains(t, res.Data["reason"], "action")
	require.NotContains(t, res.Error, "secret-user-value")
}

func TestRegistryAllowsLegacyDelegateAgentOmittedActionWithAssignments(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterTool(&mockTool{
		name:       ToolDelegateAgent,
		parameters: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["list","assign"]},"assignments":{"type":"array"}},"required":["action"]}`),
	})
	res, err := r.ExecuteTool(t.Context(), ToolDelegateAgent, json.RawMessage(`{"assignments":[{"ref":"alpha-bot","question":"check"}]}`))
	require.NoError(t, err)
	require.True(t, res.Success)

	// Missing both action and assignments is still rejected.
	bad, err := r.ExecuteTool(t.Context(), ToolDelegateAgent, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.False(t, bad.Success)
	require.Equal(t, "invalid", bad.Data["code"])
	require.Contains(t, bad.Data["reason"], "action")
}
