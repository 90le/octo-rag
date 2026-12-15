package octointegration

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func relaySourceFixture(t *testing.T, s *Store, scope *Scope) {
	t.Helper()
	db := s.db
	require.NoError(t, db.Exec("CREATE TABLE im_channels (id TEXT, agent_id TEXT, platform TEXT, enabled BOOLEAN, tenant_id INTEGER, credentials TEXT, deleted_at TIMESTAMP)").Error)
	require.NoError(t, s.putConnection(t.Context(), 1, scope.AccountID, "bf_source", &ConnectionIdentity{BotUID: "src_bot"}))
	require.NoError(t, db.Model(scope).Updates(map[string]any{"sync_status": "verified", "verified_at": time.Now()}).Error)
	account, err := utils.EncryptAESGCM(scope.AccountID, utils.GetAESKey())
	require.NoError(t, err)
	bot, err := utils.EncryptAESGCM("src_bot", utils.GetAESKey())
	require.NoError(t, err)
	raw, err := json.Marshal(map[string]string{"account_id": account, "bot_uid": bot})
	require.NoError(t, err)
	require.NoError(t, db.Exec("INSERT INTO im_channels VALUES ('channel','agent','octo',true,1,?,NULL)", string(raw)).Error)
}

func TestRelayActivationFences(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	s, _, target, scope, r := relayAdminSetup(t)
	ctx := t.Context()
	db := s.db
	store := NewStore(db)
	relaySourceFixture(t, store, scope)
	migration, err := os.ReadFile("../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)
	require.NoError(t, store.putConnection(ctx, 1, target.AccountID, "bf_fixture", &ConnectionIdentity{BotUID: "sender"}))
	rule := sampleRelayRule(scope.ID)
	rule.BusinessContext = "广告监测"
	_, err = s.saveRule(ctx, 1, target.ID, 1, rule)
	require.NoError(t, err)
	actor, role, digest := "actor", types.TenantRoleAdmin, "private-digest"
	credential := "bf_fixture"
	calls := 0
	h := NewHandler(db).WithRelayProbe(func(_ context.Context, token, uid, group, bot string) (int, int, string, error) {
		calls++
		require.Equal(t, []string{credential, "sender", target.GroupID, target.BotUID}, []string{token, uid, group, bot})
		return 4, 2, digest, nil
	})
	r.Use(func(c *gin.Context) {
		req := context.WithValue(c.Request.Context(), types.UserIDContextKey, actor)
		req = types.WithCaller(req, types.Caller{TenantID: tenant(c), UserID: actor, Role: role})
		c.Request = c.Request.WithContext(req)
	})
	r.GET("/targets/:target_id/history", h.RelayRule)
	r.POST("/targets/:target_id/preflight", h.PreflightRelayTarget)
	r.POST("/targets/:target_id/enable", h.EnableRelayTarget)
	r.POST("/targets/:target_id/pause", h.PauseRelayTarget)
	path := "/targets/" + target.ID
	preflight := func(rev int) gin.H {
		response := relayRequest(t, r, "POST", path+"/preflight", gin.H{"revision": rev}, false, 200)
		require.NotContains(t, response, "private-digest")
		require.NotContains(t, response, "bf_fixture")
		var result struct {
			Data gin.H `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(response), &result))
		return result.Data
	}
	before := preflight(2)
	require.Contains(t, before, "confirmation_token")
	require.Len(t, before["affected_scopes"], 1)
	require.Greater(t, before["expires_at"], float64(time.Now().Unix()))
	token := before["confirmation_token"].(string)
	body := gin.H{"revision": 2, "confirmation_token": token, "confirm_readonly": true, "confirm_audience": true}
	enable := func(status int) string {
		return relayRequest(t, r, "POST", path+"/enable", body, false, status)
	}
	role = types.TenantRoleViewer
	enable(403)
	role = types.TenantRoleAdmin
	body["confirm_readonly"] = false
	enable(400)
	body["confirm_readonly"] = true
	body["confirm_audience"] = false
	enable(400)
	body["confirm_audience"] = true
	enable(400)
	body["confirm_context"] = true
	body["obo"] = "other"
	enable(400)
	delete(body, "obo")
	body["confirmation_token"] = relayConfirmation(actor, digest, 2, time.Now().Unix()-1)
	enable(409)
	require.Equal(t, 1, calls)
	body["confirmation_token"] = token
	relayRequest(t, r, "POST", path+"/enable", body, true, 404)
	actor = "other"
	enable(409)
	actor = "actor"
	digest = "new-audience"
	enable(409)
	digest = "private-digest"
	require.NoError(t, db.Exec("UPDATE im_channels SET agent_id='changed'").Error)
	enable(409)
	require.NoError(t, db.Exec("UPDATE im_channels SET agent_id='agent', enabled=false").Error)
	blocked := preflight(2)
	require.Equal(t, "source_unavailable", blocked["blocked_reason"])
	require.NotContains(t, blocked, "confirmation_token")
	enable(409)
	require.NoError(t, db.Exec("UPDATE im_channels SET enabled=true").Error)
	credential = "bf_rotated"
	require.NoError(t, store.putConnection(ctx, 1, target.AccountID, credential, &ConnectionIdentity{BotUID: "sender"}))
	enable(409)
	body["confirmation_token"] = preflight(2)["confirmation_token"]
	require.NoError(t, db.Model(scope).UpdateColumn("display_name", "updated").Error)
	enable(409)
	before = preflight(2)
	body["confirmation_token"] = before["confirmation_token"]
	// A failed grant insert cannot leave an enabled target or success audit.
	require.NoError(t, db.Exec("CREATE TRIGGER reject_grant BEFORE INSERT ON octo_relay_grants BEGIN SELECT RAISE(ABORT, 'simulated storage failure'); END").Error)
	enable(500)
	stillDisabled, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.False(t, stillDisabled.Enabled)
	require.EqualValues(t, 2, stillDisabled.Revision)
	require.NoError(t, db.Exec("DROP TRIGGER reject_grant").Error)
	require.JSONEq(t, `{"success":true,"data":{"enabled":true,"revision":3}}`, enable(200))
	enable(409)
	require.NotContains(t, preflight(3), "confirmation_token")
	current, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.NoError(t, store.CheckRelayGrant(ctx, current, digest))
	require.ErrorIs(t, store.CheckRelayGrant(ctx, current, "new-audience"), ErrRelayRevoked)
	require.NoError(t, db.Exec("UPDATE im_channels SET agent_id='other'").Error)
	require.ErrorIs(t, store.CheckRelayGrant(ctx, current, digest), ErrRelayRevoked)
	require.NoError(t, db.Exec("UPDATE im_channels SET agent_id='agent'").Error)
	require.NoError(t, db.Exec("INSERT INTO im_channels SELECT 'duplicate',agent_id,platform,enabled,tenant_id,credentials,deleted_at FROM im_channels").Error)
	require.ErrorIs(t, store.CheckRelayGrant(ctx, current, digest), ErrRelayRevoked)
	require.NoError(t, db.Exec("DELETE FROM im_channels WHERE id='duplicate'").Error)
	relayRequest(t, r, "POST", path+"/pause", gin.H{"revision": 3}, false, 200)
	require.ErrorIs(t, store.CheckRelayGrant(ctx, current, digest), ErrRelayDenied)
	body["revision"] = 4
	enable(409)
	body["confirmation_token"] = preflight(4)["confirmation_token"]
	body["enable"] = true
	enable(400)
	delete(body, "confirm_context")
	delete(body, "confirm_readonly")
	delete(body, "confirm_audience")
	body["enable"] = false
	enable(400)
	body["enable"] = true
	role = types.TenantRoleViewer
	enable(403)
	role = types.TenantRoleAdmin
	enable(200)
	current, err = s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.NoError(t, store.CheckRelayGrant(ctx, current, digest))
	previous := current
	require.NoError(t, store.putConnection(ctx, 1, target.AccountID, "bf_new", &ConnectionIdentity{BotUID: "sender"}))
	credential = "bf_new"
	require.ErrorIs(t, store.CheckRelayGrant(ctx, current, digest), ErrRelayRevoked)
	nextRule := sampleRelayRule(scope.ID)
	nextRule.Strategy = "local_only"
	_, err = s.saveRule(ctx, 1, target.ID, current.Revision, nextRule)
	require.NoError(t, err)
	require.ErrorIs(t, store.CheckRelayGrant(ctx, previous, digest), ErrRelayDenied)
	local := preflight(6)
	require.Equal(t, "local_only", local["blocked_reason"])
	require.NotContains(t, local, "confirmation_token")
	var events []types.AuditLog
	require.NoError(t, db.Where("scope_type=? AND scope_id=? AND action IN ?", "octo_relay", target.ID, []string{"octo.relay.enabled", "octo.relay.paused"}).Find(&events).Error)
	require.Len(t, events, 3)
	for _, event := range events {
		require.Equal(t, "actor", event.ActorUserID)
		require.False(t, strings.Contains(string(event.Details), "private-digest"))
		require.NotContains(t, string(event.Details), token)
	}
	// Replace an active rule without invalidating the live grant on a failed preview or write.
	_, err = s.saveRule(ctx, 1, target.ID, 6, rule)
	require.NoError(t, err)
	body["revision"] = 7
	body["confirmation_token"] = preflight(7)["confirmation_token"]
	enable(200)
	live, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	candidate := rule
	candidate.Name = "Updated"
	proposed := gin.H{"revision": 8, "candidate_rule": candidate}
	var proposal struct {
		Data gin.H `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(relayRequest(t, r, "POST", path+"/preflight", proposed, false, 200)), &proposal))
	require.Equal(t, true, proposal.Data["enabled"])
	require.NotEmpty(t, proposal.Data["confirmation_token"])
	require.NoError(t, store.CheckRelayGrant(ctx, live, digest))
	body["confirmation_token"] = proposal.Data["confirmation_token"]
	body["revision"] = 8
	body["candidate_rule"] = rule
	enable(409)
	body["candidate_rule"] = candidate
	body["confirm_context"] = false
	enable(400)
	delete(body, "confirm_context")
	require.NoError(t, db.Exec("CREATE TRIGGER fail_replace BEFORE INSERT ON octo_relay_grants BEGIN SELECT RAISE(ABORT, 'simulated failure'); END").Error)
	enable(500)
	require.NoError(t, store.CheckRelayGrant(ctx, live, digest))
	require.NoError(t, db.Exec("DROP TRIGGER fail_replace").Error)
	enable(200)
	enable(409)
	require.ErrorIs(t, store.CheckRelayGrant(ctx, live, digest), ErrRelayDenied)
	now, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.EqualValues(t, 9, now.Revision)
	require.NoError(t, store.CheckRelayGrant(ctx, now, digest))
	updated, err := s.readRule(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, candidate.Name, updated.Rule.Name)
	historyPath := path + "/history?history_revision=8"
	role = types.TenantRoleViewer
	relayRequest(t, r, "GET", historyPath, nil, false, 403)
	role = types.TenantRoleAdmin
	relayRequest(t, r, "GET", historyPath, nil, true, 404)
	relayRequest(t, r, "GET", path+"/history?history_revision=9", nil, false, 400)
	getHistory := func() relayRuleView {
		out := relayRequest(t, r, "GET", historyPath, nil, false, 200)
		require.NotContains(t, out, "enc:v1:")
		require.NotContains(t, out, "_approved_history")
		var reply struct {
			Data relayRuleView `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &reply))
		return reply.Data
	}
	prior := getHistory()
	require.Equal(t, []int64{8, 5, 3}, prior.HistoryRevisions)
	require.Equal(t, rule.Name, prior.HistoricalRule.Name)
	require.Equal(t, "Updated", prior.Rule.Name)
	require.EqualValues(t, 9, prior.Revision)
	candidate.ExpiresOn = "2020-01-01"
	relayRequest(t, r, "POST", path+"/preflight", gin.H{"revision": 9, "candidate_rule": candidate}, false, 400)
	require.NoError(t, store.CheckRelayGrant(ctx, now, digest))
	relayRequest(t, r, "POST", path+"/pause", gin.H{"revision": 9}, false, 200)
	candidate.ExpiresOn = ""
	candidate.Roles = []string{"admin"}
	candidate.Strategy = "local_only"
	_, err = s.saveRule(ctx, 1, target.ID, 10, candidate)
	require.NoError(t, err)
	paused := getHistory()
	require.False(t, paused.Enabled)
	require.Equal(t, []string{"admin"}, paused.HistoricalRule.Roles)
	require.Equal(t, "local_only", paused.HistoricalRule.Strategy)
	var storage relayRuleRow
	require.NoError(t, db.Model(&RelayTarget{}).Select("*").Where("tenant_id=? AND id=?", 1, target.ID).Take(&storage).Error)
	var snapshot storedRelayRule
	require.NoError(t, json.Unmarshal([]byte(*storage.RuleJSON), &snapshot))
	snapshot.History[8] = snapshot.History[5]
	wrong, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.NoError(t, db.Model(&RelayTarget{}).Where("tenant_id=? AND id=?", 1, target.ID).UpdateColumn("rule_json", string(wrong)).Error)
	relayRequest(t, r, "GET", historyPath, nil, false, 400)
}
