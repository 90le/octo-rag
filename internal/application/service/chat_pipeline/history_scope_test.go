package chatpipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type historyDocuments struct {
	interfaces.KnowledgeService
	doc *types.Knowledge
	err error
}

func (d historyDocuments) GetKnowledgeBatchWithSharedAccess(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{d.doc}, d.err
}

func TestCurrentHistoryEvidence(t *testing.T) {
	for _, scenario := range []string{"valid", "shared", "prior_scope", "access_revoked", "source_error", "disabled", "draft", "deleting", "edited_same_length", "revision_changed", "index_pending", "different_doc", "tenant_mismatch", "scope_removed", "IM_revoked", "app_revoked", "tag_changed", "mixed", "moved_chunk"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
			k := &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 7, EnableStatus: "enabled", Title: "latest"}
			c := &types.Chunk{ID: "chunk", TenantID: 7, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID, Content: "refund policy", ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready"}
			r := &types.SearchResult{ID: c.ID, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID, Content: c.Content, KnowledgeTitle: "original", Score: 1}
			old := &types.Message{RequestID: "q1", Role: "assistant", Content: "old answer", KnowledgeReferences: types.References{r}}
			messages := &recentMessagesStub{messages: []*types.Message{
				{RequestID: "q1", Role: "user", CreatedAt: time.Unix(100, 0), Content: "refund"},
				old,
				{RequestID: "q2", Role: "user", CreatedAt: time.Unix(200, 0), Content: "hello"},
				{RequestID: "q2", Role: "assistant", Content: "hello"},
			}}
			docs := historyDocuments{doc: k}
			target := &types.SearchTarget{KnowledgeBaseID: "kb", TenantID: 7, Type: types.SearchTargetTypeKnowledge, KnowledgeIDs: []string{"doc"}}
			cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{MaxRounds: 2, SearchTargets: types.SearchTargets{target}, Query: "refund policy"}}
			switch scenario {
			case "shared":
				k.TenantID = 9
				c.TenantID = 9
				target.TenantID = 9
			case "prior_scope":
				target.KnowledgeBaseID = "other"
			case "access_revoked":
				docs.doc = nil
			case "source_error":
				docs.err = errors.New("offline")
			case "disabled":
				k.EnableStatus = "disabled"
			case "draft":
				k.Type = "manual"
				k.Metadata = types.JSON(`{"status":"draft"}`)
			case "deleting":
				k.ParseStatus = types.ParseStatusDeleting
			case "edited_same_length":
				c.Content = "refund denial"
			case "revision_changed":
				c.ContentRevision++
			case "index_pending":
				c.IndexStatus = "processing"
			case "different_doc":
				target.KnowledgeIDs = []string{"other"}
			case "tenant_mismatch":
				c.TenantID = 9
			case "scope_removed":
				cm.SearchTargets = nil
			case "IM_revoked":
				ctx = types.WithIMKnowledgeScope(ctx, []string{"other"})
			case "app_revoked":
				ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: types.StringArray{"other"}})
			case "tag_changed":
				target.TagIDs = []string{"other"}
			case "mixed":
				old.KnowledgeReferences = append(old.KnowledgeReferences, &types.SearchResult{ID: "other", KnowledgeBaseID: "off", KnowledgeID: "private"})
			case "moved_chunk":
				c.KnowledgeID = "another"
			}
			scope := historyScope{documents: docs, chunks: &expandChunkRepo{chunks: map[string]*types.Chunk{c.ID: c}}}
			plugin := PluginLoadHistory{messageService: messages, historyScope: scope}
			require.Nil(t, plugin.OnEvent(ctx, types.LOAD_HISTORY, cm, func() *PluginError { return nil }))
			rewrite := PluginQueryUnderstand{messageService: messages, historyScope: scope}
			candidate := *cm
			candidate.History = nil
			candidate.HistoryLoaded = false
			rewrite.loadHistory(ctx, &candidate)
			require.Equal(t, cm.History, candidate.History)
			got := (&PluginMerge{}).injectHistoryResults(ctx, cm, nil)
			if scenario == "valid" || scenario == "shared" {
				require.Len(t, cm.History, 2)
				require.Len(t, got, 1)
				require.Equal(t, "latest", got[0].KnowledgeTitle)
				require.Equal(t, 0.6, got[0].Score)
			} else {
				require.Empty(t, got)
				require.Len(t, cm.History, 1)
				require.Equal(t, "hello", cm.History[0].Answer)
			}
			require.Equal(t, 1.0, r.Score)
			require.Equal(t, "original", r.KnowledgeTitle)
			require.Equal(t, "old answer", old.Content)
		})
	}
}
