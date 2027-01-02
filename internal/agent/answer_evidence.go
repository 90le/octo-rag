package agent

import (
	"context"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/retrieval"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// TurnTools applies the same upper bound to the coordinator and its workers.
func TurnTools(ctx context.Context, registry *tools.ToolRegistry) *tools.ToolRegistry {
	if registry != nil && answerevidence.DocumentLookup(ctx) {
		return registry.WithoutTools(retrieval.ToolSourceBrowse, retrieval.ToolGitHubReleaseLookup)
	}
	return registry
}

// bindEvidenceTools runs after ingress classified the user's own text, before
// building the system prompt or replaying a checkpoint. Scope is per engine
// invocation, so the next question can still ask for implementation details.
func (e *AgentEngine) bindEvidenceTools(ctx context.Context) (context.Context, func()) {
	original := e.toolRegistry
	e.toolRegistry = TurnTools(ctx, original)
	hasSource := hasRegisteredTool(e, retrieval.ToolSourceBrowse)
	hasRelease := hasRegisteredTool(e, retrieval.ToolGitHubReleaseLookup)
	ctx = answerevidence.WithToolScope(ctx, hasSource, hasRelease)
	if e.collaboration != nil && e.collaboration.Child != nil && !hasSource && !hasRelease {
		ctx = answerevidence.WithSubagentScope(ctx)
	}
	return ctx, func() { e.toolRegistry = original }
}

// Keep call/result pairing when restoring a checkpoint, without reintroducing
// disabled tool inputs, outputs or images into the model's transcript.
func scopedReplayStep(ctx context.Context, step types.AgentStep) types.AgentStep {
	cloned := false
	for i, call := range step.ToolCalls {
		if (call.Name == retrieval.ToolSourceBrowse && answerevidence.ToolUnavailable(ctx, answerevidence.IntentSource)) ||
			(call.Name == retrieval.ToolGitHubReleaseLookup && answerevidence.ToolUnavailable(ctx, answerevidence.IntentRelease)) {
			if !cloned {
				step.ToolCalls = slices.Clone(step.ToolCalls)
				cloned = true
			}
			step.ToolCalls[i] = types.ToolCall{
				ID: call.ID, Name: call.Name, Args: map[string]interface{}{},
				Result: &types.ToolResult{Error: "Tool unavailable for this turn."},
			}
		}
	}
	return step
}

// recordAnswerEvidenceFromStep promotes only trusted, completed tool outcomes
// into the turn-local evidence contract. The model never controls these flags:
// source search/read and release lookup each need private markers attached by
// their trusted tools, while document evidence requires an actual returned
// passage or reader body.
func recordAnswerEvidenceFromStep(ctx context.Context, step types.AgentStep) {
	for _, call := range step.ToolCalls {
		if call.Result == nil || !call.Result.Success {
			continue
		}
		if call.Name == retrieval.ToolGitHubReleaseLookup {
			if answerevidence.ToolUnavailable(ctx, answerevidence.IntentRelease) {
				continue
			}
			action, _ := call.ExecutionArgs()["action"].(string)
			recordReleaseListResolutions(ctx, call)
			audit, hasAudit := githubReleaseLookupAudit(call.Result)
			citation, hasCitation := githubReleaseCitation(call.Result)
			if hasAudit || hasCitation || action == "latest" {
				answerevidence.RecordReleaseToolUse(ctx, true)
			}
			if hasAudit {
				answerevidence.RecordReleaseLookup(ctx, audit.Repository)
			}
			if hasCitation {
				answerevidence.RecordReleaseFact(ctx, answerevidence.ReleaseFact{
					Repository: citation.Repository,
					TagName:    citation.TagName,
					URL:        citation.URL,
					CheckedAt:  citation.CheckedAt,
				})
			}
			continue
		}
		if call.Name == retrieval.ToolSourceBrowse {
			if answerevidence.ToolUnavailable(ctx, answerevidence.IntentSource) {
				continue
			}
			action, _ := call.ExecutionArgs()["action"].(string)
			search, hasSearch := sourceBrowseSearchAudit(call.Result)
			citation, hasRead := sourceBrowseReadCitation(call.Result)
			if hasSearch || hasRead || action == "search" || action == "read" {
				answerevidence.RecordSourceToolUse(ctx)
			}
			if hasSearch {
				if search.Global {
					answerevidence.RecordSourceSearch(ctx, search.Complete, search.Matched)
					// A repository-filtered global search can legitimately precede
					// a read. Register only server-audited repositories that were
					// actually searched, never the model's filter string or a
					// merely listed repository. Keep global completeness separate.
					for _, repository := range search.Repositories {
						answerevidence.RecordSourceSearch(ctx, false, false, repository)
					}
				} else {
					answerevidence.RecordSourceSearch(ctx, search.Complete, search.Matched, search.Repository)
				}
			}
			if hasRead {
				answerevidence.RecordSourceRead(ctx, citation.Repository)
			}
			continue
		}
		if hasDocumentEvidence(call.Name, call.Result) {
			answerevidence.RecordDocumentEvidence(ctx)
		}
	}
}

// A later model-directed list may recover from a timed-out preflight. Its
// result is still produced by the scoped release tool, but an ownerless target
// can be resolved only if the list query covers every possible owner of that
// leaf. A model-filtered owner query cannot prove uniqueness.
func recordReleaseListResolutions(ctx context.Context, call types.ToolCall) {
	args := call.ExecutionArgs()
	if action, _ := args["action"].(string); action != "list" {
		return
	}
	var query string
	if raw, exists := args["query"]; exists {
		value, ok := raw.(string)
		if !ok {
			return
		}
		query = strings.ToLower(strings.TrimSpace(value))
	}
	for _, target := range answerevidence.RequiredReleaseRepositories(ctx) {
		if !strings.Contains(target, "/") && query != "" && !strings.Contains(target, query) {
			continue
		}
		if _, repository := exactReleaseReference(call.Result.Output, target); repository != "" {
			answerevidence.RecordReleaseTargetResolution(ctx, target, repository)
		}
	}
}

// githubReleaseCitation accepts only the typed, private marker attached by
// trusted release lookup code. A public tag in tool text, an arbitrary RAG
// chunk, or a source snapshot cannot set the latest-release evidence ledger.
func githubReleaseCitation(result *types.ToolResult) (types.GitHubReleaseCitation, bool) {
	if result == nil || !result.Success || result.Data == nil {
		return types.GitHubReleaseCitation{}, false
	}
	raw, ok := result.Data[types.GitHubReleaseCitationDataKey]
	if !ok {
		return types.GitHubReleaseCitation{}, false
	}
	switch citation := raw.(type) {
	case types.GitHubReleaseCitation:
		return citation, validGitHubReleaseCitation(citation)
	case *types.GitHubReleaseCitation:
		if citation != nil {
			return *citation, validGitHubReleaseCitation(*citation)
		}
	default:
	}
	return types.GitHubReleaseCitation{}, false
}

func githubReleaseLookupAudit(result *types.ToolResult) (types.GitHubReleaseLookupAudit, bool) {
	if result == nil || !result.Success || result.Data == nil {
		return types.GitHubReleaseLookupAudit{}, false
	}
	raw, ok := result.Data[types.GitHubReleaseLookupDataKey]
	if !ok {
		return types.GitHubReleaseLookupAudit{}, false
	}
	switch audit := raw.(type) {
	case types.GitHubReleaseLookupAudit:
		return audit, audit.Repository != ""
	case *types.GitHubReleaseLookupAudit:
		if audit != nil {
			return *audit, audit.Repository != ""
		}
	default:
	}
	return types.GitHubReleaseLookupAudit{}, false
}

func validGitHubReleaseCitation(citation types.GitHubReleaseCitation) bool {
	// Only a positive result from GitHub's dedicated latest-release endpoint can
	// unlock a latest-version conclusion. Bounded history, tags, and the
	// no-stable fallback remain useful context but cannot establish currentness.
	return citation.KnowledgeBaseID != "" && citation.DataSourceID != "" &&
		citation.Repository != "" && citation.TagName != "" && citation.URL != "" &&
		!citation.PublishedAt.IsZero() && !citation.CheckedAt.IsZero()
}

func sourceBrowseReadCitation(result *types.ToolResult) (types.SourceBrowseCitation, bool) {
	if result == nil || !result.Success || result.Data == nil {
		return types.SourceBrowseCitation{}, false
	}
	raw, ok := result.Data[types.SourceBrowseCitationDataKey]
	if !ok {
		return types.SourceBrowseCitation{}, false
	}
	switch citation := raw.(type) {
	case types.SourceBrowseCitation:
		return citation, citation.KnowledgeBaseID != "" && citation.Path != ""
	case *types.SourceBrowseCitation:
		if citation != nil && citation.KnowledgeBaseID != "" && citation.Path != "" {
			return *citation, true
		}
		return types.SourceBrowseCitation{}, false
	default:
		return types.SourceBrowseCitation{}, false
	}
}

func sourceBrowseSearchAudit(result *types.ToolResult) (types.SourceBrowseSearchAudit, bool) {
	if result == nil || !result.Success || result.Data == nil {
		return types.SourceBrowseSearchAudit{}, false
	}
	raw, ok := result.Data[types.SourceBrowseSearchDataKey]
	if !ok {
		return types.SourceBrowseSearchAudit{}, false
	}
	switch audit := raw.(type) {
	case types.SourceBrowseSearchAudit:
		return audit, true
	case *types.SourceBrowseSearchAudit:
		if audit != nil {
			return *audit, true
		}
	}
	return types.SourceBrowseSearchAudit{}, false
}

func hasDocumentEvidence(toolName string, result *types.ToolResult) bool {
	return retrieval.HasDocumentEvidenceResult(toolName, result)
}

func (e *AgentEngine) completeWithEvidenceFallback(
	ctx context.Context,
	state *types.AgentState,
	step types.AgentStep,
	sessionID string,
) {
	fallback := answerevidence.FallbackReply(ctx)
	if fallback == "" {
		return
	}
	logger.Warnf(ctx, "[Agent] Evidence contract stopped an unverified %s conclusion", answerevidence.IntentFromContext(ctx))
	common.PipelineWarn(ctx, "Agent", "answer_evidence_fallback", map[string]interface{}{
		"intent": string(answerevidence.IntentFromContext(ctx)),
	})
	state.FinalAnswer = fallback
	state.IsComplete = true
	state.RoundSteps = append(state.RoundSteps, historyStep(step))
	answerID := generateEventID("answer")
	_ = e.eventBus.Emit(ctx, event.Event{
		ID:        answerID,
		Type:      event.EventAgentFinalAnswer,
		SessionID: sessionID,
		Data: event.AgentFinalAnswerData{
			Content:    fallback,
			Done:       false,
			IsFallback: true,
		},
	})
	e.closeAnswerStream(ctx, sessionID, answerID, false)
	e.finishUnusedCollaboration(ctx)
}

// finishUnusedCollaboration completes a parent collaboration group when the
// turn finishes cleanly without ever delegating child work, preventing the
// deferred Binding.End cleanup from marking an unused group as "cancelled".
func (e *AgentEngine) finishUnusedCollaboration(ctx context.Context) {
	if e == nil || e.collaboration == nil || e.collaboration.Child != nil || e.collaboration.Runtime == nil || ctx == nil || ctx.Err() != nil {
		return
	}
	if delegated, err := e.collaboration.HasDelegatedWork(ctx); err == nil && !delegated {
		_, _ = e.collaboration.Runtime.Finish(e.collaboration.Context(ctx), e.collaboration.Scope, e.collaboration.Seen)
	}
}
