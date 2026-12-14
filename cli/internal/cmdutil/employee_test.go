package cmdutil

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/Tencent/WeKnora/client"
	"github.com/stretchr/testify/require"
)

func employeeSettings(t *testing.T, host string) {
	t.Helper()
	for _, p := range []string{"OCTO_RAG_", "WEKNORA_"} {
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN", "EMPLOYEE_TOOLS"} {
			t.Setenv(p+suffix, "")
		}
	}
	t.Setenv("OCTO_RAG_HOST", host)
	t.Setenv("OCTO_RAG_API_KEY", "fixture-app")
	t.Setenv("OCTO_RAG_EXTERNAL_USER_TOKEN", "fixture-employee")
}

func TestEmployeeToolAuthorizationAndResponseLimits(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case employeePrefix + "tasks/mismatch":
			_, _ = w.Write([]byte(`{"success":true,"data":{"id":"another","status":"succeeded"}}`))
		case employeePrefix + "tasks/secret":
			_, _ = w.Write([]byte(`{"success":true,"data":{"id":"secret","answer":"fixture-employee","status":"succeeded"}}`))
		case employeePrefix + "tasks/limited":
			http.Error(w, r.Header.Get("X-API-Key"), http.StatusTooManyRequests)
		case employeePrefix + "tasks/one/artifacts/too_large":
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = w.Write([]byte(strings.Repeat("x", 1<<20+1)))
		case employeePrefix + "tasks/one/artifacts/redirect":
			http.Redirect(w, r, employeePrefix+"tasks/mismatch", http.StatusFound)
		case employeePrefix + "tasks/one/artifacts/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("untrusted"))
		default:
			t.Error("unauthorized request reached server")
		}
	}))
	defer server.Close()
	employeeSettings(t, server.URL)
	t.Setenv("OCTO_RAG_EMPLOYEE_TOOLS", "task_get")
	client, err := New().Client()
	require.NoError(t, err)
	for _, path := range []string{"tasks/one/artifacts/report", "tasks/..", "tasks/one?secret=1", "tasks/one%2Fother", "tasks/one/extra", "experts/ask"} {
		_, err = client.Raw(t.Context(), http.MethodGet, employeePrefix+path, nil)
		require.Error(t, err)
	}
	_, err = client.Raw(t.Context(), http.MethodPost, employeePrefix+"experts/ask", nil)
	require.Error(t, err)
	_, err = RunEmployeeTask(t.Context(), client, "team_delegate", EmployeeRequest{ID: "team", Revision: 2, Question: "q", IdempotencyKey: "key"})
	require.Error(t, err)
	t.Setenv("OCTO_RAG_EMPLOYEE_TOOLS", "task_get,artifact_download")
	_, err = EmployeeArtifact(t.Context(), client, "one", "html")
	require.Error(t, err)
	require.Zero(t, calls.Load(), "changing the launcher cannot expand an existing transport")
	client, err = New().Client()
	require.NoError(t, err)
	for _, id := range []string{"mismatch", "secret", "limited"} {
		_, err = RunEmployeeTask(t.Context(), client, "task_get", EmployeeRequest{ID: id})
		require.Error(t, err)
		require.NotContains(t, err.Error(), "fixture-")
		if id == "limited" {
			require.Equal(t, CodeServerRateLimited, AsError(err).Code)
		}
	}
	for _, id := range []string{"too_large", "html", "redirect"} {
		_, err = EmployeeArtifact(t.Context(), client, "one", id)
		require.Error(t, err)
	}
	require.EqualValues(t, 6, calls.Load())
	t.Setenv("OCTO_RAG_EXTERNAL_USER_TOKEN", "")
	_, err = New().Client()
	require.Error(t, err)
}

func TestEmployeeEndpointAndCredentialIsolation(t *testing.T) {
	for _, host := range []string{"", "http://kb.example.com", "https://user@kb.example.com", "https://kb.example.com/path", "https://kb.example.com/?token=x", "https://kb.example.com/#frag"} {
		employeeSettings(t, host)
		_, err := New().Client()
		require.Error(t, err)
	}
	for key, value := range map[string]string{
		"OCTO_RAG_API_KEY": "", "OCTO_RAG_TOKEN": "bearer", "OCTO_RAG_EXTERNAL_USER_TOKEN": "  ",
		"WEKNORA_API_KEY": "different-app", "OCTO_RAG_PROFILE": "fallback",
	} {
		employeeSettings(t, "https://kb.example.com")
		t.Setenv(key, value)
		_, err := New().Client()
		require.Error(t, err)
	}
}

func TestEmployeeTransportRejectsRedirectsAndOtherOperations(t *testing.T) {
	var leaked, calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Add(1) }))
	defer target.Close()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-External-User-Token") != "fixture-employee" || r.Header.Get("X-API-Key") != "fixture-app" {
			t.Error("missing signed principal")
		}
		http.Redirect(w, r, target.URL+"/api/v1/knowledge-bases", http.StatusTemporaryRedirect)
	}))
	defer host.Close()
	employeeSettings(t, host.URL)
	cli, err := New().Client()
	require.NoError(t, err)
	_, err = cli.ListKnowledgeBases(t.Context())
	require.Error(t, err)
	_, err = cli.GetKnowledge(t.Context(), "doc")
	require.Error(t, err)
	_, err = SearchChunks(t.Context(), cli, "kb", &sdk.SearchParams{QueryText: "test", KnowledgeIDs: []string{"doc"}})
	require.Error(t, err)
	require.EqualValues(t, 0, leaked.Load())
	require.EqualValues(t, 1, calls.Load())
}

func TestEmployeeTransportSuppressesReflectedCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, r.Header.Get("X-External-User-Token")+" "+r.Header.Get("X-API-Key"), http.StatusForbidden)
	}))
	defer server.Close()
	employeeSettings(t, server.URL)
	cli, err := New().Client()
	require.NoError(t, err)
	_, err = cli.ListKnowledgeBases(t.Context())
	require.Error(t, err)
	require.False(t, strings.Contains(err.Error(), "fixture-"))
	require.Equal(t, CodeAuthForbidden, ClassifyHTTPError(err))
}
