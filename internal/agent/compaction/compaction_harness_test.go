package compaction

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompactionDisablesReasoningEffort(t *testing.T) {
	llm := &stubChat{response: "## Goal\ncompacted"}
	c := New(llm, newEstimator(t), testSettings())

	msgs := withStoredHistory(reactTurn(12), storedTurn("turn-a", 1, "/workspace/a.txt"))
	result, err := c.Compact(context.Background(), msgs, ReasonThreshold)
	require.NoError(t, err)
	require.True(t, result.SplitTurn)

	llm.mu.Lock()
	opts := append([]*chat.ChatOptions(nil), llm.opts...)
	llm.mu.Unlock()
	require.Len(t, opts, 2)
	for i, opt := range opts {
		require.NotNil(t, opt, "call %d options must be set", i)
		assert.Equal(t, api.ReasoningOff, opt.ReasoningEffort,
			"compaction call %d must disable provider thinking mode", i)
		assert.Equal(t, chat.CacheRetentionNone, opt.CacheRetention)
	}
}
