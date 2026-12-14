package contract_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN"} {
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
