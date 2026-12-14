package session

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type streamHistorySession struct {
	stubSessionService
	denied bool
}

func (s *streamHistorySession) CurrentStreamReferences(_ context.Context, refs types.References) (types.References, bool) {
	if s.denied {
		return nil, false
	}
	var out types.References
	for _, r := range refs {
		if r == nil || r.KnowledgeID != "doc" || r.KnowledgeBaseID != "kb" {
			return nil, false
		}
		v := *r
		v.KnowledgeTitle = "current"
		out = append(out, &v)
	}
	return out, true
}

func TestStreamCurrentEvidence(t *testing.T) {
	for _, tc := range []string{"current", "redis", "revoked", "malformed", "ordinary", "uncited_tool"} {
		t.Run(tc, func(t *testing.T) {
			session := &streamHistorySession{}
			events := completedAnswerStream()
			ctx := context.Background()
			switch tc {
			case "redis":
				bytes, err := json.Marshal(events)
				require.NoError(t, err)
				events = nil
				require.NoError(t, json.Unmarshal(bytes, &events))
			case "revoked":
				session.denied = true
			case "malformed":
				events[3].Data["references"] = []any{nil}
			case "ordinary":
				events = []interfaces.StreamEvent{{Type: types.ResponseTypeAnswer, Content: "ordinary"}, {Type: types.ResponseTypeComplete}}
			case "uncited_tool":
				events[3] = interfaces.StreamEvent{Type: types.ResponseTypeToolResult, Data: map[string]any{"tool_name": tools.ToolSearchKnowledge}, Content: "uncited"}
			}
			h := &Handler{sessionService: session, messageService: &stubMessageServiceForStream{}, streamManager: &stubStreamManager{events: events}, fileService: &stubResourceFileService{}}
			r := gin.New()
			r.GET("/sessions/:session_id", h.ContinueStream)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/sessions/s?message_id=m", nil))
			if tc == "current" || tc == "redis" || tc == "ordinary" {
				require.Equal(t, http.StatusOK, w.Code)
				if tc != "ordinary" {
					require.Contains(t, w.Body.String(), "current")
				}
			} else {
				require.Equal(t, http.StatusNotFound, w.Code)
				require.Empty(t, w.Body.String())
			}
		})
	}
}

func TestStreamRechecksBeforeNextDelta(t *testing.T) {
	session := &streamHistorySession{}
	h := &Handler{sessionService: session}
	ctx := context.Background()
	var state streamEvidence
	events := completedAnswerStream()
	_, ok := h.currentStreamEvents(ctx, &state, events[3:4])
	require.True(t, ok)
	session.denied = true
	out, ok := h.currentStreamEvents(ctx, &state, events[:1])
	require.False(t, ok)
	require.Nil(t, out)
	require.NotEmpty(t, events[0].Content)
}
