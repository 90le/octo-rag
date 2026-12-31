package octo

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Only the model and transport are scripted. A normal channel receipt
// must reach the same AgentEngine that consumes the verified evidence.
type nativeLeadProbe struct {
	*teamModel
	steps, dispatches atomic.Int32
	mixed             bool
	correctRoute      bool
	receipt           string
	original          string
	worker            atomic.Bool
}

type nativeLeadAdapter struct {
	*historyTurnAdapter
	probe *nativeLeadProbe
}

func (a *nativeLeadAdapter) DiscoverCapabilities(context.Context, im.ProductDiscoverRequest) (im.ProductDiscoveryResult, error) {
	target := im.OctoRelayTarget{TenantID: 1, ID: "target", Enabled: true, Revision: 1}
	return im.ProductDiscoveryResult{
		Capabilities: []im.ProductCapability{{Ref: "current-ref", Summary: "数据标准维度", Target: target}},
	}, nil
}

func (a *nativeLeadAdapter) DispatchAssignments(ctx context.Context, in im.ProductDispatchRequest) (bool, error) {
	target := im.OctoRelayTarget{TenantID: 1, ID: "target", Enabled: true, Revision: 1}
	wantStep := int32(1)
	if a.probe.correctRoute {
		wantStep = 3
	}
	if a.probe.mixed {
		wantStep = 2
	}
	wantQuestion := "维度有哪些？能举例吗？"
	if a.probe.mixed {
		wantQuestion = "维度有哪些？能举例吗。"
	}
	if a.probe.receipt != "" {
		wantQuestion = "帮我导出项目甲上周报表"
	}
	if a.probe.steps.Load() != wantStep || len(in.Assignments) != 1 || in.Assignments[0].Target != target || in.Assignments[0].Question != wantQuestion || in.Review == nil || in.Recheck(ctx) != nil {
		return true, oi.ErrRelayDenied
	}
	a.probe.dispatches.Add(1)
	evidence := "verified-dimensions"
	if a.probe.original != "" {
		evidence = a.probe.original
	}
	if !a.probe.mixed {
		if in.Cite == nil {
			return true, oi.ErrRelayDenied
		}
		if receipt := a.probe.receipt; receipt != "" {
			evidence = receipt + in.Cite("流程助手", receipt, oi.RelayReceiptText(oi.RelaySummarySource{Text: receipt, Files: 1}), in.Recheck)
		} else {
			evidence += in.Cite("规范核验员（规范）", evidence, "", in.Recheck)
		}
	}
	text, err := in.Review(ctx, evidence)
	if err != nil {
		return true, err
	}
	return true, in.Reply(ctx, text)
}

func (a *nativeLeadAdapter) DispatchFixedSeat(context.Context, im.ProductFixedSeatRequest) (bool, error) {
	return false, oi.ErrRelayDenied
}

func (a *nativeLeadAdapter) RecoverPendingTurn(context.Context, im.ProductRecoverRequest) (bool, string, error) {
	return false, "", oi.ErrRelayDenied
}

func (m *nativeLeadProbe) ChatStream(ctx context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	out := make(chan types.StreamResponse, 1)
	defer close(out)
	r := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Content: "没有收到证据"}
	if m.mixed {
		if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
			for _, tool := range opts.Tools {
				if tool.Function.Name == "delegate_agent" || tool.Function.Name == "spawn_agent" {
					return nil, oi.ErrRelayDenied
				}
			}
			m.worker.Store(true)
			r.Content = "verified-calculation"
		} else {
			r = m.mixedTurn(msgs, opts, r)
		}
		out <- r
		return out, nil
	}
	if m.receipt != "" {
		if m.steps.Add(1) == 1 {
			r.Content, r.FinishReason = "", "tool_calls"
			r.ToolCalls = []types.LLMToolCall{{ID: "request", Type: "function", Function: types.FunctionCall{Name: "delegate_agent", Arguments: `{"assignments":[{"ref":"current-ref","intent":"request","question":"帮我导出项目甲上周报表"}]}`}}}
		} else {
			r.Content = "办理成功，已发送全部文件。"
		}
		out <- r
		return out, nil
	}
	step := m.steps.Add(1)
	if m.correctRoute {
		if step <= 3 {
			args := `{"action":"list"}`
			if step > 1 {
				seen := false
				for _, msg := range msgs {
					if msg.Role != "tool" {
						continue
					}
					if step == 2 && strings.Contains(msg.Content, "external_members") && strings.Contains(msg.Content, "current-ref") {
						seen = true
						args = `{"action":"assign","assignments":[{"ref":"internal:greet","agent_id":"current-ref","question":"维度有哪些？能举例吗？"}]}`
					}
					if step == 3 && strings.Contains(msg.Content, "wrong_route") && strings.Contains(msg.Content, "external_members") {
						seen = true
						args = `{"action":"assign","assignments":[{"ref":"current-ref","intent":"consult","question":"维度有哪些？能举例吗？"}]}`
					}
				}
				if !seen {
					return nil, oi.ErrRelayDenied
				}
			}
			r.Content, r.FinishReason = "", "tool_calls"
			r.ToolCalls = []types.LLMToolCall{{ID: fmt.Sprintf("route-%d", step), Type: "function", Function: types.FunctionCall{Name: "delegate_agent", Arguments: args}}}
			out <- r
			return out, nil
		}
		step -= 2
	}
	switch step {
	case 1:
		for _, tool := range opts.Tools {
			if tool.Function.Name == "delegate_agent" && strings.Contains(tool.Function.Description, "current-ref") {
				r.Content, r.FinishReason = "", "tool_calls"
				r.ToolCalls = []types.LLMToolCall{{ID: "lookup", Type: "function", Function: types.FunctionCall{Name: tool.Function.Name, Arguments: `{"assignments":[{"ref":"current-ref","question":"维度有哪些？能举例吗？"}]}`}}}
			}
		}
	case 3:
		if m.original != "" {
			r.Content = "已核实，原文如下。"
		}
	case 2:
		for _, msg := range msgs {
			if m.original != "" && msg.Role == "tool" && strings.Contains(msg.Content, m.original) {
				_, ref, ok := strings.Cut(msg.Content, "〔外引-")
				if ok {
					token, _, _ := strings.Cut(ref, "〕")
					r.Content, r.FinishReason = "", "tool_calls"
					r.ToolCalls = []types.LLMToolCall{{ID: "quote", Type: "function", Function: types.FunctionCall{Name: "delegate_agent", Arguments: fmt.Sprintf(`{"action":"include_original","refs":["〔外引-%s〕"]}`, token)}}}
				}
				break
			}
			if strings.Contains(msg.Content, "verified-dimensions") {
				if _, ref, ok := strings.Cut(msg.Content, "〔外引-"); ok {
					token, _, _ := strings.Cut(ref, "〕")
					r.Content = "已核对维度和示例。〔外引-" + token + "〕"
				}
			}
		}
	}
	out <- r
	return out, nil
}

func TestRelayLeadRejectsInventedCompletion(t *testing.T) {
	t.Parallel()
	for _, receipt := range []string{"已受理", "等待本人确认", "状态未知", "已导出", "权限不足"} {
		t.Run(receipt, func(t *testing.T) {
			m := &nativeLeadProbe{teamModel: &teamModel{}, receipt: receipt}
			b := newTeamBot(t, teamScenario{mode: "auto", chatOverride: m, leadProbe: m})
			b.input("102", "user", "帮我导出项目甲上周报表", true)
			b.await("receipt delivery", func() bool { _, done := b.finished.Load("octo:bot:102"); return done })
			require.EqualValues(t, 1, m.dispatches.Load())
			require.EqualValues(t, 2, m.steps.Load())
			var replies []string
			for _, frame := range b.platform.snapshot() {
				if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "102" {
					replies = append(replies, frame.Payload.Content)
				}
			}
			require.Len(t, replies, 1)
			require.Contains(t, replies[0], receipt)
			require.Contains(t, replies[0], "未独立核实")
			require.Contains(t, replies[0], "未转发")
			require.Contains(t, replies[0], "外部智能体来源：流程助手")
			require.NotContains(t, replies[0], "办理成功")
		})
	}
}

func TestRelayLeadNativeAgentLoop(t *testing.T) {
	t.Parallel()
	t.Run("direct", func(t *testing.T) { checkNativeLead(t, false) })
	t.Run("list_wrong_route_correct", func(t *testing.T) { checkNativeLead(t, true) })
}

func checkNativeLead(t *testing.T, correct bool) {
	t.Helper()
	m := &nativeLeadProbe{teamModel: &teamModel{}, correctRoute: correct}
	b := newTeamBot(t, teamScenario{mode: "auto", chatOverride: m, leadProbe: m})
	b.input("102", "user", "维度有哪些？能举例吗？", true)
	b.await("entry delivery", func() bool { _, done := b.finished.Load("octo:bot:102"); return done })
	want := 2
	if correct {
		want = 4
	}
	require.EqualValues(t, want, m.steps.Load())
	require.EqualValues(t, 1, m.dispatches.Load())
	var answers []string
	for _, frame := range b.platform.snapshot() {
		if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "102" {
			answers = append(answers, strings.TrimPrefix(frame.Payload.Content, "@user "))
		}
	}
	require.Equal(t, []string{"已核对维度和示例。\n\n外部智能体来源：规范核验员（规范）"}, answers)
	require.Equal(t, "delivered", b.inputState("102"))
}

// Exercise delayed child results and the product evidence in the same engine.
// The product receives only its original excerpt, not the internal assignment.
func (m *nativeLeadProbe) mixedTurn(msgs []chat.Message, opts *chat.ChatOptions, r types.StreamResponse) types.StreamResponse {
	call := func(name, args string) types.StreamResponse {
		for _, tool := range opts.Tools {
			if tool.Function.Name == name {
				r.Content, r.FinishReason = "", "tool_calls"
				r.ToolCalls = []types.LLMToolCall{{ID: fmt.Sprintf("lookup-%d-%s", m.steps.Load(), name), Type: "function", Function: types.FunctionCall{Name: name, Arguments: args}}}
			}
		}
		return r
	}
	switch m.steps.Add(1) {
	case 1:
		return call("delegate_agent", `{"action":"assign","assignments":[{"ref":"internal:checker","question":"核算乘积"}]}`)
	case 2:
		return call("delegate_agent", `{"assignments":[{"ref":"current-ref","question":"维度有哪些？能举例吗。"}]}`)
	}
	var external, internal bool
	for _, msg := range msgs {
		external = external || strings.Contains(msg.Content, "verified-dimensions")
		internal = internal || strings.Contains(msg.Content, "verified-calculation")
	}
	if !internal && m.steps.Load() < 5 {
		return call("delegate_agent", `{"action":"wait"}`)
	}
	if internal && external {
		r.Content = "已核对维度和计算。"
	}
	return r
}

func TestRelayLeadMixedAgentLoop(t *testing.T) {
	t.Parallel()
	m := &nativeLeadProbe{teamModel: &teamModel{}, mixed: true}
	b := newTeamBot(t, teamScenario{mode: "auto", chatOverride: m, leadProbe: m, roster: &types.CollaborationConfig{Mode: "auto", Members: []types.CollaborationMember{{Name: "checker", Role: "校对计算"}}}})
	b.input("102", "user", "维度有哪些？能举例吗，另请校对员核算乘积。", true)
	b.await("mixed delivery", func() bool { _, done := b.finished.Load("octo:bot:102"); return done })
	require.True(t, m.worker.Load())
	require.EqualValues(t, 1, m.dispatches.Load())
	count := 0
	for _, frame := range b.platform.snapshot() {
		if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "102" {
			count++
			require.Contains(t, frame.Payload.Content, "已核对维度和计算。")
		}
	}
	require.Equal(t, 1, count)
	require.Equal(t, "delivered", b.inputState("102"))
}

func TestRelayLeadLongAnswerOriginal(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("维度与口径。", 2600) + "\n|字段|单位|\n|---|---|\n|cost|元|\n" + strings.Repeat("请注意例外。", 2400) + "\n[链接](https://example.org/doc)"
	m := &nativeLeadProbe{teamModel: &teamModel{}, original: body}
	b := newTeamBot(t, teamScenario{mode: "auto", chatOverride: m, leadProbe: m})
	b.adapter.setSegmentDelayForTest(0)
	b.input("102", "user", "维度有哪些？能举例吗？请附原文。", true)
	b.await("entry delivery", func() bool { _, done := b.finished.Load("octo:bot:102"); return done })
	require.EqualValues(t, 1, m.dispatches.Load())
	require.EqualValues(t, 3, m.steps.Load())
	var parts []string
	for _, frame := range b.platform.snapshot() {
		if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "102" {
			require.LessOrEqual(t, len([]rune(frame.Payload.Content)), octoHardMaxContentRunes)
			if len(parts) == 0 {
				require.NotEmpty(t, frame.Payload.Mention.UIDs)
			} else {
				require.Empty(t, frame.Payload.Mention.UIDs)
			}
			parts = append(parts, frame.Payload.Content)
		}
	}
	require.Greater(t, len(parts), 1)
	// Reconstruct the full delivered stream and verify exact content conservation
	// (no dropped, corrupted, or substituted clauses across segment boundaries).
	reconstructed := strings.Join(parts, "")
	require.Contains(t, reconstructed, "外部智能体来源：规范核验员（规范）")
	require.Equal(t, 2600, strings.Count(reconstructed, "维度与口径。"))
	require.Equal(t, 2400, strings.Count(reconstructed, "请注意例外。"))
	idxFirst := strings.Index(reconstructed, "维度与口径。")
	idxTable := strings.Index(reconstructed, "|字段|单位|\n|---|---|\n|cost|元|")
	idxSecond := strings.Index(reconstructed, "请注意例外。")
	idxLink := strings.Index(reconstructed, "[链接](https://example.org/doc)")
	require.Greater(t, idxTable, idxFirst)
	require.Greater(t, idxSecond, idxTable)
	require.Greater(t, idxLink, idxSecond)
}
