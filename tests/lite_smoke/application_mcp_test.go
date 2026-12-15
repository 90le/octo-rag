package lite_smoke_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"
)

// Use a workspace endpoint, not the owner's session, for every MCP call.
// Keep the same client alive across revocation to catch stale grants.
func exerciseApplicationMCP(t *testing.T, httpClient *http.Client, baseURL, owner, kbID, docID, embedding, summary string) {
	t.Helper()
	var other struct{ Data struct{ ID string } }
	doJSON(t, httpClient, http.MethodPost, baseURL+"/api/v1/knowledge-bases", owner, map[string]any{
		"name": "Out of scope", "embedding_model_id": embedding, "summary_model_id": summary,
	}, http.StatusCreated, &other)
	require.NotEmpty(t, other.Data.ID)
	require.NotEqual(t, kbID, other.Data.ID)
	// Both libraries must match the same query. An empty library could hide
	// a missing scope check behind a normal no-results response.
	const marker = "outside-scope-only"
	otherDoc := uploadMarkdownDocument(t, httpClient, baseURL, owner, other.Data.ID,
		"restricted.md", "Helios-7492 "+marker)
	waitKnowledgeIndexed(t, httpClient, baseURL, owner, otherDoc, 45*time.Second)

	const list, search = "list_knowledge_bases", "search_knowledge"
	endpoints := baseURL + "/api/v1/mcp-endpoints"
	var created struct {
		Data struct{ ID, Path, Token string }
	}
	doJSON(t, httpClient, http.MethodPost, endpoints, owner, map[string]any{
		"name": "Retrieval application", "enabled": true, "knowledge_base_ids": []string{kbID}, "tools": []string{list, search},
	}, http.StatusCreated, &created)
	ep := created.Data
	require.NotEmpty(t, ep.ID)
	require.Equal(t, "/mcp/"+ep.ID, ep.Path)
	require.NotEmpty(t, ep.Token)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cli, err := mcpclient.NewStreamableHttpClient(baseURL+ep.Path,
		transport.WithHTTPBasicClient(httpClient),
		transport.WithHTTPHeaders(map[string]string{"Authorization": "Bearer " + ep.Token}))
	require.NoError(t, err)
	require.NoError(t, cli.Start(ctx))
	defer func() { _ = cli.Close() }()
	_, err = cli.Initialize(ctx, mcp.InitializeRequest{Params: mcp.InitializeParams{
		ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
		ClientInfo:      mcp.Implementation{Name: "retrieval-smoke", Version: "1"},
	}})
	require.NoError(t, err)
	tools, err := cli.ListTools(ctx, mcp.ListToolsRequest{})
	require.NoError(t, err)
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	require.ElementsMatch(t, []string{list, search}, names)

	discovered, err := cli.CallTool(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: list, Arguments: map[string]any{}}})
	require.NoError(t, err)
	require.False(t, discovered.IsError)
	catalog, err := json.Marshal(discovered.StructuredContent)
	require.NoError(t, err)
	require.Contains(t, string(catalog), kbID)
	require.NotContains(t, string(catalog), other.Data.ID)

	query := func(id string) (*mcp.CallToolResult, error) {
		return cli.CallTool(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: search, Arguments: map[string]any{
			"query": "Helios-7492", "mode": "keyword", "knowledge_base_ids": []string{id},
		}}})
	}
	denied, err := query(other.Data.ID)
	require.NoError(t, err)
	require.True(t, denied.IsError)
	require.Empty(t, denied.StructuredContent)
	reason, err := json.Marshal(denied.Content)
	require.NoError(t, err)
	require.Contains(t, string(reason), "outside this endpoint's scope")
	require.NotContains(t, string(reason), marker)
	hit, err := query(kbID)
	require.NoError(t, err)
	require.False(t, hit.IsError)
	raw, err := json.Marshal(hit.StructuredContent)
	require.NoError(t, err)
	require.NotContains(t, string(raw), marker)
	var data struct {
		Results []struct {
			KB      string `json:"knowledge_base_id"`
			Doc     string `json:"knowledge_id"`
			Chunk   string `json:"chunk_id"`
			Content string `json:"content"`
		}
	}
	require.NoError(t, json.Unmarshal(raw, &data))
	require.NotEmpty(t, data.Results)
	for _, row := range data.Results {
		require.Equal(t, kbID, row.KB)
		require.Equal(t, docID, row.Doc)
		require.NotEmpty(t, row.Chunk)
	}
	require.Contains(t, data.Results[0].Content, "Helios-7492")

	doJSON(t, httpClient, http.MethodPut, endpoints+"/"+ep.ID, owner, map[string]any{"enabled": false}, http.StatusOK, nil)
	after, err := query(kbID)
	// The MCP client exposes the server's error text, not its HTTP status.
	require.ErrorContains(t, err, "mcp endpoint disabled")
	require.Nil(t, after)
}
