package octointegration

import (
	"context"
	"errors"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayPreflightUsesSavedTargetOnly(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	s, _, target, scope, r := relayAdminSetup(t)
	ctx := t.Context()
	store := NewStore(s.db)
	relaySourceFixture(t, store, scope)
	require.NoError(t, store.putConnection(ctx, 1, target.AccountID, "bf_fixture", &ConnectionIdentity{BotUID: "sender"}))
	calls := 0
	h := NewHandler(s.db).WithRelayProbe(func(_ context.Context, token, uid, group, bot string) (int, int, string, error) {
		calls++
		require.Equal(t, []string{"bf_fixture", "sender", target.GroupID, target.BotUID}, []string{token, uid, group, bot})
		return 6, 3, "private-digest", nil
	})
	r.POST("/targets/:target_id/preflight", h.PreflightRelayTarget)
	path := "/targets/" + target.ID + "/preflight"
	relayRequest(t, r, "POST", path, gin.H{"revision": 1}, false, 400)
	_, err := s.saveRule(ctx, 1, target.ID, 1, sampleRelayRule(scope.ID))
	require.NoError(t, err)
	body := gin.H{"revision": 2}
	relayRequest(t, r, "POST", path, body, true, 404)
	relayRequest(t, r, "POST", path, gin.H{"revision": 1}, false, 409)
	relayRequest(t, r, "POST", path, gin.H{"revision": 2, "bot_uid": "arbitrary"}, false, 400)
	require.Zero(t, calls)
	got := relayRequest(t, r, "POST", path, body, false, 200)
	require.JSONEq(t, `{"success":true,"data":{"revision":2,"membership":"verified","member_count":6,"bot_count":3,"enabled":false,"delegation":"not_checked","delivery":"not_checked","blocked_reason":"admin_required"}}`, got)
	require.Equal(t, 1, calls)
	h.relayProbe = nil
	relayRequest(t, r, "POST", path, body, false, 502)
	h.WithRelayProbe(func(context.Context, string, string, string, string) (int, int, string, error) {
		return 0, 0, "", errors.New("private-platform-error")
	})
	require.NotContains(t, relayRequest(t, r, "POST", path, body, false, 502), "private-platform-error")
	h.WithRelayProbe(func(context.Context, string, string, string, string) (int, int, string, error) {
		require.NoError(t, store.putConnection(ctx, 1, target.AccountID, "bf_rotated", &ConnectionIdentity{BotUID: "sender"}))
		return 4, 2, "digest", nil
	})
	relayRequest(t, r, "POST", path, body, false, 409)
	h.WithRelayProbe(func(context.Context, string, string, string, string) (int, int, string, error) {
		_, err := s.saveRule(ctx, 1, target.ID, 2, sampleRelayRule(scope.ID))
		require.NoError(t, err)
		return 4, 2, "digest", nil
	})
	relayRequest(t, r, "POST", path, body, false, 409)
	latest, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.False(t, latest.Enabled)
	require.EqualValues(t, 3, latest.Revision)
}

func TestRelayBotDirectoryScopedAndReadOnly(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	s, _, target, _, r := relayAdminSetup(t)
	store := NewStore(s.db)
	ctx := t.Context()
	require.NoError(t, store.putConnection(ctx, 1, target.AccountID, "bf_fixture", &ConnectionIdentity{BotUID: "sender"}))
	calls := 0
	h := NewHandler(s.db).WithRelayBots(func(_ context.Context, token, uid, group string) (map[string]string, error) {
		calls++
		require.Equal(t, []string{"bf_fixture", "sender", "group"}, []string{token, uid, group})
		return map[string]string{"sender": "self", "other": "Example"}, nil
	})
	r.GET("/bots", h.RelayBots)
	const path = "/bots?account_id=relay&group_id=group"
	relayRequest(t, r, "GET", path, nil, true, 404)
	relayRequest(t, r, "GET", path+"/child", nil, false, 400)
	require.Zero(t, calls)
	require.JSONEq(t, `{"success":true,"data":[{"bot_uid":"other","name":"Example"}]}`, relayRequest(t, r, "GET", path, nil, false, 200))
	require.Equal(t, 1, calls)
	h.WithRelayBots(func(context.Context, string, string, string) (map[string]string, error) {
		require.NoError(t, store.PutConnection(ctx, 1, target.AccountID, "bf_next"))
		return map[string]string{"other": "Example"}, nil
	})
	require.NotContains(t, relayRequest(t, r, "GET", path, nil, false, 409), "Example")
	relayRequest(t, r, "GET", path, nil, false, 409)
}
