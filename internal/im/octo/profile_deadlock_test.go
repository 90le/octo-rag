package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestResolveUserNamesNoDeadlockWithProfileCache(t *testing.T) {
	t.Run("batch_resolution_completes_without_deadlock_and_reuses_cache", func(t *testing.T) {
		var batchCalls atomic.Int32
		var singleCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/bot/users/batch":
				batchCalls.Add(1)
				var req struct {
					UIDs []string `json:"uids"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				users := make([]map[string]string, 0, len(req.UIDs))
				for _, uid := range req.UIDs {
					switch uid {
					case "u-self":
						users = append(users, map[string]string{"uid": uid, "name": uid})
					case "u-missing":
						// Omitted by server to exercise negative caching.
					default:
						users = append(users, map[string]string{"uid": uid, "name": "Nick-" + uid})
					}
				}
				_ = json.NewEncoder(w).Encode(users)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/user/info":
				singleCalls.Add(1)
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a, err := NewAdapter("bf_test_profile_deadlock", "bot-1")
		require.NoError(t, err)
		a.api.base = srv.URL
		a.tenantID = 1

		now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
		a.profileNow = func() time.Time { return now }

		done := make(chan map[string]string, 1)
		go func() {
			done <- a.ResolveUserNames(t.Context(), 1, []string{"u-1", "u-2", "u-self", "u-missing", " u-1 ", ""})
		}()

		var names map[string]string
		select {
		case names = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("ResolveUserNames deadlocked on profileMu")
		}

		require.Equal(t, map[string]string{
			"u-1": "Nick-u-1",
			"u-2": "Nick-u-2",
		}, names)
		require.EqualValues(t, 1, batchCalls.Load())
		require.Zero(t, singleCalls.Load())

		// Second call within negative TTL (2m) hits both positive and negative cache: 0 HTTP calls.
		now = now.Add(1 * time.Minute)
		names2 := a.ResolveUserNames(t.Context(), 1, []string{"u-1", "u-2", "u-self", "u-missing"})
		require.Equal(t, names, names2)
		require.EqualValues(t, 1, batchCalls.Load())

		// Negative-cached UID must NOT appear in resolveOctoUsers (contact entity verification)
		// or FindCachedUIDsByNickname.
		resolved := a.resolveOctoUsers(t.Context(), []string{"u-1", "u-missing"})
		require.Equal(t, "Nick-u-1", resolved["u-1"])
		_, foundMissing := resolved["u-missing"]
		require.False(t, foundMissing, "negative-cached UID must not be treated as a verified Octo user")
		require.EqualValues(t, 1, batchCalls.Load(), "resolveOctoUsers must honor negative cache without re-querying")

		matched := a.FindCachedUIDsByNickname(1, "nick-u-2")
		require.Equal(t, []string{"u-2"}, matched)

		// After 2m negative TTL expires, u-missing is re-queried while u-1/u-2 stay cached (5m TTL).
		now = now.Add(2 * time.Minute)
		_ = a.ResolveUserNames(t.Context(), 1, []string{"u-1", "u-missing"})
		require.EqualValues(t, 2, batchCalls.Load())
	})

	t.Run("fallback_to_single_user_info_completes_without_deadlock", func(t *testing.T) {
		var batchCalls atomic.Int32
		var singleCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/bot/users/batch":
				batchCalls.Add(1)
				w.WriteHeader(http.StatusNotFound)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/user/info":
				singleCalls.Add(1)
				uid := r.URL.Query().Get("uid")
				if uid == "u-ghost" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"uid": uid, "name": "Single-" + uid})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a, err := NewAdapter("bf_test_profile_fallback", "bot-1")
		require.NoError(t, err)
		a.api.base = srv.URL
		a.tenantID = 7

		done := make(chan map[string]string, 1)
		go func() {
			done <- a.ResolveUserNames(t.Context(), 7, []string{"u-a", "u-b", "u-c", "u-ghost"})
		}()

		var names map[string]string
		select {
		case names = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("ResolveUserNames fallback deadlocked on profileMu")
		}

		require.Equal(t, map[string]string{
			"u-a": "Single-u-a",
			"u-b": "Single-u-b",
			"u-c": "Single-u-c",
		}, names)
		require.EqualValues(t, 1, batchCalls.Load())
		require.EqualValues(t, 4, singleCalls.Load())

		// Tenant mismatch returns empty map with 0 extra HTTP calls.
		require.Empty(t, a.ResolveUserNames(t.Context(), 999, []string{"u-a"}))
		require.EqualValues(t, 1, batchCalls.Load())
	})
}

func TestResolveUserNamesTimeoutDoesNotPoisonNegativeCache(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/bot/users/batch" {
			_ = json.NewEncoder(w).Encode([]map[string]string{{"uid": "u-slow", "name": "Recovered"}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	a, err := NewAdapter("bf_test_profile_cancel", "bot-1")
	require.NoError(t, err)
	a.api.base = srv.URL
	a.tenantID = 1

	cancelledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	require.Empty(t, a.ResolveUserNames(cancelledCtx, 1, []string{"u-slow"}))

	// A healthy follow-up call must NOT be blocked by a poisoned negative cache entry.
	names := a.ResolveUserNames(t.Context(), 1, []string{"u-slow"})
	require.Equal(t, map[string]string{"u-slow": "Recovered"}, names)
}

func TestResolveUserNamesConcurrentRaceAndReconnectInvalidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bot/users/batch":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/user/info":
			uid := r.URL.Query().Get("uid")
			_ = json.NewEncoder(w).Encode(map[string]string{"uid": uid, "name": "User-" + uid})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a, err := NewAdapter("bf_test_profile_concurrent", "bot-1")
	require.NoError(t, err)
	a.api.base = srv.URL
	a.tenantID = 1

	uids := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		uids = append(uids, fmt.Sprintf("u-%02d", i))
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for worker := 0; worker < 8; worker++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for iter := 0; iter < 5; iter++ {
					got := a.ResolveUserNames(t.Context(), 1, uids)
					require.Equal(t, "User-u-00", got["u-00"])
					_ = a.profileDisplayName(t.Context(), uids[(id+iter)%len(uids)])
					_ = a.FindCachedUIDsByNickname(1, "user-u-0")
					if iter%2 == 0 {
						a.InvalidateCachesOnReconnect()
					}
				}
			}(worker)
		}
		wg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent ResolveUserNames / profileDisplayName / reconnect invalidation deadlocked")
	}
}

func TestResolveUserNamesRespects40UIDCapAndLRU512Bound(t *testing.T) {
	var requestedCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/bot/users/batch" {
			var req struct {
				UIDs []string `json:"uids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			requestedCount.Store(int32(len(req.UIDs)))
			users := make([]map[string]string, 0, len(req.UIDs))
			for _, uid := range req.UIDs {
				users = append(users, map[string]string{"uid": uid, "name": "N-" + uid})
			}
			_ = json.NewEncoder(w).Encode(users)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	a, err := NewAdapter("bf_test_profile_cap", "bot-1")
	require.NoError(t, err)
	a.api.base = srv.URL
	a.tenantID = 1

	uids := make([]string, 0, 55)
	for i := 0; i < 55; i++ {
		uids = append(uids, fmt.Sprintf("cap-%03d", i))
	}
	names := a.ResolveUserNames(t.Context(), 1, uids)
	require.Len(t, names, 40)
	require.EqualValues(t, 40, requestedCount.Load(), "ResolveUserNames must cap uncached lookup at 40 UIDs")

	// Fill cache past profileCacheMaxEntries (512) and confirm map remains bounded.
	for i := 0; i < profileCacheMaxEntries+50; i++ {
		a.setCachedProfileMissing(fmt.Sprintf("neg-%04d", i), profileCacheNegativeTTL)
	}
	a.profileMu.Lock()
	cacheLen := len(a.profileCache)
	a.profileMu.Unlock()
	require.LessOrEqual(t, cacheLen, profileCacheMaxEntries)
}
