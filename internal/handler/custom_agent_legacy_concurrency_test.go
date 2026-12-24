package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// TestLegacyWebAgentConcurrencyConfirmPreservesThree mirrors the browser flow:
// GET legacy row (materialized 3/600) -> editor confirms unchanged -> exact
// teamChange payload -> PUT -> fresh GET still resolves 3/600. Only an explicit
// change to 4 widens the saved policy.
func TestLegacyWebAgentConcurrencyConfirmPreservesThree(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "legacy-agent.db")), &gorm.Config{
		Logger: logger.Discard,
	})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}))
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	updated := time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC)
	seed := &types.CustomAgent{
		ID: "legacy-parent", TenantID: 7, Name: "legacy", CreatedBy: "creator",
		CreatedAt: updated, UpdatedAt: updated,
		Config: types.CustomAgentConfig{
			AgentMode:     types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeAuto},
		},
	}
	require.NoError(t, db.Create(seed).Error)
	svc := service.NewCustomAgentService(repository.NewCustomAgentRepository(db), nil, nil, nil, nil, nil, nil, nil)
	h := &CustomAgentHandler{service: svc, models: &stubAgentModelLookup{}}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.GET("/agents/:id", h.GetAgent)
	router.GET("/agents/:id/collaboration-policy", h.GetCollaborationPolicy)
	router.POST("/agents/:id/collaboration-policy/preview", h.PreviewCollaborationPolicy)
	router.PUT("/agents/:id", h.UpdateAgent)
	send := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(req.Context(), types.TenantIDContextKey, uint64(7))
		ctx = context.WithValue(ctx, types.UserIDContextKey, "creator")
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleContributor)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	var agentRead struct {
		Data     types.CustomAgent `json:"data"`
		Revision string            `json:"revision"`
	}
	rec := send(http.MethodGet, "/agents/legacy-parent", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &agentRead))
	require.Equal(t, 3, agentRead.Data.Config.Collaboration.MaxConcurrency)
	require.Equal(t, 600, agentRead.Data.Config.Collaboration.TimeoutSeconds)
	require.Equal(t, 0, agentRead.Data.Config.Collaboration.PolicyVersion,
		"the stored row remains legacy until the editor confirms")
	rev := agentRead.Revision
	require.NotEmpty(t, rev)

	type policyRead struct {
		Data struct {
			Revision string                        `json:"revision"`
			View     types.CollaborationPolicyView `json:"view"`
		} `json:"data"`
	}
	var policy policyRead
	rec = send(http.MethodGet, "/agents/legacy-parent/collaboration-policy?surface=web", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &policy))
	require.Equal(t, int64(3), policy.Data.View.MaxConcurrency.Value)
	require.Equal(t, int64(600), policy.Data.View.TimeoutSeconds.Value)

	// Even a v1.4 partial draft that omits concurrency/timeout must preview the
	// legacy effective defaults instead of widening the saved row on upgrade.
	partialBody := `{"surface":"web","revision":"` + rev + `","collaboration":{"mode":"required","policy_version":1}}`
	rec = send(http.MethodPost, "/agents/legacy-parent/collaboration-policy/preview", partialBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	policy = policyRead{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &policy))
	require.Equal(t, int64(3), policy.Data.View.MaxConcurrency.Value)
	require.Equal(t, int64(600), policy.Data.View.TimeoutSeconds.Value)

	// Exact payload emitted by AgentTeamSettings teamChange when the legacy
	// editor is opened and confirmed without editing concurrency/timeout.
	confirmed := `{"mode":"auto","max_concurrency":3,"timeout_seconds":600,"model_call_limit":0,` +
		`"token_limit":0,"cost_limit_micros":0,"policy_version":1,` +
		`"policy_explicit":["mode","max_concurrency","timeout_seconds","model_call_limit","token_limit","cost_limit"],` +
		`"members":[]}`
	previewBody := `{"surface":"web","revision":"` + rev + `","collaboration":` + confirmed + `}`
	rec = send(http.MethodPost, "/agents/legacy-parent/collaboration-policy/preview", previewBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &policy))
	require.Equal(t, int64(3), policy.Data.View.MaxConcurrency.Value)
	require.Equal(t, int64(600), policy.Data.View.TimeoutSeconds.Value)
	previewSignature := effectivePolicySignature(policy.Data.View)

	updateBody := `{"name":"legacy","expected_revision":"` + rev + `","config":{"agent_mode":"smart-reasoning",` +
		`"collaboration":` + confirmed + `}}`
	rec = send(http.MethodPut, "/agents/legacy-parent", updateBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// Fresh GET + effective policy readback remain 3/600 after the save.
	rec = send(http.MethodGet, "/agents/legacy-parent/collaboration-policy?surface=web", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	policy = policyRead{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &policy))
	require.Equal(t, int64(3), policy.Data.View.MaxConcurrency.Value)
	require.Equal(t, int64(600), policy.Data.View.TimeoutSeconds.Value)
	require.Equal(t, previewSignature, effectivePolicySignature(policy.Data.View))
	var stored types.CustomAgent
	require.NoError(t, db.Where("id = ? AND tenant_id = ?", "legacy-parent", 7).Take(&stored).Error)
	require.Equal(t, 3, stored.Config.Collaboration.MaxConcurrency)
	require.Equal(t, 600, stored.Config.Collaboration.TimeoutSeconds)
	require.Equal(t, types.CollaborationPolicyVersion, stored.Config.Collaboration.PolicyVersion)
	newRevision := stored.UpdatedAt.UTC().Format(time.RFC3339Nano)
	require.NotEqual(t, rev, newRevision)

	// Only an explicit administrator edit to 4 widens the saved concurrency.
	widened := strings.Replace(confirmed, `"max_concurrency":3`, `"max_concurrency":4`, 1)
	updateWidened := `{"name":"legacy","expected_revision":"` + newRevision +
		`","config":{"agent_mode":"smart-reasoning","collaboration":` + widened + `}}`
	rec = send(http.MethodPut, "/agents/legacy-parent", updateWidened)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = send(http.MethodGet, "/agents/legacy-parent/collaboration-policy?surface=web", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	policy = policyRead{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &policy))
	require.Equal(t, int64(4), policy.Data.View.MaxConcurrency.Value)
}
