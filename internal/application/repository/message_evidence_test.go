package repository

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCompletionEvidenceClearsPersistedOutput(t *testing.T) {
	db := newArtifactTestDB(t)
	repo := NewMessageRepository(db)
	ctx := t.Context()
	msg, err := repo.CreateMessage(ctx, &types.Message{
		SessionID: "s1", RequestID: "r", Role: "assistant", IsCompleted: true, Content: "old answer",
		Artifacts:           types.MessageArtifacts{testArtifact("old.pptx", "/w/old.pptx", time.Now())},
		KnowledgeReferences: types.References{{KnowledgeID: "old"}},
		AgentSteps:          types.AgentSteps{{}},
	})
	require.NoError(t, err)
	require.NoError(t, repo.UpdateMessageContextCheckpoint(ctx, "s1", msg.ID, &types.ContextCheckpoint{Summary: "old summary"}))
	msg.WithholdDerivedOutput()
	require.NoError(t, repo.UpdateMessage(ctx, msg))
	stored, err := repo.GetMessage(ctx, "s1", msg.ID)
	require.NoError(t, err)
	require.False(t, stored.IsCompleted)
	require.Equal(t, types.MessageRunStateFailed, stored.RunState)
	require.NotContains(t, stored.Content, "old")
	require.Empty(t, stored.KnowledgeReferences)
	require.Empty(t, stored.AgentSteps)
	require.Empty(t, stored.Artifacts)
	require.Nil(t, stored.ContextCheckpoint)
}
