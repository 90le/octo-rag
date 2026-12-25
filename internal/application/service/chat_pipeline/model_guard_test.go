package chatpipeline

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

type guardPipelineChat struct {
	calls atomic.Int64
}

func (c *guardPipelineChat) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	c.calls.Add(1)
	return &types.ChatResponse{Content: "unexpected"}, nil
}

func (c *guardPipelineChat) ChatStream(context.Context, []chat.Message, *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	c.calls.Add(1)
	ch := make(chan types.StreamResponse)
	close(ch)
	return ch, nil
}

func (*guardPipelineChat) GetModelName() string { return "guard" }
func (*guardPipelineChat) GetModelID() string   { return "guard" }

func TestKnowledgeQAModelEntriesHonorTaskGate(t *testing.T) {
	model := &guardPipelineChat{}
	denied := errors.New("task authority lost")
	ctx := agenttools.WithModelCallGuard(context.Background(), func(context.Context) error { return denied })
	chatManage := &types.ChatManage{}
	chatManage.SessionID = "guard-session"
	chatManage.ChatModelID = "guard"
	chatManage.EventBus = &syncEventBus{}
	plugin := &PluginChatCompletionStream{modelService: &stubModelService{model: model}}
	err := plugin.OnEvent(ctx, types.CHAT_COMPLETION_STREAM, chatManage, func() *PluginError { return nil })
	require.NotNil(t, err)
	require.ErrorIs(t, err.Err, denied)
	require.Zero(t, model.calls.Load(), "the stream model must not be called after authority loss")
}
