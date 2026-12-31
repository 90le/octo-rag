package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAPIValidationRetryAndStatusErrorClassification(t *testing.T) {
	t.Parallel()

	_, err := NewAPI("invalid_token")
	require.Error(t, err)

	var getAttempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/flaky-get":
			if getAttempts.Add(1) < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		case "/official-403":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"err.shared.permission_denied","message":"secret"}}`))
		case "/waf-403":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><title>Blocked</title></html>`))
		case "/unsupported-file":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"err.server.bot_api.file_type_unsupported"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	api, err := NewAPI("bf_test_token")
	require.NoError(t, err)
	api.Base = server.URL
	api.ReadBackoffs = []time.Duration{time.Millisecond, time.Millisecond}

	// Pure read retries transient 503 and succeeds on attempt 3.
	raw, status, _, err := api.DoWithRetry(t.Context(), http.MethodGet, "/flaky-get", nil, true)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	var out struct {
		OK bool `json:"ok"`
	}
	require.NoError(t, DecodeEnvelope(raw, &out))
	require.True(t, out.OK)
	require.Equal(t, int32(3), getAttempts.Load())

	// Official 403 does not retry and classifies as business 403 (not WAF).
	_, _, _, err = api.DoWithRetry(t.Context(), http.MethodGet, "/official-403", nil, true)
	var stErr *StatusError
	require.ErrorAs(t, err, &stErr)
	require.True(t, stErr.IsOfficialBusiness403())
	require.False(t, stErr.IsWafBlockSignal())
	require.NotContains(t, err.Error(), "secret")

	// HTML WAF 403 classifies as WAF block signal.
	_, _, _, err = api.DoOnce(t.Context(), http.MethodPost, "/waf-403", []byte(`{}`))
	require.ErrorAs(t, err, &stErr)
	require.False(t, stErr.IsOfficialBusiness403())
	require.True(t, stErr.IsWafBlockSignal())

	// Unsupported file type wraps ErrUnsupportedFileType.
	_, _, _, err = api.DoOnce(t.Context(), http.MethodGet, "/unsupported-file", nil)
	require.ErrorIs(t, err, ErrUnsupportedFileType)

	// Pure-read endpoint classifier.
	require.True(t, IsPureReadRequest(http.MethodGet, "/v1/bot/groups"))
	require.True(t, IsPureReadRequest(http.MethodPost, "/v1/bot/messages/sync"))
	require.False(t, IsPureReadRequest(http.MethodPost, "/v1/bot/sendMessage"))
	require.False(t, IsRetryableReadError(context.Canceled))
}

func TestTTLCacheLRUAndSingleflight(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cache := NewTTLCache[string, int](10*time.Second, 2)
	cache.SetClock(func() time.Time { return now })

	cache.Set("a", 1)
	cache.Set("b", 2)
	// Touch "a" so "b" becomes LRU.
	v, ok := cache.Get("a")
	require.True(t, ok)
	require.Equal(t, 1, v)

	// Inserting "c" evicts LRU "b", keeping "a" and "c".
	cache.Set("c", 3)
	require.Equal(t, 2, cache.Len())
	_, ok = cache.Get("b")
	require.False(t, ok)
	v, ok = cache.Get("a")
	require.True(t, ok)
	require.Equal(t, 1, v)

	// TTL expiration evicts on read.
	now = now.Add(10 * time.Second)
	_, ok = cache.Get("a")
	require.False(t, ok)
	require.Equal(t, 1, cache.Len())

	cache.Clear()
	require.Equal(t, 0, cache.Len())

	// Singleflight coalesces concurrent identical calls.
	var sf Singleflight[string]
	var calls atomic.Int32
	gate := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]string, 4)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			val, _, err := sf.Do("k1", func() (string, error) {
				calls.Add(1)
				<-gate
				return "shared-value", nil
			})
			require.NoError(t, err)
			results[idx] = val
		}(i)
	}
	time.Sleep(15 * time.Millisecond)
	close(gate)
	wg.Wait()
	require.Equal(t, int32(1), calls.Load())
	for _, r := range results {
		require.Equal(t, "shared-value", r)
	}
}
