package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type guardCountingChat struct {
	calls atomic.Int64
}

func (*guardCountingChat) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return &types.ChatResponse{Content: "unexpected"}, nil
}

func (c *guardCountingChat) ChatStream(context.Context, []chat.Message, *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	c.calls.Add(1)
	ch := make(chan types.StreamResponse)
	close(ch)
	return ch, nil
}

func (*guardCountingChat) GetModelName() string { return "guard-test" }
func (*guardCountingChat) GetModelID() string   { return "guard-test" }

func TestModelCallGuardBlocksSummaryAndMainStream(t *testing.T) {
	model := &guardCountingChat{}
	engine := &AgentEngine{chatModel: model}
	denied := errors.New("task authority lost")
	ctx := agenttools.WithModelCallGuard(context.Background(), func(context.Context) error { return denied })

	_, err := engine.summaryModel().ChatStream(ctx, nil, &chat.ChatOptions{})
	require.ErrorIs(t, err, denied)
	_, _, err = engine.startModelStream(ctx, nil, &chat.ChatOptions{})
	require.ErrorIs(t, err, denied)
	require.Zero(t, model.calls.Load())
}
