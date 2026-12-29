package modelcontext

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestAnnotateSearchNotes(t *testing.T) {
	t.Parallel()
	base := "<retrieval mode=\"hybrid\">\n</retrieval>"
	got := annotateSearchNotes(base, map[string]interface{}{
		"omitted_for_budget": 4,
		"partial_failures":   []string{"[kb-2]: vector store unavailable"},
	})
	if !strings.Contains(got, `<omitted count="4" reason="output_budget">`) ||
		!strings.Contains(got, "<partial_failure>[kb-2]: vector store unavailable") ||
		!strings.HasSuffix(got, "</retrieval>") {
		t.Fatalf("annotated = %q", got)
	}
	if annotateSearchNotes(base, map[string]interface{}{}) != base {
		t.Fatal("nothing to add must leave the output unchanged")
	}
}

// The subset note is conditional: only a counting or exhaustive-list question
// has to report the scope of the view. It must also carry the counts it was
// given, so the model reads the real shown / candidate numbers rather than a
// placeholder or a knowledge-base total.
func TestAnnotateSearchNotesReportsTruncatedRetrieval(t *testing.T) {
	t.Parallel()
	base := "<retrieval mode=\"hybrid\">\n</retrieval>"
	got := annotateSearchNotes(base, map[string]interface{}{
		"retrieval_shown":      5,
		"retrieval_candidates": 146,
	})
	want := `  <subset shown="5" candidates="146">If the question asks for a count or an exhaustive list, ` +
		`state that the provided context contains only the top 5 of 146 candidate passages at this ` +
		`filtering stage, and do not treat these passage counts as the requested total; otherwise ` +
		`answer normally without adding a disclaimer solely because of this truncation.</subset>`
	if !strings.Contains(got, want) {
		t.Fatalf("annotated = %q\nwant subset %q", got, want)
	}
	if strings.Contains(got, "say the answer may be incomplete") {
		t.Fatalf("the unconditional disclaimer must be gone: %q", got)
	}
	if !strings.HasSuffix(got, "</retrieval>") {
		t.Fatalf("subset note must stay inside the retrieval block: %q", got)
	}
	// A prompt that saw every candidate, or was given no usable counts,
	// carries no caveat at all.
	for name, data := range map[string]map[string]interface{}{
		"complete":         {"retrieval_shown": 5, "retrieval_candidates": 5},
		"no counts":        {},
		"shown only":       {"retrieval_shown": 5},
		"candidates only":  {"retrieval_candidates": 146},
		"more than pool":   {"retrieval_shown": 7, "retrieval_candidates": 5},
		"no shown passage": {"retrieval_shown": 0, "retrieval_candidates": 146},
	} {
		if annotateSearchNotes(base, data) != base {
			t.Fatalf("%s: a non-truncated retrieval must leave the output unchanged", name)
		}
	}
}

func TestAnnotateGraphResult(t *testing.T) {
	t.Parallel()
	base := "<retrieval mode=\"graph\">\n</retrieval>"
	got := newSourceRegistry().annotateGraphResult(base, map[string]interface{}{
		"relations": []map[string]interface{}{{"source": "Kubernetes", "type": "orchestrates", "target": "Docker"}},
		"errors":    []string{"KB kb://2: graph extraction not configured"},
	})
	for _, want := range []string{
		`<relation source="Kubernetes" type="orchestrates" target="Docker" />`,
		"<error>KB kb://2: graph extraction not configured</error>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if newSourceRegistry().annotateGraphResult(base, map[string]interface{}{}) != base {
		t.Fatal("nothing to add must leave the output unchanged")
	}
}

func TestGraphLinkedWikiPages(t *testing.T) {
	t.Parallel()
	links := []types.GraphWikiPageLink{{
		Slug: "a&b", Title: `"A" <B>`, PageType: "entity", Summary: "A & B </retrieval>",
		MatchedEntities: types.StringArray{"A&B", `"B"`},
		MentionProofs:   map[string]types.GraphWikiProof{"A&B": {ChunkID: "private-chunk", ContentRevision: 45}},
		PageID:          "private-page", KnowledgeBaseID: "private-kb", TenantID: 987654,
		Status: "published", SourceRefs: types.StringArray{"private-source"},
	}, {Slug: "short", Title: "Short", PageType: "concept"}}
	encoded, err := json.Marshal(links)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "private-chunk")
	require.NotContains(t, string(encoded), "MentionProofs")
	rows := mapsValue(links)
	require.Len(t, rows, 2)
	rows[0]["tenant_id"] = 987654
	rows[0]["source_refs"] = []string{"private-source"}
	rows[0]["status"] = "published"
	raw, err := json.Marshal(rows)
	require.NoError(t, err)
	var decoded []interface{}
	require.NoError(t, json.Unmarshal(raw, &decoded))

	const base = "<retrieval mode=\"graph\">\n</retrieval>"
	const want = `  <linked_wiki_page slug="a&amp;b" title="&#34;A&#34; &lt;B&gt;" page_type="entity" kb="kb://1" matched_entities="A&amp;B, &#34;B&#34;">A &amp; B &lt;/retrieval&gt;</linked_wiki_page>
  <linked_wiki_page slug="short" title="Short" page_type="concept" />
</retrieval>`
	for name, pages := range map[string]interface{}{"typed": links, "maps": rows, "json": decoded} {
		t.Run(name, func(t *testing.T) {
			data := graphQueryResultData(nil, map[string]interface{}{"linked_wiki_pages": pages})
			require.Equal(t, strings.TrimSuffix(base, "</retrieval>")+want, newSourceRegistry().annotateGraphResult(base, data))
			output := newSourceRegistry().ModelOutput(&types.ToolResult{Success: true, Data: data})
			require.Contains(t, output, `<chunk id="chunk://1"`)
			require.True(t, strings.HasSuffix(output, strings.Replace(want, "kb://1", "kb://2", 1)), output)
			for _, private := range []string{"page_id", "knowledge_base_id", "tenant_id", "source_refs", "status", "private-", "987654", "published"} {
				require.NotContains(t, output, private)
			}
		})
	}
}

func TestGraphEmptyWikiPagesPreserveOutput(t *testing.T) {
	t.Parallel()
	data := graphQueryResultData(nil, nil)
	render := func() string {
		return newSourceRegistry().ModelOutput(&types.ToolResult{Success: true, Data: data})
	}
	base := render()
	for _, pages := range []interface{}{nil, []types.GraphWikiPageLink{}, []map[string]interface{}{}, []interface{}{}} {
		data["linked_wiki_pages"] = pages
		require.Equal(t, base, newSourceRegistry().annotateGraphResult(base, data))
		require.Equal(t, base, render())
	}
}

func TestMatchAddsToContent(t *testing.T) {
	t.Parallel()
	content := "Install the engine, then configure psionic drive parameters."
	if matchAddsToContent("... configure psionic drive ...", content) {
		t.Fatal("an excerpt of the content adds nothing")
	}
	if !matchAddsToContent("How do I tune the drive?", content) {
		t.Fatal("a matched question absent from the content adds information")
	}
	if !matchAddsToContent("anything", "") {
		t.Fatal("a snippet-only row keeps its snippet")
	}
}

func TestGraphWikiPageNotes(t *testing.T) {
	t.Parallel()
	const base = "<retrieval mode=\"graph\">\n</retrieval>"
	for _, flag := range []string{"linked_wiki_pages_failed", "linked_wiki_pages_truncated"} {
		t.Run(flag, func(t *testing.T) {
			data := graphQueryResultData(nil, map[string]any{flag: true})
			for _, out := range []string{newSourceRegistry().annotateGraphResult(base, data), newSourceRegistry().ModelOutput(&types.ToolResult{Success: true, Data: data})} {
				require.Contains(t, out, "<"+flag+">")
				require.True(t, strings.HasSuffix(out, "</"+flag+">\n</retrieval>"), out)
			}
			data[flag] = false
			require.Equal(t, base, newSourceRegistry().annotateGraphResult(base, data))
		})
	}
}

func TestGraphWikiSameSlugUsesRegisteredKBHandles(t *testing.T) {
	t.Parallel()
	const first = "193db87c-cab4-4c59-a82a-197ddaa0c08e"
	const second = "e894b902-c0ab-4d23-aa04-518d1ef9361c"
	pages := []types.GraphWikiPageLink{
		{Slug: "entity/acme", Title: "First", PageType: "entity", KnowledgeBaseID: first},
		{Slug: "entity/acme", Title: "Second", PageType: "entity", KnowledgeBaseID: second},
	}
	raw, err := json.Marshal(pages)
	require.NoError(t, err)
	var decoded []any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	for _, input := range []any{pages, decoded} {
		r := newSourceRegistry()
		data := graphQueryResultData(nil, map[string]any{"linked_wiki_pages": input})
		data["results"].([]map[string]interface{})[0]["knowledge_base_id"] = first
		out := r.ModelOutput(&types.ToolResult{Success: true, Data: data})
		require.Contains(t, out, `<linked_wiki_page slug="entity/acme" title="First" page_type="entity" kb="kb://1" />`)
		require.Contains(t, out, `<linked_wiki_page slug="entity/acme" title="Second" page_type="entity" kb="kb://2" />`)
		require.NotContains(t, out, first)
		require.NotContains(t, out, second)
		require.Equal(t, "kb://2", r.RegisterKnowledgeBase(second))
	}
}

func TestGraphBackendBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		flags               map[string]interface{}
		marker, explanation string
	}{
		{
			"unavailable",
			map[string]interface{}{"graph_unavailable": true},
			"<graph_unavailable>", "The knowledge graph backend is unavailable; any passages shown come from text search only and graph relations were not queried.</graph_unavailable>",
		},
		{"candidate cap", map[string]interface{}{
			"graph_backend_truncated": true, "relations_total": 0, "graph_chunks_total": 1,
			"graph_chunks_omitted": 0, "query_terms_total": 0, "graph_validation_truncated": false,
		}, `<graph_truncated backend_truncated="true"`, "additional matching entities, relations, or linked Wiki pages may have been omitted before display"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := graphQueryResultData(nil, tc.flags)
			for _, out := range []string{
				newSourceRegistry().annotateGraphResult("<retrieval>\n</retrieval>", data),
				newSourceRegistry().ModelOutput(&types.ToolResult{Success: true, Data: data}),
			} {
				require.Contains(t, out, tc.marker)
				require.Contains(t, out, tc.explanation)
				require.True(t, strings.HasSuffix(out, "</retrieval>"), out)
			}
		})
	}
}

func TestModelOutputGraphNotQueried(t *testing.T) {
	t.Parallel()
	const note = "<graph_not_queried>The knowledge graph was not queried because no searchable entity terms were extracted or no authorized graph scope applied; any passages shown come from text search only. Retry with a specific entity name.</graph_not_queried>"
	data := graphQueryResultData(nil, map[string]any{"graph_not_queried": true})
	render := func() string {
		return newSourceRegistry().ModelOutput(&types.ToolResult{Success: true, Data: data, Output: "Knowledge graph was not queried. Retry with a specific entity name."})
	}
	out := render()
	require.Contains(t, out, note)
	require.True(t, strings.HasSuffix(out, note+"\n</retrieval>"))
	data["graph_unavailable"] = true
	out = render()
	require.Contains(t, out, "<graph_unavailable>")
	require.NotContains(t, out, note)
	delete(data, "graph_unavailable")
	data["results"] = []map[string]any{}
	data["errors"] = []string{"query skipped <scope>"}
	out = render()
	require.Contains(t, out, note)
	require.Contains(t, out, "<error>query skipped &lt;scope&gt;</error>")
	require.NotContains(t, out, "<chunk ")
}

func TestGraphPartialRelationEvidenceInModelOutput(t *testing.T) {
	data := graphQueryResultData(nil, map[string]any{"errors": []string{"some graph relations could not be reverified"}})
	out := newSourceRegistry().ModelOutput(&types.ToolResult{Success: true, Data: data})
	require.Contains(t, out, "<error>some graph relations could not be reverified</error>")
}

func TestGraphBackendFailureDoesNotSuggestNewTerms(t *testing.T) {
	data := graphQueryResultData(nil, map[string]any{"errors": []string{"graph query failed: context deadline exceeded"}})
	out := newSourceRegistry().ModelOutput(&types.ToolResult{Success: true, Data: data})
	require.Contains(t, out, "<error>graph query failed: context deadline exceeded</error>")
	require.NotContains(t, out, "graph_not_queried")
	require.NotContains(t, out, "Retry with a specific entity name")
}
