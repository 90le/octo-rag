package octointegration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func setupExpertPolicy(t *testing.T) (*Store, *gin.Engine, string, string, string) {
	t.Helper()
	relay, _, target, scope, r := relayAdminSetup(t)
	second, err := relay.RegisterTarget(t.Context(), 1, "relay", "dedicated", "other-bot")
	require.NoError(t, err)
	require.NoError(t, relay.db.AutoMigrate(&types.CustomAgent{}))
	require.NoError(t, relay.db.Create(&types.CustomAgent{TenantID: 1, ID: "custom", Name: "Sample"}).Error)
	h := NewHandler(relay.db)
	r.GET("/policies/:kind/:owner_id", h.GetExpertPolicy)
	r.PUT("/policies/:kind/:owner_id", h.PutExpertPolicy)
	return h.store, r, scope.ID, target.ID, second.ID
}

func TestRelayExpertPolicyIntersection(t *testing.T) {
	s, r, scope, first, second := setupExpertPolicy(t)
	const agentPath = "/policies/agent/custom"
	scopePath := "/policies/scope/" + scope
	expect := func(id, strategy string, a, b bool) {
		t.Helper()
		allowed, got, err := s.ExpertRestrictions(t.Context(), 1, "custom", id)
		require.NoError(t, err)
		require.Equal(t, strategy, got)
		require.Equal(t, a, allowed(first))
		require.Equal(t, b, allowed(second))
	}
	expect(scope, "inherit", true, true)
	require.JSONEq(t, `{"success":true,"data":{"mode":"inherit","target_ids":[],"strategy":"inherit","revision":0,"external_enabled":true}}`,
		relayRequest(t, r, http.MethodGet, agentPath, nil, false, 200))
	agent := expertPolicyView{Mode: "selected", TargetIDs: []string{first, second}, Strategy: "explicit"}
	put := func(path string, p expertPolicyView) {
		t.Helper()
		result := relayRequest(t, r, http.MethodPut, path, p, false, 200)
		require.JSONEq(t, result, relayRequest(t, r, http.MethodGet, path, nil, false, 200))
		relayRequest(t, r, http.MethodPut, path, p, false, 409)
	}
	// Legacy PUT payload with strategy="explicit" is accepted and normalized to "auto".
	putExplicit := relayRequest(t, r, http.MethodPut, agentPath, expertPolicyView{Mode: "selected", TargetIDs: []string{first, second}, Strategy: "explicit"}, false, 200)
	require.Contains(t, putExplicit, `"strategy":"auto"`)
	agent.Strategy = "auto"
	agent.Revision = 1
	require.JSONEq(t, putExplicit, relayRequest(t, r, http.MethodGet, agentPath, nil, false, 200))
	relayRequest(t, r, http.MethodPut, agentPath, expertPolicyView{Mode: "selected", TargetIDs: []string{first, second}, Strategy: "auto", Revision: 0}, false, 409)
	expect(scope, "auto", true, true)
	limit := expertPolicyView{Mode: "selected", TargetIDs: []string{second}, Strategy: "inherit"}
	put(scopePath, limit)
	expect(scope, "auto", false, true)
	agent.TargetIDs = []string{first}
	put(agentPath, agent)
	expect(scope, "auto", false, false)
	expect("sibling", "auto", true, false)
	put(scopePath, expertPolicyView{Mode: "disabled", TargetIDs: []string{}, Strategy: "inherit", Revision: 1})
	expect(scope, "local_only", false, false)
	expect("sibling", "auto", true, false)
	require.NoError(t, s.db.Create(&types.CustomAgent{TenantID: 2, ID: "custom", Name: "Sample"}).Error)
	allowed, strategy, err := s.ExpertRestrictions(t.Context(), 2, "custom", scope)
	require.NoError(t, err)
	require.True(t, allowed(second))
	require.Equal(t, "inherit", strategy)
	put(scopePath, expertPolicyView{Mode: "inherit", TargetIDs: []string{}, Strategy: "inherit", Revision: 2})
	expect(scope, "auto", true, false)
	// Legacy stored rows with strategy='explicit' remain readable and normalize to 'auto'.
	require.NoError(t, s.db.Exec("UPDATE octo_expert_policies SET strategy='explicit' WHERE tenant_id=1 AND kind='agent' AND owner_id='custom'").Error)
	expect(scope, "auto", true, false)
	var n int64
	require.NoError(t, s.db.Model(&types.AuditLog{}).Where("tenant_id = ? AND action = ?", 1, "octo.relay.policy.saved").Count(&n).Error)
	require.Equal(t, int64(5), n)
}

func TestRelayExpertPolicyConcurrentEdits(t *testing.T) {
	s, r, _, first, second := setupExpertPolicy(t)
	// Serialize database access as in SQLite deployments, but let both browser
	// requests race with the same stale revision at creation and replacement.
	db, err := s.db.DB()
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	const path = "/policies/agent/custom"
	for rev := range int64(2) {
		codes := make(chan int, 2)
		for _, id := range []string{first, second} {
			body, err := json.Marshal(expertPolicyView{
				Mode: "selected", TargetIDs: []string{id}, Strategy: "inherit", Revision: rev,
			})
			require.NoError(t, err)
			go func() {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body)))
				codes <- w.Code
			}()
		}
		require.ElementsMatch(t, []int{http.StatusOK, http.StatusConflict}, []int{<-codes, <-codes})
	}
	allowed, _, err := s.ExpertRestrictions(t.Context(), 1, "custom", "source")
	require.NoError(t, err)
	require.NotEqual(t, allowed(first), allowed(second))
}

func TestRelayExpertPolicyValidation(t *testing.T) {
	s, r, scope, first, _ := setupExpertPolicy(t)
	const path = "/policies/agent/custom"
	const builtin = "/policies/agent/" + types.BuiltinQuickAnswerID
	p := expertPolicyView{Mode: "selected", TargetIDs: []string{first}, Strategy: "inherit"}
	for _, route := range []string{path, "/policies/scope/" + scope} {
		relayRequest(t, r, http.MethodGet, route, nil, true, 404)
		relayRequest(t, r, http.MethodPut, route, p, true, 404)
	}
	relayRequest(t, r, http.MethodPut, builtin, p, true, 400)
	relayRequest(t, r, http.MethodPut, builtin, p, false, 200)
	relayRequest(t, r, http.MethodPut, "/policies/agent/"+types.BuiltinWikiFixerID, p, false, 400)
	relayRequest(t, r, http.MethodPut, "/policies/channel/custom", p, false, 400)
	for _, invalid := range []any{
		expertPolicyView{Mode: "selected", TargetIDs: []string{}, Strategy: "inherit"},
		expertPolicyView{Mode: "selected", TargetIDs: []string{first, first}, Strategy: "inherit"},
		expertPolicyView{Mode: "inherit", TargetIDs: []string{first}, Strategy: "inherit"},
		expertPolicyView{Mode: "disabled", TargetIDs: []string{}, Strategy: "unknown"},
		gin.H{"mode": "inherit", "target_ids": []string{}, "strategy": "inherit"},
		gin.H{"mode": "inherit", "target_ids": []string{}, "strategy": "inherit", "revision": 0, "tenant_id": 2},
	} {
		relayRequest(t, r, http.MethodPut, path, invalid, false, 400)
	}
	p.Strategy = "joint"
	relayRequest(t, r, http.MethodPut, "/policies/scope/"+scope, p, false, 400)
	require.NoError(t, s.db.Where("tenant_id = ? AND id = ?", 1, "custom").Delete(&types.CustomAgent{}).Error)
	relayRequest(t, r, http.MethodPut, path, p, false, 404)
}

func TestRelayExpertPolicyFailsClosed(t *testing.T) {
	s, r, scope, first, _ := setupExpertPolicy(t)
	const path = "/policies/agent/custom"
	p := expertPolicyView{Mode: "selected", TargetIDs: []string{first}, Strategy: "inherit"}
	relayRequest(t, r, http.MethodPut, path, p, false, 200)
	require.NoError(t, s.db.Migrator().DropTable(&types.AuditLog{}))
	p.Revision = 1
	p.Mode, p.TargetIDs = "inherit", []string{}
	relayRequest(t, r, http.MethodPut, path, p, false, 500)
	require.Contains(t, relayRequest(t, r, http.MethodGet, path, nil, false, 200), `"revision":1`)
	check := func() {
		t.Helper()
		allowed, strategy, err := s.ExpertRestrictions(t.Context(), 1, "custom", scope)
		require.Error(t, err)
		require.False(t, allowed(first))
		require.Equal(t, "local_only", strategy)
	}
	require.NoError(t, s.db.Exec("UPDATE octo_expert_policies SET target_ids='[]'").Error)
	check()
	require.NoError(t, s.db.Migrator().DropTable(&ExpertPolicy{}))
	check()
}

func TestRelayExpertLegacyOffAndIndependentConsultation(t *testing.T) {
	s, r, scope, first, second := setupExpertPolicy(t)
	ctx := t.Context()
	const path = "/policies/agent/custom"
	config := types.CustomAgentConfig{Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeOff}}
	require.NoError(t, s.db.Model(&types.CustomAgent{}).Where("tenant_id=1 AND id='custom'").UpdateColumn("config", config).Error)
	ids, err := json.Marshal([]string{first})
	require.NoError(t, err)
	require.NoError(t, s.db.Create(&ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: "custom", Mode: "selected", TargetIDs: string(ids), Strategy: "auto", Revision: 2}).Error)
	check := func(allow bool) {
		t.Helper()
		permit, strategy, err := s.ExpertRestrictions(ctx, 1, "custom", scope)
		require.NoError(t, err)
		require.Equal(t, allow, permit(first))
		require.False(t, permit(second))
		require.Equal(t, !allow, strategy == "local_only")
	}
	// Internal CollaborationModeOff keeps authorized external consultation active by default.
	check(true)
	loaded := relayRequest(t, r, "GET", path, nil, false, 200)
	require.Contains(t, loaded, first)
	require.Contains(t, loaded, `"external_enabled":true`)
	// Mismatched external_enabled is still rejected.
	relayRequest(t, r, "PUT", path, gin.H{"revision": 2, "mode": "selected", "strategy": "auto", "target_ids": []string{first}, "external_enabled": false}, false, 400)
	// Explicit disable at scope level blocks consultation.
	relayRequest(t, r, "PUT", "/policies/scope/"+scope, gin.H{"revision": 0, "mode": "disabled", "strategy": "inherit", "target_ids": []string{}}, false, 200)
	check(false)
	// Re-enabling scope restores authorized access.
	relayRequest(t, r, "PUT", "/policies/scope/"+scope, gin.H{"revision": 1, "mode": "inherit", "strategy": "inherit", "target_ids": []string{}}, false, 200)
	check(true)
	// Explicit disable at agent level blocks consultation, and explicit re-enable restores it.
	relayRequest(t, r, "PUT", path, gin.H{"revision": 2, "mode": "disabled", "strategy": "inherit", "target_ids": []string{}, "external_enabled": false}, false, 200)
	check(false)
	relayRequest(t, r, "PUT", path, gin.H{"revision": 3, "mode": "selected", "strategy": "auto", "target_ids": []string{first}}, false, 200)
	check(true)
	// Explicit local_only at agent level blocks consultation.
	relayRequest(t, r, "PUT", path, gin.H{"revision": 4, "mode": "selected", "strategy": "local_only", "target_ids": []string{first}, "external_enabled": false}, false, 200)
	check(false)
	permit, _, err := s.ExpertRestrictions(ctx, 2, "custom", scope)
	require.Error(t, err)
	require.False(t, permit(first))
}
