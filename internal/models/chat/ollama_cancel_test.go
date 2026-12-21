package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/models/utils/ollama"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOllamaImageStatusAndCancellation(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("image"))
		case "/wait":
			close(started)
			<-r.Context().Done()
		default:
			http.Error(w, "not image data", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	require.Equal(t, "image", string(fetchOllamaImage(t.Context(), srv.Client(), srv.URL+"/ok")))
	require.Nil(t, fetchOllamaImage(t.Context(), srv.Client(), srv.URL+"/missing"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan []byte, 1)
	go func() { result <- fetchOllamaImage(ctx, srv.Client(), srv.URL+"/wait") }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request never began")
	}
	cancel()
	select {
	case got := <-result:
		require.Nil(t, got)
	case <-time.After(3 * time.Second):
		t.Fatal("image request survived cancellation")
	}
}

type waitingOllamaStream struct {
	*OllamaChat
	input chan types.StreamResponse
}

func (m *waitingOllamaStream) ChatStream(context.Context, []Message, *ChatOptions) (<-chan types.StreamResponse, error) {
	return m.input, nil
}

func TestOllamaCancellationReleasesBlockedSendsAndDebugWrapper(t *testing.T) {
	for _, buffered := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			blocked := make(chan types.StreamResponse)
			sent := make(chan error, 1)
			go func() { sent <- sendChatChunk(ctx, blocked, types.StreamResponse{Done: true}) }()
			inner := &waitingOllamaStream{OllamaChat: &OllamaChat{}, input: make(chan types.StreamResponse, 1)}
			if buffered {
				inner.input <- types.StreamResponse{Content: "partial"}
			}
			wrapped, err := (&debugChat{inner: inner}).ChatStream(ctx, nil, nil)
			require.NoError(t, err)
			synctest.Wait()
			cancel()
			synctest.Wait()
			require.ErrorIs(t, <-sent, context.Canceled)
			_, open := <-wrapped
			require.False(t, open)
		})
	}
}

func TestOllamaStreamCancellationStopsUnconsumedResponse(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"m:latest"}]}`))
		case "/api/chat":
			defer close(stopped)
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","thinking":"partial"},"done":false}` + "\n"))
			w.(http.Flusher).Flush()
			close(started)
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_BASE_URL", srv.URL)
	t.Setenv("OLLAMA_OPTIONAL", "")
	svc, err := ollama.GetOllamaService()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch, err := (&OllamaChat{modelName: "m", ollamaService: svc}).ChatStream(ctx, []Message{{Role: "user", Content: "hello"}}, nil)
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("stream never began")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request not cancelled")
	}
	select {
	case _, open := <-ch:
		require.False(t, open)
	case <-time.After(3 * time.Second):
		t.Fatal("producer still blocked")
	}
}
