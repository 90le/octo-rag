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
		require.NotEmpty(t, res.Data["reason"])
		require.NotContains(t, res.Error, "never echo")
	}
}

func TestMemberFailureKnownMappings(t *testing.T) {
	for _, tc := range []struct {
		msg      string
		code     string
		dispatch string
		retry    bool
	}{
		{"only same-workspace reasoning agents without management privileges may be delegated", "denied", "none", false},
		{"selected resource is outside the delegated scope or no longer available", "denied", "none", false},
		{"delegated template identity changed", "denied", "none", false},
		{"delegated template permissions changed; start a newly authorized turn", "denied", "none", false},
		{"only child agents can address /root", "denied", "none", false},
		{"expected 1 to 16 child agents", "invalid", "none", true},
		{"SQLITE_BUSY: database is locked", "busy", "none", true},
		{"ERROR: could not serialize access due to concurrent update", "busy", "none", true},
	} {
		result := MemberExecutionFailure(errors.New(tc.msg))
		require.Equal(t, tc.code, result.Data["code"], tc.msg)
		require.Equal(t, tc.dispatch, result.Data["dispatch"], tc.msg)
		require.Equal(t, tc.retry, result.Data["retryable"], tc.msg)
		require.NotEmpty(t, result.Data["reason"], tc.msg)
		require.NotContains(t, result.Error, tc.msg)
	}
}

func TestMemberFailureInvalidRefAndGuidance(t *testing.T) {
	fail := MemberFailure("invalid_ref", "none")
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(fail.Error), &body))
	require.False(t, fail.Success)
	require.Equal(t, fail.Data, body)
	require.Equal(t, "invalid_ref", body["code"])
	require.Equal(t, "none", body["dispatch"])
	require.Equal(t, true, body["retryable"])
	require.Contains(t, body["next"], "list")
	require.Contains(t, body["next"], "ext_")

	guided := MemberFailureWithGuidance("invalid", "none", "duplicate target", "请拆分为单目标调用")
	var guidedBody map[string]any
	require.NoError(t, json.Unmarshal([]byte(guided.Error), &guidedBody))
	require.Equal(t, "invalid", guidedBody["code"])
	require.Equal(t, "none", guidedBody["dispatch"])
	require.Equal(t, true, guidedBody["retryable"])
	require.Equal(t, "duplicate target", guidedBody["reason"])
	require.Equal(t, "请拆分为单目标调用", guidedBody["next"])
}
