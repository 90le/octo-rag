package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type outcomeTool struct {
	BaseTool
	result *types.ToolResult
	err    error
}

func (t *outcomeTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, t.err
}

func TestRegistryPreservesFailureWithoutEncouragingToolHopping(t *testing.T) {
	registry := NewToolRegistry()
	registry.RegisterTool(&outcomeTool{
		BaseTool: NewBaseTool("denied", "", json.RawMessage(`{"type":"object"}`)),
		result:   &types.ToolResult{Success: false, Error: "permission denied"},
	})
	result, err := registry.ExecuteTool(context.Background(), "denied", json.RawMessage(`{}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, "permission denied", result.Error)
}

func TestRegistryRedirectsRetiredSkillTools(t *testing.T) {
	registry := NewToolRegistry()
	for _, name := range []string{LegacyToolExecuteSkillScript, LegacyToolReadSkill, LegacyToolReadSandboxFile} {
		result, err := registry.ExecuteTool(context.Background(), name, json.RawMessage(`{}`))
		require.NoError(t, err)
		require.False(t, result.Success)
		require.Equal(t, RetiredToolReplacement(name), result.Error)
		require.NotContains(t, result.Error, "tool not found")
	}
	result, err := registry.ExecuteTool(context.Background(), "not_a_tool", json.RawMessage(`{}`))
	require.Error(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "tool not found")
}

func TestRegistryNormalizesMissingAndContradictoryResults(t *testing.T) {
	for _, outcome := range []*outcomeTool{
		{result: nil},
		{result: &types.ToolResult{Success: true}, err: errors.New("transport failed")},
	} {
		outcome.BaseTool = NewBaseTool("test", "", json.RawMessage(`{"type":"object"}`))
		registry := NewToolRegistry()
		registry.RegisterTool(outcome)
		result, _ := registry.ExecuteTool(context.Background(), "test", json.RawMessage(`{}`))
		require.NotNil(t, result)
		require.False(t, result.Success)
		require.NotEmpty(t, result.Error)
	}
}

type panickingTool struct{ BaseTool }

func (t *panickingTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	var items []int
	_ = items[len(items)] // index out of range: a runtime panic like a buggy tool would raise
	return nil, nil
}

func TestRegistryRecoversToolPanic(t *testing.T) {
	registry := NewToolRegistry()
	registry.RegisterTool(&panickingTool{BaseTool: NewBaseTool("crashy", "", json.RawMessage(`{"type":"object"}`))})

	result, err := registry.ExecuteTool(context.Background(), "crashy", json.RawMessage(`{}`))
	require.Error(t, err)
	require.NotNil(t, result)
	require.False(t, result.Success)
	require.Equal(t, "tool crashy failed with an internal error", result.Error)
	require.NotContains(t, result.Error, "index out of range")
}

type admittedTool struct {
	BaseTool
	calls                  int
	cancelDuringValidation context.CancelFunc
}

func (t *admittedTool) ValidateArguments(args json.RawMessage) error {
	if t.cancelDuringValidation != nil {
		t.cancelDuringValidation()
	}
	if string(args) == "{}" {
		return errors.New("missing required field")
	}
	return nil
}

func (t *admittedTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	t.calls++
	return &types.ToolResult{Success: true}, nil
}

// Use a tool that deliberately ignores cancellation. A guard/validator may
// return successfully after the turn was canceled, even on a deferred call.
func TestRegistryLastExecutionBoundary(t *testing.T) {
	for _, tc := range []string{"direct", "deferred", "invalid", "revoked", "removed", "cancel_guard", "cancel_validation", "expired"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			registry := NewToolRegistry()
			tool := &admittedTool{BaseTool: NewBaseTool("probe", "", json.RawMessage(`{"type":"object"}`))}
			if tc == "deferred" || tc == "cancel_guard" {
				registry.RegisterDeferredTool(tool)
				require.Empty(t, registry.GetModelFunctionDefinitions())
			} else {
				registry.RegisterTool(tool)
			}
			args := json.RawMessage(`{"id":"1"}`)
			deny := errors.New("revoked")
			switch tc {
			case "invalid":
				args = json.RawMessage(`{}`)
			case "revoked":
				registry.SetExecutionGuard(func(context.Context, types.Tool) error { return deny })
			case "removed":
				registry.RestrictTools(nil)
			case "cancel_guard":
				registry.SetExecutionGuard(func(context.Context, types.Tool) error { cancel(); return nil })
			case "cancel_validation":
				tool.cancelDuringValidation = cancel
			case "expired":
				expired, stop := context.WithTimeout(ctx, 0)
				defer stop()
				ctx = expired
			}
			got, err := registry.ExecuteTool(ctx, "probe", args)
			if tc == "direct" || tc == "deferred" {
				require.NoError(t, err)
				require.True(t, got.Success)
				require.Equal(t, 1, tool.calls)
				return
			}
			require.Zero(t, tool.calls)
			require.False(t, got.Success)
			switch tc {
			case "cancel_guard", "cancel_validation":
				require.ErrorIs(t, err, context.Canceled)
			case "expired":
				require.ErrorIs(t, err, context.DeadlineExceeded)
			case "revoked":
				require.ErrorIs(t, err, deny)
			case "invalid":
				require.NoError(t, err)
				require.Contains(t, got.Error, "missing required field")
			case "removed":
				require.Error(t, err)
			}
		})
	}
}

func TestRegistryRetiredSkillRespectsIMGrant(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(context.Background(), nil)
	registry := NewToolRegistry()
	for _, available := range []bool{false, true} {
		if available {
			registry.RegisterTool(NewIMSkillExecTool(nil, nil, nil))
		}
		result, err := registry.ExecuteTool(ctx, LegacyToolExecuteSkillScript, json.RawMessage(`{}`))
		require.NoError(t, err)
		require.False(t, result.Success)
		require.NotContains(t, result.Error, ToolShellExec)
		require.Equal(t, available, strings.Contains(result.Error, ToolExecuteApprovedSkill))
	}
	result, err := registry.ExecuteTool(ctx, ToolExecuteApprovedSkill, json.RawMessage(`{"skill_name":"report","script":"report.py"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "unavailable")
}

// Compare serialized model inputs with identical synthetic tools. This is
// a context-size check, not a model-specific token or latency estimate.
func TestRegistryDeferredContextCost(t *testing.T) {
	ctx := catalogTestContext()
	service := &types.MCPService{ID: "docs", Name: "Reports", Description: "Report templates", Enabled: true}
	measure := func(direct bool) (int, int) {
		catalog := newMCPCatalog(ctx, []*types.MCPService{service}, nil,
			func(context.Context, *types.MCPService, bool) ([]*MCPTool, error) {
				var exposed []*MCPTool
				for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
					exposed = append(exposed, NewMCPTool(service, &types.MCPTool{
						Name: name, Description: strings.Repeat("Report tool description. ", 32),
						InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
					}, nil, nil, 0))
				}
				return exposed, nil
			}, nil)
		registry := NewToolRegistry()
		installMCPCatalog(registry, catalog)
		if direct {
			registry.PrepareMCPToolsDirect(ctx)
		} else {
			registry.PrepareMCPTools(ctx)
		}
		defs := registry.GetModelFunctionDefinitions()
		payload, err := json.Marshal(defs)
		require.NoError(t, err)
		return len(defs), len(payload)
	}
	deferredCount, deferredBytes := measure(false)
	directCount, directBytes := measure(true)
	t.Logf("initial definitions: deferred %d (%d JSON bytes), direct %d (%d JSON bytes)", deferredCount, deferredBytes, directCount, directBytes)
	require.Equal(t, 1, deferredCount)
	require.Equal(t, 10, directCount)
	require.Less(t, deferredBytes, directBytes)
}
