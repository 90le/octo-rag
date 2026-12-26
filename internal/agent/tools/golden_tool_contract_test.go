package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestGoldenDelegateDynamicPolicyLimitsAndTokenCap(t *testing.T) {
	cards := make([]ExternalMember, 0, 8)
	var items6 []string
	for i := 1; i <= 8; i++ {
		ref := fmt.Sprintf("ext-%d", i)
		cards = append(cards, ExternalMember{Ref: ref, Name: fmt.Sprintf("Ext%d", i), Responsibility: "口径查询"})
		if i <= 6 {
			items6 = append(items6, fmt.Sprintf(`{"ref":%q,"question":"q%d"}`, ref, i))
		}
	}

	// 1. Dual-mode with remote externalPolicyLimits (ExternalMaxBatch=6, ExternalMaxTurnCalls=24).
	r, _, ctx := collaborationTools(t)
	remote := &policyLimitsDirectoryProbe{
		directoryProbe: &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "动态批次。", json.RawMessage(`{"type":"object"}`))},
			cards:       cards,
		},
		maxBatch:     6,
		maxTurnCalls: 24,
	}
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = WithProductConsultation(ctx, "s", remote)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s", AssistantMessageID: "m", ToolCallID: "call"})
	r.RegisterMemberDelegation(remote)

	defs := r.GetModelFunctionDefinitions()
	require.Len(t, defs, 1)
	require.Equal(t, ToolDelegateAgent, defs[0].Name)
	require.Contains(t, defs[0].Description, "assign≤6项")
	require.Contains(t, defs[0].Description, "累计≤24次")

	// Dual-mode estimated token cap <= 650.
	cjk, other := 0, 0
	for _, ch := range defs[0].Description + string(defs[0].Parameters) {
		if ch > 0x7f {
			cjk++
		} else {
			other++
		}
	}
	estTokens := cjk + (other+3)/4
	require.LessOrEqual(t, estTokens, 650, "delegate_agent dual-mode exceeded 650 estimated tokens (%d)", estTokens)

	// Execute honors ExternalMaxBatch=6 and rejects 7.
	res6, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(fmt.Sprintf(`{"action":"assign","assignments":[%s]}`, strings.Join(items6, ","))))
	require.NoError(t, err)
	require.True(t, res6.Success, res6.Error)

	res7, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(fmt.Sprintf(`{"action":"assign","assignments":[%s,{"ref":"ext-7","question":"q7"}]}`, strings.Join(items6, ","))))
	require.NoError(t, err)
	require.False(t, res7.Success)
	require.Equal(t, "invalid", res7.Data["code"])
	require.Contains(t, res7.Data["reason"], "at most 6")

	// 2. External-only registry SetExternalPolicyLimits drives schema() maxItems & Description().
	extOnly := NewToolRegistry()
	extOnly.SetExternalPolicyLimits(5, 20)
	extRemote := &directoryProbe{
		memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "外部直连。", json.RawMessage(`{"type":"object"}`))},
		cards:       cards,
	}
	extOnly.RegisterMemberDelegation(extRemote)
	tool, err := extOnly.GetTool(ToolDelegateAgent)
	require.NoError(t, err)
	require.Contains(t, tool.Description(), "assign≤5项")
	require.Contains(t, tool.Description(), "累计≤20次")

	var schema map[string]any
	require.NoError(t, json.Unmarshal(tool.Parameters(), &schema))
	maxItems := schema["properties"].(map[string]any)["assignments"].(map[string]any)["maxItems"].(float64)
	require.EqualValues(t, 5, maxItems)

	// Without context CollaborationConfig, Execute() falls back to registry limit (5):
	// 5 succeeds and 6 fails.
	regCtx := types.WithExecutionTenant(ctx, 1)
	regCtx = WithProductConsultation(regCtx, "s-reg", extRemote)
	regCtx = WithToolExecContext(regCtx, &ToolExecContext{SessionID: "s-reg", AssistantMessageID: "m", ToolCallID: "call"})
	res5, err := extOnly.ExecuteTool(regCtx, ToolDelegateAgent, json.RawMessage(fmt.Sprintf(`{"action":"assign","assignments":[%s]}`, strings.Join(items6[:5], ","))))
	require.NoError(t, err)
	require.True(t, res5.Success, res5.Error)
	res6Over, err := extOnly.ExecuteTool(regCtx, ToolDelegateAgent, json.RawMessage(fmt.Sprintf(`{"action":"assign","assignments":[%s]}`, strings.Join(items6, ","))))
	require.NoError(t, err)
	require.False(t, res6Over.Success)
	require.Equal(t, "invalid", res6Over.Data["code"])
	require.Contains(t, res6Over.Data["reason"], "at most 5")

	// With context CollaborationConfig (ExternalMaxBatch=4), context overrides registry (5):
	// 4 succeeds and 5 fails ("at most 4").
	extCtx := types.WithCollaborationConfig(regCtx, &types.CollaborationConfig{ExternalMaxBatch: 4, ExternalMaxTurnCalls: 12})
	extCtx = WithProductConsultation(extCtx, "s-ctx", extRemote)
	extCtx = WithToolExecContext(extCtx, &ToolExecContext{SessionID: "s-ctx", AssistantMessageID: "m", ToolCallID: "call"})
	res4, err := extOnly.ExecuteTool(extCtx, ToolDelegateAgent, json.RawMessage(fmt.Sprintf(`{"action":"assign","assignments":[%s]}`, strings.Join(items6[:4], ","))))
	require.NoError(t, err)
	require.True(t, res4.Success, res4.Error)
	res5Over, err := extOnly.ExecuteTool(extCtx, ToolDelegateAgent, json.RawMessage(fmt.Sprintf(`{"action":"assign","assignments":[%s]}`, strings.Join(items6[:5], ","))))
	require.NoError(t, err)
	require.False(t, res5Over.Success)
	require.Equal(t, "invalid", res5Over.Data["code"])
	require.Contains(t, res5Over.Data["reason"], "at most 4")
}

func TestGoldenPollTimeoutCanonicalAndAliasWait(t *testing.T) {
	waitCases := []struct {
		name string
		raw  string
		want bool
	}{
		{"default_wait", `{"action":"wait"}`, true},
		{"poll_timeout_min", `{"action":"wait","poll_timeout_ms":1000}`, true},
		{"poll_timeout_max", `{"action":"wait","poll_timeout_ms":60000}`, true},
		{"timeout_alias", `{"action":"wait","timeout_ms":30000}`, true},
		{"mixed_keys_rejected", `{"action":"wait","poll_timeout_ms":2000,"timeout_ms":2000}`, false},
		{"duplicate_poll_timeout_rejected", `{"action":"wait","poll_timeout_ms":2000,"poll_timeout_ms":3000}`, false},
		{"duplicate_timeout_alias_rejected", `{"action":"wait","timeout_ms":2000,"timeout_ms":3000}`, false},
		{"poll_timeout_below_range", `{"action":"wait","poll_timeout_ms":999}`, false},
		{"poll_timeout_above_range", `{"action":"wait","poll_timeout_ms":60001}`, false},
		{"timeout_alias_below_range", `{"action":"wait","timeout_ms":999}`, false},
		{"timeout_alias_above_range", `{"action":"wait","timeout_ms":60001}`, false},
		{"duplicate_action_rejected", `{"action":"wait","action":"wait"}`, false},
		{"unknown_field_rejected", `{"action":"wait","extra":1}`, false},
	}

	for _, tc := range waitCases {
		t.Run("IsDelegateWait/"+tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, IsDelegateWait(json.RawMessage(tc.raw)))
		})
	}

	r, _, ctx := collaborationTools(t)
	r.RegisterMemberDelegation(nil)
	waitProbe := &memberProbe{BaseTool: NewBaseTool("wait_agent", "", nil)}
	r.tools["wait_agent"] = waitProbe

	for _, tc := range []struct {
		name     string
		raw      string
		wantOK   bool
		wantCall string
	}{
		{"canonical_poll_timeout_ms", `{"action":"wait","poll_timeout_ms":4500}`, true, `{"timeout_ms":4500}`},
		{"alias_timeout_ms", `{"action":"wait","timeout_ms":3200}`, true, `{"timeout_ms":3200}`},
		{"mixed_rejected", `{"action":"wait","poll_timeout_ms":2000,"timeout_ms":2000}`, false, ""},
		{"duplicate_rejected", `{"action":"wait","poll_timeout_ms":2000,"poll_timeout_ms":3000}`, false, ""},
		{"out_of_range_rejected", `{"action":"wait","poll_timeout_ms":60001}`, false, ""},
	} {
		t.Run("Execute/"+tc.name, func(t *testing.T) {
			before := len(waitProbe.calls)
			res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(tc.raw))
			require.NoError(t, err)
			if tc.wantOK {
				require.True(t, res.Success, res.Error)
				require.Len(t, waitProbe.calls, before+1)
				require.Equal(t, tc.wantCall, waitProbe.calls[before])
			} else {
				require.False(t, res.Success)
				require.Equal(t, "invalid", res.Data["code"])
				require.Len(t, waitProbe.calls, before)
			}
		})
	}
}

func TestGoldenDelegateAgentVsEvidenceWrongRouteAndPrematureCiteGate(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	remote := &statefulEvidenceRemote{
		directoryProbe: &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "证据闭环。", json.RawMessage(`{"type":"object"}`))},
			cards:       []ExternalMember{{Ref: "ext-alpha", Name: "Alpha", Responsibility: "指标口径"}},
		},
	}
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = WithProductConsultation(ctx, "s", remote)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s", AssistantMessageID: "m", ToolCallID: "call"})
	r.RegisterMemberDelegation(remote)

	// Before external evidence exists: premature cite on both delegate_agent and delegate_evidence returns wrong_route.
	for _, tc := range []struct {
		tool   string
		args   string
		needle string
	}{
		{ToolDelegateAgent, `{"action":"cite","refs":["src-1"]}`, "delegate_evidence"},
		{ToolDelegateAgent, `{"action":"read_file","refs":["file-1"]}`, "delegate_evidence"},
		{ToolDelegateEvidence, `{"action":"cite","refs":["src-1"]}`, "delegate_agent"},
		{ToolDelegateEvidence, `{"action":"assign","assignments":[{"ref":"ext-alpha","question":"q"}]}`, "delegate_agent"},
		{ToolDelegateAgent, `{"action":"assign","assignments":[{"ref":"internal:ext-alpha","question":"q"}]}`, "external_members"},
		{ToolDelegateAgent, `{"action":"assign","assignments":[{"ref":"ext-alpha","agent_id":"tmpl","question":"q"}]}`, "agent_id"},
	} {
		t.Run("before_evidence/"+tc.tool+"/"+tc.needle, func(t *testing.T) {
			res, err := r.ExecuteTool(ctx, tc.tool, json.RawMessage(tc.args))
			require.NoError(t, err)
			require.False(t, res.Success)
			require.Equal(t, "wrong_route", res.Data["code"])
			require.Equal(t, "none", res.Data["dispatch"])
			require.Contains(t, res.Error, tc.needle)
		})
	}
	require.Empty(t, remote.calls)

	// Assigning external work marks evidence ready and exposes delegate_evidence cleanly.
	assignRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"ext-alpha","question":"Alpha 如何配置","intent":"consult"}]}`))
	require.NoError(t, err)
	require.True(t, assignRes.Success, assignRes.Error)
	require.True(t, r.RefreshDelegateEvidence())

	// Calling delegation actions on delegate_evidence still fails with wrong_route guiding to delegate_agent.
	wrongEv, err := r.ExecuteTool(ctx, ToolDelegateEvidence, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.False(t, wrongEv.Success)
	require.Equal(t, "wrong_route", wrongEv.Data["code"])
	require.Contains(t, wrongEv.Data["reason"], ToolDelegateAgent)

	// Valid evidence actions succeed on delegate_evidence and compatible delegate_agent route.
	citeRes, err := r.ExecuteTool(ctx, ToolDelegateEvidence, json.RawMessage(`{"action":"cite","refs":["src-1"]}`))
	require.NoError(t, err)
	require.True(t, citeRes.Success, citeRes.Error)

	readRes, err := r.ExecuteTool(ctx, ToolDelegateEvidence, json.RawMessage(`{"action":"read_original","refs":["src-1"],"offset":0}`))
	require.NoError(t, err)
	require.True(t, readRes.Success, readRes.Error)
}

func TestGoldenUnavailableSlotAndSanitizeAllowlist(t *testing.T) {
	// 1. Unified SanitizedUnavailableSlot accepts allowlisted codes, strips controls, redacts secrets, and rejects unlisted codes.
	for _, code := range []string{
		ReasonNotIMChannel,
		ReasonDMNotSupported,
		ReasonAttachmentTurnUnsupported,
		ReasonAttachmentRequestBlocked,
		ReasonPolicyDisabled,
		ReasonChannelDisabled,
		ReasonExternalChoiceDisabled,
		ReasonLocalOnly,
		ReasonTargetCooldown,
		ReasonNoAuthorizedTargets,
		ReasonPreflightUnavailable,
		ReasonFixedTeamLocked,
		ReasonTeamFollowupUnsupported,
	} {
		slot, ok := SanitizedUnavailableSlot(code, "提示\n请重试\t")
		require.True(t, ok, code)
		require.Equal(t, code, slot.UnavailableReason)
		require.Equal(t, "提示 请重试", slot.FixPath)
	}

	_, ok := SanitizedUnavailableSlot("internal_stack_trace_leak", "secret")
	require.False(t, ok)

	redactedSlot, ok := SanitizedUnavailableSlot(ReasonPolicyDisabled, "token=sk-1234567890abcdef1234 密码: secret123 请联系管理员")
	require.True(t, ok)
	require.NotContains(t, redactedSlot.FixPath, "sk-1234567890abcdef1234")
	require.NotContains(t, redactedSlot.FixPath, "secret123")
	require.Contains(t, redactedSlot.FixPath, types.RedactedMemoryPlaceholder)

	// MemberUnavailableFailure falls back safely when given an unlisted reason and never leaks secrets.
	fail := MemberUnavailableFailure("unlisted_internal_code", "密码: secret123 请检查配置")
	require.Equal(t, "unavailable", fail.Data["code"])
	require.Equal(t, "none", fail.Data["dispatch"])
	require.Equal(t, ReasonNoAuthorizedTargets, fail.Data["unavailable_reason"])
	require.NotContains(t, fail.Data["fix_path"], "secret123")
	require.NotContains(t, fail.Error, "secret123")

	// 2. delegate_agent(action="list") propagates WithProductConsultationReason for the matching session only.
	r, _, ctx := collaborationTools(t)
	r.RegisterMemberDelegation(nil)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "sess-golden", AssistantMessageID: "m", ToolCallID: "c"})
	reasonCtx := WithProductConsultationReason(ctx, "sess-golden", ReasonAttachmentRequestBlocked, "带附件消息不支持办理请求，请改用只读咨询。")
	listRes, err := r.ExecuteTool(reasonCtx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, listRes.Success, listRes.Error)
	require.Equal(t, ReasonAttachmentRequestBlocked, listRes.Data["unavailable_reason"])
	require.Equal(t, "带附件消息不支持办理请求，请改用只读咨询。", listRes.Data["fix_path"])

	// 3. SanitizeToolDataForPersist and SanitizeToolDataForClient strictly enforce productConsultationAllowedFields allowlist.
	raw := map[string]any{
		"display_type":       "product_consultation",
		"action":             "list",
		"targets":            []string{"Alpha"},
		"status":             "ok",
		"source_count":       1,
		"duration_ms":        120,
		"code":               "unavailable",
		"dispatch":           "none",
		"retryable":          false,
		"next":               "safe next",
		"external_reason":    ReasonTargetCooldown,
		"external_hint":      "safe hint",
		"unavailable_reason": ReasonTargetCooldown,
		"fix_path":           "safe fix path",
		"reason":             "public reason",
		// Forbidden fields that must be stripped:
		"raw_answer":           "SECRET_ANSWER_BODY",
		"raw_target_id":        "SECRET_TARGET_UUID",
		"internal_token":       "SECRET_TOKEN",
		"_internal_provenance": "SECRET_PROVENANCE",
	}

	for _, sanitized := range []map[string]any{
		SanitizeToolDataForPersist(ToolDelegateAgent, raw),
		SanitizeToolDataForClient(ToolDelegateAgent, raw),
	} {
		for _, forbidden := range []string{"raw_answer", "raw_target_id", "internal_token", "_internal_provenance"} {
			_, exists := sanitized[forbidden]
			require.False(t, exists, "forbidden field %q leaked", forbidden)
		}
		for _, allowed := range []string{
			"display_type", "action", "targets", "status", "source_count", "duration_ms",
			"code", "dispatch", "retryable", "next", "external_reason", "external_hint",
			"unavailable_reason", "fix_path", "reason",
		} {
			_, exists := sanitized[allowed]
			require.True(t, exists, "allowed field %q dropped", allowed)
		}
	}
}
