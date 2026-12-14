package mcp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
)

func TestEmployeeMCPUsesScopedSearchOnly(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/api/v1/knowledge-search" || r.Method != "POST" || r.Header.Get("X-External-User-Token") != "fixture-subject" || r.Header.Get("X-API-Key") != "fixture-application" {
			t.Error("unexpected retrieval request")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"success":true,"data":[{"id":"chunk","knowledge_id":"doc","content":"evidence"}]}`)
	}))
	defer ts.Close()
	for _, p := range []string{"OCTO_RAG_", "WEKNORA_"} {
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN"} {
			t.Setenv(p+suffix, "")
		}
	}
	t.Setenv("OCTO_RAG_HOST", ts.URL)
	t.Setenv("OCTO_RAG_API_KEY", "fixture-application")
	t.Setenv("OCTO_RAG_EXTERNAL_USER_TOKEN", "fixture-subject")
	cli, err := cmdutil.New().Client()
	require.NoError(t, err)
	c, _ := newTestServer(t, cli)
	tools, err := c.ListTools(t.Context(), nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	require.ElementsMatch(t, []string{"kb_list", "search_chunks"}, names)
	var result searchChunksOutput
	callTool(t, c, "search_chunks", map[string]any{"kb_id": "kb", "query": "fixture"}, &result)
	require.Len(t, result.Results, 1)
	require.Equal(t, "doc", result.Results[0].KnowledgeID)
}
