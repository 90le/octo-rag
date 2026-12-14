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
		for _, suffix := range []string{"HOST", "API_KEY", "TOKEN", "PROFILE", "BASE_URL", "KB_ID", "EXTERNAL_USER_TOKEN"} {
			t.Setenv(p+suffix, "")
		}
	}
	t.Setenv("OCTO_RAG_HOST", host)
	t.Setenv("OCTO_RAG_API_KEY", "fixture-app")
	t.Setenv("OCTO_RAG_EXTERNAL_USER_TOKEN", "fixture-employee")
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
