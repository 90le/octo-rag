package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/modelcontext"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
)

// langfuseToolOutputPreview caps the Output field we send to Langfuse for a
// tool call. Tool outputs are already truncated by the registry to
// DefaultMaxToolOutput (16KB) before this point, but rendering 16KB in the
// Langfuse UI for every tool call is noisy. We keep a generous slice so the
// gist is preserved, and include the original length in metadata.
const langfuseToolOutputPreview = 4000

const postPreflightSourceBrowseBudgetError = "System evidence preflight already read " +
	"every explicitly named repository. " +
	"The narrow follow-up source_browse budget is exhausted. " +
	"Do not repeat broad searches; answer from the verified evidence, " +
	"or state which precise file or line remains unavailable."

// truncateForLangfuse returns s truncated to at most n runes, with a "…"
// marker appended when truncated. Runes (not bytes) are used so multi-byte
// CJK content is never split mid-character.
func truncateForLangfuse(s string, n int) string {
	if n <= 0 || len(s) == 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// argKeys returns the sorted list of top-level keys in a tool's argument
// map. Used when we choose not to send the raw arguments to Langfuse
// (e.g. database_query's SQL) but still want to signal what was passed in.
func argKeys(args map[string]any) []string {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// traceArgumentValue keeps valid model-emitted JSON structured in Langfuse
// while preserving malformed payloads verbatim for diagnosis.
func traceArgumentValue(raw string) interface{} {
	var value interface{}
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return raw
	}
	return value
}

// buildToolSpanInput exposes both sides of the model-context boundary:
// model_arguments is exactly what the model emitted (including temporary
// handles), while resolved_arguments is the durable payload actually executed.
// Langfuse never performs mapping itself; it only observes the registry's audit.
func buildToolSpanInput(tc types.LLMToolCall, resolvedArgs map[string]any, sensitive bool) map[string]interface{} {
	modelArguments := tc.ModelArguments
	if modelArguments == "" {
		modelArguments = tc.Function.Arguments
	}
	resolution := tc.ArgumentResolution
	if resolution == "" {
		resolution = modelcontext.ArgumentResolutionUnchanged
	}
	if sensitive {
		modelArgKeys := []string(nil)
		if parsed, ok := traceArgumentValue(modelArguments).(map[string]interface{}); ok {
			modelArgKeys = argKeys(parsed)
		}
		return map[string]interface{}{
			"tool_call_id":            tc.ID,
			"model_arg_keys":          modelArgKeys,
			"resolved_arg_keys":       argKeys(resolvedArgs),
			"argument_resolution":     resolution,
			"unresolved_handle_count": len(tc.UnresolvedHandles),
			"args_redacted":           true,
		}
	}
	return map[string]interface{}{
		"tool_call_id":        tc.ID,
		"model_arguments":     traceArgumentValue(modelArguments),
		"resolved_arguments":  resolvedArgs,
		"argument_resolution": resolution,
		"unresolved_handles":  tc.UnresolvedHandles,
	}
}

// finishToolSpan serialises a completed tool call into a Langfuse span
// update. Extracted from runToolCall so the tool-call pipeline keeps
// a single assignment per line and the observability-specific logic
// (payload shaping, error classification) lives in one place.
func finishToolSpan(span *langfuse.Span, tc types.ToolCall, execErr error, durationMs int64) {
	if span == nil {
		return
	}
	success := tc.Result != nil && tc.Result.Success
	output := map[string]interface{}{
		"success":     success,
		"duration_ms": durationMs,
	}
	if tc.Result != nil {
		if tc.Result.Output != "" {
			if tc.Name != agenttools.ToolConsultProduct && tc.Name != agenttools.ToolDelegateAgent && tc.Name != agenttools.ToolDelegateEvidence {
				output["output"] = truncateForLangfuse(tc.Result.Output, langfuseToolOutputPreview)
			}
			output["output_len"] = len(tc.Result.Output)
		}
		if tc.Result.Error != "" {
			output["error"] = tc.Result.Error
		}
		if len(tc.Result.Data) > 0 {
			// Data is structured but can be arbitrarily large (e.g. full
			// search-result payloads). Only report key shape so Langfuse
			// users see what was surfaced without blowing up trace size.
			output["data_keys"] = dataKeys(tc.Result.Data)
		}
		if len(tc.Result.Images) > 0 {
			output["image_count"] = len(tc.Result.Images)
		}
	}
	// Classify the span's outcome: a non-nil execErr is always an error, and
	// a result with Success=false is treated as an error too (matches the
	// user-visible behaviour — the LLM would see this as a failed tool call
	// and try a different approach).
	var spanErr error
	switch {
	case execErr != nil:
		spanErr = execErr
	case tc.Result != nil && !tc.Result.Success:
		msg := tc.Result.Error
		if msg == "" {
			msg = "tool returned success=false"
		}
		spanErr = errors.New(msg)
	}
	span.Finish(output, map[string]interface{}{
		"success":     success,
		"duration_ms": durationMs,
	}, spanErr)
}

// dataKeys returns the sorted top-level keys of a tool's Data map.
func dataKeys(data map[string]interface{}) []string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// toolDisplayNames maps internal tool names to user-friendly display labels.
var toolDisplayNames = map[string]string{
	agenttools.ToolConsultProduct:            "咨询外部成员",
	agenttools.ToolDelegateAgent:             "委派成员",
	agenttools.ToolDelegateEvidence:          "处理外部证据",
	agenttools.ToolDiscoverMCPTools:          "查看外部工具",
	agenttools.ToolCallMCPTool:               "调用外部工具",
	agenttools.ToolThinking:                  "深度思考",
	agenttools.ToolTodoWrite:                 "制定计划",
	agenttools.ToolSearchKnowledge:           "检索知识库",
	agenttools.ToolReadDocument:              "阅读文档",
	agenttools.ToolListDocuments:             "浏览文档列表",
	agenttools.ToolQueryKnowledgeGraph:       "查询知识图谱",
	agenttools.LegacyToolGrepChunks:          "关键词搜索",
	agenttools.LegacyToolKnowledgeSearch:     "知识搜索",
	agenttools.LegacyToolListKnowledgeChunks: "查看文档分块",
	agenttools.LegacyToolGetDocumentInfo:     "获取文档信息",
	agenttools.ToolSearchConversations:       "回顾历史对话",
	agenttools.ToolAskUser:                   "向用户提问",
	agenttools.ToolSearchMemory:              "查询长期记忆",
	agenttools.ToolDatabaseQuery:             "查询数据",
	agenttools.ToolDataAnalysis:              "数据分析",
	agenttools.ToolDataSchema:                "查看数据结构",
	agenttools.ToolWebSearch:                 "搜索网页",
	agenttools.ToolWebFetch:                  "获取网页",
	agenttools.LegacyToolExecuteSkillScript:  "执行技能脚本",
	agenttools.LegacyToolReadSkill:           "读取技能",
	agenttools.ToolReadFile:                  "读取文件",
	agenttools.ToolListSandboxFiles:          "列出沙箱文件",
	agenttools.LegacyToolReadSandboxFile:     "读取沙箱文件",
	agenttools.ToolWriteSandboxFile:          "写入沙箱文件",
	agenttools.ToolEditSandboxFile:           "编辑沙箱文件",
	agenttools.ToolShellExec:                 "执行沙箱命令",
}

// toolHintSensitiveArgs lists tools whose arguments should NOT be shown in hints
// (e.g., database_query exposes raw SQL which leaks implementation details).
var toolHintSensitiveArgs = map[string]bool{
	agenttools.ToolConsultProduct:   true,
	agenttools.ToolDelegateAgent:    true,
	agenttools.ToolDelegateEvidence: true,
	agenttools.ToolDatabaseQuery:    true,
}

// formatToolHint returns a concise human-readable hint for a tool call, e.g. `搜索网页("query text")`.
// Uses display names instead of internal tool names, and hides sensitive arguments.
func formatToolHint(name string, args map[string]any) string {
	displayName := name
	if dn, ok := toolDisplayNames[name]; ok {
		displayName = dn
	}

	if len(args) == 0 || toolHintSensitiveArgs[name] {
		return displayName
	}
	for _, v := range args {
		if s, ok := v.(string); ok {
			s = truncateForLangfuse(s, 40)
			return fmt.Sprintf(`%s("%s")`, displayName, s)
		}
	}
	return displayName
}

// executeToolCalls runs every tool call in the LLM response, appending results to step.ToolCalls.
// It also emits tool-call and tool-result events, and optionally runs reflection after each call.
// When ParallelToolCalls is enabled and there are 2+ tool calls, they execute concurrently.
//
// A call that suspends on a user prompt stops the round: it and the calls
// after it do not run and are not appended, and the suspension is returned.
func (e *AgentEngine) executeToolCalls(
	ctx context.Context, response *types.ChatResponse,
	step *types.AgentStep, iteration int, sessionID, assistantMessageID string,
) *types.PromptSuspension {
	if len(response.ToolCalls) == 0 {
		return nil
	}

	round := iteration + 1
	n := len(response.ToolCalls)

	// A completion-token cap cuts the response mid-serialization, so every call
	// in it may carry incomplete arguments. Running them is worse than failing
	// them: a truncated write_sandbox_file lands a half-written file and still
	// reports success, which the model only discovers by reading the file back.
	if isLengthFinishReason(response.FinishReason) {
		logger.Warnf(ctx, "[Agent][Round-%d] Response hit the completion-token cap (finish=%s); "+
			"refusing %d tool call(s) with possibly truncated arguments",
			round, response.FinishReason, n)
		e.failTruncatedToolCalls(ctx, response, step, iteration, sessionID)
		return nil
	}

	logger.Infof(ctx, "[Agent][Round-%d] Executing %d tool call(s)", round, n)

	// Use parallel execution when enabled and there are multiple tool calls
	if e.config.ParallelToolCalls && n >= 2 {
		return e.executeToolCallsParallel(ctx, response, step, iteration, sessionID, assistantMessageID)
	}

	for i, tc := range response.ToolCalls {
		if s := e.executeSingleToolCall(ctx, tc, i, step, iteration, round, sessionID, assistantMessageID); s != nil {
			return s
		}
	}
	return nil
}

// truncatedArgumentsError is handed to the model instead of a tool result when
// the arguments were cut off. It stays tool-neutral: any tool can be the one
// that got truncated, and naming another tool's fields would send the model
// chasing arguments the failing call does not have.
const truncatedArgumentsError = "Tool call was not executed: the model output was cut off " +
	"before the arguments finished, so they are incomplete rather than wrong. " +
	"Re-issue exactly one needed call with a complete JSON object under 6 KiB. " +
	"Use a narrow query or range; do not include a whole document or file body. " +
	"If more work is needed, split it into smaller calls in later rounds " +
	"(or use append mode / a compact generator script). " +
	"Do not answer from this failed call."

// failTruncatedToolCalls records every call in a truncated response as failed
// without running any of them, emitting the same events a real execution would
// so the UI and the transcript stay consistent.
func (e *AgentEngine) failTruncatedToolCalls(
	ctx context.Context, response *types.ChatResponse,
	step *types.AgentStep, iteration int, sessionID string,
) {
	e.failUnexecutedToolCalls(ctx, response, step, iteration, sessionID, truncatedArgumentsError)
}

// failUnexecutedToolCalls preserves tool-call/result pairing without replaying
// malformed or oversized arguments to the provider on the next round.
func (e *AgentEngine) failUnexecutedToolCalls(
	ctx context.Context, response *types.ChatResponse,
	step *types.AgentStep, iteration int, sessionID, reason string,
) {
	for i, tc := range response.ToolCalls {
		toolCall := types.ToolCall{
			ID:   agenttools.NormalizeToolCallID(tc.ID, tc.Function.Name, i),
			Name: tc.Function.Name,
			// Keep the assistant/tool-result pair valid for provider replay, but
			// never send incomplete (possibly sensitive and very large) JSON back
			// into the next model request or persisted AgentSteps.
			Args:             map[string]any{},
			ProviderMetadata: tc.ProviderMetadata,
			Result:           &types.ToolResult{Success: false, Error: reason},
		}
		step.ToolCalls = append(step.ToolCalls, toolCall)
		e.emitToolOutcome(ctx, toolCall, iteration, sessionID)
	}
}

const parallelToolConcurrencyLimit = 12

type wikiPostWriteDeferKey struct{}

type wikiPostWriteEntry struct {
	slugs []string
	seen  map[string]struct{}
	flush func(ctx context.Context, kbID string, slugs []string)
}

type wikiPostWriteBatch struct {
	mu      sync.Mutex
	order   []string
	entries map[string]*wikiPostWriteEntry
}

func (b *wikiPostWriteBatch) record(kbID, slug string, flush func(ctx context.Context, kbID string, slugs []string)) {
	if b == nil || kbID == "" || slug == "" || flush == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = make(map[string]*wikiPostWriteEntry)
	}
	entry, ok := b.entries[kbID]
	if !ok {
		entry = &wikiPostWriteEntry{seen: make(map[string]struct{}), flush: flush}
		b.entries[kbID] = entry
		b.order = append(b.order, kbID)
	}
	if _, dup := entry.seen[slug]; !dup {
		entry.seen[slug] = struct{}{}
		entry.slugs = append(entry.slugs, slug)
	}
}

func (b *wikiPostWriteBatch) flushAll(ctx context.Context) {
	if b == nil {
		return
	}
	b.mu.Lock()
	order := b.order
	entries := b.entries
	b.order = nil
	b.entries = nil
	b.mu.Unlock()

	for _, kbID := range order {
		entry := entries[kbID]
		if entry != nil && entry.flush != nil && len(entry.slugs) > 0 {
			entry.flush(ctx, kbID, entry.slugs)
		}
	}
}

func withWikiPostWriteDefer(
	ctx context.Context,
	fn func(kbID, slug string, flush func(ctx context.Context, kbID string, slugs []string)),
) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, wikiPostWriteDeferKey{}, fn)
}

func wikiPostWriteDeferFromContext(ctx context.Context) func(kbID, slug string, flush func(ctx context.Context, kbID string, slugs []string)) {
	fn, _ := ctx.Value(wikiPostWriteDeferKey{}).(func(kbID, slug string, flush func(ctx context.Context, kbID string, slugs []string)))
	return fn
}

// executeToolCallsParallel schedules tool calls using tri-state concurrency:
// pure parallel reads run concurrently, keyed mutations serialize strictly per
// resource key while running concurrently across distinct keys, and barriers
// drain prior work and run synchronously. Results are always collected in
// original model order.
func (e *AgentEngine) executeToolCallsParallel(
	ctx context.Context, response *types.ChatResponse,
	step *types.AgentStep, iteration int, sessionID, assistantMessageID string,
) *types.PromptSuspension {
	round := iteration + 1
	n := len(response.ToolCalls)
	logger.Infof(ctx, "[Agent][Round-%d] Parallel execution of %d tool calls", round, n)

	// Pre-classify each tool call and collect mutated resource domains/keys so
	// read-after-write and write-after-read dependencies on the same resource
	// stay strictly ordered while independent work runs in parallel.
	modes := make([]agenttools.ConcurrencyMode, n)
	keys := make([]string, n)
	mutatedKeys := make(map[string]struct{})
	mutatedDomains := make(map[string]struct{})
	wikiWriteCount := 0
	for i, tc := range response.ToolCalls {
		mode, key := agenttools.ClassifyConcurrency(tc.Function.Name, tc.Function.Arguments, e.toolRegistry)
		modes[i] = mode
		keys[i] = key
		if mode == agenttools.ConcurrencyKeyed && key != "" {
			mutatedKeys[key] = struct{}{}
			if colon := strings.IndexByte(key, ':'); colon > 0 {
				mutatedDomains[key[:colon+1]] = struct{}{}
			}
		}
		if tc.Function.Name == agenttools.ToolWikiWritePage {
			wikiWriteCount++
		}
	}

	// Only batch wiki post-write cross-link/index rebuilds when the round writes
	// multiple wiki pages; single-page writes keep inline behavior.
	var wikiBatch *wikiPostWriteBatch
	batchCtx := ctx
	if wikiWriteCount >= 2 {
		wikiBatch = &wikiPostWriteBatch{}
		batchCtx = withWikiPostWriteDefer(ctx, wikiBatch.record)
	}

	results := make([]types.ToolCall, n)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, parallelToolConcurrencyLimit)
	keyedTails := make(map[string]<-chan struct{})
	batchConcurrent := 0
	hadParallelBatch := false

	drainInFlight := func() {
		wg.Wait()
		wikiBatch.flushAll(ctx)
		clear(keyedTails)
		if batchConcurrent >= 2 {
			hadParallelBatch = true
		}
		batchConcurrent = 0
	}

	for i, tc := range response.ToolCalls {
		i, tc := i, tc // capture loop vars
		mode, key := modes[i], keys[i]

		// Coordinate reads against mutations in the same round: a directory
		// listing or wiki search drains mutations in that domain; a single-file
		// or single-page read chains onto the same key if that key is mutated.
		if mode == agenttools.ConcurrencyParallel {
			if domain := agenttools.ReadDependsOnDomain(tc.Function.Name); domain != "" {
				if _, mutated := mutatedDomains[domain]; mutated {
					mode = agenttools.ConcurrencyBarrier
				}
			} else if readKey := agenttools.ExtractReadResourceKey(tc.Function.Name, tc.Function.Arguments); readKey != "" {
				if _, mutated := mutatedKeys[readKey]; mutated {
					mode = agenttools.ConcurrencyKeyed
					key = readKey
				}
			}
		}

		if mode == agenttools.ConcurrencyBarrier {
			// Drain preceding parallel/keyed work before a barrier, and finish
			// the barrier before starting later calls. Preserve model order.
			drainInFlight()
			results[i] = e.runToolCall(ctx, tc, i, iteration, round, sessionID, assistantMessageID)
			if s := suspensionOf(results[i]); s != nil {
				// Everything before the barrier has finished; keep it.
				if hadParallelBatch {
					e.harness.recordParallelRound()
				}
				e.appendToolOutcomes(ctx, step, results[:i], iteration, sessionID)
				return s
			}
			e.recordCall(i, results[i])
			continue
		}
		var prevDone <-chan struct{}
		var myDone chan struct{}
		if mode == agenttools.ConcurrencyKeyed && key != "" {
			prevDone = keyedTails[key]
			myDone = make(chan struct{})
			keyedTails[key] = myDone
		}

		batchConcurrent++
		wg.Add(1)
		go func(callCtx context.Context, prev <-chan struct{}, done chan struct{}) {
			defer wg.Done()
			if done != nil {
				defer close(done)
			}
			if prev != nil {
				<-prev
			}
			sem <- struct{}{}
			defer func() { <-sem }()
			// The registry recovers panics inside tool execution; this guards
			// the bookkeeping around it, which would otherwise crash the
			// process from a goroutine nothing above can recover.
			defer func() {
				if r := recover(); r != nil {
					logger.Errorf(ctx, "[Agent][Round-%d] Tool call %s panicked: %v\n%s",
						round, tc.Function.Name, r, debug.Stack())
					mu.Lock()
					results[i] = panickedToolCall(tc, i)
					mu.Unlock()
					e.recordCall(i, results[i])
				}
			}()
			toolCall := e.runToolCall(callCtx, tc, i, iteration, round, sessionID, assistantMessageID)
			mu.Lock()
			results[i] = toolCall
			mu.Unlock()
			e.recordCall(i, toolCall)
		}(batchCtx, prevDone, myDone)
	}

	drainInFlight()
	if hadParallelBatch {
		e.harness.recordParallelRound()
	}

	e.appendToolOutcomes(ctx, step, results, iteration, sessionID)
	return nil
}

// appendToolOutcomes appends finished calls to step and emits their events
// in original order.
func (e *AgentEngine) appendToolOutcomes(
	ctx context.Context, step *types.AgentStep, calls []types.ToolCall, iteration int, sessionID string,
) {
	for _, toolCall := range calls {
		step.ToolCalls = append(step.ToolCalls, toolCall)
		e.emitToolOutcome(ctx, toolCall, iteration, sessionID)
	}
}

// panickedToolCall is the failed record for a call whose handling panicked, so
// the round still returns one result per tool call the model issued.
func panickedToolCall(tc types.LLMToolCall, i int) types.ToolCall {
	return types.ToolCall{
		ID:               agenttools.NormalizeToolCallID(tc.ID, tc.Function.Name, i),
		Name:             tc.Function.Name,
		Args:             map[string]any{"_raw": tc.Function.Arguments},
		ProviderMetadata: tc.ProviderMetadata,
		Result: &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("tool %s failed with an internal error", tc.Function.Name),
		},
	}
}

// emitToolOutcome publishes the result and action events for one finished tool
// call. Every path that produces a ToolCall goes through here — sequential,
// parallel, and refused-as-truncated — so the UI sees one event shape.
func (e *AgentEngine) emitToolOutcome(
	ctx context.Context, toolCall types.ToolCall, iteration int, sessionID string,
) {
	result := toolCall.Result
	if result == nil {
		result = &types.ToolResult{Success: false, Error: "no result"}
	}
	if result.Error == truncatedArgumentsError || result.Error == invalidToolRecoveryError {
		// A refused call exits before runToolCall emits its normal start event.
		// The Web and Octo streams use that event to retract an optimistic
		// answer/preamble. Emit it with no model arguments before the failure
		// result, so a partial answer cannot survive as the final reply.
		_ = e.eventBus.Emit(ctx, event.Event{
			ID:        toolCall.ID + "-tool-call-refused",
			Type:      event.EventAgentToolCall,
			SessionID: sessionID,
			Data: event.AgentToolCallData{
				ToolCallID: toolCall.ID,
				ToolName:   toolCall.ExecutionName(),
				Iteration:  iteration,
			},
		})
	}

	e.eventBus.Emit(ctx, event.Event{
		ID:        toolCall.ID + "-tool-result",
		Type:      event.EventAgentToolResult,
		SessionID: sessionID,
		Data: event.AgentToolResultData{
			ToolCallID: toolCall.ID,
			ToolName:   toolCall.ExecutionName(),
			Output:     result.Output,
			Error:      result.Error,
			Success:    result.Success,
			Duration:   toolCall.Duration,
			Iteration:  iteration,
			Data:       agenttools.SanitizeToolDataForClient(toolCall.Name, result.Data),
		},
	})

	e.eventBus.Emit(ctx, event.Event{
		ID:        toolCall.ID + "-tool-exec",
		Type:      event.EventAgentTool,
		SessionID: sessionID,
		Data: event.AgentActionData{
			Iteration:  iteration,
			ToolName:   toolCall.ExecutionName(),
			ToolInput:  toolCall.ExecutionArgs(),
			ToolOutput: result.Output,
			Success:    result.Success,
			Error:      result.Error,
			Duration:   toolCall.Duration,
		},
	})
}

// executeSingleToolCall runs one tool call sequentially (original behavior).
// A call suspended on a user prompt is not appended; its suspension is
// returned instead.
func (e *AgentEngine) executeSingleToolCall(
	ctx context.Context, tc types.LLMToolCall, i int,
	step *types.AgentStep, iteration, round int, sessionID, assistantMessageID string,
) *types.PromptSuspension {
	toolCall := e.runToolCall(ctx, tc, i, iteration, round, sessionID, assistantMessageID)
	if s := suspensionOf(toolCall); s != nil {
		return s
	}
	e.recordCall(i, toolCall)
	step.ToolCalls = append(step.ToolCalls, toolCall)
	e.emitToolOutcome(ctx, toolCall, iteration, sessionID)
	return nil
}

// runToolCall handles argument parsing, execution, logging, and pipeline events for a single tool call.
// It returns the completed ToolCall struct. Safe to call from multiple goroutines.
func (e *AgentEngine) runToolCall(
	ctx context.Context, tc types.LLMToolCall, i int,
	iteration, round int, sessionID, assistantMessageID string,
) types.ToolCall {
	return e.runToolCallAnswered(ctx, tc, i, iteration, round, sessionID, assistantMessageID, nil)
}

// runToolCallAnswered is runToolCall for a call whose prompt may already be
// answered (see ToolExecContext.Answered).
func (e *AgentEngine) runToolCallAnswered(
	ctx context.Context, tc types.LLMToolCall, i int,
	iteration, round int, sessionID, assistantMessageID string, answered *types.AgentPrompt,
) types.ToolCall {
	emptyCallID := tc.ID == ""
	tc.ID = agenttools.NormalizeToolCallID(tc.ID, tc.Function.Name, i)
	total := "?" // unknown in isolation; callers log the batch size
	toolTag := fmt.Sprintf("[Agent][Round-%d][Tool %d/%s]", round, i+1, total)

	var args map[string]any
	argsStr := tc.Function.Arguments
	repairedJSON := false
	dsmlSanitized := false
	if err := json.Unmarshal([]byte(argsStr), &args); err != nil {
		repairedJSON = true
		repaired, truncated := agenttools.RepairJSONDetail(argsStr)
		if repairErr := json.Unmarshal([]byte(repaired), &args); repairErr != nil {
			logger.Errorf(ctx, "%s Failed to parse arguments (repair failed): %v", toolTag, err)
			return types.ToolCall{
				ID:               tc.ID,
				Name:             tc.Function.Name,
				Args:             map[string]any{},
				ProviderMetadata: tc.ProviderMetadata,
				Result: &types.ToolResult{
					Success: false,
					Error: fmt.Sprintf(
						"Failed to parse tool arguments: %v", err,
					) + "\n\nIf the JSON looks cut off, the previous round likely hit the output token cap. " +
						"Retry with complete JSON (required fields first) and a smaller payload.\n\n" +
						"[Analyze the error above and try a different approach.]",
				},
			}
		}
		// Closing off an unterminated string or bracket makes the payload
		// parse, but the values inside are still the partial ones the provider
		// managed to emit. Executing that writes half a file or searches half a
		// query, and the tool reports success either way — so refuse instead.
		// This is the belt for streams that break without a finish reason,
		// where the length check in executeToolCalls has nothing to match on.
		if truncated {
			logger.Warnf(ctx, "%s Arguments were cut off mid-emission (%d bytes); refusing to execute",
				toolTag, len(argsStr))
			return types.ToolCall{
				ID:               tc.ID,
				Name:             tc.Function.Name,
				Args:             map[string]any{},
				ProviderMetadata: tc.ProviderMetadata,
				Result:           &types.ToolResult{Success: false, Error: truncatedArgumentsError},
			}
		}
		logger.Warnf(ctx, "%s Repaired malformed JSON arguments", toolTag)
		// The initial model-context pass could not inspect malformed JSON.
		// Decode the repaired payload before execution, while preserving the
		// exact provider payload already stored in tc.ModelArguments.
		decoded := tc
		decoded.ModelArguments = ""
		decoded.Function.Arguments = repaired
		decodedCalls := []types.LLMToolCall{decoded}
		e.modelContext.DecodeToolCalls(decodedCalls)
		tc.Function.Arguments = decodedCalls[0].Function.Arguments
		tc.ArgumentResolution = decodedCalls[0].ArgumentResolution
		tc.UnresolvedHandles = decodedCalls[0].UnresolvedHandles
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			return types.ToolCall{
				ID:               tc.ID,
				Name:             tc.Function.Name,
				Args:             map[string]any{},
				ProviderMetadata: tc.ProviderMetadata,
				Result: &types.ToolResult{
					Success: false,
					Error:   fmt.Sprintf("Failed to parse repaired tool arguments: %v", err),
				},
			}
		}
	}

	if sanitizedRaw, changed := sanitizeDSMLToolArguments(tc.Function.Arguments); changed {
		dsmlSanitized = true
		if tc.ModelArguments == "" {
			tc.ModelArguments = tc.Function.Arguments
		}
		var cleanedArgs map[string]any
		if json.Unmarshal([]byte(sanitizedRaw), &cleanedArgs) == nil && cleanedArgs != nil {
			tc.Function.Arguments = sanitizedRaw
			args = cleanedArgs
			logger.Warnf(ctx, "%s Sanitized leaked DSML protocol fragment from tool arguments", toolTag)
		}
	}

	// A named channel-project question has already received one authenticated
	// source read per repository from the system-owned preflight. Prevent a
	// model from spending the rest of the same turn repeatedly searching those
	// snapshots. The gate is inactive for ordinary source requests, incomplete
	// preflights, and every other tool; it is also reached only after arguments
	// parsed successfully, so malformed calls do not consume the allowance.
	if tc.Function.Name == agenttools.ToolSourceBrowse && len(tc.UnresolvedHandles) == 0 &&
		!answerevidence.ConsumePostPreflightSourceBrowseBudget(ctx) {
		return types.ToolCall{
			ID:               tc.ID,
			Name:             tc.Function.Name,
			Args:             args,
			ProviderMetadata: tc.ProviderMetadata,
			Result:           &types.ToolResult{Success: false, Error: postPreflightSourceBrowseBudgetError},
		}
	}

	// Keep the provider-visible proxy call intact; resolve a separate target
	// identity for live events, persisted presentation and tracing.
	var target *types.ToolCallTarget
	if len(tc.UnresolvedHandles) == 0 {
		target = e.toolRegistry.MCPCallTarget(ctx, tc.Function.Name, json.RawMessage(tc.Function.Arguments))
	}
	executionName, executionArgs := tc.Function.Name, args
	if target != nil {
		executionName, executionArgs = target.Name, target.Args
	}

	logger.Debugf(ctx, "%s Args: bytes=%d", toolTag, len(tc.Function.Arguments))

	toolCallStartTime := time.Now()

	// Emit tool hint for UI progress display
	toolHint := formatToolHint(executionName, executionArgs)
	e.eventBus.Emit(ctx, event.Event{
		ID:        tc.ID + "-tool-hint",
		Type:      event.EventAgentToolCall,
		SessionID: sessionID,
		Data: event.AgentToolCallData{
			ToolCallID: tc.ID,
			ToolName:   executionName,
			Arguments:  agenttools.SanitizeSandboxFileCallArgs(executionName, executionArgs),
			Iteration:  iteration,
			Hint:       toolHint,
		},
	})

	common.PipelineInfo(ctx, "Agent", "tool_call_start", map[string]interface{}{
		"iteration":    iteration,
		"round":        round,
		"tool":         executionName,
		"tool_call_id": tc.ID,
		"tool_index":   fmt.Sprintf("%d/%s", i+1, total),
	})

	// Open a Langfuse span for the tool invocation so the Langfuse UI shows
	// trace → agent.execute → agent.round.N → agent.tool.<name>, alongside
	// any nested generations (embedding/rerank/VLM) that the tool itself
	// triggers. No-op when Langfuse is disabled.
	mgr := langfuse.GetManager()
	// database_query's SQL is treated as sensitive by the UI hint layer
	// (toolHintSensitiveArgs) because it exposes implementation details.
	// Mirror that policy for Langfuse: redact raw arguments to avoid
	// leaking raw SQL into the observability backend.
	toolSpanInput := buildToolSpanInput(tc, executionArgs, toolHintSensitiveArgs[executionName])
	if target != nil {
		toolSpanInput["mcp_service"] = target.ServiceName
		toolSpanInput["mcp_tool"] = target.ToolName
	}
	argumentResolution, _ := toolSpanInput["argument_resolution"].(string)
	toolCtx, toolSpan := mgr.StartSpan(ctx, langfuse.SpanOptions{
		Name:  "agent.tool." + executionName,
		Input: toolSpanInput,
		Metadata: map[string]interface{}{
			"iteration":               iteration,
			"round":                   round,
			"tool_index":              i + 1,
			"tool_call_id":            tc.ID,
			"session_id":              sessionID,
			"argument_resolution":     argumentResolution,
			"unresolved_handle_count": len(tc.UnresolvedHandles),
		},
	})

	principal, _ := types.PrincipalFromContext(ctx)
	// Same ID stored on this turn's user messages; host auto-review uses it
	// to tell current-turn authorization from earlier / forked history.
	requestID, _ := types.RequestIDFromContext(toolCtx)
	execTimeout := toolExecutionTimeout(tc.Function.Name, tc.Function.Arguments)
	if tool, lookupErr := e.toolRegistry.GetTool(tc.Function.Name); lookupErr == nil {
		if timed, ok := tool.(interface{ ExecutionTimeout() time.Duration }); ok {
			execTimeout = max(execTimeout, timed.ExecutionTimeout())
		}
	}
	toolExecCtx := agenttools.WithToolExecContext(toolCtx, &agenttools.ToolExecContext{
		SessionID:          sessionID,
		AssistantMessageID: assistantMessageID,
		RequestID:          requestID,
		EventBus:           e.eventBus,
		ToolCallID:         tc.ID,
		UserID:             principal.StorageID(),
		// ApprovalCtx keeps the round-level ctx without the per-tool execution timeout,
		// so MCP tool human-approval (issue #1173) can legitimately block longer.
		ApprovalCtx:        toolCtx,
		ExecTimeout:        execTimeout,
		Snapshot:           e.snapshotFunc(i, tc.Function.Name),
		SourceProof:        e.currentResultSourceProof,
		Answered:           answered,
		Mode:               e.mode,
		DeferWikiPostWrite: wikiPostWriteDeferFromContext(ctx),
	})

	var result *types.ToolResult
	var err error
	if deniedPath(ctx, tc.Function.Name, args) {
		result = &types.ToolResult{Success: false, Error: progressDenied}
	} else if len(tc.UnresolvedHandles) > 0 && !webFetchValidatesReferences(tc) {
		// A temporary handle is not an application identity. Fail before tool
		// execution so a hallucinated/stale kb://, doc://, chunk://, url://, iN or res:// token can
		// never reach persistence, an external service, or a routing decision.
		err = fmt.Errorf("tool arguments contain unresolved model handles: %v", tc.UnresolvedHandles)
	} else {
		execCtx, toolCancel := context.WithTimeout(toolExecCtx, execTimeout)
		key := tc.ID
		if emptyCallID {
			key = fmt.Sprintf("%s:%d:%d", key, round, iteration)
		}
		result, err = e.executeCheckpointed(execCtx, key, tc.Function.Name, json.RawMessage(tc.Function.Arguments))
		toolCancel()
		if err == nil {
			e.describeToolImages(toolCtx, result)
		}
	}
	duration := time.Since(toolCallStartTime).Milliseconds()

	rawModelArgs := ""
	if !repairedJSON && !dsmlSanitized && len(tc.UnresolvedHandles) == 0 {
		candidate := tc.ModelArguments
		if candidate == "" {
			candidate = tc.Function.Arguments
		}
		if strings.TrimSpace(candidate) != "" && json.Valid([]byte(candidate)) {
			rawModelArgs = candidate
		}
	}
	toolCall := types.ToolCall{
		Target:            target,
		ID:                tc.ID,
		Name:              tc.Function.Name,
		Args:              args,
		RawModelArguments: rawModelArgs,
		Result:            result,
		Duration:          duration,
		ProviderMetadata:  tc.ProviderMetadata,
	}

	if err != nil {
		logger.Errorf(ctx, "%s Failed in %dms: error_type=%T", toolTag, duration, err)
		var outcome *types.ToolOutcome
		if result != nil {
			outcome = result.Outcome
		}
		toolCall.Result = &types.ToolResult{
			Success: false,
			Error:   err.Error(),
			Outcome: outcome,
		}
	} else {
		success := result != nil && result.Success
		outputLen := 0
		if result != nil {
			outputLen = len(result.Output)
		}
		logger.Infof(ctx, "%s Completed in %dms: success=%v, output=%d chars",
			toolTag, duration, success, outputLen)
	}

	finishToolSpan(toolSpan, toolCall, err, duration)

	// Pipeline event for monitoring
	toolSuccess := toolCall.Result != nil && toolCall.Result.Success
	pipelineFields := map[string]interface{}{
		"iteration":    iteration,
		"round":        round,
		"tool":         executionName,
		"tool_call_id": tc.ID,
		"duration_ms":  duration,
		"success":      toolSuccess,
	}
	if toolCall.Result != nil && toolCall.Result.Error != "" {
		pipelineFields["error"] = toolCall.Result.Error
	}
	if err != nil {
		common.PipelineError(ctx, "Agent", "tool_call_result", pipelineFields)
	} else if toolSuccess {
		common.PipelineInfo(ctx, "Agent", "tool_call_result", pipelineFields)
	} else {
		common.PipelineWarn(ctx, "Agent", "tool_call_result", pipelineFields)
	}

	if toolCall.Result != nil && toolCall.Result.Output != "" {
		logger.Debugf(ctx, "%s Output: bytes=%d", toolTag, len(toolCall.Result.Output))
	}
	if toolCall.Result != nil && toolCall.Result.Error != "" {
		logger.Debugf(ctx, "%s Tool error: bytes=%d", toolTag, len(toolCall.Result.Error))
	}

	return toolCall
}

// web_fetch validates each URL before any I/O. Unknown web references are item
// errors, so one invented handle cannot discard valid pages in the same batch.
// Other tools and other handle namespaces retain the fail-closed boundary.
func webFetchValidatesReferences(tc types.LLMToolCall) bool {
	if tc.Function.Name != agenttools.ToolWebFetch {
		return false
	}
	for _, handle := range tc.UnresolvedHandles {
		if !agenttools.IsPageHandleShaped(handle) {
			return false
		}
	}
	return true
}

type agentDSMLTagSpan struct {
	start   int
	end     int
	closing bool
	name    string
}

func scanAgentDSMLTagsOutsideCode(s string) []agentDSMLTagSpan {
	var tags []agentDSMLTagSpan
	inFence := false
	var fenceChar byte
	fenceLen := 0
	inlineTicks := 0

	offset := 0
	for offset < len(s) {
		nl := strings.IndexByte(s[offset:], '\n')
		lineStart := offset
		var line string
		if nl < 0 {
			line = s[offset:]
			offset = len(s)
		} else {
			line = s[offset : offset+nl]
			offset += nl + 1
		}
		line = strings.TrimSuffix(line, "\r")

		lead := 0
		for lead < 3 && lead < len(line) && line[lead] == ' ' {
			lead++
		}
		scanFrom := 0
		if inFence {
			if lead < len(line) && line[lead] == fenceChar {
				run := 0
				for lead+run < len(line) && line[lead+run] == fenceChar {
					run++
				}
				if run >= fenceLen {
					rest := line[lead+run:]
					if strings.Trim(rest, " \t") == "" {
						inFence = false
						fenceChar = 0
						fenceLen = 0
						continue
					}
					if tag, ok := parseAgentDSMLTagAt(line, lead+run); ok && tag.closing {
						inFence = false
						fenceChar = 0
						fenceLen = 0
						scanFrom = lead + run
					}
				}
			}
			if inFence {
				continue
			}
		} else if inlineTicks == 0 && lead < len(line) && (line[lead] == '`' || line[lead] == '~') {
			ch := line[lead]
			run := 0
			for lead+run < len(line) && line[lead+run] == ch {
				run++
			}
			if run >= 3 && (ch == '~' || !strings.ContainsRune(line[lead+run:], '`')) {
				inFence = true
				fenceChar = ch
				fenceLen = run
				continue
			}
		}
		if strings.TrimSpace(line[scanFrom:]) == "" {
			inlineTicks = 0
			continue
		}
		for i := scanFrom; i < len(line); {
			if inlineTicks == 0 && line[i] == '\\' && i+1 < len(line) && line[i+1] == '`' {
				i += 2
				continue
			}
			if line[i] == '`' {
				run := 0
				for i+run < len(line) && line[i+run] == '`' {
					run++
				}
				if inlineTicks == 0 {
					inlineTicks = run
				} else if run == inlineTicks {
					inlineTicks = 0
				}
				i += run
				continue
			}
			if inlineTicks == 0 && line[i] == '<' {
				if tag, ok := parseAgentDSMLTagAt(s, lineStart+i); ok {
					tags = append(tags, tag)
					if tag.end > lineStart+len(line) {
						offset = tag.end
						break
					}
					i = tag.end - lineStart
					continue
				}
			}
			i++
		}
	}
	return tags
}

func skipAgentDSMLPad(s string, i int) int {
	for i < len(s) {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == ' ' || r == '\t' || r == '\u200b' {
			i += w
			continue
		}
		break
	}
	return i
}

func scanAgentDSMLBars(s string, i int) (int, int) {
	count := 0
	for count < 2 {
		i = skipAgentDSMLPad(s, i)
		if strings.HasPrefix(s[i:], "｜") {
			i += len("｜")
			count++
			continue
		}
		if i < len(s) && s[i] == '|' {
			i++
			count++
			continue
		}
		break
	}
	return i, count
}

func parseAgentDSMLTagAt(s string, pos int) (agentDSMLTagSpan, bool) {
	if pos < 0 || pos >= len(s) || s[pos] != '<' {
		return agentDSMLTagSpan{}, false
	}
	i := skipAgentDSMLPad(s, pos+1)
	closing := false
	if i < len(s) && s[i] == '/' {
		closing = true
		i = skipAgentDSMLPad(s, i+1)
	}
	var bars int
	i, bars = scanAgentDSMLBars(s, i)
	if bars < 1 {
		return agentDSMLTagSpan{}, false
	}
	i = skipAgentDSMLPad(s, i)
	if !strings.HasPrefix(s[i:], "DSML") {
		return agentDSMLTagSpan{}, false
	}
	i += len("DSML")
	i, bars = scanAgentDSMLBars(s, i)
	if bars < 1 {
		return agentDSMLTagSpan{}, false
	}
	i = skipAgentDSMLPad(s, i)

	var name string
	switch {
	case strings.HasPrefix(s[i:], "function_calls"):
		name = "function_calls"
		i += len("function_calls")
	case strings.HasPrefix(s[i:], "calls"):
		name = "function_calls"
		i += len("calls")
	case strings.HasPrefix(s[i:], "invoke"):
		name = "invoke"
		i += len("invoke")
	case strings.HasPrefix(s[i:], "parameter"):
		name = "parameter"
		i += len("parameter")
	default:
		return agentDSMLTagSpan{}, false
	}
	if i >= len(s) {
		return agentDSMLTagSpan{}, false
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	if r != '>' && r != ' ' && r != '\t' && r != '\r' && r != '\n' && r != '\u200b' {
		return agentDSMLTagSpan{}, false
	}
	if closing {
		i = skipAgentDSMLPad(s, i)
		for i < len(s) && (s[i] == '\r' || s[i] == '\n') {
			i++
		}
		i = skipAgentDSMLPad(s, i)
		if i >= len(s) || s[i] != '>' {
			return agentDSMLTagSpan{}, false
		}
		return agentDSMLTagSpan{start: pos, end: i + 1, closing: true, name: name}, true
	}
	inQuote := byte(0)
	for i < len(s) {
		ch := s[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(s) {
				i += 2
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			i++
			continue
		}
		if ch == '<' {
			return agentDSMLTagSpan{}, false
		}
		if ch == '>' {
			return agentDSMLTagSpan{start: pos, end: i + 1, closing: false, name: name}, true
		}
		i++
	}
	return agentDSMLTagSpan{}, false
}

func stripLeakedAgentDSMLTail(s string) (string, bool) {
	if !strings.Contains(s, "DSML") {
		return s, false
	}
	tags := scanAgentDSMLTagsOutsideCode(s)
	if len(tags) == 0 {
		return s, false
	}

	var stack []int
	matchedOpener := make([]int, len(tags))
	for i := range matchedOpener {
		matchedOpener[i] = -1
	}
	firstUnmatchedClose := -1
	for i, tag := range tags {
		if !tag.closing {
			stack = append(stack, i)
			continue
		}
		matchPos := -1
		for k := len(stack) - 1; k >= 0; k-- {
			if tags[stack[k]].name == tag.name {
				matchPos = k
				break
			}
		}
		if matchPos < 0 {
			if firstUnmatchedClose < 0 {
				firstUnmatchedClose = i
			}
			continue
		}
		matchedOpener[i] = stack[matchPos]
		stack = stack[:matchPos]
	}

	validProtocolTail := func(fromIdx int) bool {
		last := tags[len(tags)-1]
		if (last.closing || last.name != "parameter") && strings.TrimSpace(s[last.end:]) != "" {
			return false
		}
		for k := fromIdx; k+1 < len(tags); k++ {
			cur, next := tags[k], tags[k+1]
			if !cur.closing && cur.name == "parameter" && (next.name == "parameter" || next.closing) {
				continue
			}
			if strings.TrimSpace(s[cur.end:next.start]) != "" {
				return false
			}
		}
		return true
	}

	walkBackBareParams := func(idx int) int {
		for idx > 0 {
			prev := idx - 1
			if !tags[prev].closing {
				if tags[prev].name == "parameter" {
					idx = prev
					continue
				}
				break
			}
			opener := matchedOpener[prev]
			if opener < 0 || tags[opener].name == "function_calls" {
				break
			}
			if strings.TrimSpace(s[tags[prev].end:tags[idx].start]) != "" {
				break
			}
			idx = opener
		}
		return idx
	}

	cutIdx := -1
	switch {
	case firstUnmatchedClose >= 0:
		if !validProtocolTail(firstUnmatchedClose) {
			return s, false
		}
		cutIdx = walkBackBareParams(firstUnmatchedClose)
	case len(stack) > 0:
		top := stack[0]
		if tags[top].name != "parameter" || !validProtocolTail(top) {
			return s, false
		}
		cutIdx = walkBackBareParams(top)
	default:
		if tags[0].name == "parameter" && !tags[0].closing &&
			len(tags) == 2 && tags[1].closing && tags[1].name == "parameter" &&
			strings.TrimSpace(s[tags[1].end:]) == "" && tags[0].start > 0 {
			r, _ := utf8.DecodeLastRuneInString(s[:tags[0].start])
			if !unicode.IsSpace(r) {
				cutIdx = 0
			}
		}
	}

	if cutIdx < 0 {
		return s, false
	}
	trimmed := s[:tags[cutIdx].start]
	if tags[cutIdx].name != "parameter" && !strings.Contains(strings.TrimRight(trimmed, "\r\n"), "\n") {
		trimmed = strings.TrimRight(trimmed, "\r\n")
	}
	return trimmed, true
}

func sanitizeAgentDSMLValue(v any) (any, bool) {
	switch val := v.(type) {
	case string:
		cleaned, changed := stripLeakedAgentDSMLTail(val)
		if !changed {
			return v, false
		}
		return cleaned, true
	case map[string]any:
		changed := false
		for k, child := range val {
			if cleaned, childChanged := sanitizeAgentDSMLValue(child); childChanged {
				val[k] = cleaned
				changed = true
			}
		}
		return val, changed
	case []any:
		changed := false
		for i, elem := range val {
			if cleaned, elemChanged := sanitizeAgentDSMLValue(elem); elemChanged {
				val[i] = cleaned
				changed = true
			}
		}
		return val, changed
	default:
		return v, false
	}
}

func sanitizeDSMLToolArguments(args string) (string, bool) {
	if !strings.Contains(args, "DSML") {
		return args, false
	}
	dec := json.NewDecoder(strings.NewReader(args))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return args, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return args, false
	}
	cleaned, changed := sanitizeAgentDSMLValue(obj)
	if !changed {
		return args, false
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cleaned); err != nil {
		return args, false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}
