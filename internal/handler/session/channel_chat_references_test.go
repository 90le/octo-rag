package session

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type channelReferenceMessages struct {
	interfaces.MessageService
	knowledge map[string]*types.Knowledge
}

func (s *channelReferenceMessages) ChannelChatKnowledge(_ context.Context, id string) (*types.Knowledge, error) {
	if k := s.knowledge[id]; k != nil {
		return k, nil
	}
	return nil, errors.New("missing")
}

type channelReferenceKBs struct {
	interfaces.KnowledgeBaseService
	values      map[string]*types.KnowledgeBase
	chunks      map[string]*types.Chunk
	failedOwner uint64
	reads       []uint64
}

func (s *channelReferenceKBs) GetKnowledgeBaseByIDOnly(_ context.Context, id string) (*types.KnowledgeBase, error) {
	if kb := s.values[id]; kb != nil {
		return kb, nil
	}
	return nil, errors.New("missing")
}

func (s *channelReferenceKBs) ChannelChatChunks(_ context.Context, owner uint64, ids []string) ([]*types.Chunk, error) {
	s.reads = append(s.reads, owner)
	if owner == s.failedOwner {
		return nil, errors.New("lookup unavailable")
	}
	var rows []*types.Chunk
	for _, id := range ids {
		rows = append(rows, s.chunks[id])
	}
	return rows, nil
}

type channelReferenceShares struct {
	interfaces.KBShareService
	allowed bool
	fail    bool
}

func (s *channelReferenceShares) CheckTenantKBPermission(
	context.Context, string, uint64, types.TenantRole,
) (types.OrgMemberRole, bool, error) {
	if s.fail {
		return "", false, errors.New("permission lookup failed")
	}
	return types.OrgRoleViewer, s.allowed, nil
}

func TestChannelChatReferenceAuthorization(t *testing.T) {
	lookup := &channelReferenceMessages{knowledge: map[string]*types.Knowledge{
		"own":    {ID: "own", EnableStatus: "enabled", TenantID: 7, KnowledgeBaseID: "own-kb"},
		"shared": {ID: "shared", EnableStatus: "enabled", TenantID: 8, KnowledgeBaseID: "shared-kb"},
	}}
	kbs := &channelReferenceKBs{values: map[string]*types.KnowledgeBase{
		"own-kb": {ID: "own-kb", TenantID: 7}, "shared-kb": {ID: "shared-kb", TenantID: 8},
	}}
	kbs.chunks = map[string]*types.Chunk{
		"1": {ID: "1", TenantID: 7, KnowledgeID: "own", KnowledgeBaseID: "own-kb", Content: "snippet", IsEnabled: true},
		"2": {ID: "2", TenantID: 8, KnowledgeID: "shared", KnowledgeBaseID: "shared-kb", Content: "shared", IsEnabled: true},
	}
	shares := &channelReferenceShares{allowed: true}
	h := &Handler{messageService: lookup, knowledgebaseService: kbs, kbShareService: shares}
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 7, UserID: "alice", Role: types.TenantRoleViewer,
	})
	input := func() []*types.Message {
		return []*types.Message{{Role: "assistant", KnowledgeReferences: types.References{
			{
				ID: "1", KnowledgeID: "own", Content: "snippet",
				Metadata: map[string]string{"token": "secret"}, ImageInfo: "secret",
			},
			{ID: "2", KnowledgeID: "shared", KnowledgeBaseID: "shared-kb", Content: "shared"},
			{ID: "3", KnowledgeID: "own", KnowledgeBaseID: "wrong", Content: "mismatch"},
			{ID: "4", KnowledgeID: "missing", Content: "missing"},
			{ID: "5", Content: "unknown"},
		}}}
	}
	messages := input()
	h.filterChannelChatReferences(ctx, messages)
	require.Len(t, messages[0].KnowledgeReferences, 2)
	require.Equal(t, "own-kb", messages[0].KnowledgeReferences[0].KnowledgeBaseID)
	require.Equal(t, "snippet", messages[0].KnowledgeReferences[0].Content)
	require.Empty(t, messages[0].KnowledgeReferences[0].Metadata)
	require.Empty(t, messages[0].KnowledgeReferences[0].ImageInfo)
	require.ElementsMatch(t, []uint64{7, 8}, kbs.reads)
	kbs.reads = nil
	shares.allowed = false
	messages = input()
	h.filterChannelChatReferences(ctx, messages)
	require.Len(t, messages[0].KnowledgeReferences, 1)
	require.Equal(t, []uint64{7}, kbs.reads)
	shares.allowed = true
	shares.fail = true
	messages = input()
	h.filterChannelChatReferences(ctx, messages)
	require.Len(t, messages[0].KnowledgeReferences, 1)
	require.Equal(t, "own", messages[0].KnowledgeReferences[0].KnowledgeID)
	delete(kbs.values, "own-kb")
	messages = input()
	h.filterChannelChatReferences(ctx, messages)
	require.Empty(t, messages[0].KnowledgeReferences)
}

func TestChannelChatArtifactHandleHiddenWithThoughts(t *testing.T) {
	const visible = "resource://AbCdEfGhIjKlMnOpQrStUv"
	const hidden = "resource://abcdefghijklmnopqrstuv"
	msg := &types.Message{
		Role: "assistant", Content: "<think>" + hidden + "</think>![image](" + visible + ")",
		Artifacts: types.MessageArtifacts{{URL: visible}, {URL: hidden}},
	}
	stripChannelChatThoughts(msg)
	require.Equal(t, visible, msg.Artifacts[0].URL)
	require.Empty(t, msg.Artifacts[1].URL)
}

func TestChannelChatCurrentReference(t *testing.T) {
	ctx := types.WithCaller(context.Background(), types.Caller{TenantID: 7, UserID: "alice", Role: types.TenantRoleViewer})
	for _, tc := range []string{
		"current", "disabled", "draft", "deleted", "cancelled", "deleting", "missing_chunk",
		"tenant_changed", "kb_changed", "doc_changed", "chunk_disabled", "chunk_deleted", "index_pending",
		"same_length_edit", "revision_changed", "merged", "unavailable",
	} {
		t.Run(tc, func(t *testing.T) {
			k := &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 7, EnableStatus: "enabled", Title: "current", FileName: "new.txt"}
			c := &types.Chunk{ID: "block", KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: 7, Content: "snapshot", IsEnabled: true, IndexStatus: "ready"}
			ref := &types.SearchResult{ID: "block", KnowledgeID: "doc", KnowledgeBaseID: "kb", KnowledgeTitle: "old", Content: "snapshot"}
			kbs := &channelReferenceKBs{values: map[string]*types.KnowledgeBase{"kb": {ID: "kb", TenantID: 7}}, chunks: map[string]*types.Chunk{"block": c}}
			h := &Handler{messageService: &channelReferenceMessages{knowledge: map[string]*types.Knowledge{"doc": k}}, knowledgebaseService: kbs}
			switch tc {
			case "disabled":
				k.EnableStatus = "disabled"
			case "draft":
				k.Type = "manual"
				k.Metadata = types.JSON(`{"status":"draft"}`)
			case "deleted":
				k.DeletedAt.Valid = true
			case "cancelled":
				k.ParseStatus = types.ParseStatusCancelled
			case "deleting":
				k.ParseStatus = types.ParseStatusDeleting
			case "missing_chunk":
				delete(kbs.chunks, "block")
			case "tenant_changed":
				c.TenantID = 8
			case "kb_changed":
				c.KnowledgeBaseID = "other"
			case "doc_changed":
				c.KnowledgeID = "other"
			case "chunk_disabled":
				c.IsEnabled = false
			case "chunk_deleted":
				c.DeletedAt.Valid = true
			case "index_pending":
				c.IndexStatus = "processing"
			case "same_length_edit":
				c.Content = "replaced"
			case "revision_changed":
				c.ContentRevision++
			case "merged":
				ref.SubChunkID = []string{"other"}
			case "unavailable":
				kbs.failedOwner = 7
			}
			messages := []*types.Message{{Role: "assistant", Content: "history", KnowledgeReferences: types.References{ref}}}
			h.filterChannelChatReferences(ctx, messages)
			if tc == "current" {
				require.Len(t, messages[0].KnowledgeReferences, 1)
				got := messages[0].KnowledgeReferences[0]
				require.Equal(t, "current", got.KnowledgeTitle)
				require.Equal(t, "new.txt", got.KnowledgeFilename)
				require.Equal(t, "snapshot", got.Content)
			} else {
				require.Empty(t, messages[0].KnowledgeReferences)
			}
			require.Equal(t, "old", ref.KnowledgeTitle)
			require.Equal(t, "history", messages[0].Content)
		})
	}
}
