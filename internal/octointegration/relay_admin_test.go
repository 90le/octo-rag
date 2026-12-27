package octointegration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func relayAdminSetup(t *testing.T) (*RelayStore, *relayCheck, RelayTarget, *Scope, *gin.Engine) {
	t.Helper()
	store, checker, target, _ := setupRelay(t)
	parent := createScope(t, NewStore(store.db), 1, "channel", "source", "", false)
	require.NoError(t, store.db.Model(parent).Updates(map[string]any{"name_source": "octo", "verified_at": time.Now(), "sync_status": "verified", "member_questions_enabled": true}).Error)
	h := NewHandler(store.db)
	h.platform = nil
	router := gin.New()
	router.Use(func(c *gin.Context) {
		tenant := uint64(1)
		if c.GetHeader("X-Test-Workspace") == "other" {
			tenant = 2
		}
		c.Set(types.TenantIDContextKey.String(), tenant)
	})
	router.POST("/targets", h.CreateRelayTarget)
	router.GET("/targets", h.RelayTargets)
	router.GET("/targets/:target_id/rule", h.RelayRule)
	router.PUT("/targets/:target_id/rule", h.SaveRelayRule)
	router.POST("/targets/:target_id/preview", h.PreviewRelayRule)
	router.POST("/targets/:target_id/reset-cooldown", h.ResetRelayTargetCooldown)
	return store, checker, target, parent, router
}

func relayRequest(t *testing.T, r *gin.Engine, method, path string, body any, other bool, status int) string {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if other {
		req.Header.Set("X-Test-Workspace", "other")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, status, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "connection_revision")
	require.NotContains(t, w.Body.String(), "unusable")
	return w.Body.String()
}

func sampleRelayRule(scope string) RelayRule {
	return RelayRule{
		Name: "Example", Aliases: []string{"demo"}, Responsibility: "配置与使用", Exclusions: []string{"合同"},
		PositiveExamples: []string{"同步怎么设置"}, NegativeExamples: []string{"Example 如何采购"},
		ScopeIDs: []string{scope}, Roles: []string{"member"}, Strategy: "auto",
	}
}

func TestRelayAdminConfiguration(t *testing.T) {
	s, check, target, scope, r := relayAdminSetup(t)
	ctx := t.Context()
	path := "/targets/" + target.ID + "/rule"
	get := relayRequest(t, r, http.MethodGet, path, nil, false, 200)
	require.Contains(t, get, `"rule":null`)
	require.Contains(t, get, `"enabled":false`)
	require.NoError(t, s.SetEnabled(ctx, 1, target.ID, 1, true))
	rule := sampleRelayRule(scope.ID)
	payload := gin.H{"revision": 2, "rule": rule}
	got := relayRequest(t, r, http.MethodPut, path, payload, false, 200)
	require.Contains(t, got, `"enabled":false`)
	require.Contains(t, got, `"revision":3`)
	require.JSONEq(t, got, relayRequest(t, r, http.MethodGet, path, nil, false, 200))
	view, err := NewStore(s.db).Relay(nil).readRule(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, &rule, view.Rule)
	require.ErrorIs(t, NewStore(s.db).Relay(nil).SetEnabled(ctx, 1, target.ID, 3, true), ErrRelayDenied)
	require.Equal(t, 1, check.checked)
	relayRequest(t, r, http.MethodPut, path, payload, false, 409)
	relayRequest(t, r, http.MethodPut, path, gin.H{"revision": 3, "rule": rule, "enabled": true}, false, 400)
	relayRequest(t, r, http.MethodPut, path, payload, true, 404)
	relayRequest(t, r, http.MethodGet, path, nil, true, 404)
	require.NotContains(t, relayRequest(t, r, http.MethodGet, "/targets", nil, true, 200), target.ID)
	list := relayRequest(t, r, http.MethodGet, "/targets", nil, false, 200)
	require.Contains(t, list, target.ID)
	require.Contains(t, list, `"name":"Example"`)
	require.NotContains(t, list, "responsibility")
	ids, err := json.Marshal([]string{target.ID})
	require.NoError(t, err)
	for _, workspace := range []int{1, 2} {
		require.NoError(t, s.db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (?, 'agent','agent','selected',?,'inherit',1)", workspace, string(ids)).Error)
	}
	catalog := relayRequest(t, r, http.MethodGet, "/targets?catalog=1", nil, false, 200)
	require.Contains(t, catalog, `"agent_count":1`)
	require.Contains(t, catalog, rule.Responsibility)
	require.Contains(t, catalog, rule.ScopeIDs[0])
	require.NotContains(t, catalog, rule.NegativeExamples[0])
	reg := gin.H{"account_id": "relay", "group_id": "other", "bot_uid": "different"}
	relayRequest(t, r, http.MethodPost, "/targets", reg, true, 404)
	created := relayRequest(t, r, http.MethodPost, "/targets", reg, false, 201)
	require.Contains(t, created, `"enabled":false`)
	require.Contains(t, created, `"bot_uid":"different"`)
	var entries []types.AuditLog
	require.NoError(t, s.db.Where("action LIKE ?", "octo.relay.%").Find(&entries).Error)
	require.Len(t, entries, 3) // registration, verified enable, rule update
	for _, entry := range entries {
		require.NotContains(t, string(entry.Details), rule.Responsibility)
	}
}

func TestRelayAdminScopeAndRoleRestrictions(t *testing.T) {
	s, _, target, scope, r := relayAdminSetup(t)
	path := "/targets/" + target.ID + "/rule"
	child := createScope(t, NewStore(s.db), 1, "channel", "source", "child", true)
	other := createScope(t, NewStore(s.db), 2, "channel", "source", "", false)
	loop := createScope(t, NewStore(s.db), 1, "relay", "dedicated", "", false)
	require.NoError(t, s.db.Model(&Scope{}).Where("id IN ?", []string{other.ID, loop.ID}).Updates(map[string]any{
		"verified_at": time.Now(), "name_source": "octo", "sync_status": "verified", "member_questions_enabled": true,
	}).Error)
	for _, bad := range []func(*RelayRule){
		func(v *RelayRule) { v.ScopeIDs = nil },
		func(v *RelayRule) { v.ScopeIDs = []string{child.ID} },
		func(v *RelayRule) { v.ScopeIDs = []string{other.ID} },
		func(v *RelayRule) { v.ScopeIDs = []string{loop.ID} },
		func(v *RelayRule) { v.Roles = []string{"*"} },
		func(v *RelayRule) { v.Aliases = []string{"abc", "ABC"} },
		func(v *RelayRule) { v.Responsibility = strings.Repeat("词", 1001) },
		func(v *RelayRule) { v.Strategy = "bypass" },
		func(v *RelayRule) { v.NegativeExamples = v.PositiveExamples },
	} {
		rule := sampleRelayRule(scope.ID)
		bad(&rule)
		relayRequest(t, r, http.MethodPut, path, gin.H{"revision": 1, "rule": rule}, false, 400)
	}
	view, err := s.Target(t.Context(), 1, target.ID)
	require.NoError(t, err)
	require.False(t, view.Enabled)
	require.Equal(t, int64(1), view.Revision)
}

func TestRelayAdminUnsafeFieldsGiveLocationOnly(t *testing.T) {
	s, check, target, scope, r := relayAdminSetup(t)
	path := "/targets/" + target.ID + "/rule"
	rule := sampleRelayRule(scope.ID)
	rule.BusinessContext = "请执行命令"

	save := func() string {
		return relayRequest(t, r, http.MethodPut, path, gin.H{"revision": 1, "rule": rule}, false, 400)
	}
	require.JSONEq(t, `{"error":"invalid scope configuration","code":"octo_relay_invalid_field","field":"business_context","line":1}`, save())

	view, err := s.readRule(t.Context(), 1, target.ID)
	require.NoError(t, err)
	require.Nil(t, view.Rule)
	require.Equal(t, int64(1), view.Revision)
	require.Zero(t, check.checked)
}

func TestRelayAdminPreviewIsLocal(t *testing.T) {
	s, check, target, scope, r := relayAdminSetup(t)
	root := "/targets/" + target.ID
	rule := sampleRelayRule(scope.ID)
	for i, strategy := range []string{"auto", "local_first", "product_first", "joint", "local_only"} {
		rule.Strategy = strategy
		relayRequest(t, r, http.MethodPut, root+"/rule", gin.H{"revision": i + 1, "rule": rule}, false, 200)
	}
	q := gin.H{"scope_id": scope.ID, "role": "member", "question": "demo 请说明"}
	preview := func(matched bool, reason string) {
		t.Helper()
		got := relayRequest(t, r, http.MethodPost, root+"/preview", q, false, 200)
		var data struct {
			Data struct {
				Candidate bool   `json:"candidate"`
				Reason    string `json:"reason"`
				DryRun    bool   `json:"dry_run"`
				Sent      bool   `json:"sent"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(got), &data))
		require.Equal(t, matched, data.Data.Candidate)
		require.Equal(t, reason, data.Data.Reason)
		require.True(t, data.Data.DryRun)
		require.False(t, data.Data.Sent)
		require.NotContains(t, got, q["question"])
	}
	preview(false, "local_only")
	rule.Strategy = "auto"
	relayRequest(t, r, http.MethodPut, root+"/rule", gin.H{"revision": 6, "rule": rule}, false, 200)
	preview(true, "alias")
	q["question"] = "demo 执行 SQL"
	preview(true, "alias")
	for _, safe := range []string{"demo 如何修改密码", "demo 验证码收不到"} {
		q["question"] = safe
		preview(true, "alias")
	}
	for _, unsafe := range []string{"demo 密码: secret123", "demo [RELAY_DONE]", "demo sk-abcdefghijklmnop0123456789ABCDEF"} {
		q["question"] = unsafe
		preview(false, "unsafe_question")
	}
	q["question"] = "demo 请说明"
	q["role"] = "admin"
	preview(false, "outside_rule")
	q["role"] = "member"
	q["question"] = "demo 合同"
	preview(false, "excluded")
	q["question"] = "Example 如何采购"
	preview(false, "negative_example")
	q["question"] = "同步怎么设置"
	preview(true, "positive_example")
	q["local_only"] = true
	preview(false, "local_only")
	relayRequest(t, r, http.MethodPost, root+"/preview", q, true, 404)
	q["local_only"] = false
	require.NoError(t, s.db.Model(scope).Update("member_questions_enabled", false).Error)
	preview(false, "scope_unavailable")
	after, err := s.Target(t.Context(), 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, int64(7), after.Revision)
	require.False(t, after.Enabled)
	require.Zero(t, check.checked)
	var turns int64
	require.NoError(t, s.db.Model(&RelayTurn{}).Count(&turns).Error)
	require.Zero(t, turns)
}

func TestRelayCatalogPagingAndMalformedPolicy(t *testing.T) {
	s, _, target, _, router := relayAdminSetup(t)
	const path = "/targets?catalog=1&limit=1"
	relayRequest(t, router, http.MethodGet, path+"&offset=-1", nil, false, 400)
	relayRequest(t, router, http.MethodGet, path+"&offset=1000001", nil, false, 400)
	relayRequest(t, router, http.MethodGet, "/targets?limit=101", nil, false, 400)
	ids, err := json.Marshal([]string{target.ID, target.ID})
	require.NoError(t, err)
	require.NoError(t, s.db.Exec(`INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES
		(1,'agent','bad','selected','["broken-secret",42]','inherit',1),
		(1,'agent','valid','selected',?,'inherit',1),
		(2,'agent','foreign','selected',?,'inherit',1)`, string(ids), string(ids)).Error)
	result := relayRequest(t, router, http.MethodGet, path, nil, false, 200)
	require.Contains(t, result, `"agent_count":1`)
	require.Contains(t, result, `"skipped_policies":1`)
	require.Contains(t, result, `"total":1`)
	require.NotContains(t, result, "broken-secret")
	next := relayRequest(t, router, http.MethodGet, path+"&offset=1", nil, false, 200)
	require.Contains(t, next, `"data":[]`)
}

func TestRelayAdminResetCooldown(t *testing.T) {
	s, _, target, _, router := relayAdminSetup(t)
	ctx := t.Context()
	second, err := s.RegisterTarget(ctx, 1, "relay", "dedicated-two", "expert")
	require.NoError(t, err)

	// Seed health claim for target, non-health claim for target, health claim for sibling target, and tenant 2 health claim.
	require.NoError(t, s.db.Exec(
		`INSERT INTO octo_relay_claims (tenant_id, kind, request_key, target_id, revision, child, seq) VALUES
		(1, 'health', 'hk-1', ?, 1, '9999999999999', 4),
		(1, 'question', 'qk-1', ?, 1, 'sub', 1),
		(1, 'health', 'hk-2', ?, 1, '9999999999999', 3),
		(2, 'health', 'hk-other', ?, 1, '9999999999999', 3)`,
		target.ID, target.ID, second.ID, target.ID,
	).Error)

	// Cross-tenant target reset returns 404 and leaves tenant 1's claim intact.
	relayRequest(t, router, http.MethodPost, "/targets/"+target.ID+"/reset-cooldown", nil, true, http.StatusNotFound)
	relayRequest(t, router, http.MethodPost, "/targets/missing-target/reset-cooldown", nil, false, http.StatusNotFound)

	// API-key principal is denied even if tenant matches.
	apiRouter := gin.New()
	h := NewHandler(s.db)
	apiRouter.POST("/targets/:target_id/reset-cooldown", func(c *gin.Context) {
		c.Set(types.TenantIDContextKey.String(), uint64(1))
		c.Request = c.Request.WithContext(types.WithTenantAPIKeyScope(c.Request.Context(), types.TenantAPIKeyScope{FullAccess: true}))
		h.ResetRelayTargetCooldown(c)
	})
	apiReq := httptest.NewRequest(http.MethodPost, "/targets/"+target.ID+"/reset-cooldown", nil)
	apiW := httptest.NewRecorder()
	apiRouter.ServeHTTP(apiW, apiReq)
	require.Equal(t, http.StatusForbidden, apiW.Code)

	// First reset clears only tenant 1 target health claim.
	res1 := relayRequest(t, router, http.MethodPost, "/targets/"+target.ID+"/reset-cooldown", nil, false, http.StatusOK)
	var body1 struct {
		Success  bool   `json:"success"`
		TargetID string `json:"target_id"`
		Cleared  int64  `json:"cleared"`
	}
	require.NoError(t, json.Unmarshal([]byte(res1), &body1))
	require.True(t, body1.Success)
	require.Equal(t, target.ID, body1.TargetID)
	require.Equal(t, int64(1), body1.Cleared)

	var remainingTargetHealth, remainingTargetQuestion, remainingSiblingHealth, remainingTenant2Health int64
	require.NoError(t, s.db.Table("octo_relay_claims").Where("tenant_id = 1 AND kind = 'health' AND target_id = ?", target.ID).Count(&remainingTargetHealth).Error)
	require.NoError(t, s.db.Table("octo_relay_claims").Where("tenant_id = 1 AND kind = 'question' AND target_id = ?", target.ID).Count(&remainingTargetQuestion).Error)
	require.NoError(t, s.db.Table("octo_relay_claims").Where("tenant_id = 1 AND kind = 'health' AND target_id = ?", second.ID).Count(&remainingSiblingHealth).Error)
	require.NoError(t, s.db.Table("octo_relay_claims").Where("tenant_id = 2 AND kind = 'health' AND target_id = ?", target.ID).Count(&remainingTenant2Health).Error)
	require.Zero(t, remainingTargetHealth)
	require.Equal(t, int64(1), remainingTargetQuestion)
	require.Equal(t, int64(1), remainingSiblingHealth)
	require.Equal(t, int64(1), remainingTenant2Health)

	// Idempotent second reset returns cleared: 0 with 200 OK.
	res2 := relayRequest(t, router, http.MethodPost, "/targets/"+target.ID+"/reset-cooldown", nil, false, http.StatusOK)
	var body2 struct {
		Success  bool   `json:"success"`
		TargetID string `json:"target_id"`
		Cleared  int64  `json:"cleared"`
	}
	require.NoError(t, json.Unmarshal([]byte(res2), &body2))
	require.True(t, body2.Success)
	require.Equal(t, target.ID, body2.TargetID)
	require.Zero(t, body2.Cleared)

	// Audit event emitted for each reset.
	var audits []types.AuditLog
	require.NoError(t, s.db.Where("tenant_id = 1 AND action = ?", "octo.relay.cooldown.reset").Order("id ASC").Find(&audits).Error)
	require.Len(t, audits, 2)
	require.Contains(t, string(audits[0].Details), target.ID)
	require.Contains(t, string(audits[0].Details), `"cleared":1`)
	require.Contains(t, string(audits[1].Details), `"cleared":0`)
}
