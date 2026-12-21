package ollama

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOllamaSlowHeartbeatDoesNotHoldLockOrOverwriteNewerProbe(t *testing.T) {
	var count atomic.Int32
	began, finish := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 1 {
			close(began)
			select {
			case <-finish:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_BASE_URL", srv.URL)
	t.Setenv("OLLAMA_OPTIONAL", "")
	s, err := GetOllamaService()
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- s.StartService(t.Context()) }()
	select {
	case <-began:
	case <-time.After(3 * time.Second):
		t.Fatal("heartbeat not started")
	}
	second := make(chan error, 1)
	go func() { second <- s.StartService(t.Context()) }()
	select {
	case err = <-second:
		close(finish)
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		close(finish)
		t.Fatal("second heartbeat blocked by first")
	}
	require.Error(t, <-done)
	require.True(t, s.IsAvailable())
}

func TestOllamaMissingModelUsesOneList(t *testing.T) {
	var lists, pulls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/api/tags":
			lists.Add(1)
			_, _ = w.Write([]byte(`{"models":[]}`))
		case "/api/pull":
			pulls.Add(1)
			_, _ = w.Write([]byte(`{"status":"success"}` + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_BASE_URL", srv.URL)
	t.Setenv("OLLAMA_OPTIONAL", "")
	s, err := GetOllamaService()
	require.NoError(t, err)
	require.NoError(t, s.EnsureModelAvailable(t.Context(), "fixture"))
	require.EqualValues(t, 1, lists.Load())
	require.EqualValues(t, 1, pulls.Load())
}
