package types

import "testing"

func TestClassifyResponseType_CoversAllConstants(t *testing.T) {
	all := []ResponseType{
		ResponseTypeAnswer,
		ResponseTypeReferences,
		ResponseTypeThinking,
		ResponseTypeProgress,
		ResponseTypeToolCall,
		ResponseTypeToolResult,
		ResponseTypeInstallOutput,
		ResponseTypeCommandOutput,
		ResponseTypeWorkStarted,
		ResponseTypeWorkEvent,
		ResponseTypeWorkFinished,
		ResponseTypeError,
		ResponseTypeReflection,
		ResponseTypeSessionTitle,
		ResponseTypeAgentQuery,
		ResponseTypeComplete,
		ResponseTypeArtifactsPending,
		ResponseTypeRunSuspended,
		ResponseTypeRunResumed,
		ResponseTypeToolApprovalRequired,
		ResponseTypeToolApprovalResolved,
		ResponseTypeAgentPromptRequired,
		ResponseTypeAgentPromptResolved,
		ResponseTypeMCPOAuthRequired,
		ResponseTypeMCPOAuthResolved,
		ResponseTypeMemoryRecalled,
		ResponseTypeSteer,
		ResponseTypeUserMessageInjected,
		ResponseTypeContextCompacted,
		ResponseTypeInstallPrompt,
		ResponseType("collaboration_status"),
		ResponseType("stop"),
		ResponseType("heartbeat"),
	}

	for _, rt := range all {
		cat := ClassifyResponseType(rt)
		if cat == "" {
			t.Errorf("ResponseType %q is missing a StreamEventCategory classification", rt)
		}
	}

	if got := ClassifyResponseType(ResponseTypeToolApprovalRequired); got != StreamCategoryInteraction {
		t.Fatalf("expected interaction, got %q", got)
	}
	if got := ClassifyResponseType(ResponseTypeWorkStarted); got != StreamCategoryBackground {
		t.Fatalf("expected background, got %q", got)
	}
	if got := ClassifyResponseType(ResponseType("unknown_future_event")); got != "" {
		t.Fatalf("expected empty category for unknown type, got %q", got)
	}
}
