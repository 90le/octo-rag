package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type proofStream struct{ capturingStreamManager }

func (s *proofStream) ResetEvents(_ context.Context, _, _ string) error { s.events = nil; return nil }

func TestAgentCompletionEvidenceBeforePersistenceAndPublication(t *testing.T) {
	for _, phase := range []string{"before-collection", "after-collection", "during-save", "missing", "allowed"} {
		t.Run(phase, func(t *testing.T) {
			ctx := types.WithExecutionTenant(t.Context(), 1)
			streams := &proofStream{}
			messages := &imageCompletionMessages{}
			h := &Handler{streamManager: streams, messageService: messages}
			msg := &types.Message{ID: "m", Role: "assistant", SessionID: "s"}
			handler := NewAgentStreamHandler(ctx, "s", "m", "r", 1, time.Now(), msg, streams, nil, nil, nil, nil)
			allowed := phase != "before-collection"
			check := func(call context.Context) error {
				if !allowed || types.MustTenantIDFromContext(call) != 1 {
					return errors.New("private cause")
				}
				return nil
			}
			if phase == "missing" {
				check = nil
			}
			data := event.AgentCompleteData{
				MessageID: "m", FinalAnswer: "secret", RequiresEvidence: true, RecheckEvidence: check,
				Artifacts:     types.MessageArtifacts{{FileName: "secret.md", URL: "local://secret"}},
				KnowledgeRefs: []any{&types.SearchResult{KnowledgeID: "source"}},
			}
			require.NoError(t, handler.handleComplete(context.Background(), event.Event{ID: "done", Data: data}))
			if phase == "after-collection" {
				allowed = false
			}
			if phase == "during-save" {
				messages.beforeSave = func() { allowed = false }
			}
			h.completeStreamAssistantMessage(ctx, &sseStreamContext{assistantMessage: msg, streamHandler: handler}, "", "")
			require.NotNil(t, messages.saved)
			if phase == "allowed" {
				require.Equal(t, "secret", messages.saved.Content)
				require.Len(t, messages.saved.Artifacts, 1)
				require.Equal(t, types.ResponseTypeComplete, streams.events[len(streams.events)-1].Type)
				return
			}
			require.NotContains(t, messages.saved.Content, "secret")
			require.Empty(t, messages.saved.KnowledgeReferences)
			require.Empty(t, messages.saved.Artifacts)
			require.False(t, messages.saved.IsCompleted)
			require.Len(t, streams.events, 1)
			require.Equal(t, types.ResponseTypeError, streams.events[0].Type)
			require.NotContains(t, streams.events[0].Content, "private cause")
		})
	}
}
