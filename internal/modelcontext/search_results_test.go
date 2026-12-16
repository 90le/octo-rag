package modelcontext

import (
	"encoding/json"
	"html"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSearchResultsScopeAndProvenance(t *testing.T) {
	for _, replay := range []bool{false, true} {
		registry := NewRegistry(true)
		public := registry.RegisterKnowledgeBase("public-real-id")
		result := &types.ToolResult{Success: true, Output: "private text", Data: map[string]any{
			"display_type": "search_results", "mode": "hybrid",
			"retrieval_status": map[string]string{
				"public-real-id": "ok", "private-real-id": "denied", "kb://89": "denied",
				"timeout-real-id": "error", "limited-real-id": "truncated", "empty-real-id": "empty",
			},
			"results": []map[string]any{
				{
					"knowledge_base_id": "public-real-id", "knowledge_id": "doc-old", "knowledge_title": "Old rules", "chunk_id": "old-row",
					"content": "earlier text", "knowledge_filename": "old.pdf", "version": "1", "updated_at": "2023-01-02", "effective_status": "expired",
					"source_locators": types.SourceLocators{{Type: "pdf", Page: 7, SourceID: "private block", SourceHash: "private hash"}},
				},
				{
					"knowledge_base_id": "public-real-id", "knowledge_id": "doc-new", "knowledge_title": "New rules", "chunk_id": "new-row",
					"content": "current text", "version": "2", "effective_status": "active",
				},
				{
					"knowledge_base_id": "private-real-id", "knowledge_id": "private-doc", "knowledge_title": "private title", "chunk_id": "private-chunk",
					"content": "private text", "knowledge_filename": "private.pdf",
				},
			},
		}}
		if replay {
			b, err := json.Marshal(result.Data)
			require.NoError(t, err)
			result.Data = nil
			require.NoError(t, json.Unmarshal(b, &result.Data))
		}
		view := html.UnescapeString(registry.ModelToolResultForTool("search_knowledge", result))
		for _, want := range []string{
			`kb="` + public + `" status="ok"`, `kb="kb://89" status="denied"`, `status="error"`, `status="truncated"`, `status="empty"`,
			"only from verified passages", "State explicitly", "Never infer", "Old rules", "New rules", "old.pdf",
			`version="1"`, `updated_at="2023-01-02"`, `effective_status="expired"`, "Do not present as currently effective policy",
			`"page":7`, `version="2"`, `updated_at="unknown"`, `effective_status="active"`, `source_locators="unknown"`,
			`provenance chunk="` + registry.ChunkHandle("old-row") + `"`,
		} {
			require.Contains(t, view, want)
		}
		require.NotContains(t, view, "private")
		require.NotContains(t, view, "real-id")
		require.Empty(t, registry.ChunkHandle("private-chunk"))
		_, known := registry.sources.kbs.handleForKey("private-real-id")
		require.False(t, known)
	}
}

func TestSearchResultsNoRowsStateLimitations(t *testing.T) {
	for _, success := range []bool{true, false} {
		view := NewRegistry(true).ModelToolResultForTool("search_knowledge", &types.ToolResult{
			Success: success, Output: "No matching chunks across all libraries", Error: "secret adapter message",
			Data: map[string]any{"display_type": "search_results", "retrieval_status": map[string]string{"a-real": "empty", "b-real": "error"}},
		})
		require.Contains(t, view, `status="empty"`)
		require.Contains(t, view, `status="error"`)
		require.Contains(t, view, "could not be fully verified")
		require.NotContains(t, view, "across all libraries")
		require.NotContains(t, view, "secret")
	}
}
