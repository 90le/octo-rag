package octo

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPublishCommandsUserBotPublishesSafeNativeMenu(t *testing.T) {
	t.Parallel()

	var (
		calls   atomic.Int32
		gotPath string
		gotAuth string
		gotBody struct {
			Commands []BotCommand `json:"commands"`
		}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		require.Equal(t, http.MethodPost, r.Method)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer srv.Close()

	a := &Adapter{
		uid:       "knowledge_bot",
		channelID: "ch-menu",
		api: &apiClient{
			token: "bf_user_bot_token",
			base:  srv.URL,
			http:  srv.Client(),
		},
	}

	require.NoError(t, a.PublishCommands(t.Context()))
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, "/v1/bot/setCommands", gotPath)
	require.Equal(t, "Bearer bf_user_bot_token", gotAuth)

	wantNames := []string{"help", "status", "tasks", "files", "new", "clear", "stop"}
	require.Len(t, gotBody.Commands, len(wantNames))
	for i, want := range wantNames {
		require.Equal(t, want, gotBody.Commands[i].Command)
		require.NotEmpty(t, gotBody.Commands[i].Description)
	}
}

func TestPublishCommandsSkipsAppBotAndBestEffortOnError(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	// App Bot (non-bf_ token) skips /v1/bot/setCommands cleanly without HTTP traffic.
	appBot := &Adapter{
		uid:       "app_bot",
		channelID: "ch-app",
		api: &apiClient{
			token: "ba_app_bot_token",
			base:  srv.URL,
			http:  srv.Client(),
		},
	}
	require.NoError(t, appBot.PublishCommands(t.Context()))
	require.Zero(t, calls.Load())

	// User Bot failure returns error from PublishCommands, while publishCommandMenu
	// is best-effort (logs warning, does not panic or block).
	userBot := &Adapter{
		uid:       "user_bot",
		channelID: "ch-user",
		api: &apiClient{
			token: "bf_user_token",
			base:  srv.URL,
			http:  srv.Client(),
		},
	}
	require.Error(t, userBot.PublishCommands(t.Context()))
	require.Equal(t, int32(1), calls.Load())

	userBot.publishCommandMenu(t.Context())
	require.Equal(t, int32(2), calls.Load())
}
