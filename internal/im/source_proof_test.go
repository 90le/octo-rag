package im

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMAssistantMessagePersistsInheritedSourceProof(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 3, Digest: strings.Repeat("b", 64),
	}
	message := &types.Message{ID: "im-message", SessionID: "im-session", Role: "assistant"}
	data := event.AgentCompleteData{
		MessageID: "im-message", FinalAnswer: "round two restates the inherited source",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		},
	}
	applyIMCompleteDataToMessage(message, data)
	require.NotNil(t, message.ExecutionContext.ResultSourceProof)
	require.Empty(t, message.ExecutionContext.ResultSourceProof.AnswerDigest,
		"IM post-processing must finish before the proof is sealed")

	message.Content = data.FinalAnswer
	finalizeIMAssistantMessage(message, nil)
	require.True(t, message.IsCompleted)
	proof := message.ExecutionContext.ResultSourceProof
	require.NotNil(t, proof)
	require.NotEmpty(t, proof.AnswerDigest)
	sources, err := collaboration.ValidateStoredResultSourceProof(proof, message.Content)
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{source}, sources)

	tampered := *message
	tampered.Content = "rewritten after sealing"
	_, err = collaboration.ValidateStoredResultSourceProof(
		tampered.ExecutionContext.ResultSourceProof, tampered.Content,
	)
	require.Error(t, err)
}

func TestIMFailedRunClearsInheritedSourceProof(t *testing.T) {
	message := &types.Message{ID: "im-failed", SessionID: "im-session", Role: "assistant"}
	applyIMCompleteDataToMessage(message, event.AgentCompleteData{
		MessageID: "im-failed", FinalAnswer: "partial",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime,
		},
	})
	message.Content = "partial"
	finalizeIMAssistantMessage(message, context.Canceled)
	require.False(t, message.IsCompleted)
	require.Nil(t, message.ExecutionContext.ResultSourceProof)
}
