package retrieval

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestDocumentOutcomePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, key, count, tag string
		rows, empty           any
	}{
		{ToolSearchKnowledge, "results", "count", "<content>", []map[string]any{{"match_snippet": "body"}}, []any{}},
		{LegacyToolKnowledgeSearch, "results", "count", "<answer>", []map[string]any{{"faq_answers": []string{"answer"}}}, []map[string]any{{"faq_answers": []string{" "}}}},
		{ToolReadDocument, "chunks", "fetched_chunks", "<chunk id", []map[string]any{{"content": "body"}}, []map[string]any{{"content": "  "}}},
		{LegacyToolListKnowledgeChunks, "chunks", "fetched_chunks", "<faq id", []map[string]any{{"faq_answers": []string{"answer"}}}, []any{}},
		{ToolWikiReadPage, "read_evidence", "", "<wiki_page>", []types.WikiReadEvidence{{Slug: "foo"}}, []any{}},
		{ToolWikiReadPage, "read_kbs", "", "<wiki_page>", map[string][]string{"foo": {"kb"}}, map[string][]string{}},
		{ToolWebFetch, "results", "successful_count", "Content (untrusted evidence):", []map[string]any{{"status": "success", "returned_chars": 1}}, []map[string]any{{"status": "failed", "raw_content": "text"}}},
	} {
		t.Run(tc.name+tc.key, func(t *testing.T) {
			data := map[string]any{tc.count: 1, "found_kbs": map[string][]string{"foo": {"kb"}}}
			require.True(t, HasDocumentEvidence(tc.name, tc.tag, data))
			data[tc.key] = tc.rows
			require.True(t, HasDocumentEvidence(tc.name, "", data))
			b, err := json.Marshal(data)
			require.NoError(t, err)
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(b, &decoded))
			require.True(t, HasDocumentEvidence(tc.name, "scrambled", decoded))
			r := &types.ToolResult{Success: true, Output: tc.tag, Data: data, Outcome: &types.ToolOutcome{}}
			require.False(t, HasDocumentEvidenceResult(tc.name, r))
			data[tc.key] = tc.empty
			require.False(t, HasDocumentEvidence(tc.name, tc.tag, data))
			r.Output = ""
			r.Outcome.HasDocumentEvidence = true
			require.True(t, HasDocumentEvidenceResult(tc.name, r))
			require.False(t, HasDocumentEvidenceResult(ToolListDocuments, r))
			r.Success = false
			require.False(t, HasDocumentEvidenceResult(tc.name, r))
		})
	}
	require.False(t, HasDocumentEvidenceResult(ToolSearchKnowledge, nil))
}

func TestRenderedPDFPageEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages []types.PDFPage
		want  bool
	}{
		{"rendered", []types.PDFPage{{Number: 1, Problem: "missing"}, {Number: 2, Method: "render", Text: "body", Truncated: true}}, true},
		{"problems", []types.PDFPage{{Number: 1, Method: "render", Text: "stale", Problem: "missing"}, {Number: 2, Problem: "failed"}}, false},
		{"no readable render", []types.PDFPage{{Number: 1, Method: "render", Text: " "}, {Number: 2, Method: "index", Text: "body"}}, false},
		{"empty", []types.PDFPage{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := map[string]any{"pdf_pages": tc.pages}
			if !tc.want {
				data["fetched_chunks"] = 1
			}
			raw, err := json.Marshal(data)
			require.NoError(t, err)
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(raw, &decoded))
			for _, payload := range []map[string]any{data, decoded} {
				for _, tool := range []string{ToolReadDocument, LegacyToolListKnowledgeChunks} {
					r := &types.ToolResult{Success: true, Output: "<chunk id", Data: payload}
					require.Equal(t, tc.want, HasDocumentEvidence(tool, r.Output, payload))
					require.Equal(t, tc.want, HasDocumentEvidenceResult(tool, r))
					r.Outcome = &types.ToolOutcome{HasDocumentEvidence: tc.want}
					require.Equal(t, tc.want, HasDocumentEvidenceResult(tool, r))
				}
			}
		})
	}
}
