package mcp

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"testing"

	sdk "github.com/Tencent/WeKnora/client"
	"github.com/stretchr/testify/require"
)

// Replay the shared knowledge API examples through in-memory MCP. This
// exercises the current tools, not a promise that legacy tool names are aliases.
func TestKnowledgeClientOperations(t *testing.T) {
	var fixture struct {
		Calls []struct {
			Path  string
			Query map[string]string
			Body  struct {
				Query            string
				KnowledgeBaseIDs []string `json:"knowledge_base_ids"`
				AgentID          string   `json:"agent_id"`
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "tests", "knowledge_contract", "testdata", "api-contract.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &fixture))
	paths := map[string]int{}
	for i, c := range fixture.Calls {
		paths[c.Path] = i
	}
	require.Len(t, paths, 8)
	lookup := func(p string) int { i, ok := paths["/api/v1/"+p]; require.True(t, ok, p); return i }
	search := fixture.Calls[lookup("knowledge-search")].Body
	require.Len(t, search.KnowledgeBaseIDs, 1)
	kb := search.KnowledgeBaseIDs[0]
	doc := fixture.Calls[lookup("knowledge/doc-retrieval-pipeline")]
	docID := path.Base(doc.Path)
	parts := fixture.Calls[lookup("chunks/"+docID)]
	limit, err := strconv.Atoi(parts.Query["page_size"])
	require.NoError(t, err)
	stream := fixture.Calls[lookup("knowledge-chat/session-mock-1")]
	follow := fixture.Calls[lookup("agent-chat/s1")]
	svc := &fakeSvc{
		listKBs:       []sdk.KnowledgeBase{{ID: kb}},
		getDoc:        &sdk.Knowledge{ID: docID},
		hybridResults: []*sdk.SearchResult{{KnowledgeID: docID}},
		chunks:        []sdk.Chunk{{ID: "c1", ChunkIndex: 0}, {ID: "c2", ChunkIndex: 1}},
		chunksTotal:   2,
		kbStreamEvents: []*sdk.StreamResponse{
			{ResponseType: sdk.ResponseTypeReferences, KnowledgeReferences: []*sdk.SearchResult{{ID: "c1", KnowledgeID: docID}}},
			{ResponseType: sdk.ResponseTypeAnswer, Content: "检索证据"},
			{ResponseType: sdk.ResponseTypeComplete},
		},
		agentEvents: []*sdk.AgentStreamResponse{
			{ResponseType: sdk.AgentResponseTypeAnswer, Content: "后续回答"},
			{ResponseType: sdk.AgentResponseTypeComplete, Done: true},
		},
	}
	c, _ := newTestServer(t, svc)
	var list kbListOutput
	callTool(t, c, "kb_list", map[string]any{}, &list)
	require.Len(t, list.Items, 1)
	require.Equal(t, kb, list.Items[0].ID)
	var hits searchChunksOutput
	callTool(t, c, "search_chunks", map[string]any{"kb_id": kb, "query": search.Query}, &hits)
	require.Equal(t, kb, svc.calls.hybridKBID)
	require.Equal(t, search.Query, svc.calls.hybridParams.QueryText)
	require.Len(t, hits.Results, 1)
	require.Equal(t, docID, hits.Results[0].KnowledgeID)
	keyword := fixture.Calls[lookup("knowledge/search")].Query["keyword"]
	callTool(t, c, "doc_list", map[string]any{"kb_id": kb, "keyword": keyword}, nil)
	require.Equal(t, kb, svc.calls.docListKBID)
	require.Equal(t, search.Query, svc.calls.docListFilter.Keyword)
	var detail sdk.Knowledge
	callTool(t, c, "doc_view", map[string]any{"doc_id": docID}, &detail)
	require.Equal(t, docID, detail.ID)
	var chunks chunkListOutput
	callTool(t, c, "chunk_list", map[string]any{"doc_id": docID, "limit": limit}, &chunks)
	require.Equal(t, docID, svc.calls.chunkDocID)
	require.Equal(t, 1, svc.calls.chunkPage)
	require.Equal(t, limit, svc.calls.chunkPageSize)
	require.Equal(t, svc.chunks, chunks.Chunks)
	var answer chatOutput
	callTool(t, c, "chat", map[string]any{"kb_id": kb, "query": stream.Body.Query, "reference": true}, &answer)
	require.NotEmpty(t, answer.SessionID)
	require.Len(t, answer.Events, 2)
	require.Len(t, answer.Events[0].KnowledgeReferences, 1)
	require.Equal(t, "c1", answer.Events[0].KnowledgeReferences[0].ChunkID)
	require.Equal(t, "检索证据", answer.Events[1].Content)
	var continued sessionAskOutput
	callTool(t, c, "session_ask", map[string]any{"agent_id": follow.Body.AgentID, "query": follow.Body.Query, "session_id": answer.SessionID}, &continued)
	require.Equal(t, follow.Body.AgentID, svc.calls.agentReq.AgentID)
	require.Equal(t, answer.SessionID, svc.calls.agentSess)
	require.Len(t, continued.Events, 1)
	require.Equal(t, "后续回答", continued.Events[0].Content)
}
