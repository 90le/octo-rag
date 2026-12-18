package tools

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/stretchr/testify/require"
)

func TestMemberFailureContract(t *testing.T) {
	for _, tc := range []struct {
		err            error
		code, dispatch string
		retry          bool
	}{
		{collaboration.ErrBudgetExceeded, "budget", "none", false},
		{collaboration.ErrConflict, "duplicate", "none", false},
		{collaboration.ErrScope, "denied", "none", false},
		{collaboration.ErrConcurrencyBusy, "busy", "none", true},
		{errors.New("private backend message"), "unknown", "unknown", false},
	} {
		result := MemberExecutionFailure(tc.err)
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(result.Error), &body))
		require.False(t, result.Success)
		require.Equal(t, result.Data, body)
		require.Equal(t, tc.code, body["code"])
		require.Equal(t, tc.dispatch, body["dispatch"])
		require.Equal(t, tc.retry, body["retryable"])
		require.NotEmpty(t, body["next"])
		require.NotContains(t, result.Error, tc.err.Error())
	}
}

func TestMemberInvalidArgumentsReturnSafeFeedback(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	r.RegisterMemberDelegation(nil)
	for _, a := range []string{`{"action":"wait","assignments":[{"ref":"wrong"}]}`, `{"action":"invalid","private":"never echo this"}`, `{"action":"assign","assignments":[]}`} {
		res, e := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(a))
		require.NoError(t, e)
		require.Equal(t, "invalid", res.Data["code"])
		require.NotContains(t, res.Error, "never echo")
	}
}
