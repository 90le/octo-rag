package im

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMCompletionEvidenceOnAgentReturn(t *testing.T) {
	for _, stream := range []bool{false, true} {
		result := startQAExitHandler(t.Context(), stream, true, func(ctx context.Context, bus *event.EventBus) error {
			return bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
				FinalAnswer: "classified", RequiresEvidence: true,
				RecheckEvidence: func(context.Context) error { return errors.New("revoked") },
				Artifacts:       types.MessageArtifacts{{FileName: "classified.txt"}},
			}})
		})
		got := <-result
		require.ErrorIs(t, got.err, ErrScopeDenied)
		require.NotContains(t, got.answer, "classified")
	}
}

func TestIMCompletionEvidenceBeforeTeamAndFileOutput(t *testing.T) {
	ctx := event.WithCompletionEvidence(t.Context())
	stage := &textOutputStage{}
	ctx = context.WithValue(ctx, textOutputKey{}, stage)
	ctx = context.WithValue(ctx, octoTeamTurnKey{}, &octoTeamTurn{})
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{RequiresEvidence: true})
	msg := &types.Message{ID: "m", Role: "assistant", Content: "private", KnowledgeReferences: types.References{{KnowledgeID: "secret"}}, Artifacts: types.MessageArtifacts{{FileName: "secret.md"}}}
	answer := (&Service{}).finalizeIMArtifacts(ctx, msg, msg.Content, true)
	require.NotContains(t, answer, "private")
	require.Empty(t, msg.Artifacts)
	require.NotNil(t, msg.Artifacts)
	require.Empty(t, msg.KnowledgeReferences)
	require.True(t, stage.closed)
	require.ErrorIs(t, authorizeIMSources(imOutboundContext(ctx)), ErrScopeDenied)
}
