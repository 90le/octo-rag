package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttoken "github.com/Tencent/WeKnora/internal/agent/token"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIsWaitCallRecognizesDelegateAgentWait(t *testing.T) {
	waitCall := types.ToolCall{
		ID:     "call-1",
		Name:   agenttools.ToolDelegateAgent,
		Args:   map[string]any{"action": "wait", "timeout_ms": 5000},
		Result: &types.ToolResult{Success: true, RuntimeWait: true},
	}
	require.True(t, isWaitCall(waitCall))

	// Round-trip WaitPositions through RunSnapshot JSON marshaling and decoding.
	snap := RunSnapshot{
		Version: RunSnapshotVersion,
		CompletedSteps: []types.AgentStep{
			{ToolCalls: []types.ToolCall{waitCall}},
		},
	}
	data, err := json.Marshal(snap)
	require.NoError(t, err)
	decoded, err := DecodeRunSnapshot(data)
	require.NoError(t, err)
	require.Len(t, decoded.CompletedSteps, 1)
	require.True(t, decoded.CompletedSteps[0].ToolCalls[0].Result.RuntimeWait)

	// Non-wait delegate_agent actions and failed results must not be treated as waits.
	assignCall := types.ToolCall{
		ID:     "call-2",
		Name:   agenttools.ToolDelegateAgent,
		Args:   map[string]any{"action": "assign", "assignments": []any{}},
		Result: &types.ToolResult{Success: true, RuntimeWait: true},
	}
	require.False(t, isWaitCall(assignCall))

	failedWait := waitCall
	failedWait.Result = &types.ToolResult{Success: false, RuntimeWait: true}
	require.False(t, isWaitCall(failedWait))
}

func TestRetryableModelStartExpandedCodes(t *testing.T) {
	retryable := []error{
		&api.HTTPError{StatusCode: http.StatusTooManyRequests},
		&api.HTTPError{StatusCode: http.StatusServiceUnavailable},
		&api.HTTPError{StatusCode: http.StatusRequestTimeout},
		&api.HTTPError{StatusCode: http.StatusInternalServerError},
		&api.HTTPError{StatusCode: http.StatusBadGateway},
		&api.HTTPError{StatusCode: http.StatusGatewayTimeout},
		&api.HTTPError{StatusCode: 529},
		&api.TransportError{Err: errors.New("connection reset")},
		context.DeadlineExceeded,
	}
	for _, err := range retryable {
		require.True(t, retryableModelStart(err), "expected retryable: %v", err)
	}

	nonRetryable := []error{
		&api.HTTPError{StatusCode: http.StatusBadRequest},
		&api.HTTPError{StatusCode: http.StatusForbidden},
		&api.HTTPError{StatusCode: http.StatusUnauthorized},
		context.Canceled,
		errors.New("plain error"),
	}
	for _, err := range nonRetryable {
		require.False(t, retryableModelStart(err), "expected non-retryable: %v", err)
	}
}

func TestTrimEvidenceToWindowIncludesUserRoleMemberResult(t *testing.T) {
	estimator, err := agenttoken.NewEstimator()
	require.NoError(t, err)
	memberMsg := chat.Message{
		Role:    "user",
		Kind:    compaction.MemberResultKind,
		Content: strings.Repeat("alpha-bot final analysis segment. ", 2500),
	}
	toolMsg := chat.Message{
		Role:       "tool",
		Name:       "knowledge_search",
		ToolCallID: "tc-1",
		Content:    strings.Repeat("ordinary search hit. ", 200),
	}
	messages := []chat.Message{memberMsg, toolMsg}

	trimmed, ok := trimEvidenceToWindow(messages, estimator, 4000, 1000)
	require.True(t, ok)
	require.Len(t, trimmed, 2)
	require.Equal(t, "user", trimmed[0].Role)
	require.Equal(t, compaction.MemberResultKind, trimmed[0].Kind)
	require.Less(t, len(trimmed[0].Content), len(memberMsg.Content))
	require.Contains(t, trimmed[0].Content, "Partial member evidence")
}
