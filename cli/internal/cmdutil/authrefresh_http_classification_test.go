package cmdutil

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/cli/internal/secrets"
	"github.com/Tencent/WeKnora/cli/internal/testutil"
	sdk "github.com/Tencent/WeKnora/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRejectedAutomaticRefreshPreservesHTTPClassification(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			testutil.XDGTempDir(t)
			store, err := secrets.NewFileStore()
			require.NoError(t, err)
			require.NoError(t, store.Set("test", "refresh", "rejected-refresh"))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/auth/refresh" {
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"message":"refresh rejected: rejected-refresh"}`))
					return
				}
				assert.Equal(t, "/api/v1/knowledge/doc-test", r.URL.Path)
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer server.Close()
			transport := NewAuthRetryTransport(http.DefaultTransport, "expired-access",
				func(ctx context.Context) (string, error) {
					return RefreshAndPersist(ctx, store, sdk.NewClient(server.URL), "test")
				})
			client := sdk.NewClient(server.URL, sdk.WithBearerToken("expired-access"), sdk.WithTransport(transport))
			_, err = client.GetKnowledge(context.Background(), "doc-test")
			require.Error(t, err)
			wrapped := WrapHTTP(err, "fetch document")
			assert.Equal(t, ClassifyHTTPStatus(status), wrapped.Code)
			assert.True(t, IsAuthError(wrapped))
			assert.Equal(t, 3, ExitCode(wrapped))
			assert.NotContains(t, ErrorToDetail(wrapped).Message, "rejected-refresh")
		})
	}
}

func TestAutomaticRefreshPersistsOneGenerationAcrossRestart(t *testing.T) {
	testutil.XDGTempDir(t)
	store, err := secrets.NewFileStore()
	require.NoError(t, err)
	require.NoError(t, store.Set("demo", "refresh", "old-refresh"))
	require.NoError(t, store.Set("demo", "access", "old-access"))
	var refreshes, requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == sdk.PathAuthRefresh {
			refreshes.Add(1)
			var body map[string]string
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, "old-refresh", body["refreshToken"])
			_, _ = w.Write([]byte(`{"success":true,"access_token":"rotated-access","refresh_token":"rotated-refresh"}`))
			return
		}
		requests.Add(1)
		assert.Equal(t, "/api/v1/knowledge/doc-test", r.URL.Path)
		if r.Header.Get("Authorization") == "Bearer old-access" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		assert.Equal(t, "Bearer rotated-access", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"success":true,"data":{"id":"doc-test"}}`))
	}))
	defer server.Close()
	transport := NewAuthRetryTransport(http.DefaultTransport, "old-access", func(ctx context.Context) (string, error) {
		return RefreshAndPersist(ctx, store, sdk.NewClient(server.URL), "demo")
	})
	client := sdk.NewClient(server.URL, sdk.WithBearerToken("old-access"), sdk.WithTransport(transport))
	_, err = client.GetKnowledge(t.Context(), "doc-test")
	require.NoError(t, err)
	require.Equal(t, int32(1), refreshes.Load())
	require.Equal(t, int32(2), requests.Load())
	reopened, err := secrets.NewFileStore()
	require.NoError(t, err)
	for _, key := range []string{"access", "refresh"} {
		value, err := reopened.Get("demo", key)
		require.NoError(t, err)
		require.Equal(t, "rotated-"+key, value)
	}
}
