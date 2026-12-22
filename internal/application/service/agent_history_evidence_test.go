package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type historyEvidenceDocuments struct {
	interfaces.KnowledgeService
	doc *types.Knowledge
	err error
}

func (d *historyEvidenceDocuments) GetKnowledgeBatchWithSharedAccess(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{d.doc}, d.err
}

type historyEvidenceChunks struct {
	interfaces.ChunkService
	chunk *types.Chunk
}

func (c *historyEvidenceChunks) GetChunkByIDOnly(context.Context, string) (*types.Chunk, error) {
	return c.chunk, nil
}

func historyEvidenceFixture() (context.Context, *agentHistoryEvidence, *types.SearchResult) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	doc := &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 7, EnableStatus: "enabled"}
	c := &types.Chunk{ID: "block", KnowledgeID: doc.ID, KnowledgeBaseID: "kb", TenantID: 7, Content: "latest", IsEnabled: true}
	h := &agentHistoryEvidence{
		documents: &historyEvidenceDocuments{doc: doc}, chunks: &historyEvidenceChunks{chunk: c},
		targets: types.SearchTargets{&types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, TenantID: 7, KnowledgeBaseID: "kb"}},
	}
	return ctx, h, &types.SearchResult{ID: c.ID, KnowledgeID: doc.ID, KnowledgeBaseID: "kb", Content: c.Content}
}

func TestAgentHistoryCurrentEvidence(t *testing.T) {
	for _, tc := range []string{"valid", "revoked", "disabled", "edited", "checkpoint", "uncited_tool", "ordinary", "agent_scope", "im_scope", "app_scope", "failed", "wrong_owner", "revision", "mixed", "plain_checkpoint"} {
		t.Run(tc, func(t *testing.T) {
			ctx, h, ref := historyEvidenceFixture()
			rows := storedTurns(3)
			repo := &historyRepo{rows: rows}
			h.MessageRepository = repo
			msg := rows[3]
			msg.KnowledgeReferences = types.References{ref}
			msg.AgentSteps = types.AgentSteps{{ToolCalls: []types.ToolCall{{Name: tools.ToolSearchKnowledge, Result: &types.ToolResult{Success: true, Output: "uncited-output"}}}}}
			docs := h.documents.(*historyEvidenceDocuments)
			chunk := h.chunks.(*historyEvidenceChunks).chunk
			switch tc {
			case "revoked":
				docs.doc = nil
			case "disabled":
				docs.doc.EnableStatus = "disabled"
			case "edited":
				chunk.Content = "edited"
			case "checkpoint":
				repo.checkpoint = checkpointOn(msg, "sensitive-summary")
				docs.doc = nil
			case "uncited_tool":
				msg.KnowledgeReferences = nil
			case "ordinary", "plain_checkpoint":
				msg.AgentSteps = nil
				msg.KnowledgeReferences = nil
				if tc == "plain_checkpoint" {
					repo.checkpoint = checkpointOn(msg, "ordinary-summary")
				}
			case "agent_scope":
				h.targets = nil
			case "im_scope":
				ctx = types.WithIMKnowledgeScope(ctx, []string{"other"})
			case "app_scope":
				ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: types.StringArray{"other"}})
			case "failed":
				docs.err = errors.New("unavailable")
			case "wrong_owner":
				chunk.TenantID = 8
			case "revision":
				chunk.ContentRevision++
			case "mixed":
				msg.KnowledgeReferences = append(msg.KnowledgeReferences, &types.SearchResult{ID: "unknown", KnowledgeID: "private", KnowledgeBaseID: "private"})
			}
			got, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
			require.NoError(t, err)
			text := contents(got)
			require.Contains(t, text, "answer 3")
			require.NotContains(t, strings.Join(text, " "), "uncited-output")
			require.NotContains(t, strings.Join(text, " "), "sensitive-summary")
			if tc == "valid" || tc == "ordinary" {
				require.Contains(t, text, "answer 2")
				for _, m := range got {
					if m.Content == "answer 2" {
						require.Equal(t, tc == "valid", m.NoCheckpoint, "authorized knowledge must not become unscoped history")
					}
				}
			} else {
				require.NotContains(t, text, "answer 2")
			}
			if tc == "plain_checkpoint" {
				require.Contains(t, text[0], "ordinary-summary")
			} else {
				require.Contains(t, text, "answer 1")
			}
			require.Equal(t, "answer 2", msg.Content)
			require.True(t, msg.IsCompleted)
		})
	}
}

func TestAgentResumeCurrentEvidence(t *testing.T) {
	ctx, h, ref := historyEvidenceFixture()
	snapshot := agent.RunSnapshot{Version: agent.RunSnapshotVersion}
	validate := func() error {
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		return h.validateResume(ctx, raw)
	}
	require.NoError(t, validate())
	snapshot.KnowledgeRefs = []*types.SearchResult{ref}
	require.NoError(t, validate())
	h.targets = nil
	require.Error(t, validate())
	snapshot.KnowledgeRefs = nil
	snapshot.PendingRound.Step.ToolCalls = []types.ToolCall{{Name: tools.ToolReadDocument}}
	require.Error(t, validate())
	require.Error(t, h.validateResume(ctx, []byte("invalid")))
}

func TestCurrentStreamReferences(t *testing.T) {
	ctx, h, r := historyEvidenceFixture()
	s := &sessionService{knowledgeService: h.documents, chunkService: h.chunks}
	refs := types.References{r}
	docs := h.documents.(*historyEvidenceDocuments)
	docs.doc.Title = "current"
	c := h.chunks.(*historyEvidenceChunks).chunk
	c.ImageInfo = "current-image"
	r.ImageInfo = "old-image"
	r.Metadata = map[string]string{"private": "old"}
	ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: types.StringArray{"kb"}})
	got, ok := s.CurrentStreamReferences(ctx, refs)
	require.True(t, ok)
	require.Equal(t, "current", got[0].KnowledgeTitle)
	require.Equal(t, "current-image", got[0].ImageInfo)
	require.Empty(t, got[0].Metadata)
	require.Equal(t, "old-image", r.ImageInfo)
	_, ok = s.CurrentStreamReferences(types.WithIMKnowledgeScope(ctx, []string{"other"}), refs)
	require.False(t, ok)
	_, ok = s.CurrentStreamReferences(types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: types.StringArray{"other"}}), refs)
	require.False(t, ok)
	c.Content = "edited"
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
	c.Content = r.Content
	docs.doc.EnableStatus = "disabled"
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
	docs.doc = nil
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
}
