package octointegration

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type revisionFixture struct {
	t        *testing.T
	router   *gin.Engine
	store    *Store
	target   RelayTarget
	rule     RelayRule
	path     string
	audience RelayAudience
}

func revisionSetup(t *testing.T) *revisionFixture {
	t.Helper()
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	relay, _, target, scope, r := relayAdminSetup(t)
	f := &revisionFixture{t: t, router: r, store: NewStore(relay.db), target: target, rule: sampleRelayRule(scope.ID), path: "/targets/" + target.ID, audience: RelayAudience{Digest: "roster-a"}}
	relaySourceFixture(t, f.store, scope)
	require.NoError(t, f.store.putConnection(t.Context(), 1, target.AccountID, "bf_fixture", &ConnectionIdentity{BotUID: "sender"}))
	h := NewHandler(relay.db).WithRelayAudienceProbe(func(context.Context, string, string, string, string) (int, int, RelayAudience, error) {
		return 4, 2, f.audience, nil
	})
	r.Use(func(c *gin.Context) {
		actor := adminCaller(tenant(c))
		req := context.WithValue(c.Request.Context(), types.UserIDContextKey, actor.UserID)
		c.Request = c.Request.WithContext(types.WithCaller(req, actor))
	})
	r.POST("/targets/:target_id/preflight", h.PreflightRelayTarget)
	r.POST("/targets/:target_id/enable", h.EnableRelayTarget)
	r.POST("/targets/:target_id/pause", h.PauseRelayTarget)
	return f
}

func (f *revisionFixture) request(method, action string, body gin.H, status int) gin.H {
	f.t.Helper()
	raw := relayRequest(f.t, f.router, method, f.path+action, body, false, status)
	var result struct {
		Data gin.H `json:"data"`
	}
	require.NoError(f.t, json.Unmarshal([]byte(raw), &result))
	return result.Data
}

func (f *revisionFixture) save(rev int) gin.H {
	f.t.Helper()
	return f.request("PUT", "/rule", gin.H{"revision": rev, "rule": f.rule}, 200)
}

func (f *revisionFixture) preview(rev int) gin.H {
	f.t.Helper()
	return f.request("POST", "/preflight", gin.H{"revision": rev}, 200)
}

func (f *revisionFixture) confirmation(rev int) gin.H {
	f.t.Helper()
	preview := f.preview(rev)
	require.NotEmpty(f.t, preview["confirmation_token"])
	return gin.H{"revision": rev, "confirmation_token": preview["confirmation_token"], "purpose": f.rule.Purpose, "consult_expired": f.rule.ConsultExpired, "audience_policy": f.rule.audience()}
}

func (f *revisionFixture) live(rev int64) RelayTarget {
	f.t.Helper()
	t, err := f.store.Relay(nil).Target(f.t.Context(), 1, f.target.ID)
	require.NoError(f.t, err)
	require.True(f.t, t.Enabled)
	require.Equal(f.t, rev, t.Revision)
	require.NoError(f.t, f.store.CheckRelayAudience(f.t.Context(), t, f.audience))
	return t
}

func TestRelayRevisionCandidateSwitchAndPause(t *testing.T) {
	f := revisionSetup(t)
	ctx := t.Context()
	db := f.store.db
	f.save(1)
	legacy := gin.H{"revision": 2, "confirmation_token": f.preview(2)["confirmation_token"], "confirm_readonly": true, "confirm_audience": true}
	f.request("POST", "/enable", legacy, 200)
	old := f.live(3)
	f.rule.Purpose = "request"
	f.rule.ConsultExpired = true
	f.rule.AudiencePolicy = "strict"
	f.rule.Responsibility = "管理配置"
	draft := f.save(3)
	require.Equal(t, true, draft["pending"])
	require.EqualValues(t, 3, draft["active_revision"])
	require.EqualValues(t, 4, draft["revision"])
	require.Equal(t, old, f.live(3))
	active, err := f.store.Relay(nil).readRule(ctx, 1, old.ID)
	require.NoError(t, err)
	require.Empty(t, active.Rule.Purpose)
	require.False(t, active.Rule.ConsultExpired)
	require.NotEqual(t, f.rule.Responsibility, active.Rule.Responsibility)
	catalog := relayRequest(t, f.router, "GET", "/targets?catalog=1", nil, false, 200)
	require.Contains(t, catalog, active.Rule.Responsibility)
	require.NotContains(t, catalog, f.rule.Responsibility)
	token := f.confirmation(4)
	legacy["revision"], legacy["confirmation_token"] = 4, token["confirmation_token"]
	f.request("POST", "/enable", legacy, 400)
	for key, value := range (gin.H{"purpose": "consult", "consult_expired": false, "audience_policy": "group", "confirm_readonly": true}) {
		was := token[key]
		token[key] = value
		f.request("POST", "/enable", token, 400)
		if was == nil {
			delete(token, key)
		} else {
			token[key] = was
		}
	}
	f.rule.Responsibility = "管理配置与自助服务"
	f.save(4)
	f.request("POST", "/enable", token, 409)
	token = f.confirmation(5)
	require.NoError(t, db.Exec("CREATE TRIGGER reject_switch BEFORE INSERT ON octo_relay_grants BEGIN SELECT RAISE(ABORT,'failure'); END").Error)
	f.request("POST", "/enable", token, 500)
	require.Equal(t, old, f.live(3))
	require.Equal(t, true, f.request("GET", "/rule", nil, 200)["pending"])
	require.NoError(t, db.Exec("DROP TRIGGER reject_switch").Error)
	f.request("POST", "/enable", token, 200)
	f.request("POST", "/enable", token, 409)
	current := f.live(6)
	require.ErrorIs(t, f.store.CheckRelayGrant(ctx, old, f.audience.Digest), ErrRelayDenied)
	history := f.request("GET", "/rule?revision=3", nil, 200)
	require.Equal(t, false, history["enabled"])
	require.EqualValues(t, 3, history["revision"])
	relayRequest(t, f.router, "GET", f.path+"/rule?revision=3", nil, true, 404)
	read, err := f.store.Relay(nil).readRule(ctx, 1, old.ID)
	require.NoError(t, err)
	require.Equal(t, f.rule, *read.Rule)
	f.rule.Responsibility = "后续候选"
	f.save(6)
	pausedToken := f.confirmation(7)
	f.request("POST", "/pause", gin.H{"revision": 7}, 200)
	f.request("POST", "/enable", pausedToken, 409)
	require.ErrorIs(t, f.store.CheckRelayGrant(ctx, current, f.audience.Digest), ErrRelayDenied)
	paused := f.request("GET", "/rule", nil, 200)
	require.EqualValues(t, 8, paused["revision"])
	require.Equal(t, false, paused["enabled"])
	require.NotContains(t, paused, "pending")
	require.Contains(t, paused["rule"], "responsibility")
	// An older application sees only the disabled head, even though all
	// historical grants and editable revisions are retained.
	var grants int64
	require.NoError(t, db.Model(&relayGrant{}).Where("tenant_id=? AND target_id=?", 1, old.ID).Count(&grants).Error)
	require.EqualValues(t, 2, grants)
}

func TestRelayRevisionAudienceProofAndReview(t *testing.T) {
	f := revisionSetup(t)
	ctx := t.Context()
	f.rule.Purpose = "consult"
	f.rule.AudiencePolicy = "group"
	f.save(1)
	require.Equal(t, "strict", f.preview(2)["effective_audience_policy"])
	token := f.confirmation(2)
	f.audience.GroupDigest = "verified-group-policy-v1"
	f.request("POST", "/enable", token, 409)
	require.Equal(t, "group", f.preview(2)["effective_audience_policy"])
	f.request("POST", "/enable", f.confirmation(2), 200)
	first := f.live(3)
	// Only the trusted directory can attest that roster changes remain
	// within the same approved boundary.
	f.audience.Digest = "roster-b"
	require.Equal(t, first, f.live(3))
	f.audience.GroupDigest = "different-visibility"
	require.ErrorIs(t, f.store.CheckRelayAudience(ctx, first, f.audience), ErrRelayRevoked)
	f.audience.GroupDigest = ""
	require.ErrorIs(t, f.store.CheckRelayGrant(ctx, first, f.audience.Digest), ErrRelayRevoked)
	f.request("POST", "/pause", gin.H{"revision": 3}, 200)
	f.request("POST", "/enable", f.confirmation(4), 200)
	second := f.live(5)
	active, err := f.store.Relay(nil).readRule(ctx, 1, second.ID)
	require.NoError(t, err)
	require.Equal(t, "strict", active.Rule.AudiencePolicy)
	require.ErrorIs(t, f.store.CheckRelayGrant(ctx, second, "roster-c"), ErrRelayRevoked)
}

func TestRelayRevisionRollbackAndReconcile(t *testing.T) {
	f := revisionSetup(t)
	ctx := t.Context()
	db := f.store.db
	f.save(1)
	f.request("POST", "/enable", f.confirmation(2), 200)
	first := f.live(3)
	f.rule.Purpose = "consult"
	f.save(3)
	token := f.confirmation(4)
	// A platform write could begin after preflight. No new activation can
	// steal this original receipt, even if the former worker timed out.
	require.NoError(t, db.Exec("INSERT INTO octo_relay_claims(tenant_id,kind,request_key,target_id,revision,child) VALUES(1,'answer','original',?,3,'')", first.ID).Error)
	f.request("POST", "/enable", token, 409)
	require.Equal(t, "pending_delivery", f.preview(4)["blocked_reason"])
	require.Equal(t, first, f.live(3))
	require.NoError(t, db.Exec("UPDATE octo_relay_claims SET receipt='900' WHERE tenant_id=1 AND kind='answer' AND request_key='original' AND receipt=''").Error)
	f.request("POST", "/enable", f.confirmation(4), 200)
	current := f.live(5)
	f.rule.Purpose = ""
	f.save(5)
	f.rule.Responsibility = "核验后备用"
	f.save(6)
	token = f.confirmation(7)
	// A rollback only understands the old target schema. It pauses the
	// original head without touching candidate rows or prior receipts.
	require.NoError(t, db.Exec("UPDATE octo_relay_targets SET enabled=false,revision=revision+1 WHERE tenant_id=1 AND id=? AND revision=5", first.ID).Error)
	f.request("POST", "/enable", token, 409)
	require.ErrorIs(t, f.store.CheckRelayGrant(ctx, current, f.audience.Digest), ErrRelayDenied)
	require.EqualValues(t, 8, f.save(6)["revision"])
	f.request("POST", "/enable", f.confirmation(8), 200)
	f.live(9)
	var receipt string
	require.NoError(t, db.Raw("SELECT receipt FROM octo_relay_claims WHERE tenant_id=1 AND kind='answer' AND request_key='original'").Scan(&receipt).Error)
	require.Equal(t, "900", receipt)
}

func TestRelayUpgradePreservesTenantScopedReferences(t *testing.T) {
	// The CI PostgreSQL job and the normal SQLite job use their own real
	// migration scripts on a disposable schema with pre-upgrade data.
	store := managementStore(t)
	db := store.db
	driver := "sqlite"
	files := []string{"000084_octo_relay", "000085_octo_relay_rule", "000087_octo_relay_runtime", "000088_octo_expert_policies", "000095_octo_relay_target_revisions"}
	if db.Name() == "postgres" {
		driver = "versioned"
		files = []string{"000168_octo_relay", "000169_octo_relay_rule", "000171_octo_relay_runtime", "000172_octo_expert_policies", "000179_octo_relay_target_revisions"}
	}
	migrate := func(name string) {
		raw, err := os.ReadFile("../../migrations/" + driver + "/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(raw)).Error)
	}
	for _, name := range files[:4] {
		migrate(name)
	}
	for _, tenant := range []uint64{1, 2} {
		require.NoError(t, db.Exec("INSERT INTO octo_connections (tenant_id,account_id,token,verified_identity,updated_at) VALUES (?,?,?,?,?)", tenant, "account", "unused", `{"bot_uid":"sender"}`, time.Now().UTC()).Error)
		legacy := sampleRelayRule("origin")
		if tenant == 2 {
			legacy.Responsibility = "其他租户职责"
		}
		raw, err := json.Marshal(legacy)
		require.NoError(t, err)
		require.NoError(t, db.Exec("INSERT INTO octo_relay_targets (tenant_id,id,account_id,group_id,bot_uid,connection_revision,enabled,revision,rule_json) VALUES (?,'same','account','dedicated','expert','old',false,7,?)", tenant, string(raw)).Error)
		require.NoError(t, db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (?,'agent','owner','disabled','[]','inherit',4)", tenant).Error)
	}
	migrate(files[4])
	for _, tenant := range []uint64{1, 2} {
		view, err := store.Relay(nil).readRule(t.Context(), tenant, "same")
		require.NoError(t, err)
		require.False(t, view.Enabled)
		require.EqualValues(t, 7, view.Revision)
		require.Equal(t, tenant == 2, view.Rule.Responsibility == "其他租户职责")
		var policy ExpertPolicy
		require.NoError(t, db.Where("tenant_id=? AND kind='agent' AND owner_id='owner'", tenant).Take(&policy).Error)
		require.Nil(t, policy.ExternalRevision)
		require.Equal(t, "disabled", policy.Mode)
		require.EqualValues(t, 4, policy.Revision)
		raw, err := json.Marshal(view.Rule)
		require.NoError(t, err)
		row := relayRevision{TenantID: tenant, TargetID: "same", Revision: 8, BaseRevision: 7, State: "candidate", RuleJSON: string(raw)}
		require.NoError(t, db.Create(&row).Error)
		row.Revision++
		require.Error(t, db.Create(&row).Error)
	}
}

func TestRelayRevisionDepartmentViewsRemainIndependent(t *testing.T) {
	store, router, draft := newInternalExpertFixture(t)
	ctx := t.Context()
	first := publishInternalExpertFixture(t, router, draft)
	// One stable registration supports distinct discover-only and invoke
	// views. The compatibility endpoint must not duplicate the agent.
	internalExpertRequest(t, router, "admin", "POST", "/experts", gin.H{"draft": draft}, 409)
	member := types.Caller{TenantID: 1, UserID: "member", Role: types.TenantRoleViewer}
	peer := types.Caller{TenantID: 1, UserID: "reader", Role: types.TenantRoleViewer}
	allowed := func(who types.Caller, id string, revision int64) bool {
		_, err := store.ResolveInternalExpert(ctx, who, id, revision)
		return err == nil
	}
	require.True(t, allowed(member, first.ID, first.Revision))
	require.Contains(t, string(internalExpertRequest(t, router, "reader", "GET", "/experts", nil, 200)), first.ID)
	require.False(t, allowed(peer, first.ID, first.Revision))
	require.False(t, allowed(adminCaller(2), first.ID, first.Revision))
	var source types.CustomAgent
	require.NoError(t, store.db.Where("tenant_id=1 AND id=?", draft.AgentID).Take(&source).Error)
	tag := "dept"
	source.Config.DepartmentTag = &tag
	require.NoError(t, store.db.Model(&source).UpdateColumn("config", source.Config).Error)
	require.False(t, allowed(peer, first.ID, first.Revision))
	// Neither reverting a display label nor reading a prior published
	// revision can undo a domain administrator's explicit pause.
	source.Config.DepartmentTag = nil
	require.NoError(t, store.db.Model(&source).UpdateColumn("config", source.Config).Error)
	internalExpertRequest(t, router, "admin", "POST", "/experts/"+first.ID+"/pause", gin.H{"revision": first.Revision}, 200)
	require.False(t, allowed(member, first.ID, first.Revision))
	require.False(t, allowed(peer, first.ID, first.Revision))
	var count int64
	require.NoError(t, store.db.Model(&internalExpertRecord{}).Where("tenant_id=1 AND agent_id=?", draft.AgentID).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestRelayRegistrationRetryNeverRepoints(t *testing.T) {
	s, _, target, scope, router := relayAdminSetup(t)
	body := gin.H{"account_id": target.AccountID, "group_id": target.GroupID, "bot_uid": target.BotUID}
	require.Contains(t, relayRequest(t, router, "POST", "/targets", body, false, 201), target.ID)
	_, err := s.saveRule(t.Context(), 1, target.ID, 1, sampleRelayRule(scope.ID))
	require.NoError(t, err)
	relayRequest(t, router, "POST", "/targets", body, false, 409)
	body["bot_uid"] = "replacement"
	require.NotContains(t, relayRequest(t, router, "POST", "/targets", body, false, 201), target.ID)
	original, err := s.Target(t.Context(), 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, target.BotUID, original.BotUID)
	require.False(t, original.Enabled)
}

func TestRelayOldClientCannotReopenLegacyOff(t *testing.T) {
	store, r, scope, first, _ := setupExpertPolicy(t)
	config := types.CustomAgentConfig{Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeOff}}
	require.NoError(t, store.db.Model(&types.CustomAgent{}).Where("tenant_id=1 AND id='custom'").UpdateColumn("config", config).Error)
	// Internal CollaborationModeOff keeps authorized external consultation active by default.
	allowed, strategy, err := store.ExpertRestrictions(t.Context(), 1, "custom", scope)
	require.NoError(t, err)
	require.True(t, allowed(first))
	require.Equal(t, "inherit", strategy)

	const path = "/policies/agent/custom"
	// Explicit disable blocks consultation, and contradicting external_enabled=true is rejected.
	relayRequest(t, r, "PUT", path, gin.H{"revision": 0, "mode": "disabled", "strategy": "inherit", "target_ids": []string{}, "external_enabled": true}, false, 400)
	relayRequest(t, r, "PUT", path, gin.H{"revision": 0, "mode": "disabled", "strategy": "inherit", "target_ids": []string{}}, false, 200)
	allowed, strategy, err = store.ExpertRestrictions(t.Context(), 1, "custom", scope)
	require.NoError(t, err)
	require.False(t, allowed(first))
	require.Equal(t, "local_only", strategy)

	// Explicit enable restores consultation cleanly.
	relayRequest(t, r, "PUT", path, gin.H{"revision": 1, "mode": "inherit", "strategy": "auto", "target_ids": []string{}, "external_enabled": true}, false, 200)
	allowed, strategy, err = store.ExpertRestrictions(t.Context(), 1, "custom", scope)
	require.NoError(t, err)
	require.True(t, allowed(first))
	require.Equal(t, "auto", strategy)
}

func TestRelayPurposeOptionalForCurrentClients(t *testing.T) {
	for _, legacy := range []string{"", RelayConsult, RelayRequest} {
		t.Run(legacy, func(t *testing.T) {
			f := revisionSetup(t)
			f.rule.Purpose = legacy
			f.rule.AudiencePolicy = "strict"
			f.rule.ConsultExpired = true
			f.save(1)
			token := f.confirmation(2)
			delete(token, "purpose")
			f.request("POST", "/enable", token, 200)
			_ = f.live(3)
		})
	}
}

func TestRelayCancelledAnswerKeepsFence(t *testing.T) {
	f := revisionSetup(t)
	db := f.store.db
	f.save(1)
	f.request("POST", "/enable", f.confirmation(2), 200)
	first := f.live(3)
	o := RelayOrigin{ChannelID: "channel", ScopeID: "scope", UserID: "user", SessionID: "session", Generation: 1}
	key := relayDigest(singleRelayKey("answer", 1, o, "original"))
	require.NoError(t, db.Create(&relayThread{TenantID: 1, ID: "thread", TargetID: first.ID, TargetRevision: 3, RelayOrigin: o, GroupID: "group", SubareaID: "area"}).Error)
	require.NoError(t, db.Create(&RelayTurn{TenantID: 1, ID: "turn", ThreadID: "thread", RequestKey: "turn-key", OriginalID: "original", State: "cancelled", Deadline: time.Now().Unix() + 3600}).Error)
	require.NoError(t, db.Exec("INSERT INTO octo_relay_claims(tenant_id,kind,request_key,target_id,revision,child) VALUES(1,'answer',?,?,3,'')", key, first.ID).Error)
	f.request("POST", "/pause", gin.H{"revision": 3}, 200)
	require.Equal(t, "pending_delivery", f.preview(4)["blocked_reason"])
	require.NoError(t, db.Exec("UPDATE octo_relay_turns SET deadline=1,original_id='other'").Error)
	require.Equal(t, "pending_delivery", f.preview(4)["blocked_reason"])
	require.NoError(t, db.Exec("UPDATE octo_relay_turns SET original_id='original'").Error)
	f.request("POST", "/enable", f.confirmation(4), 200)
	f.live(5)
	var count int64
	require.NoError(t, db.Table("octo_relay_claims").Where("tenant_id=1 AND kind='answer' AND request_key=? AND target_id=? AND revision=3 AND receipt=''", key, first.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)
}
