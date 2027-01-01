package agent

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type funcTool struct {
	agenttools.BaseTool
	fn func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error)
}

func (f *funcTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	return f.fn(ctx, args)
}

func TestTriStateSchedulerKeyedParallelAndSameKeySerialization(t *testing.T) {
	reg := agenttools.NewToolRegistry()

	// Barrier proves /workspace/a.py and /workspace/b.py execute concurrently.
	bothStarted := make(chan struct{})
	var startOnce sync.Once
	var distinctInFlight atomic.Int32
	var sameKeyMu sync.Mutex
	var sameKeyOrder []string
	var shellSawWrites atomic.Int32
	var completedWrites atomic.Int32

	reg.RegisterTool(&funcTool{
		BaseTool: agenttools.NewBaseTool(agenttools.ToolWriteSandboxFile, "write", json.RawMessage(`{"type":"object"}`)),
		fn: func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
			var in struct {
				Path    string `json:"path"`
				Content string `json:"content"`
			}
			_ = json.Unmarshal(args, &in)
			switch in.Content {
			case "a1", "b1":
				if distinctInFlight.Add(1) >= 2 {
					startOnce.Do(func() { close(bothStarted) })
				}
				select {
				case <-bothStarted:
				case <-time.After(2 * time.Second):
					return &types.ToolResult{Success: false, Error: "distinct paths did not run concurrently"}, nil
				}
			}
			if in.Content == "a1" || in.Content == "a2" {
				sameKeyMu.Lock()
				sameKeyOrder = append(sameKeyOrder, in.Content)
				sameKeyMu.Unlock()
				if in.Content == "a1" {
					time.Sleep(25 * time.Millisecond)
				}
			}
			completedWrites.Add(1)
			return &types.ToolResult{Success: true, Output: in.Content}, nil
		},
	})
	reg.RegisterTool(&funcTool{
		BaseTool: agenttools.NewBaseTool(agenttools.ToolReadFile, "read", json.RawMessage(`{"type":"object"}`)),
		fn: func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
			sameKeyMu.Lock()
			sameKeyOrder = append(sameKeyOrder, "read_a")
			sameKeyMu.Unlock()
			return &types.ToolResult{Success: true, Output: "read_ok"}, nil
		},
	})
	reg.RegisterTool(&funcTool{
		BaseTool: agenttools.NewBaseTool(agenttools.ToolShellExec, "shell", json.RawMessage(`{"type":"object"}`)),
		fn: func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
			shellSawWrites.Store(completedWrites.Load())
			return &types.ToolResult{Success: true, Output: "shell_ok"}, nil
		},
	})

	engine := NewAgentEngine(&types.AgentConfig{
		MaxIterations:     3,
		ParallelToolCalls: true,
	}, nil, reg, nil, nil, nil, "sess-sched", "")
	require.NotNil(t, engine)

	resp := &types.ChatResponse{
		ToolCalls: []types.LLMToolCall{
			{ID: "c1", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolWriteSandboxFile, Arguments: `{"path":"/workspace/a.py","content":"a1"}`}},
			{ID: "c2", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolWriteSandboxFile, Arguments: `{"path":"/workspace/b.py","content":"b1"}`}},
			// Relative path "a.py" normalizes to "/workspace/a.py" -> must serialize after c1.
			{ID: "c3", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolWriteSandboxFile, Arguments: `{"path":"a.py","content":"a2"}`}},
			// read_file on mutated /workspace/a.py -> must serialize after c3.
			{ID: "c4", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolReadFile, Arguments: `{"path":"/workspace/a.py"}`}},
			// shell_exec barrier -> must drain all 3 writes first.
			{ID: "c5", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolShellExec, Arguments: `{"command":"echo ok"}`}},
		},
	}

	step := &types.AgentStep{}
	susp := engine.executeToolCallsParallel(context.Background(), resp, step, 0, "sess-sched", "msg-1")
	require.Nil(t, susp)
	require.Len(t, step.ToolCalls, 5)
	for i, tc := range step.ToolCalls {
		require.NotNil(t, tc.Result, "call %d result nil", i)
		require.True(t, tc.Result.Success, "call %d failed: %s", i, tc.Result.Error)
	}
	assert.Equal(t, []string{"a1", "a2", "read_a"}, sameKeyOrder,
		"same-path writes and subsequent read must execute strictly in model order")
	assert.Equal(t, int32(3), shellSawWrites.Load(),
		"shell_exec barrier must wait for all preceding keyed writes to complete")
}

func TestTriStateSchedulerWikiDeferredPostWriteRunsOncePerKB(t *testing.T) {
	reg := agenttools.NewToolRegistry()
	var flushCalls atomic.Int32
	var flushedMu sync.Mutex
	var flushedSlugs []string

	reg.RegisterTool(&funcTool{
		BaseTool: agenttools.NewBaseTool(agenttools.ToolWikiWritePage, "wiki write", json.RawMessage(`{"type":"object"}`)),
		fn: func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
			var in struct {
				Slug string `json:"slug"`
			}
			_ = json.Unmarshal(args, &in)
			meta, ok := agenttools.ToolExecFromContext(ctx)
			require.True(t, ok)
			require.NotNil(t, meta.DeferWikiPostWrite, "multi-write round should provide deferred wiki flush hook")
			meta.DeferWikiPostWrite("kb-1", in.Slug, func(_ context.Context, _ string, slugs []string) {
				flushCalls.Add(1)
				flushedMu.Lock()
				flushedSlugs = append(flushedSlugs, slugs...)
				flushedMu.Unlock()
			})
			return &types.ToolResult{Success: true, Output: "written " + in.Slug}, nil
		},
	})

	engine := NewAgentEngine(&types.AgentConfig{
		MaxIterations:     3,
		ParallelToolCalls: true,
	}, nil, reg, nil, nil, nil, "sess-wiki", "")
	require.NotNil(t, engine)

	resp := &types.ChatResponse{
		ToolCalls: []types.LLMToolCall{
			{ID: "w1", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolWikiWritePage, Arguments: `{"slug":"entity/alpha"}`}},
			{ID: "w2", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolWikiWritePage, Arguments: `{"slug":"entity/beta"}`}},
			{ID: "w3", Type: "function", Function: types.FunctionCall{Name: agenttools.ToolWikiWritePage, Arguments: `{"slug":"entity/gamma"}`}},
		},
	}

	step := &types.AgentStep{}
	susp := engine.executeToolCallsParallel(context.Background(), resp, step, 0, "sess-wiki", "msg-1")
	require.Nil(t, susp)
	require.Len(t, step.ToolCalls, 3)
	assert.Equal(t, int32(1), flushCalls.Load(), "wiki post-write flush must execute exactly once per KB per round")
	assert.ElementsMatch(t, []string{"entity/alpha", "entity/beta", "entity/gamma"}, flushedSlugs)
}
