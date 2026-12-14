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
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN", "EMPLOYEE_TOOLS"} {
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

func TestEmployeeMCPExpertToolsAreOptIn(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-External-User-Token") != "fixture-user" || r.Header.Get("X-API-Key") != "fixture-app" {
			t.Error("missing employee credentials")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "POST /api/v1/employee/experts/ask", "POST /api/v1/employee/teams/delegate", "GET /api/v1/employee/tasks/one":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"success":true,"data":{"id":"one","status":"succeeded","answer":"ok"}}`)
		case "GET /api/v1/employee/tasks/one/artifacts/doc":
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = io.WriteString(w, "# Sample\n")
		default:
			t.Error("unexpected request")
		}
	}))
	defer ts.Close()
	for _, p := range []string{"OCTO_RAG_", "WEKNORA_"} {
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN", "EMPLOYEE_TOOLS"} {
			t.Setenv(p+suffix, "")
		}
	}
	t.Setenv("OCTO_RAG_HOST", ts.URL)
	t.Setenv("OCTO_RAG_API_KEY", "fixture-app")
	t.Setenv("OCTO_RAG_EXTERNAL_USER_TOKEN", "fixture-user")
	for _, tc := range []struct {
		setting string
		extra   []string
	}{
		{"*", nil},
		{"task_get,unexpected", nil},
		{"task_get", []string{"task_get"}},
		{"expert_ask,team_delegate,task_get,artifact_download", []string{"expert_ask", "team_delegate", "task_get", "artifact_download"}},
	} {
		t.Setenv("OCTO_RAG_EMPLOYEE_TOOLS", tc.setting)
		client, err := cmdutil.New().Client()
		require.NoError(t, err)
		c, _ := newTestServer(t, client)
		tools, err := c.ListTools(t.Context(), nil)
		require.NoError(t, err)
		var names []string
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
			if tool.Name == "expert_ask" || tool.Name == "team_delegate" {
				require.False(t, tool.Annotations.ReadOnlyHint)
			}
		}
		require.ElementsMatch(t, append([]string{"kb_list", "search_chunks"}, tc.extra...), names)
		if len(tc.extra) != 4 {
			continue
		}
		var result cmdutil.EmployeeTask
		for _, op := range []string{"expert_ask", "team_delegate"} {
			callTool(t, c, op, map[string]any{"id": "approved", "revision": 1, "question": "fixture", "idempotency_key": "req_" + op}, &result)
			require.Equal(t, "one", result.ID)
		}
		callTool(t, c, "task_get", map[string]any{"id": "one"}, &result)
		require.Equal(t, "ok", result.Answer)
		var artifact map[string]string
		callTool(t, c, "artifact_download", map[string]any{"task_id": "one", "artifact_id": "doc"}, &artifact)
		require.Equal(t, "# Sample\n", artifact["markdown"])
	}
}
