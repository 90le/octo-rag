package contract_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
)

func TestEmployeeRetrievalCommands(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-API-Key") != "fixture-app" || r.Header.Get("X-External-User-Token") != "fixture-user" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected credentials")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/v1/knowledge-bases":
			_, _ = io.WriteString(w, `{"success":true,"data":[{"id":"`+id+`","name":"test"}]}`)
		case "POST /api/v1/knowledge-search":
			var req struct {
				IDs   []string `json:"knowledge_base_ids"`
				Query string   `json:"query"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.IDs) != 1 || req.IDs[0] != id || req.Query != "fixture" {
				t.Error("invalid search request")
			}
			_, _ = io.WriteString(w, `{"success":true,"data":[{"id":"chunk","knowledge_id":"doc","content":"evidence"}]}`)
		default:
			t.Error("unexpected operation")
		}
	}))
	defer ts.Close()
	for _, p := range []string{"OCTO_RAG_", "WEKNORA_"} {
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN", "EMPLOYEE_TOOLS"} {
			t.Setenv(p+suffix, "")
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("OCTO_RAG_HOST", ts.URL)
	t.Setenv("OCTO_RAG_API_KEY", "fixture-app")
	t.Setenv("OCTO_RAG_EXTERNAL_USER_TOKEN", "fixture-user")
	out, _, code := runCmd(t, cmdutil.New(), "kb", "list", "--format", "json")
	require.Zero(t, code)
	require.Contains(t, out, id)
	out, _, code = runCmd(t, cmdutil.New(), "search", "chunks", "fixture", "--kb", id, "--format", "json")
	require.Zero(t, code)
	require.Contains(t, out, "evidence")
	require.Contains(t, out, "knowledge_id")
	for _, args := range [][]string{{"auth", "token"}, {"chat", "fixture", "--kb", id}, {"api", "/sessions", "-X", "POST"}, {"kb", "delete", id}, {"doc", "download", "doc"}} {
		out, stderr, code := runCmd(t, cmdutil.New(), args...)
		require.NotZero(t, code)
		require.NotContains(t, out+stderr, "fixture-user")
		require.NotContains(t, out+stderr, "fixture-app")
	}
	require.EqualValues(t, 2, calls.Load())
}

func TestEmployeeExpertCLI(t *testing.T) {
	t.Chdir(t.TempDir())
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-API-Key") != "fixture-app" || r.Header.Get("X-External-User-Token") != "fixture-user" {
			t.Error("missing scoped employee credentials")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "POST /api/v1/employee/experts/ask", "POST /api/v1/employee/teams/delegate":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			if string(body) != `{"id":"approved","revision":2,"question":"fixture","idempotency_key":"req1"}` {
				t.Error("unexpected request")
			}
		case "GET /api/v1/employee/tasks/t1":
		case "GET /api/v1/employee/tasks/t1/artifacts/f1":
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.Header().Set("Content-Disposition", "attachment; filename=../wrong.md")
			_, _ = io.WriteString(w, "# Report\n")
			return
		default:
			t.Error("unexpected request")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"success":true,"data":{"id":"t1","status":"succeeded","answer":"ok","internal":"hidden","artifacts":[{"id":"f1","name":"report.md"}]}}`)
	}))
	defer ts.Close()
	for _, p := range []string{"OCTO_RAG_", "WEKNORA_"} {
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN", "EMPLOYEE_TOOLS"} {
			t.Setenv(p+suffix, "")
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("OCTO_RAG_HOST", ts.URL)
	t.Setenv("OCTO_RAG_API_KEY", "fixture-app")
	t.Setenv("OCTO_RAG_EXTERNAL_USER_TOKEN", "fixture-user")
	run := func(ok bool, args ...string) string {
		t.Helper()
		out, stderr, code := runCmd(t, cmdutil.New(), append([]string{"employee"}, args...)...)
		require.Equal(t, ok, code == 0, stderr)
		require.NotContains(t, out+stderr, "fixture-user")
		require.NotContains(t, out+stderr, "hidden")
		return out
	}
	run(false, "task", "t1")
	t.Setenv("OCTO_RAG_EMPLOYEE_TOOLS", "task_get")
	run(false, "download", "t1", "f1", "-O", "report.md")
	run(false, "task", "t1", "--profile", "other")
	t.Setenv("OCTO_RAG_EMPLOYEE_TOOLS", "expert_ask,team_delegate,task_get,artifact_download")
	run(false, "ask", "approved", "fixture", "--revision", "2")
	run(false, "task", "../t1")
	run(false, "download", "t1", "f1", "-O", "../report.md")
	run(false, "download", "t1", "f1", "-O", "script.exe")
	require.Zero(t, calls.Load())
	for _, verb := range []string{"ask", "delegate"} {
		require.Contains(t, run(true, verb, "approved", "fixture", "--revision", "2", "--idempotency-key", "req1"), "succeeded")
	}
	require.Contains(t, run(true, "task", "t1"), "report.md")
	require.Contains(t, run(true, "download", "t1", "f1", "-O", "report.md"), "report.md")
	require.EqualValues(t, 4, calls.Load())
	require.NoError(t, os.WriteFile("report.md", []byte("untouched"), 0o600))
	run(false, "download", "t1", "f1", "-O", "report.md", "--yes")
	got, err := os.ReadFile("report.md")
	require.NoError(t, err)
	require.Equal(t, "untouched", string(got))
}
