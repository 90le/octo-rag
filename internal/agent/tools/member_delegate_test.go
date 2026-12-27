package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

type memberProbe struct {
	BaseTool
	calls  []string
	result *types.ToolResult
	err    error
}

func (p *memberProbe) Execute(_ context.Context, raw json.RawMessage) (*types.ToolResult, error) {
	p.calls = append(p.calls, string(raw))
	if p.result != nil || p.err != nil {
		return p.result, p.err
	}
	return &types.ToolResult{Success: true, Output: "verified"}, nil
}

func memberSchema(t *testing.T, r *ToolRegistry) *jsonschema.Schema {
	t.Helper()
	d, err := r.GetTool(ToolDelegateAgent)
	require.NoError(t, err)
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(d.Parameters()))
	require.NoError(t, err)
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(nil)
	require.NoError(t, compiler.AddResource("urn:agent:delegation", doc))
	schema, err := compiler.Compile("urn:agent:delegation")
	require.NoError(t, err)
	return schema
}

func TestMemberDelegateLocalCommandsAndLeases(t *testing.T) {
	r, b, ctx := collaborationTools(t)
	r.RegisterMemberDelegation(nil)
	schema := memberSchema(t, r)
	require.Len(t, r.GetModelFunctionDefinitions(), 1)
	require.Equal(t, ToolDelegateAgent, r.GetModelFunctionDefinitions()[0].Name)
	for _, name := range CollaborationToolNames {
		_, err := r.GetTool(name)
		require.NoError(t, err, "legacy collaboration tool %s must remain executable", name)
	}
	input := `{"action":"assign","assignments":[{"ref":"internal:review","question":"verify","agent_id":"template"}]}`
	var value any
	require.NoError(t, json.Unmarshal([]byte(input), &value))
	require.NoError(t, schema.Validate(value))
	for range 2 {
		result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(input))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
	}
	group, err := b.Runtime.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 1)
	require.Equal(t, "template", group.Members[0].AgentID)
	run := group.Members[0].Runs[0].ID
	send := func(expected string) *types.ToolResult {
		result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(fmt.Sprintf(`{"action":"send_message","target":"internal:review","message":"guidance","expected_run_id":%q}`, expected)))
		require.NoError(t, err)
		return result
	}
	stale := send("stale")
	require.False(t, stale.Success)
	require.Equal(t, "duplicate", stale.Data["code"])
	require.True(t, send(run).Success)
	require.True(t, send(run).Success)
	group, err = b.Runtime.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members[0].Runs, 1)
	require.Len(t, group.Members[0].Mail, 1)
	require.Equal(t, "guidance", group.Members[0].Mail[0].Content)
	for _, raw := range []string{
		`{"action":"assign","assignments":[{"ref":"internal:a","question":"one"},{"ref":"internal:b","question":"two"},{"ref":"internal:c","question":"three"},{"ref":"internal:d","question":"four"},{"ref":"internal:e","question":"five"},{"ref":"internal:f","question":"six"},{"ref":"internal:g","question":"seven"},{"ref":"internal:h","question":"eight"},{"ref":"internal:i","question":"nine"}]}`,
		`{"action":"assign","assignments":[{"ref":"internal:a","question":"one"},{"ref":"internal:a","question":"dup"}]}`,
		`{"action":"wait","timeout_ms":60001}`,
		`{"action":"wait","timeout_ms":1000,"timeout_ms":2000}`,
		`{"action":"followup","assignments":[{"ref":"internal:a","question":"new","agent_id":"other"}]}`,
		`{"action":"followup","assignments":[{"ref":"internal:a","question":"one"},{"ref":"internal:b","question":"two"}]}`,
		`{"action":"send_message","target":"/root","message":"no"}`,
	} {
		result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(raw))
		require.NoError(t, err)
		require.Equal(t, "invalid", result.Data["code"], raw)
		require.NotEmpty(t, result.Data["reason"], raw)
	}
	// Multi-item internal assign executes atomically via SpawnBatchWithReceipts.
	batchRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"internal:batch_one","question":"first task"},{"ref":"internal:batch_two","question":"second task"}]}`))
	require.NoError(t, err)
	require.True(t, batchRes.Success, batchRes.Error)
	var batchOut struct {
		Receipts []map[string]any `json:"receipts"`
	}
	require.NoError(t, json.Unmarshal([]byte(batchRes.Output), &batchOut))
	require.Len(t, batchOut.Receipts, 2)
	group, err = b.Runtime.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 3)
	wait := &memberProbe{BaseTool: NewBaseTool("wait_agent", "", nil)}
	r.tools["wait_agent"] = wait
	result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"wait","timeout_ms":1700}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, []string{`{"timeout_ms":1700}`}, wait.calls)
}

type directoryProbe struct {
	*memberProbe
	cards []ExternalMember
}

func (p *directoryProbe) ExternalMembers() []ExternalMember { return p.cards }

func TestMemberDelegateExternalDirectoryAndCorrection(t *testing.T) {
	r, b, ctx := collaborationTools(t)
	remote := &directoryProbe{memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "directory", json.RawMessage(`{"type":"object"}`))}}
	for i := 0; i < 100; i++ {
		remote.cards = append(remote.cards, ExternalMember{Ref: fmt.Sprintf("ref-%d", i), Name: fmt.Sprintf("助手%d", i), Responsibility: "查询指标"})
	}
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = WithProductConsultation(ctx, "s", remote)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s", AssistantMessageID: "m", ToolCallID: "call"})
	r.RegisterMemberDelegation(remote)
	list := json.RawMessage(`{"action":"list"}`)
	denied, err := r.ExecuteTool(types.WithExecutionTenant(ctx, 2), ToolDelegateAgent, list)
	require.NoError(t, err)
	require.False(t, denied.Success)
	require.NotContains(t, denied.Output, "ref-")
	res, err := r.ExecuteTool(ctx, ToolDelegateAgent, list)
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	var got struct {
		External []ExternalMember `json:"external_members"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.Output), &got))
	require.Equal(t, remote.cards, got.External)
	require.Contains(t, res.Output, `"members":[]`)
	for _, card := range got.External {
		for _, bad := range []string{
			`{"ref":"internal:greet","agent_id":"%s","question":"你好"}`,
			`{"ref":"internal:%s","question":"你好"}`,
			`{"ref":"%s","agent_id":"template","question":"你好"}`,
		} {
			raw := fmt.Sprintf(`{"action":"assign","assignments":[`+bad+`]}`, card.Ref)
			rejected, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(raw))
			require.NoError(t, err)
			require.Equal(t, "wrong_route", rejected.Data["code"])
			require.Equal(t, "none", rejected.Data["dispatch"])
			require.Contains(t, rejected.Error, "external_members")
		}
	}
	require.Empty(t, remote.calls)
	group, err := b.Runtime.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Empty(t, group.Members)
	for _, card := range got.External {
		raw := fmt.Sprintf(`{"action":"assign","assignments":[{"ref":"%s","question":"你好","intent":"consult"}]}`, card.Ref)
		ok, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(raw))
		require.NoError(t, err)
		require.True(t, ok.Success, ok.Error)
		require.JSONEq(t, raw, remote.calls[len(remote.calls)-1])
	}
	require.Len(t, remote.calls, 100)
}

func TestMemberDelegateMixedBatchIsolation(t *testing.T) {
	r, b, ctx := collaborationTools(t)
	remote := &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "external-card", json.RawMessage(`{"type":"object"}`))}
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
	require.Contains(t, defs[0].Description, "external-card")
	require.NotContains(t, defs[0].Description, "Start a child task")
	for _, name := range CollaborationToolNames {
		_, err := r.GetTool(name)
		require.NoError(t, err)
	}
	res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	require.NotContains(t, res.Output, "external-card")
	require.Contains(t, res.Output, `"members":[]`)
	require.NotContains(t, res.Output, "secret_config")
	schema := memberSchema(t, r)
	// Schema requires action and enforces no nested oneOf/anyOf/not; cross-field rules are enforced in Execute.
	var emptyAction any
	require.NoError(t, json.Unmarshal([]byte(`{"assignments":[{"ref":"a","question":"one"}]}`), &emptyAction))
	require.Error(t, schema.Validate(emptyAction), "action must be required in schema")
	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{`{"action":"assign","assignments":[{"ref":"external-a","question":"one","agent_id":"template"}]}`, false},
		{`{"action":"assign","assignments":[{"ref":"external-a","question":"one"},{"ref":"internal:b","question":"two"}]}`, false},
		{`{"action":"assign","assignments":[{"ref":"a"},{"ref":"b"},{"ref":"c"},{"ref":"d"}]}`, false},
		{`{"action":"assign","assignments":[{"ref":"a","continue_topic":true},{"ref":"b"}]}`, false},
		{`{"action":"assign","assignments":[{"ref":"a","agent_id":"untrusted"},{"ref":"b"}]}`, false},
		{`{"action":"assign","assignments":[{"ref":"a","question":"one"},{"ref":"b","question":"two"},{"ref":"c","question":"three"}]}`, true},
		// Backward-compat: empty action still defaults to assign in Execute.
		{`{"assignments":[{"ref":"alpha-bot","question":"one"}]}`, true},
	} {
		res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(tc.raw))
		require.NoError(t, err)
		require.Equal(t, tc.ok, res.Success, tc.raw)
		if !tc.ok {
			require.NotEmpty(t, res.Data["reason"], tc.raw)
		}
	}
	for _, bad := range [][2]string{
		{`{"action":"followup","assignments":[{"ref":"a","question":"one"},{"ref":"b","question":"two"}]}`, "invalid"},
		{`{"action":"assign","assignments":[{"ref":"a","question":"one","agent_id":"untrusted"}]}`, "wrong_route"},
	} {
		result, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(bad[0]))
		require.NoError(t, err)
		require.Equal(t, bad[1], result.Data["code"])
		require.NotEmpty(t, result.Data["reason"])
	}
	require.Len(t, remote.calls, 2)
	group, err := b.Runtime.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Empty(t, group.Members)
	for _, denied := range []context.Context{
		types.WithExecutionTenant(ctx, 2),
		collaboration.WithBinding(ctx, &collaboration.Binding{Child: &collaboration.Work{}}),
	} {
		res, err := r.ExecuteTool(denied, ToolDelegateAgent, json.RawMessage(`{"assignments":[{"ref":"external-a","question":"test"}]}`))
		require.NoError(t, err)
		require.Equal(t, "denied", res.Data["code"])
	}
	require.Len(t, remote.calls, 2)
}

func TestMemberDelegateKeepsOnlyPublicFailureDetails(t *testing.T) {
	r := NewToolRegistry()
	team := &memberProbe{BaseTool: NewBaseTool("consult_team", "role", nil)}
	r.RegisterTool(team)
	r.RegisterMemberDelegation(nil)
	for _, tc := range []struct {
		err  error
		code string
	}{
		{collaboration.ErrClosed, "closed"},
		{collaboration.ErrModelBudget, "budget"},
		{collaboration.ErrHistoryLimit, "budget"},
		{collaboration.ErrInvalidControl, "invalid"},
		{collaboration.ErrScope, "denied"},
		{context.DeadlineExceeded, "timeout"},
		{errors.New("private path"), "unknown"},
	} {
		team.err = fmt.Errorf("private backend: %w", tc.err)
		res, err := r.ExecuteTool(t.Context(), ToolDelegateAgent, json.RawMessage(`{"action":"team"}`))
		require.NoError(t, err)
		require.Equal(t, tc.code, res.Data["code"])
		require.NotContains(t, res.Error, "private")
	}
	team.err = nil
	team.result = &types.ToolResult{Error: "message budget exhausted"}
	res, err := r.ExecuteTool(t.Context(), ToolDelegateAgent, json.RawMessage(`{"action":"team"}`))
	require.NoError(t, err)
	require.Equal(t, "budget", res.Data["code"])
	require.NotEmpty(t, res.Data["reason"])
}

func TestMemberDelegateZeroCardFixedTeamSchema(t *testing.T) {
	r := NewToolRegistry()
	team := &memberProbe{BaseTool: NewBaseTool("consult_team", "team role", nil)}
	r.RegisterTool(team)
	remote := &directoryProbe{
		memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "empty directory", json.RawMessage(`{"type":"object"}`))},
		cards:       nil,
	}
	r.RegisterMemberDelegation(remote)
	defs := r.GetModelFunctionDefinitions()
	require.Len(t, defs, 1)
	require.Equal(t, ToolDelegateAgent, defs[0].Name)
	var schema map[string]any
	require.NoError(t, json.Unmarshal(defs[0].Parameters, &schema))
	props := schema["properties"].(map[string]any)
	_, hasAssignments := props["assignments"]
	require.False(t, hasAssignments, "zero-card fixed team must not expose assignments")
	actionEnum := props["action"].(map[string]any)["enum"].([]any)
	require.Contains(t, actionEnum, "list")
	require.Contains(t, actionEnum, "team")
	require.NotContains(t, actionEnum, "assign")
	require.NotContains(t, actionEnum, "followup")
	require.NotContains(t, actionEnum, "read_file", "evidence actions moved to delegate_evidence")
	require.Equal(t, []any{"action"}, schema["required"])
	evTool, err := r.GetTool(ToolDelegateEvidence)
	require.NoError(t, err)
	var evSchema map[string]any
	require.NoError(t, json.Unmarshal(evTool.Parameters(), &evSchema))
	evActions := evSchema["properties"].(map[string]any)["action"].(map[string]any)["enum"].([]any)
	require.Contains(t, evActions, "read_file")
}

func TestMemberDelegateListExposesExternalReason(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	r.RegisterMemberDelegation(nil)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "sess-1", AssistantMessageID: "m", ToolCallID: "c"})

	// Default fallback when reason is unset.
	res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.Output), &body))
	require.Equal(t, ReasonNotIMChannel, body["unavailable_reason"])

	// Sanitized reason propagates when attached for the same session.
	reasonCtx := WithProductConsultationReason(ctx, "sess-1", ReasonNoAuthorizedTargets, "当前群未授权可用外部专家")
	res, err = r.ExecuteTool(reasonCtx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	body = nil
	require.NoError(t, json.Unmarshal([]byte(res.Output), &body))
	require.Equal(t, ReasonNoAuthorizedTargets, body["unavailable_reason"])
	require.Equal(t, "当前群未授权可用外部专家", body["fix_path"])

	// Wrong session does not receive another session's reason.
	code, hint := ProductConsultationReasonFromContext(reasonCtx, "other-sess")
	require.Empty(t, code)
	require.Empty(t, hint)

	// Unlisted reason codes are ignored.
	badCtx := WithProductConsultationReason(ctx, "sess-1", "arbitrary_leak", "secret")
	code, hint = ProductConsultationReasonFromContext(badCtx, "sess-1")
	require.Empty(t, code)
	require.Empty(t, hint)

	// list populates sanitized Data metadata alongside Output.
	res, err = r.ExecuteTool(reasonCtx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.Equal(t, "product_consultation", res.Data["display_type"])
	require.Equal(t, "list", res.Data["action"])
	require.Equal(t, ReasonNoAuthorizedTargets, res.Data["unavailable_reason"])
	require.Equal(t, "当前群未授权可用外部专家", res.Data["fix_path"])

	t.Run("fixed_team_remote_with_zero_cards_exposes_reason_and_hint", func(t *testing.T) {
		r2, _, ctx2 := collaborationTools(t)
		remote := &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "fixed team", json.RawMessage(`{"type":"object"}`))},
			cards:       nil,
		}
		ctx2 = types.WithExecutionTenant(ctx2, 1)
		ctx2 = types.WithPrincipal(ctx2, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
		ctx2 = types.WithPrincipalAuthSource(ctx2, types.AuthSourceIM)
		ctx2 = types.WithIMKnowledgeScope(ctx2, []string{"scope"})
		ctx2 = WithProductConsultation(ctx2, "sess-1", remote)
		ctx2 = WithProductConsultationReason(ctx2, "sess-1", ReasonFixedTeamLocked, "当前为固定团队模式，已锁定外部产品成员。")
		ctx2 = WithToolExecContext(ctx2, &ToolExecContext{SessionID: "sess-1", AssistantMessageID: "m", ToolCallID: "c"})
		r2.RegisterMemberDelegation(remote)

		res, err := r2.ExecuteTool(ctx2, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Output), &body))
		require.Equal(t, ReasonFixedTeamLocked, body["unavailable_reason"])
		require.Equal(t, "当前为固定团队模式，已锁定外部产品成员。", body["fix_path"])
		require.Equal(t, ReasonFixedTeamLocked, res.Data["unavailable_reason"])
		require.Equal(t, "当前为固定团队模式，已锁定外部产品成员。", res.Data["fix_path"])
	})
}

func TestMemberDelegatePreservesStructuredErrorAndScopeDenied(t *testing.T) {
	r := NewToolRegistry()
	team := &memberProbe{BaseTool: NewBaseTool("consult_team", "role", nil)}
	r.RegisterTool(team)
	r.RegisterMemberDelegation(nil)

	// Structured result code must not be clobbered by err mapping.
	team.result = MemberFailure("unavailable", "none")
	team.err = errors.New("IM execution scope denied")
	res, err := r.ExecuteTool(t.Context(), ToolDelegateAgent, json.RawMessage(`{"action":"team"}`))
	require.NoError(t, err)
	require.Equal(t, "unavailable", res.Data["code"])
	require.Equal(t, "none", res.Data["dispatch"])

	// Bare IM scope denied maps to denied/none instead of unknown/unknown.
	team.result = nil
	res, err = r.ExecuteTool(t.Context(), ToolDelegateAgent, json.RawMessage(`{"action":"team"}`))
	require.NoError(t, err)
	require.Equal(t, "denied", res.Data["code"])
	require.Equal(t, "none", res.Data["dispatch"])
}

func TestMemberDelegateSpawnInternalBatchDistinctNames(t *testing.T) {
	r, b, ctx := collaborationTools(t)
	r.RegisterMemberDelegation(nil)
	batch := json.RawMessage(`{"action":"assign","assignments":[{"ref":"internal:task_alpha","question":"same query","agent_id":"template"},{"ref":"internal:task_beta","question":"same query","agent_id":"template"}]}`)
	res, err := r.ExecuteTool(ctx, ToolDelegateAgent, batch)
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	group, err := b.Runtime.Store.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 2)
}

type statefulEvidenceRemote struct {
	*directoryProbe
	ready bool
}

func (s *statefulEvidenceRemote) HasExternalEvidence() bool { return s.ready }

func TestDelegateAgentSchemaTokenRatchetAndEvidenceSplit(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	remote := &statefulEvidenceRemote{
		directoryProbe: &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "首批≤3项，累计≤16项。", json.RawMessage(`{"type":"object"}`))},
			cards:       []ExternalMember{{Ref: "alpha", Name: "Alpha", Responsibility: "查询口径"}},
		},
	}
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = WithProductConsultation(ctx, "s", remote)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s", AssistantMessageID: "m", ToolCallID: "call"})
	r.RegisterMemberDelegation(remote)

	// Before evidence exists, only delegate_agent is exposed.
	defs := r.GetModelFunctionDefinitions()
	require.Len(t, defs, 1)
	require.Equal(t, ToolDelegateAgent, defs[0].Name)
	descRunes := utf8.RuneCountInString(defs[0].Description)
	paramRunes := utf8.RuneCountInString(string(defs[0].Parameters))
	totalRunes := descRunes + paramRunes
	totalBytes := len(defs[0].Description) + len(defs[0].Parameters)
	estTokensByChars := (totalRunes + 1) / 2 // conservative for CJK+JSON
	estTokensByBytes := (totalBytes + 2) / 3
	// Compute a stricter token estimate counting CJK runes at ~1 tok and ASCII/JSON at ~4 chars/tok.
	cjk, other := 0, 0
	for _, ch := range defs[0].Description + string(defs[0].Parameters) {
		if ch > 0x7f {
			cjk++
		} else {
			other++
		}
	}
	estTokens := cjk + (other+3)/4
	t.Logf("delegate_agent dual-mode size: desc=%d runes, params=%d runes, total=%d runes / %d bytes, estTokens=%d (chars/2=%d, bytes/3=%d)",
		descRunes, paramRunes, totalRunes, totalBytes, estTokens, estTokensByChars, estTokensByBytes)
	require.LessOrEqual(t, estTokens, 650, "delegate_agent definition exceeded 650 estimated tokens")
	require.NotContains(t, defs[0].Description, types.MemberAnswerGuidance)

	// Schema marks internal-only fields and exposes poll_timeout_ms + timeout_ms alias.
	var schema map[string]any
	require.NoError(t, json.Unmarshal(defs[0].Parameters, &schema))
	props := schema["properties"].(map[string]any)
	pollTimeoutDesc := props["poll_timeout_ms"].(map[string]any)["description"].(string)
	require.Contains(t, pollTimeoutDesc, "1000-60000ms")
	timeoutDesc := props["timeout_ms"].(map[string]any)["description"].(string)
	require.Contains(t, timeoutDesc, "wait-slice polling window only")
	require.Contains(t, timeoutDesc, "NOT task lifetime")
	itemProps := props["assignments"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	for _, field := range []string{"step_id", "depends_on", "review_of"} {
		require.Contains(t, itemProps[field].(map[string]any)["description"], "internal:")
	}

	// Evidence actions are excluded from delegate_agent schema.
	for _, removed := range []string{"cite", "read_original", "include_original", "read_file", "deliver_files", "save_files"} {
		require.NotContains(t, props["action"].(map[string]any)["enum"], removed)
	}

	// list.usage documents intent=request, followup, and delegate_evidence.
	listRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, listRes.Success, listRes.Error)
	var listBody map[string]any
	require.NoError(t, json.Unmarshal([]byte(listRes.Output), &listBody))
	require.Contains(t, listBody["usage"], "intent=request")
	require.Contains(t, listBody["usage"], "followup")
	require.Contains(t, listBody["usage"], "delegate_evidence")

	// Before external evidence exists, calling evidence action on delegate_agent returns wrong_route.
	premature, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"cite","refs":["ext-1"]}`))
	require.NoError(t, err)
	require.False(t, premature.Success)
	require.Equal(t, "wrong_route", premature.Data["code"])
	require.Equal(t, "none", premature.Data["dispatch"])
	require.Contains(t, premature.Data["reason"], "delegate_evidence")

	// Once external evidence exists, RefreshDelegateEvidence dynamically exposes delegate_evidence.
	remote.ready = true
	require.True(t, r.RefreshDelegateEvidence())
	require.False(t, r.RefreshDelegateEvidence(), "second refresh is idempotent")
	defs = r.GetModelFunctionDefinitions()
	names := []string{defs[0].Name, defs[1].Name}
	require.Equal(t, []string{ToolDelegateAgent, ToolDelegateEvidence}, names)

	// Measure delegate_evidence lean size too.
	evBytes := len(defs[1].Description) + len(defs[1].Parameters)
	t.Logf("delegate_evidence size: %d runes / %d bytes", utf8.RuneCountInString(defs[1].Description)+utf8.RuneCountInString(string(defs[1].Parameters)), evBytes)
	require.LessOrEqual(t, evBytes, 750)

	// Both direct delegate_evidence and backward-compatible delegate_agent route work when evidence exists.
	evRes, err := r.ExecuteTool(ctx, ToolDelegateEvidence, json.RawMessage(`{"action":"cite","refs":["ext-1"]}`))
	require.NoError(t, err)
	require.True(t, evRes.Success, evRes.Error)
	compatRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"read_original","refs":["ext-1"],"offset":0}`))
	require.NoError(t, err)
	require.True(t, compatRes.Success, compatRes.Error)
	require.Len(t, remote.calls, 2)
}

type policyLimitsDirectoryProbe struct {
	*directoryProbe
	maxBatch, maxTurnCalls int
}

func (p *policyLimitsDirectoryProbe) ExternalPolicyLimits() (int, int) {
	return p.maxBatch, p.maxTurnCalls
}

func TestMemberDelegateDynamicBatchLimitsAndPollTimeout(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	cards := make([]ExternalMember, 0, 8)
	var assignItems []string
	for i := 0; i < 6; i++ {
		ref := fmt.Sprintf("ext-%d", i+1)
		cards = append(cards, ExternalMember{Ref: ref, Name: fmt.Sprintf("Ext%d", i+1), Responsibility: "查询"})
		assignItems = append(assignItems, fmt.Sprintf(`{"ref":%q,"question":"q%d"}`, ref, i+1))
	}
	remote := &policyLimitsDirectoryProbe{
		directoryProbe: &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "dynamic", json.RawMessage(`{"type":"object"}`))},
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
	require.Contains(t, defs[0].Description, "assign≤6项")
	require.Contains(t, defs[0].Description, "累计≤24次")

	// 6 external items succeed when ExternalMaxBatch=6, even in dual-mode.
	batch6 := fmt.Sprintf(`{"action":"assign","assignments":[%s]}`, strings.Join(assignItems, ","))
	res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(batch6))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)

	// 7 external items are rejected against effectiveMaxBatch=6.
	batch7 := fmt.Sprintf(`{"action":"assign","assignments":[%s,{"ref":"ext-7","question":"q7"}]}`, strings.Join(assignItems, ","))
	rejected, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(batch7))
	require.NoError(t, err)
	require.False(t, rejected.Success)
	require.Equal(t, "invalid", rejected.Data["code"])
	require.Contains(t, rejected.Data["reason"], "at most 6")

	// poll_timeout_ms works canonically and forwards timeout_ms to wait_agent,
	// while duplicate/mixed keys fail validation.
	wait := &memberProbe{BaseTool: NewBaseTool("wait_agent", "", nil)}
	r.tools["wait_agent"] = wait
	waitRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"wait","poll_timeout_ms":2500}`))
	require.NoError(t, err)
	require.True(t, waitRes.Success, waitRes.Error)
	require.Equal(t, []string{`{"timeout_ms":2500}`}, wait.calls)

	bothRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"wait","poll_timeout_ms":2500,"timeout_ms":2500}`))
	require.NoError(t, err)
	require.False(t, bothRes.Success)
	require.Equal(t, "invalid", bothRes.Data["code"])

	// External-only registry uses effectiveMaxBatch as schema maxItems.
	extOnly := NewToolRegistry()
	extOnly.SetExternalPolicyLimits(5, 20)
	extRemote := &directoryProbe{
		memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "ext-only", json.RawMessage(`{"type":"object"}`))},
		cards:       cards,
	}
	extOnly.RegisterMemberDelegation(extRemote)
	var schema map[string]any
	d, err := extOnly.GetTool(ToolDelegateAgent)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(d.Parameters(), &schema))
	maxItems := schema["properties"].(map[string]any)["assignments"].(map[string]any)["maxItems"].(float64)
	require.EqualValues(t, 5, maxItems)

	// Premature delegate_evidence returns clean wrong_route guidance instead of denied.
	extCtx := WithProductConsultation(ctx, "s-ext", extRemote)
	extCtx = WithToolExecContext(extCtx, &ToolExecContext{SessionID: "s-ext", AssistantMessageID: "m", ToolCallID: "call"})
	ev := extOnly.tools[ToolDelegateEvidence].(*delegateEvidence)
	prematureEv, err := ev.Execute(extCtx, json.RawMessage(`{"action":"cite","refs":["ext-1"]}`))
	require.NoError(t, err)
	require.False(t, prematureEv.Success)
	require.Equal(t, "wrong_route", prematureEv.Data["code"])
	require.Contains(t, prematureEv.Data["reason"], "delegate_agent")

	// ExecuteTool on delegate_evidence routes delegate_agent actions to wrong_route
	// while still enforcing auth guards and strict schema on evidence actions.
	routeAssign, err := extOnly.ExecuteTool(extCtx, ToolDelegateEvidence, json.RawMessage(`{"action":"assign","assignments":[{"ref":"ext-1","question":"q1"}]}`))
	require.NoError(t, err)
	require.False(t, routeAssign.Success)
	require.Equal(t, "wrong_route", routeAssign.Data["code"])
	require.Contains(t, routeAssign.Data["reason"], "delegate_agent")

	unauthRoute, err := extOnly.ExecuteTool(context.Background(), ToolDelegateEvidence, json.RawMessage(`{"action":"assign","assignments":[{"ref":"ext-1","question":"q1"}]}`))
	require.NoError(t, err)
	require.False(t, unauthRoute.Success)
	require.Equal(t, "denied", unauthRoute.Data["code"])

	unknownEvidenceField, err := extOnly.ExecuteTool(extCtx, ToolDelegateEvidence, json.RawMessage(`{"action":"cite","refs":["ext-1"],"extra":1}`))
	require.NoError(t, err)
	require.False(t, unknownEvidenceField.Success)
	require.Equal(t, "invalid", unknownEvidenceField.Data["code"])

	// Unified sanitized unavailable slot drops unlisted reasons and redacts secrets.
	unlisted := MemberUnavailableFailure("arbitrary_internal_reason", "token=sk-secret1234567890abcdef 请联系管理员")
	require.Equal(t, "unavailable", unlisted.Data["code"])
	require.Equal(t, ReasonNoAuthorizedTargets, unlisted.Data["unavailable_reason"])
	require.NotContains(t, unlisted.Data["fix_path"], "sk-secret1234567890abcdef")
	require.NotContains(t, unlisted.Error, "sk-secret1234567890abcdef")

	listed := MemberUnavailableFailure(ReasonTargetCooldown, "目标暂处于冷却，请稍后重试。")
	require.Equal(t, ReasonTargetCooldown, listed.Data["unavailable_reason"])
	require.Equal(t, "目标暂处于冷却，请稍后重试。", listed.Data["fix_path"])
}

type cooldownDirectoryProbe struct {
	*directoryProbe
	unavailable []UnavailableExternalMember
}

func (p *cooldownDirectoryProbe) UnavailableExternalMembers() []UnavailableExternalMember {
	return p.unavailable
}

func TestMemberDelegateListPartialCooldownAndDefensiveCopy(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	remote := &cooldownDirectoryProbe{
		directoryProbe: &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "partial cooldown", json.RawMessage(`{"type":"object"}`))},
			cards: []ExternalMember{
				{Ref: "ext-1", Name: "Alpha", Responsibility: "产品A口径"},
				{Ref: "ext-2", Name: "Beta", Responsibility: "产品B口径"},
			},
		},
		unavailable: []UnavailableExternalMember{
			{Name: "Gamma\n", Status: "cooldown", RetryAfterS: 120},
			{Name: "   ", Status: "cooldown", RetryAfterS: 30},
		},
	}
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = WithProductConsultation(ctx, "s-partial", remote)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s-partial", AssistantMessageID: "m", ToolCallID: "call"})
	r.RegisterMemberDelegation(remote)

	// Defensive copy & sanitization: mutating returned slice does not mutate probe state.
	rawTool, err := r.GetTool(ToolDelegateAgent)
	require.NoError(t, err)
	delegate := rawTool.(*memberDelegate)
	copied := delegate.unavailableDirectory()
	require.Len(t, copied, 1)
	require.Equal(t, UnavailableExternalMember{Name: "Gamma", Status: "cooldown", RetryAfterS: 120}, copied[0])
	copied[0].Name = "mutated"
	require.Equal(t, "Gamma\n", remote.unavailable[0].Name)

	// list surfaces 2 healthy targets in external_members and 1 sanitized cooling target in unavailable_members.
	res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)

	var rawBody map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.Output), &rawBody))
	_, hasUnavailableReason := rawBody["unavailable_reason"]
	require.False(t, hasUnavailableReason, "partial degradation must not mark the whole turn unavailable")
	require.EqualValues(t, 1, rawBody["unavailable_count"])
	require.EqualValues(t, 2, res.Data["source_count"])

	rawUnavailable, ok := rawBody["unavailable_members"].([]any)
	require.True(t, ok)
	require.Len(t, rawUnavailable, 1)
	entry, ok := rawUnavailable[0].(map[string]any)
	require.True(t, ok)
	_, hasRef := entry["ref"]
	require.False(t, hasRef, "unavailable_members entries must carry zero callable ref")
	require.Equal(t, "Gamma", entry["name"])
	require.Equal(t, "cooldown", entry["status"])
	require.EqualValues(t, 120, entry["retry_after_s"])

	var typedBody struct {
		External    []ExternalMember            `json:"external_members"`
		Unavailable []UnavailableExternalMember `json:"unavailable_members"`
		Count       int                         `json:"unavailable_count"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.Output), &typedBody))
	require.Equal(t, remote.cards, typedBody.External)
	require.Equal(t, []UnavailableExternalMember{{Name: "Gamma", Status: "cooldown", RetryAfterS: 120}}, typedBody.Unavailable)
	require.Equal(t, 1, typedBody.Count)

	// Healthy targets remain dispatchable in parallel during partial degradation.
	assignRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"ext-1","question":"查A口径","intent":"consult"},{"ref":"ext-2","question":"查B口径","intent":"consult"}]}`))
	require.NoError(t, err)
	require.True(t, assignRes.Success, assignRes.Error)
	require.Len(t, remote.calls, 1)

	// When all targets recover (unavailable empty), unavailable_members and unavailable_count are omitted.
	remote.unavailable = nil
	healthyRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.True(t, healthyRes.Success, healthyRes.Error)
	var healthyBody map[string]any
	require.NoError(t, json.Unmarshal([]byte(healthyRes.Output), &healthyBody))
	_, hasUnavailableMembers := healthyBody["unavailable_members"]
	_, hasUnavailableCount := healthyBody["unavailable_count"]
	require.False(t, hasUnavailableMembers)
	require.False(t, hasUnavailableCount)
}

func TestMemberDelegateListAllExternalTargetsInCooldown(t *testing.T) {
	for _, withLocal := range []bool{false, true} {
		name := "external_only"
		if withLocal {
			name = "dual_mode"
		}
		t.Run(name, func(t *testing.T) {
			var r *ToolRegistry
			var ctx context.Context
			if withLocal {
				r, _, ctx = collaborationTools(t)
			} else {
				r = NewToolRegistry()
				ctx = t.Context()
			}
			remote := &cooldownDirectoryProbe{
				directoryProbe: &directoryProbe{
					memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "all cooldown", json.RawMessage(`{"type":"object"}`))},
					cards:       nil,
				},
				unavailable: []UnavailableExternalMember{
					{Name: "Alpha", Status: "cooldown", RetryAfterS: 60},
					{Name: "Beta", Status: "", RetryAfterS: -5},
				},
			}
			ctx = types.WithExecutionTenant(ctx, 1)
			ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
			ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
			ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
			ctx = WithProductConsultation(ctx, "s-all-cool", remote)
			ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s-all-cool", AssistantMessageID: "m", ToolCallID: "call"})
			r.RegisterMemberDelegation(remote)

			res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
			require.NoError(t, err)
			require.True(t, res.Success, res.Error)
			require.Equal(t, ReasonTargetCooldown, res.Data["unavailable_reason"])
			require.EqualValues(t, 0, res.Data["source_count"])

			var rawBody map[string]any
			require.NoError(t, json.Unmarshal([]byte(res.Output), &rawBody))
			extSlice, ok := rawBody["external_members"].([]any)
			require.True(t, ok, "external_members must serialize as empty array")
			require.Empty(t, extSlice)
			require.Equal(t, ReasonTargetCooldown, rawBody["unavailable_reason"])
			require.EqualValues(t, 2, rawBody["unavailable_count"])

			var typedBody struct {
				External    []ExternalMember            `json:"external_members"`
				Unavailable []UnavailableExternalMember `json:"unavailable_members"`
				Count       int                         `json:"unavailable_count"`
			}
			require.NoError(t, json.Unmarshal([]byte(res.Output), &typedBody))
			require.Empty(t, typedBody.External)
			require.Equal(t, []UnavailableExternalMember{
				{Name: "Alpha", Status: "cooldown", RetryAfterS: 60},
				{Name: "Beta", Status: "cooldown", RetryAfterS: 0},
			}, typedBody.Unavailable)
			require.Equal(t, 2, typedBody.Count)
		})
	}
}

func TestMemberDelegateRejectsForgedAndCoolingTargetDispatch(t *testing.T) {
	r, _, ctx := collaborationTools(t)
	remote := &cooldownDirectoryProbe{
		directoryProbe: &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "partial cooldown", json.RawMessage(`{"type":"object"}`))},
			cards: []ExternalMember{
				{Ref: "ext-1", Name: "Alpha", Responsibility: "产品A口径"},
				{Ref: "ext-2", Name: "Beta", Responsibility: "产品B口径"},
			},
		},
		unavailable: []UnavailableExternalMember{
			{Name: "Gamma", Status: "cooldown", RetryAfterS: 90},
		},
	}
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
	ctx = WithProductConsultation(ctx, "s-reject", remote)
	ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s-reject", AssistantMessageID: "m", ToolCallID: "call"})
	r.RegisterMemberDelegation(remote)

	for _, tc := range []struct {
		name              string
		raw               string
		wantCode          string
		wantUnavailableBy string
	}{
		{
			name:              "assign_display_name_of_cooling_target",
			raw:               `{"action":"assign","assignments":[{"ref":"Gamma","question":"查询口径","intent":"consult"}]}`,
			wantCode:          "unavailable",
			wantUnavailableBy: ReasonTargetCooldown,
		},
		{
			name:              "request_display_name_of_cooling_target",
			raw:               `{"action":"assign","assignments":[{"ref":"Gamma","question":"原样发送","intent":"request"}]}`,
			wantCode:          "unavailable",
			wantUnavailableBy: ReasonTargetCooldown,
		},
		{
			name:              "followup_display_name_of_cooling_target",
			raw:               `{"action":"followup","assignments":[{"ref":"Gamma","question":"追问细节"}]}`,
			wantCode:          "unavailable",
			wantUnavailableBy: ReasonTargetCooldown,
		},
		{
			name:              "batch_mixing_healthy_and_cooling_name",
			raw:               `{"action":"assign","assignments":[{"ref":"ext-1","question":"查A"},{"ref":"Gamma","question":"查C"}]}`,
			wantCode:          "unavailable",
			wantUnavailableBy: ReasonTargetCooldown,
		},
		{
			name:     "forged_unknown_ref",
			raw:      `{"action":"assign","assignments":[{"ref":"forged-ref","question":"越权查询","intent":"consult"}]}`,
			wantCode: "invalid_ref",
		},
		{
			name:     "internal_prefix_impersonating_cooling_target",
			raw:      `{"action":"assign","assignments":[{"ref":"internal:Gamma","question":"绕过冷却"}]}`,
			wantCode: "wrong_route",
		},
		{
			name:     "agent_id_impersonating_cooling_target",
			raw:      `{"action":"assign","assignments":[{"ref":"internal:sub","agent_id":"Gamma","question":"绕过冷却"}]}`,
			wantCode: "wrong_route",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(tc.raw))
			require.NoError(t, err)
			require.False(t, res.Success)
			require.Equal(t, tc.wantCode, res.Data["code"])
			require.Equal(t, "none", res.Data["dispatch"])
			if tc.wantUnavailableBy != "" {
				require.Equal(t, tc.wantUnavailableBy, res.Data["unavailable_reason"])
			}
		})
	}
	require.Empty(t, remote.calls, "rejected calls must never dispatch to remote")
}

func TestDelegateAgentListExplainsDynamicSubtasksWhenMembersEmpty(t *testing.T) {
	t.Run("internal_enabled_empty_members", func(t *testing.T) {
		r, _, ctx := collaborationTools(t)
		r.RegisterMemberDelegation(nil)

		res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)

		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Output), &body))
		require.Equal(t, true, body["internal"])
		require.Equal(t, false, body["external"])
		members, ok := body["members"].([]any)
		require.True(t, ok, "members must be an array")
		require.Empty(t, members)
		require.Equal(t, true, body["dynamic_internal_subtasks"])
		dynUsage, ok := body["dynamic_internal_usage"].(string)
		require.True(t, ok, "dynamic_internal_usage must be a string when internal=true")
		require.Contains(t, dynUsage, `ref="internal:<任务名>"`)
		require.Contains(t, dynUsage, "8")
		require.Contains(t, dynUsage, "members")

		// Dynamic subtask dispatch succeeds immediately even though initial members was [].
		assignRes, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"assign","assignments":[{"ref":"internal:dynamic_check","question":"核对指标口径"}]}`))
		require.NoError(t, err)
		require.True(t, assignRes.Success, assignRes.Error)
	})

	t.Run("internal_enabled_with_external_preserves_both_usages", func(t *testing.T) {
		r, _, ctx := collaborationTools(t)
		remote := &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "directory", json.RawMessage(`{"type":"object"}`))},
			cards:       []ExternalMember{{Ref: "ext_1", Name: "TargetA", Responsibility: "查询口径"}},
		}
		ctx = types.WithExecutionTenant(ctx, 1)
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
		ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
		ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
		ctx = WithProductConsultation(ctx, "s-dyn-ext", remote)
		ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s-dyn-ext", AssistantMessageID: "m", ToolCallID: "call"})
		r.RegisterMemberDelegation(remote)

		res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)

		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Output), &body))
		require.Equal(t, true, body["internal"])
		require.Equal(t, true, body["external"])
		require.Empty(t, body["members"])
		require.Equal(t, true, body["dynamic_internal_subtasks"])
		dynUsage, ok := body["dynamic_internal_usage"].(string)
		require.True(t, ok)
		require.Contains(t, dynUsage, `ref="internal:<任务名>"`)
		extUsage, ok := body["usage"].(string)
		require.True(t, ok)
		require.Contains(t, extUsage, "intent=request")
	})

	t.Run("internal_disabled_fail_closed", func(t *testing.T) {
		r := NewToolRegistry()
		remote := &directoryProbe{
			memberProbe: &memberProbe{BaseTool: NewBaseTool(ToolConsultProduct, "directory", json.RawMessage(`{"type":"object"}`))},
			cards:       []ExternalMember{{Ref: "ext_1", Name: "TargetA", Responsibility: "查询口径"}},
		}
		ctx := types.WithExecutionTenant(t.Context(), 1)
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sender"})
		ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
		ctx = types.WithIMKnowledgeScope(ctx, []string{"scope"})
		ctx = WithProductConsultation(ctx, "s-ext-only", remote)
		ctx = WithToolExecContext(ctx, &ToolExecContext{SessionID: "s-ext-only", AssistantMessageID: "m", ToolCallID: "call"})
		r.RegisterMemberDelegation(remote)

		res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)

		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Output), &body))
		require.Equal(t, false, body["internal"])
		require.Equal(t, true, body["external"])
		if dyn, exists := body["dynamic_internal_subtasks"]; exists {
			require.Equal(t, false, dyn, "dynamic_internal_subtasks must be false or omitted when internal=false")
		}
		_, hasDynUsage := body["dynamic_internal_usage"]
		require.False(t, hasDynUsage, "internal usage hint must never be emitted when internal=false")
		_, hasInternalUsage := body["internal_usage"]
		require.False(t, hasInternalUsage, "internal usage hint must never be emitted when internal=false")
		if usage, ok := body["usage"].(string); ok {
			require.NotContains(t, usage, "internal:<")
			require.NotContains(t, usage, "动态子任务")
		}
	})

	t.Run("fixed_roster_disables_dynamic_internal_subtasks", func(t *testing.T) {
		r, b, ctx := collaborationTools(t)
		for _, tool := range NewTeamCollaborationTools(
			b,
			func(context.Context, string, string) (string, error) { return `{}`, nil },
			types.CollaborationMember{Name: "analyst_1", Role: "指标核对", AgentID: "tpl-1"},
		) {
			r.tools[tool.Name()] = tool
		}
		r.RegisterMemberDelegation(nil)

		res, err := r.ExecuteTool(ctx, ToolDelegateAgent, json.RawMessage(`{"action":"list"}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)

		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Output), &body))
		require.Equal(t, true, body["internal"])
		if dyn, exists := body["dynamic_internal_subtasks"]; exists {
			require.Equal(t, false, dyn)
		}
		_, hasDynUsage := body["dynamic_internal_usage"]
		require.False(t, hasDynUsage)
	})
}
