package agent

import (
	"context"
	"encoding/json"
	"testing"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type captureArgsTool struct {
	agenttools.BaseTool
	gotRaw  []json.RawMessage
	gotArgs []map[string]any
}

func (t *captureArgsTool) Execute(_ context.Context, raw json.RawMessage) (*types.ToolResult, error) {
	t.gotRaw = append(t.gotRaw, append(json.RawMessage(nil), raw...))
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	t.gotArgs = append(t.gotArgs, parsed)
	return &types.ToolResult{Success: true, Output: "ok"}, nil
}

func TestDSMLToolArgumentSanitizationAndPreambleBacktickRecovery(t *testing.T) {
	t.Run("runToolCallAnswered strips leaked trailing DSML fragments before tool execution", func(t *testing.T) {
		engine := newTestEngine(t, &mockChat{})
		engine.toolRegistry = agenttools.NewToolRegistry()
		searchTool := &captureArgsTool{
			BaseTool: agenttools.NewBaseTool(agenttools.ToolSearchKnowledge, "search", json.RawMessage(`{"type":"object"}`)),
		}
		engine.toolRegistry.RegisterTool(searchTool)

		dirty := "{\"query\":\"synthetic query</\u200b｜DSML｜parameter>\\n<|DSML|parameter name=\\\"limit\\\" string=\\\"false\\\">5</|DSML|parameter>\\n</｜DSML｜invoke>\\n</｜DSML｜function_calls>\"}"
		step := &types.AgentStep{}
		susp := engine.executeSingleToolCall(
			context.Background(),
			types.LLMToolCall{
				ID:   "call-dsml-1",
				Type: "function",
				Function: types.FunctionCall{
					Name:      agenttools.ToolSearchKnowledge,
					Arguments: dirty,
				},
			},
			0, step, 0, 1, "sess-synth", "msg-synth",
		)
		require.Nil(t, susp)
		require.Len(t, step.ToolCalls, 1)
		require.NotNil(t, step.ToolCalls[0].Result)
		require.True(t, step.ToolCalls[0].Result.Success)
		require.Len(t, searchTool.gotArgs, 1)
		require.Equal(t, "synthetic query", searchTool.gotArgs[0]["query"])
		require.Equal(t, "synthetic query", step.ToolCalls[0].Args["query"])
	})

	t.Run("runToolCallAnswered preserves legitimate markdown and code payloads discussing DSML", func(t *testing.T) {
		engine := newTestEngine(t, &mockChat{})
		engine.toolRegistry = agenttools.NewToolRegistry()
		writeTool := &captureArgsTool{
			BaseTool: agenttools.NewBaseTool(agenttools.ToolWriteSandboxFile, "write", json.RawMessage(`{"type":"object"}`)),
		}
		shellTool := &captureArgsTool{
			BaseTool: agenttools.NewBaseTool(agenttools.ToolShellExec, "shell", json.RawMessage(`{"type":"object"}`)),
		}
		engine.toolRegistry.RegisterTool(writeTool)
		engine.toolRegistry.RegisterTool(shellTool)

		docMarkdown := "# Protocol Note\n\n```xml\n<｜DSML｜function_calls>\n<｜DSML｜invoke name=\"search_knowledge\">\n<｜DSML｜parameter name=\"query\" string=\"true\">alpha</｜DSML｜parameter>\n</｜DSML｜invoke>\n</｜DSML｜function_calls>\n```\n"
		writePayload, err := json.Marshal(map[string]any{
			"path":    "/workspace/output/dsml_note.md",
			"content": docMarkdown,
		})
		require.NoError(t, err)

		shellCmd := "echo 'Explain </｜DSML｜parameter> syntax in docs'"
		shellPayload, err := json.Marshal(map[string]any{
			"command": shellCmd,
		})
		require.NoError(t, err)

		step := &types.AgentStep{}
		engine.executeSingleToolCall(
			context.Background(),
			types.LLMToolCall{
				ID:   "call-write-doc",
				Type: "function",
				Function: types.FunctionCall{
					Name:      agenttools.ToolWriteSandboxFile,
					Arguments: string(writePayload),
				},
			},
			0, step, 0, 1, "sess-synth", "msg-synth",
		)
		engine.executeSingleToolCall(
			context.Background(),
			types.LLMToolCall{
				ID:   "call-shell-doc",
				Type: "function",
				Function: types.FunctionCall{
					Name:      agenttools.ToolShellExec,
					Arguments: string(shellPayload),
				},
			},
			1, step, 0, 1, "sess-synth", "msg-synth",
		)

		require.Len(t, writeTool.gotArgs, 1)
		require.Equal(t, docMarkdown, writeTool.gotArgs[0]["content"])
		require.Len(t, shellTool.gotArgs, 1)
		require.Equal(t, shellCmd, shellTool.gotArgs[0]["command"])
	})
}
