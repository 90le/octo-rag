package octo

import (
	"context"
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
	worker            atomic.Bool
}

type nativeLeadAdapter struct {
	*historyTurnAdapter
	probe *nativeLeadProbe
}

func (a *nativeLeadAdapter) RunProductRelay(ctx context.Context, in im.ProductRelayInput) (bool, error) {
	target := oi.RelayTarget{TenantID: 1, ID: "target", Enabled: true, Revision: 1}
	if in.Discover != nil {
		in.Discover([]im.ProductCapability{{Ref: "current-ref", Summary: "数据标准维度", Target: target}})
		return false, nil
	}
	wantStep := int32(1)
	if a.probe.mixed {
		wantStep = 2
	}
	wantQuestion := "维度有哪些？能举例吗？"
	if a.probe.mixed {
		wantQuestion = "维度有哪些？能举例吗"
	}
	if a.probe.steps.Load() != wantStep || len(in.Assignments) != 1 || in.Assignments[0].Target != target || in.Assignments[0].Question != wantQuestion || in.Review == nil || in.Recheck(ctx) != nil {
		return true, oi.ErrRelayDenied
	}
	a.probe.dispatches.Add(1)
	text, err := in.Review(ctx, "verified-dimensions")
	if err != nil {
		return true, err
	}
	return true, in.Reply(ctx, text)
}

func (m *nativeLeadProbe) ChatStream(ctx context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	out := make(chan types.StreamResponse, 1)
	defer close(out)
	r := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Content: "没有收到证据"}
	if m.mixed {
		if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
			for _, tool := range opts.Tools {
				if tool.Function.Name == "consult_product" || tool.Function.Name == "spawn_agent" {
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
	switch m.steps.Add(1) {
	case 1:
		for _, tool := range opts.Tools {
			if tool.Function.Name == "consult_product" && strings.Contains(tool.Function.Description, "current-ref") {
				r.Content, r.FinishReason = "", "tool_calls"
				r.ToolCalls = []types.LLMToolCall{{ID: "lookup", Type: "function", Function: types.FunctionCall{Name: tool.Function.Name, Arguments: `{"assignments":[{"ref":"current-ref","question":"维度有哪些？能举例吗？"}]}`}}}
			}
		}
	case 2:
		for _, msg := range msgs {
			if strings.Contains(msg.Content, "verified-dimensions") {
				r.Content = "已核对维度和示例。"
			}
		}
	}
	out <- r
	return out, nil
}

func TestRelayLeadNativeAgentLoop(t *testing.T) {
	m := &nativeLeadProbe{teamModel: &teamModel{}}
	b := newTeamBot(t, teamScenario{mode: "auto", chatOverride: m, leadProbe: m})
	b.input("102", "user", "维度有哪些？能举例吗？", true)
	b.await("entry delivery", func() bool { _, done := b.finished.Load("octo:bot:102"); return done })
	require.EqualValues(t, 2, m.steps.Load())
	require.EqualValues(t, 1, m.dispatches.Load())
	var answers []string
	for _, frame := range b.platform.snapshot() {
		if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "102" {
			answers = append(answers, strings.TrimPrefix(frame.Payload.Content, "@user "))
		}
	}
	require.Equal(t, []string{"已核对维度和示例。"}, answers)
	require.Equal(t, "delivered", b.inputState("102"))
}

// Exercise delayed child results and the product evidence in the same engine.
// The product receives only its original excerpt, not the internal assignment.
func (m *nativeLeadProbe) mixedTurn(msgs []chat.Message, opts *chat.ChatOptions, r types.StreamResponse) types.StreamResponse {
	call := func(name, args string) types.StreamResponse {
		for _, tool := range opts.Tools {
			if tool.Function.Name == name {
				r.Content, r.FinishReason = "", "tool_calls"
				r.ToolCalls = []types.LLMToolCall{{ID: "lookup-" + name, Type: "function", Function: types.FunctionCall{Name: name, Arguments: args}}}
			}
		}
		return r
	}
	switch m.steps.Add(1) {
	case 1:
		return call("spawn_agent", `{"task_name":"checker","message":"核算乘积"}`)
	case 2:
		return call("consult_product", `{"assignments":[{"ref":"current-ref","question":"维度有哪些？能举例吗。"}]}`)
	}
	var external, internal bool
	for _, msg := range msgs {
		external = external || strings.Contains(msg.Content, "verified-dimensions")
		internal = internal || strings.Contains(msg.Content, "verified-calculation")
	}
	if !internal && m.steps.Load() < 5 {
		return call("wait_agent", `{"timeout_ms":1000}`)
	}
	if internal && external {
		r.Content = "已核对维度和计算。"
	}
	return r
}

func TestRelayLeadMixedAgentLoop(t *testing.T) {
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
