package session

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func TestCollaborationChildCompletionKeepsUsageOffTheStream(t *testing.T) {
	usage := &types.TokenUsage{PromptTokens: 12, CompletionTokens: 7, TotalTokens: 19}
	for _, child := range []bool{true, false} {
		b := &collaboration.Binding{}
		if child {
			b.Child = &collaboration.Work{Member: collaboration.Member{SessionID: "s"}}
		}
		ctx := collaboration.WithBinding(context.Background(), b)
		stream := &completionEventRecorder{}
		m := &types.Message{ID: "m"}
		h := NewAgentStreamHandler(ctx, "s", "m", "req", 1, time.Now(), m, stream, nil, nil, nil, nil)
		data := event.AgentCompleteData{MessageID: "m", ModelID: "model", Usage: usage}
		require.NoError(t, h.handleComplete(ctx, event.Event{Data: data}))
		require.NoError(t, h.publishCompletion(context.Background()))
		require.Equal(t, usage, m.Usage, "the worker still needs persisted usage for recovery")
		require.NotEmpty(t, stream.events)
		last := stream.events[len(stream.events)-1]
		require.Equal(t, "model", last.Data["model_id"])
		if child {
			require.Nil(t, last.Usage)
			require.NotContains(t, last.Data, "usage")
		} else {
			require.Equal(t, usage, last.Usage)
			require.Equal(t, usage, last.Data["usage"])
		}
	}
}

func TestCollaborationChildStreamRedactsCachedCompletion(t *testing.T) {
	usage := &types.TokenUsage{PromptTokens: 12, CompletionTokens: 7, TotalTokens: 19}
	cached := interfaces.StreamEvent{
		ID: "complete", Type: types.ResponseTypeComplete, Done: true, Usage: usage,
		Data: map[string]interface{}{"usage": usage, "model_id": "model"},
	}
	for _, kind := range []string{types.SessionKindAgentDelegated, types.SessionKindAssistant} {
		h := &Handler{
			sessionService: &stubSessionService{session: &types.Session{ID: "s", TenantID: 1, Kind: kind}},
			messageService: &stubMessageServiceForStream{},
			streamManager:  &stubStreamManager{events: []interfaces.StreamEvent{cached}},
		}
		r := gin.New()
		r.Use(middleware.ErrorHandler())
		r.GET("/continue/:session_id", h.ContinueStream)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/continue/s?message_id=m", nil))
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), `"model_id":"model"`)
		if kind == types.SessionKindAgentDelegated {
			require.NotContains(t, w.Body.String(), `"usage"`)
			require.NotContains(t, w.Body.String(), "tokens")
		} else {
			require.Contains(t, w.Body.String(), `"total_tokens":19`)
		}
		require.Same(t, usage, cached.Data["usage"], "replay must not mutate a shared map")
	}
}
