package relayplanner

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestNeedsVerification(t *testing.T) {
	for _, tc := range []struct {
		name, question, output string
		gap                    bool
	}{
		{"ordinary", "如何统计？", `["local"]`, false},
		{"contradiction", "统计周期是什么？", `["conflict","按自然周统计","按自然月统计"]`, true},
		{"invented_quote", "统计周期是什么？", `["conflict","按自然周统计","按季度统计"]`, false},
		{"same_document", "统计周期是什么？", `["conflict","按自然周统计","按自然月统计"]`, false},
		{"live", "今天的汇总结果是多少？", `["realtime","今天"]`, true},
		{"no_live_request", "汇总方法是什么？", `["realtime","今天"]`, false},
		{"invented_operation", "统计周期是什么？", `["contact","someone"]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := []Evidence{{1, "按自然周统计"}, {2, "按自然月统计"}}
			if tc.name == "same_document" {
				evidence[1].Document = 1
			}
			model := decisionModel{ask: func(_ context.Context, messages []chat.Message, opts *chat.ChatOptions) (*types.ChatResponse, error) {
				require.True(t, opts.Isolated)
				require.Empty(t, opts.Tools)
				require.Len(t, messages, 2)
				require.Contains(t, messages[1].Content, tc.question)
				return &types.ChatResponse{Content: tc.output}, nil
			}}
			require.Equal(t, tc.gap, NeedsVerification(t.Context(), model, tc.question, evidence))
		})
	}
}
