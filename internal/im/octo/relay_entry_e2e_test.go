package octo

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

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
	if a.probe.steps.Load() != 1 || len(in.Assignments) != 1 || in.Assignments[0].Target != target || in.Assignments[0].Question != "维度有哪些？能举例吗？" || in.Review == nil || in.Recheck(ctx) != nil {
		return true, oi.ErrRelayDenied
	}
	a.probe.dispatches.Add(1)
	text, err := in.Review(ctx, "verified-dimensions")
	if err != nil {
		return true, err
	}
	return true, in.Reply(ctx, text)
}

func (m *nativeLeadProbe) ChatStream(_ context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	out := make(chan types.StreamResponse, 1)
	defer close(out)
	r := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Content: "没有收到证据"}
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
