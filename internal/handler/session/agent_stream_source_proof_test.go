package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type sourceProofMessageService struct {
	interfaces.MessageService
	stored *types.Message
}

func (s *sourceProofMessageService) UpdateMessage(_ context.Context, message *types.Message) error {
	s.stored = message
	return nil
}

func TestAgentStreamCompletionPersistsInheritedSourceProof(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 2, Digest: strings.Repeat("a", 64),
	}
	message := &types.Message{ID: "m1", SessionID: "s1", Role: "assistant"}
	handler := NewAgentStreamHandler(
		context.Background(), "s1", "m1", "req1", 7, time.Now(), message,
		&capturingStreamManager{}, event.NewEventBus(), nil, nil, nil,
	)
	completed := event.AgentCompleteData{
		MessageID: "m1", FinalAnswer: "round two restates the inherited source",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		},
	}
	snapshot := handler.snapshotCompletion(&completed, nil)
	require.NotNil(t, snapshot)
	require.NotNil(t, message.ExecutionContext.ResultSourceProof)
	require.Empty(t, message.ExecutionContext.ResultSourceProof.AnswerDigest,
		"the raw engine proof must wait until persisted Content is final")

	store := &sourceProofMessageService{}
	sessionHandler := &Handler{messageService: store}
	require.NoError(t, sessionHandler.completeAssistantMessage(
		context.Background(), message, "", "",
	))
	require.True(t, message.IsCompleted)
	require.Same(t, message, store.stored)
	proof := message.ExecutionContext.ResultSourceProof
	require.NotNil(t, proof)
	require.NotEmpty(t, proof.AnswerDigest)
	sources, err := collaboration.ValidateStoredResultSourceProof(proof, message.Content)
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{source}, sources)
}
