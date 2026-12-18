package types

// StreamEventCategory groups the 30+ flat SSE ResponseType values into five
// stable semantic families so backend handlers and frontend timelines can share
// coarse routing without duplicating per-event branching.
type StreamEventCategory string

// Semantic categories for SSE response types.
const (
	StreamCategoryContent     StreamEventCategory = "content"
	StreamCategoryStep        StreamEventCategory = "step"
	StreamCategoryInteraction StreamEventCategory = "interaction"
	StreamCategoryBackground  StreamEventCategory = "background"
	StreamCategoryLifecycle   StreamEventCategory = "lifecycle"
)

// ClassifyResponseType maps a wire ResponseType into its semantic category.
func ClassifyResponseType(rt ResponseType) StreamEventCategory {
	switch rt {
	case ResponseTypeAnswer,
		ResponseTypeReferences,
		ResponseTypeThinking,
		ResponseTypeReflection,
		ResponseTypeMemoryRecalled:
		return StreamCategoryContent

	case ResponseTypeProgress,
		ResponseTypeToolCall,
		ResponseTypeToolResult,
		ResponseTypeInstallOutput,
		ResponseTypeCommandOutput,
		ResponseTypeAgentQuery,
		ResponseTypeArtifactsPending:
		return StreamCategoryStep

	case ResponseTypeToolApprovalRequired,
		ResponseTypeToolApprovalResolved,
		ResponseTypeAgentPromptRequired,
		ResponseTypeAgentPromptResolved,
		ResponseTypeMCPOAuthRequired,
		ResponseTypeMCPOAuthResolved,
		ResponseTypeInstallPrompt:
		return StreamCategoryInteraction

	case ResponseTypeWorkStarted,
		ResponseTypeWorkEvent,
		ResponseTypeWorkFinished,
		ResponseType("collaboration_status"):
		return StreamCategoryBackground

	case ResponseTypeSessionTitle,
		ResponseTypeRunSuspended,
		ResponseTypeRunResumed,
		ResponseTypeSteer,
		ResponseTypeUserMessageInjected,
		ResponseTypeContextCompacted,
		ResponseTypeComplete,
		ResponseTypeError,
		ResponseType("stop"),
		ResponseType("heartbeat"):
		return StreamCategoryLifecycle

	default:
		return ""
	}
}

// IsInteractionResponse reports whether rt belongs to the human-in-the-loop
// interaction family (approvals, prompts, OAuth, install prompts).
func IsInteractionResponse(rt ResponseType) bool {
	return ClassifyResponseType(rt) == StreamCategoryInteraction
}

// IsBackgroundResponse reports whether rt belongs to background work or
// multi-agent collaboration progress updates.
func IsBackgroundResponse(rt ResponseType) bool {
	return ClassifyResponseType(rt) == StreamCategoryBackground
}
