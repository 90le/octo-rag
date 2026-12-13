package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewClientBaseURLTrailingSlash(t *testing.T) {
	for _, suffix := range []string{"", "/", "///", "/weknora", "/weknora/"} {
		t.Run(suffix, func(t *testing.T) {
			wantPath := "/api/v1/knowledge-bases"
			if suffix == "/weknora" || suffix == "/weknora/" {
				wantPath = "/weknora" + wantPath
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != wantPath {
					t.Errorf("request path = %q, want %q", r.URL.Path, wantPath)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()

			c := NewClient(srv.URL + suffix)
			resp, err := c.Raw(context.Background(), http.MethodGet, "/api/v1/knowledge-bases", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Errorf("close response body: %v", err)
				}
			}()
			if resp.StatusCode != http.StatusNoContent {
				t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusNoContent)
			}
		})
	}
}

func TestListKnowledgeBasesWorkspaceCredentials(t *testing.T) {
	for _, tc := range []struct {
		name          string
		option        ClientOption
		apiKey        string
		authorization string
	}{
		{"api key", WithAPIKey("fixture-key"), "fixture-key", ""},
		{"bearer", WithBearerToken("fixture-token"), "", "Bearer fixture-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/octo/api/v1/knowledge-bases" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("X-API-Key") != tc.apiKey || r.Header.Get("Authorization") != tc.authorization {
					t.Error("incorrect credential headers")
				}
				if r.Header.Get("X-Tenant-ID") != "" {
					t.Error("a default workspace request must not set X-Tenant-ID")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"success":true,"data":[{"id":"example"}]}`))
			}))
			defer srv.Close()

			bases, err := NewClient(srv.URL+"/octo/", tc.option).ListKnowledgeBases(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(bases) != 1 || bases[0].ID != "example" {
				t.Fatalf("unexpected knowledge bases: %+v", bases)
			}
		})
	}
}
