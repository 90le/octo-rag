package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

const finalAnswerSynthesisFallback = "抱歉，回答生成失败，请稍后重试。"

// Keep the final instruction separate from tool output and account for it
// during compaction. Supply it separately so it cannot be mistaken for quoted data.
const finalSynthesisNotice = "<runtime_event>{\"source\":\"runtime\",\"type\":\"final_synthesis\",\"message\":\"Tool " +
	"execution has ended for this run. Respond to the current task, including the " +
	"latest user corrections and source restrictions in the conversation. Base " +
	"claims on the evidence actually obtained; distinguish completed work from " +
	"remaining work and explain any missing evidence. Use the user's requested " +
	"language and format. Do not claim that an unperformed action " +
	"succeeded.\"}</runtime_event>"

// streamFinalAnswerToEventBus streams the final answer generation through EventBus
func (e *AgentEngine) streamFinalAnswerToEventBus(
	ctx context.Context,
	query string,
	state *types.AgentState,
	sessionID string,
	conversation []chat.Message,
) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Max-iteration/error synthesis has no new tool phase. If the active
	// contract still lacks its required evidence, asking an LLM to summarize
	// would merely give it another chance to invent a conclusion. Finish with
	// the deterministic uncertainty response instead.
	if answerevidence.NeedsSynthesisFallback(ctx) {
		state.FinalAnswer = answerevidence.FallbackReply(ctx)
		answerID := generateEventID("answer")
		_ = e.eventBus.Emit(ctx, event.Event{
			ID:        answerID,
			Type:      event.EventAgentFinalAnswer,
			SessionID: sessionID,
			Data: event.AgentFinalAnswerData{
				Content:    state.FinalAnswer,
				Done:       true,
				IsFallback: true,
			},
		})
		common.PipelineWarn(ctx, "Agent", "answer_evidence_synthesis_fallback", map[string]interface{}{
			"intent": string(answerevidence.IntentFromContext(ctx)),
		})
		return nil
	}
	totalToolCalls := countTotalToolCalls(state.RoundSteps)
	logger.Infof(ctx, "[Agent][FinalAnswer] Synthesizing from %d steps, %d tool calls",
		len(state.RoundSteps), totalToolCalls)
	common.PipelineInfo(ctx, "Agent", "final_answer_start", map[string]interface{}{
		"session_id":   sessionID,
		"query_len":    len(query),
		"steps":        len(state.RoundSteps),
		"tool_results": totalToolCalls,
	})

	// Reuse the live transcript, including history, images, compaction and steer
	// messages. Tool output must retain its role and call ID; never promote it
	// into user instructions during error recovery or iteration-limit synthesis.
	runtimeNotice := finalSynthesisNotice
	input := e.prepareFinalInput(conversation, runtimeNotice)
	if e.config.MaxContextTokens > 0 && input.tokens > e.finalAnswerInputBudget() {
		input = e.compactFinalAnswerContext(ctx, input, state.CurrentRound+1, runtimeNotice, compaction.ReasonThreshold)
	}

	// Generate a single ID for this entire final answer stream
	answerID := generateEventID("answer")
	logger.Debugf(ctx, "[Agent][FinalAnswer] AnswerID: %s", answerID)
	var visibleAnswer strings.Builder
	// Gateway and budgeting failures must close the IM stream exactly once.
	// Preserve already emitted text and never append a second, unrelated answer.
	defer func() {
		if retErr == nil || ctx.Err() != nil {
			return
		}
		state.FinalAnswer = visibleAnswer.String()
		terminal := event.AgentFinalAnswerData{Done: true}
		if errors.Is(retErr, agenttools.ErrProtocolArtifact) {
			// Retract rejected provider output without persisting a successful
			// fallback. The caller still receives the original protocol error.
			state.FinalAnswer = ""
			terminal.Replace = visibleAnswer.Len() > 0
		} else if strings.TrimSpace(state.FinalAnswer) == "" {
			state.FinalAnswer = finalAnswerSynthesisFallback
			terminal.Content, terminal.IsFallback = state.FinalAnswer, true
		}
		_ = e.eventBus.Emit(ctx, event.Event{
			ID: answerID, Type: event.EventAgentFinalAnswer, SessionID: sessionID, Data: terminal,
		})
	}()
	providerDone := false
	terminalContent := ""
	splitter := agenttools.NewThinkStreamSplitter()

	var llmResult *streamLLMResult
	var err error
	// This phase has its own single overflow retry. The last tool results and
	// the tool-free synthesis request differ from the preceding ReAct round.
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		inputTokens := input.tokens
		budget := e.clampCompletionBudgetToContext(inputTokens)
		if e.config.MaxContextTokens > 0 && inputTokens+budget > e.config.MaxContextTokens {
			return fmt.Errorf("final answer synthesis cannot fit after compaction: estimated input %d tokens "+
				"plus completion budget %d exceeds context window %d", inputTokens, budget, e.config.MaxContextTokens)
		}
		// Synthesis has its own attempt lineage independent of the
		// preceding ReAct request and any recovery compaction.
		llmResult, err = e.streamEncodedLLM(
			context.WithValue(ctx, businessRetryKey{}, attempt > 0),
			input.encoded,
			&chat.ChatOptions{
				RuntimeNotice: runtimeNotice,

				Temperature:         e.config.Temperature,
				MaxCompletionTokens: budget,
				PromptCacheKey:      sessionID,
				Thinking:            new(false), // A nil preference can enable the provider's default thinking mode.
			},
			func(chunk *types.StreamResponse, _ string) {
				// Defensive filter: only emit answer content, skip thinking chunks
				if chunk.ResponseType == types.ResponseTypeThinking {
					return
				}
				_, answerContent := splitter.Feed(chunk.Content)
				if splitter.TakeAnswerReset() {
					visibleAnswer.Reset()
					terminalContent = ""
					_ = e.eventBus.Emit(ctx, event.Event{
						ID: answerID, Type: event.EventAgentFinalAnswer, SessionID: sessionID,
						Data: event.AgentFinalAnswerData{Replace: true},
					})
				}
				if chunk.Done {
					_, tail := splitter.Flush()
					answerContent += tail
					providerDone = true
				}
				// Do not close the answer until the whole stream has succeeded: a
				// later error may require replacing this attempt with a retry.
				if providerDone || e.sharedEvidenceActive.Load() {
					terminalContent += answerContent
					return
				}
				if answerContent != "" {
					logger.Debugf(ctx, "[Agent][FinalAnswer] Emitting answer chunk: %d chars", len(answerContent))
					_ = e.eventBus.Emit(ctx, event.Event{
						ID:        answerID,
						Type:      event.EventAgentFinalAnswer,
						SessionID: sessionID,
						Data: event.AgentFinalAnswerData{
							Content: answerContent,
						},
					})
					visibleAnswer.WriteString(answerContent)
				}
			},
		)
		// A provider can report a full window as a length stop instead of an
		// HTTP/stream error. Reuse the ReAct detector, and account for every
		// measured attempt even when its answer is replaced by recovery.
		overflow := providerOverflow(err)
		if llmResult != nil && llmResult.Usage != nil {
			state.TurnUsage.Accumulate(*llmResult.Usage)
			if err == nil && e.responseHitContextLimit(&types.ChatResponse{
				FinishReason: llmResult.FinishReason, Usage: *llmResult.Usage,
			}) {
				overflow = true
				err = fmt.Errorf("final answer synthesis reached the context window: finish=%s prompt=%d completion=%d",
					llmResult.FinishReason, llmResult.Usage.PromptTokens, llmResult.Usage.CompletionTokens)
			}
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err == nil || attempt == 1 || !overflow {
			break
		}
		logger.Warnf(ctx, "[Agent][FinalAnswer] Context overflow; compacting before one retry: error_type=%T", err)
		compacted := e.compactFinalAnswerContext(ctx, input, state.CurrentRound+1,
			runtimeNotice, compaction.ReasonOverflow)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if compacted.tokens >= input.tokens {
			break // Sending the same rejected context again cannot recover.
		}
		input = compacted
		if visibleAnswer.Len() > 0 {
			_ = e.eventBus.Emit(ctx, event.Event{
				ID: answerID, Type: event.EventAgentFinalAnswer, SessionID: sessionID,
				Data: event.AgentFinalAnswerData{Replace: true},
			})
		}
		visibleAnswer.Reset()
		providerDone, terminalContent = false, ""
		splitter = agenttools.NewThinkStreamSplitter()
	}
	if err != nil {
		logger.Errorf(ctx, "[Agent][FinalAnswer] Final answer generation failed: error_type=%T", err)
		common.PipelineError(ctx, "Agent", "final_answer_stream_failed", map[string]interface{}{
			"session_id": sessionID,
			"error_type": fmt.Sprintf("%T", err),
		})
		return err
	}
	if err := e.checkSharedEvidence(ctx); err != nil {
		return err
	}
	// Validate the visible answer before publishing a successful terminal event.
	fullAnswer := agenttools.StripThinkBlocks(llmResult.Content)
	if strings.TrimSpace(fullAnswer) == "" {
		return fmt.Errorf("final answer synthesis returned no visible content")
	}
	_, tail := splitter.Flush()
	truncated := isLengthFinishReason(llmResult.FinishReason)
	_ = e.eventBus.Emit(ctx, event.Event{
		ID: answerID, Type: event.EventAgentFinalAnswer, SessionID: sessionID,
		Data: event.AgentFinalAnswerData{Content: terminalContent + tail, Done: true, Truncated: truncated},
	})

	logger.Infof(ctx, "[Agent][FinalAnswer] Final answer generated: %d characters", len(fullAnswer))
	common.PipelineInfo(ctx, "Agent", "final_answer_done", map[string]interface{}{
		"session_id": sessionID,
		"answer_len": len(fullAnswer),
	})
	// History is rebuilt from steps, not live answer events. Record a partial
	// synthesis so reloads retain the cap.
	if truncated {
		state.RoundSteps = append(state.RoundSteps, types.AgentStep{
			Iteration: state.CurrentRound,
			Thought:   fullAnswer, Truncated: true, Timestamp: time.Now(),
		})
	}
	state.FinalAnswer = fullAnswer
	return nil
}

// finalInput keeps the original transcript for compaction and the wire view
// for both budgeting and streaming. Rebuild only when the transcript changes.
type finalInput struct {
	messages, encoded  []chat.Message
	tokens, toolTokens int
}

func (e *AgentEngine) prepareFinalInput(messages []chat.Message, notice string) finalInput {
	in := finalInput{messages: messages, encoded: e.modelContext.EncodeMessages(messages)}
	if e.config.MaxContextTokens <= 0 {
		return in
	}
	in.tokens = e.tokenEstimator.EstimateMessages(nil) + e.tokenEstimator.EstimateRuntimeNotice(notice)
	for i := range in.encoded {
		cost := e.tokenEstimator.EstimateMessage(&in.encoded[i])
		in.tokens += cost
		if in.encoded[i].Role == "tool" {
			in.toolTokens += cost
		}
	}
	return in
}

func (e *AgentEngine) finalAnswerInputBudget() int {
	return max(e.config.MaxContextTokens-e.getCompletionTokenBudget()-contextSafetyTokens, 1)
}

// Reuse the encoded request unless compaction or trimming changed it.
func (e *AgentEngine) compactFinalAnswerContext(
	ctx context.Context, in finalInput, round int, notice string, reason compaction.Reason,
) finalInput {
	if ctx.Err() != nil || e.config.MaxContextTokens <= 0 {
		return in
	}
	compacted, changed := e.runCompaction(ctx, in.messages, round, reason)
	if ctx.Err() != nil {
		return in
	}
	if changed {
		in = e.prepareFinalInput(compacted, notice)
	}
	if in.tokens > e.finalAnswerInputBudget() || (reason == compaction.ReasonOverflow && !changed) {
		budget := max(e.finalAnswerInputBudget()-(in.tokens-in.toolTokens), 1)
		if trimmed, ok := trimEvidenceToWindow(in.messages, e.tokenEstimator, e.config.MaxContextTokens, budget); ok {
			e.contextRewrites++
			logger.Infof(ctx, "[Agent][FinalAnswer] Trimmed tool results to %d tokens", budget)
			in = e.prepareFinalInput(trimmed, notice)
		}
	}
	return in
}

// handleMaxIterations generates a final answer when the agent loop exhausted all iterations
// without the LLM producing a natural stop. Completion still persists the
// fallback and prior steps on failure, while the error remains observable.
func (e *AgentEngine) handleMaxIterations(
	ctx context.Context, query string, state *types.AgentState, sessionID string, messages []chat.Message,
) error {
	logger.Info(ctx, "Reached max iterations, generating final answer")
	common.PipelineWarn(ctx, "Agent", "max_iterations_reached", map[string]interface{}{
		"iterations": state.CurrentRound,
		"max":        e.config.MaxIterations,
	})

	// Stream final answer generation through EventBus
	if err := e.streamFinalAnswerToEventBus(ctx, query, state, sessionID, messages); err != nil {
		logger.Errorf(ctx, "Failed to synthesize final answer: error_type=%T", err)
		common.PipelineError(ctx, "Agent", "final_answer_failed", map[string]interface{}{
			"error_type": fmt.Sprintf("%T", err),
		})
		if ctx.Err() == nil && !e.withholdDerived(err) && strings.TrimSpace(state.FinalAnswer) == "" {
			e.emitFallbackFinalAnswer(ctx, state, sessionID, maxIterationsFallback(ctx))
		}
		state.IsComplete = true
		return fmt.Errorf("failed to synthesize final answer after max iterations: %w", err)
	}
	if ctx.Err() == nil && strings.TrimSpace(state.FinalAnswer) == "" {
		e.emitFallbackFinalAnswer(ctx, state, sessionID, maxIterationsFallback(ctx))
	}
	state.IsComplete = true
	return nil
}

func (e *AgentEngine) emitFallbackFinalAnswer(ctx context.Context, state *types.AgentState, sessionID, text string) {
	state.FinalAnswer = text
	if e.eventBus == nil {
		return
	}
	_ = e.eventBus.Emit(ctx, event.Event{
		ID:        generateEventID("answer"),
		Type:      event.EventAgentFinalAnswer,
		SessionID: sessionID,
		Data: event.AgentFinalAnswerData{
			Content:    state.FinalAnswer,
			Done:       true,
			IsFallback: true,
		},
	})
}

// emitCompletionEvent emits the EventAgentComplete event with execution summary.
func (e *AgentEngine) emitCompletionEvent(
	ctx context.Context, state *types.AgentState, sessionID, messageID string, startTime time.Time, loopErr error,
) {
	if loopErr == nil && state.Suspended == nil {
		e.recordCompletionEvidence(context.WithoutCancel(ctx))
	}
	// Agent tool results use request-local citation handles rather than the
	// quick-QA reference event. Recover only the chunks actually cited in the
	// final decoded answer so IM delivery can resolve their published sources.
	state.StandaloneUsage = e.StandaloneUsage()
	state.KnowledgeRefs = e.modelContext.CitedKnowledgeReferences(state.FinalAnswer)
	steps := state.RoundSteps
	if state.SuspendedStep != nil {
		steps = append(append([]types.AgentStep(nil), steps...), *state.SuspendedStep)
	}
	seen := e.takeBackgroundSeen()
	if len(state.PendingSteerMessages) > 0 || len(state.PendingBackground) > 0 || len(seen) > 0 {
		// A stop or model failure can arrive after delivery but before the next
		// response exists. Preserve that boundary without inventing an answer.
		steps = append(append([]types.AgentStep(nil), steps...), types.AgentStep{
			Iteration:            state.CurrentRound,
			UserMessagesBefore:   state.PendingSteerMessages,
			BackgroundInjections: state.PendingBackground,
			BackgroundSeenIDs:    seen,
		})
	}
	// Pending messages must not recreate a withheld step in the terminal event.
	withhold := e.withholdDerived(loopErr)
	if withhold {
		steps = nil
	}
	// Convert knowledge refs to interface{} slice for event data
	knowledgeRefsInterface := make([]interface{}, 0, len(state.KnowledgeRefs))
	for _, ref := range state.KnowledgeRefs {
		knowledgeRefsInterface = append(knowledgeRefsInterface, ref)
	}

	cancelled := loopErr != nil && errors.Is(context.Cause(ctx), context.Canceled)
	ctx = context.WithoutCancel(ctx)
	data := event.AgentCompleteData{
		Cancelled:          cancelled,
		Failed:             loopErr != nil && !cancelled,
		FinalAnswer:        state.FinalAnswer,
		NoFiles:            e.collaboration.ParentTextOnly() || withhold,
		KnowledgeRefs:      knowledgeRefsInterface,
		AgentSteps:         steps,
		SourceProof:        e.resultSourceProof(steps),
		ProjectSourceProof: e.projectSourceProof(steps),
		Usage:              turnUsage(state),
		TotalSteps:         len(state.RoundSteps),
		TotalDurationMs:    time.Since(startTime).Milliseconds(),
		MessageID:          messageID, // Include message ID for proper message update
	}
	data.RequiresEvidence, data.RecheckEvidence = e.completionEvidence(ctx)
	if withhold {
		// Signal stream handlers (withholdRevokedCompletion) to discard any
		// buffered answer tokens already emitted before revocation was detected.
		data.RequiresEvidence = true
		data.RecheckEvidence = nil
	}
	if data.RequiresEvidence && data.RecheckEvidence == nil {
		data.NoFiles = true
		data.FinalAnswer = ""
		data.AgentSteps = nil
		data.KnowledgeRefs = nil
		data.Failed = !data.Cancelled
	} else if !data.Cancelled && state.Suspended == nil &&
		!withhold &&
		!errors.Is(loopErr, collaboration.ErrExpertSelectionRequired) &&
		(state.IsComplete || data.Failed) &&
		strings.TrimSpace(data.FinalAnswer) == "" {
		if e.collaborationOwnsFailure(ctx) {
			data.FinalAnswer = e.collaborationFailureSummary(ctx, loopErr)
		} else if errors.Is(loopErr, types.ErrAgentNoProgress) {
			data.FinalAnswer = noProgressFallback(ctx)
		} else {
			data.FinalAnswer = finalAnswerSynthesisFallback
		}
	}
	if !data.NoFiles {
		data.Artifacts = e.collaborationArtifacts()
	}
	// The turn's usage is aggregated only from calls made through this chat
	// model (each round and the final answer), so it is the model the usage
	// belongs to. The message row keeps the requested binding, which can differ
	// when a request override falls back to the agent's model.
	if e.chatModel != nil {
		data.ModelID = e.chatModel.GetModelID()
	}
	if state.Suspended != nil {
		data.Suspended = state.Suspended
	}
	e.eventBus.Emit(ctx, event.Event{
		ID:        generateEventID("complete"),
		Type:      event.EventAgentComplete,
		SessionID: sessionID,
		Data:      data,
	})

	if data.Failed && state.Suspended == nil {
		// Execute and Resume share this sole terminal error publisher. Return
		// the original cause to the caller, never put provider details on SSE.
		if err := e.eventBus.Emit(ctx, event.Event{
			ID:        generateEventID("error"),
			Type:      event.EventError,
			SessionID: sessionID,
			Data: event.ErrorData{
				Error: finalAnswerSynthesisFallback, Stage: "agent_execution", SessionID: sessionID,
			},
		}); err != nil {
			logger.Warnf(ctx, "[Agent] Failed to emit execution error: %T", err)
		}
	}
	logger.Infof(ctx, "Agent execution completed in %d rounds", state.CurrentRound)
}

// turnUsage returns the turn's aggregated LLM usage, or nil when no round
// reported usage so the field stays absent from the completion event and the
// persisted message alike.
func turnUsage(state *types.AgentState) *types.TokenUsage {
	// A token scale is worth persisting on its own: the next turn's history
	// loading is calibrated by it even when this provider reported no total.
	if state == nil || (state.TurnUsage.TotalTokens == 0 && state.TurnUsage.ContextTokenScale <= 0) {
		return nil
	}
	usage := state.TurnUsage
	return &usage
}
