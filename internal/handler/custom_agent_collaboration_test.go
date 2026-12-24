package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCollaborationEffectivePolicyHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	updated := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	svc := &asrAgentService{existing: &types.CustomAgent{
		ID: "parent", Name: "parent", TenantID: 7, CreatedBy: "creator", UpdatedAt: updated,
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 0,
				ModelCallLimit: 120, TokenLimit: 5_000_000,
				CostLimitMicros: 900_000, CostCurrency: "USD",
				PolicyVersion: types.CollaborationPolicyVersion,
				PolicyExplicit: []string{
					types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
					types.CollaborationFieldTimeoutSeconds, types.CollaborationFieldModelCallLimit,
					types.CollaborationFieldTokenLimit, types.CollaborationFieldCostLimit,
				},
			},
		},
	}}
	h := &CustomAgentHandler{service: svc, models: &stubAgentModelLookup{}, webModelCallLimit: 100}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.GET("/agents/:id/collaboration-policy", h.GetCollaborationPolicy)
	router.POST("/agents/:id/collaboration-policy/preview", h.PreviewCollaborationPolicy)
	router.PUT("/agents/:id", h.UpdateAgent)
	send := func(method, path, user string, role types.TenantRole, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.Background()
		ctx = context.WithValue(ctx, types.TenantIDContextKey, uint64(7))
		ctx = context.WithValue(ctx, types.UserIDContextKey, user)
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, role)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	rev := updated.Format(time.RFC3339Nano)

	rec := send(http.MethodGet, "/agents/parent/collaboration-policy?surface=web", "creator", types.TenantRoleContributor, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var read struct {
		Data struct {
			Revision string                        `json:"revision"`
			View     types.CollaborationPolicyView `json:"view"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, rev, read.Data.Revision)
	require.Equal(t, int64(100), read.Data.View.ModelCallLimit.Value)
	require.Equal(t, types.PolicySourceDeployment, read.Data.View.ModelCallLimit.Source)
	require.True(t, read.Data.View.ModelCallLimit.Overridden)
	require.Equal(t, int64(5_000_000), read.Data.View.TokenLimit.Value)
	require.Equal(t, int64(900_000), read.Data.View.CostLimit.Value)
	require.Equal(t, "USD", read.Data.View.CostLimit.Currency)
	require.Equal(t, types.PolicyStateUnlimited, read.Data.View.TimeoutSeconds.State)
	require.True(t, read.Data.View.ChildInheritsPolicy)
	require.True(t, read.Data.View.ChildPermissionsIntersect)

	viewer := send(http.MethodGet, "/agents/parent/collaboration-policy?surface=web", "reader", types.TenantRoleViewer, "")
	require.Equal(t, http.StatusForbidden, viewer.Code)
	imWithoutAdmin := send(http.MethodGet, "/agents/parent/collaboration-policy?surface=im", "creator", types.TenantRoleContributor, "")
	require.Equal(t, http.StatusForbidden, imWithoutAdmin.Code)

	previewBody := `{"surface":"web","revision":"` + rev + `","collaboration":{` +
		`"mode":"required","max_concurrency":2,"timeout_seconds":0,"model_call_limit":0,` +
		`"token_limit":0,"cost_limit_micros":0,"policy_version":1,` +
		`"policy_explicit":["mode","max_concurrency","timeout_seconds","model_call_limit","token_limit","cost_limit"]}}`
	rec = send(http.MethodPost, "/agents/parent/collaboration-policy/preview", "creator", types.TenantRoleContributor, previewBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Nil(t, svc.updated, "preview must not write")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, types.CollaborationModeRequired, read.Data.View.Mode.Mode)
	require.Equal(t, int64(2), read.Data.View.MaxConcurrency.Value)
	require.Equal(t, types.PolicyStateLimited, read.Data.View.ModelCallLimit.State)
	require.Equal(t, int64(100), read.Data.View.ModelCallLimit.Value)
	require.Equal(t, types.PolicySourceDeployment, read.Data.View.ModelCallLimit.Source)
	require.True(t, read.Data.View.ModelCallLimit.Overridden)

	stale := send(http.MethodPost, "/agents/parent/collaboration-policy/preview", "creator",
		types.TenantRoleContributor, strings.Replace(previewBody, rev, "stale", 1))
	require.Equal(t, http.StatusConflict, stale.Code)
	viewerPreview := send(http.MethodPost, "/agents/parent/collaboration-policy/preview", "reader",
		types.TenantRoleViewer, previewBody)
	require.Equal(t, http.StatusForbidden, viewerPreview.Code)

	updateBody := `{"name":"parent","expected_revision":"` + rev + `","config":{"agent_mode":"smart-reasoning",` +
		`"collaboration":{"mode":"required","max_concurrency":2,"timeout_seconds":0,"model_call_limit":0,` +
		`"token_limit":0,"cost_limit_micros":0,"policy_version":1,` +
		`"policy_explicit":["mode","max_concurrency","timeout_seconds","model_call_limit","token_limit","cost_limit"]}}}`
	conflict := send(http.MethodPut, "/agents/parent", "creator", types.TenantRoleContributor,
		strings.Replace(updateBody, rev, "stale", 1))
	require.Equal(t, http.StatusConflict, conflict.Code)
	require.Nil(t, svc.updated)
	rec = send(http.MethodPut, "/agents/parent", "creator", types.TenantRoleContributor, updateBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, svc.updated)
	require.Zero(t, svc.updated.Config.Collaboration.ModelCallLimit)
	require.Zero(t, svc.updated.Config.Collaboration.TokenLimit)
	require.Zero(t, svc.updated.Config.Collaboration.CostLimitMicros)
	require.Equal(t, types.CollaborationPolicyVersion, svc.updated.Config.Collaboration.PolicyVersion)

	// A legacy stored row is reported as the effective 600 seconds and flags review.
	svc.existing.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
	rec = send(http.MethodGet, "/agents/parent/collaboration-policy?surface=web", "creator", types.TenantRoleContributor, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, int64(types.CollaborationLegacyTimeoutSeconds), read.Data.View.TimeoutSeconds.Value)
	require.Equal(t, types.PolicySourceLegacyAuto, read.Data.View.TimeoutSeconds.Source)
	require.True(t, read.Data.View.RequiresReview)
}

func TestCollaborationAgentSettingsHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	lookup := &stubAgentModelLookup{model: &types.Model{
		ID: "chat", TenantID: 7, Status: types.ModelStatusActive, Type: types.ModelTypeKnowledgeQA,
	}}
	svc := &asrAgentService{existing: &types.CustomAgent{
		ID: "parent", Name: "parent", TenantID: 7, CreatedBy: "creator",
		Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
	}}
	h := &CustomAgentHandler{service: svc, models: lookup}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.POST("/agents", h.CreateAgent)
	router.PUT("/agents/:id", h.UpdateAgent)
	router.GET("/agents/:id", h.GetAgent)
	send := func(method, path, user, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(req.Context(), types.TenantIDContextKey, uint64(7))
		ctx = context.WithValue(ctx, types.UserIDContextKey, user)
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleContributor)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}

	const body = `{"name":"parent","config":{"agent_mode":"smart-reasoning","collaboration":{"mode":"required",` +
		`"max_concurrency":4,"timeout_seconds":60,"members":[{"name":"review","role":"private-role","skill_names":[],` +
		`"model_id":"chat","pricing":{"currency":"USD","input_per_million":1}},{"name":"author","model_id":"chat"}]}}}`
	rec := send(http.MethodPost, "/agents", "creator", body)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, []string{"chat"}, lookup.lookups)
	require.Len(t, svc.created.Config.Collaboration.Members, 2)
	require.NotNil(t, svc.created.Config.Collaboration.Members[0].SkillNames)

	for _, invalid := range []string{
		strings.Replace(body, "required", "unknown", 1),
		strings.Replace(body, "60", "2", 1),
		strings.Replace(body, "author", "review", 1),
	} {
		rec = send(http.MethodPut, "/agents/parent", "creator", invalid)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Nil(t, svc.updated)
	}
	rec = send(http.MethodPut, "/agents/parent", "other", body)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Nil(t, svc.updated)
	for _, model := range []*types.Model{
		activeASRModel("chat"),
		{ID: "chat", TenantID: 8, Status: types.ModelStatusActive, Type: types.ModelTypeKnowledgeQA},
		{ID: "chat", TenantID: 7, Status: types.ModelStatusDownloading, Type: types.ModelTypeKnowledgeQA},
		{ID: "other", TenantID: 7, Status: types.ModelStatusActive, Type: types.ModelTypeKnowledgeQA},
	} {
		lookup.model = model
		rec = send(http.MethodPut, "/agents/parent", "creator", body)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Nil(t, svc.updated)
	}
	lookup.model = &types.Model{ID: "chat", IsBuiltin: true, Status: types.ModelStatusActive, Type: types.ModelTypeKnowledgeQA}
	rec = send(http.MethodPut, "/agents/parent", "creator", body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, svc.created.Config.Collaboration, svc.updated.Config.Collaboration)
	svc.existing.Config.Collaboration = svc.updated.Config.Collaboration

	rec = send(http.MethodGet, "/agents/parent", "other", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), "private-role")
	require.NotContains(t, rec.Body.String(), "input_per_million")
	require.Contains(t, rec.Body.String(), `"max_concurrency":4`)
	rec = send(http.MethodGet, "/agents/parent", "creator", "")
	require.Contains(t, rec.Body.String(), "private-role")
	require.Contains(t, rec.Body.String(), "input_per_million")

	rec = send(http.MethodPut, "/agents/parent", "creator", body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Nil(t, svc.updated.Config.Collaboration, "an unchanged policy should not overwrite a concurrent disable")

	const roleBody = `{"name":"parent","config":{"agent_mode":"smart-reasoning","allow_as_entry":false,"allow_as_team_lead":false,"allow_as_subagent":true,"department_tag":"editor"}}`
	rec = send(http.MethodPut, "/agents/parent", "other", roleBody)
	require.Equal(t, http.StatusForbidden, rec.Code)
	rec = send(http.MethodPut, "/agents/parent", "creator", strings.Replace(roleBody, "editor", strings.Repeat("a", 65), 1))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = send(http.MethodPut, "/agents/parent", "creator", roleBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.False(t, svc.updated.Config.EntryEnabled())
	require.False(t, svc.updated.Config.TeamLeadEnabled())
	require.True(t, svc.updated.Config.SubagentEnabled())

	svc.existing.Config.Collaboration.Mode = types.CollaborationModeOff
	lookup.model = nil
	rec = send(http.MethodPut, "/agents/parent", "creator", `{"name":"team","config":{"collaboration":{"mode":"auto"}}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, "re-enabling a team must revalidate the stored models")
}

func TestCollaborationAgentUpdateMapsRepositoryConflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	updated := time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC)
	svc := &asrAgentService{existing: &types.CustomAgent{
		ID: "parent", Name: "parent", TenantID: 7, CreatedBy: "creator", UpdatedAt: updated,
		Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
	}}
	svc.updateErr = service.ErrAgentConflict
	h := &CustomAgentHandler{service: svc}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.PUT("/agents/:id", h.UpdateAgent)
	rev := updated.Format(time.RFC3339Nano)
	req := httptest.NewRequest(http.MethodPut, "/agents/parent", strings.NewReader(
		`{"name":"parent","expected_revision":"`+rev+`","config":{"agent_mode":"smart-reasoning"}}`))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "creator")
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleContributor)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(ctx))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Equal(t, rev, svc.expectedRevision, "expected_revision reaches the service for CAS")

	// An invalid revision never reaches the service.
	svc.updateErr = nil
	svc.expectedRevision = ""
	bad := httptest.NewRequest(http.MethodPut, "/agents/parent", strings.NewReader(
		`{"name":"parent","expected_revision":"not-a-revision","config":{"agent_mode":"smart-reasoning"}}`))
	bad.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, bad.WithContext(ctx))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Empty(t, svc.expectedRevision)
}

func effectivePolicySignature(v types.CollaborationPolicyView) string {
	data, _ := json.Marshal(map[string]any{
		"mode":            []any{v.Mode.Mode, v.Mode.State, v.Mode.Source},
		"max_concurrency": []any{v.MaxConcurrency.Value, v.MaxConcurrency.State, v.MaxConcurrency.Source},
		"timeout_seconds": []any{v.TimeoutSeconds.Value, v.TimeoutSeconds.State, v.TimeoutSeconds.Source},
		"model_call_limit": []any{
			v.ModelCallLimit.Value, v.ModelCallLimit.State, v.ModelCallLimit.Source,
		},
		"token_limit": []any{v.TokenLimit.Value, v.TokenLimit.State, v.TokenLimit.Source},
		"cost_limit": []any{
			v.CostLimit.Value, v.CostLimit.State, v.CostLimit.Source, v.CostLimit.Currency,
		},
	})
	return string(data)
}

func TestCollaborationAgentPreviewMatchesSaveMergeFieldByField(t *testing.T) {
	gin.SetMode(gin.TestMode)
	updated := time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC)
	stored := &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 300,
		ModelCallLimit: 120, TokenLimit: 5_000_000, CostLimitMicros: 900_000, CostCurrency: "USD",
		PolicyVersion: types.CollaborationPolicyVersion,
		PolicyExplicit: []string{
			types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
			types.CollaborationFieldTimeoutSeconds, types.CollaborationFieldModelCallLimit,
			types.CollaborationFieldTokenLimit, types.CollaborationFieldCostLimit,
		},
	}
	svc := &asrAgentService{existing: &types.CustomAgent{
		ID: "parent", Name: "parent", TenantID: 7, CreatedBy: "creator", UpdatedAt: updated,
		Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, Collaboration: stored},
	}}
	h := &CustomAgentHandler{service: svc, models: &stubAgentModelLookup{}}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.GET("/agents/:id/collaboration-policy", h.GetCollaborationPolicy)
	router.POST("/agents/:id/collaboration-policy/preview", h.PreviewCollaborationPolicy)
	router.PUT("/agents/:id", h.UpdateAgent)
	rev := updated.Format(time.RFC3339Nano)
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
	var read struct {
		Data struct {
			Revision string                        `json:"revision"`
			View     types.CollaborationPolicyView `json:"view"`
		} `json:"data"`
	}
	// A partial draft (only mode + policy version) must keep the stored quotas
	// and timeout, exactly like CollaborationForUpdate during a real save.
	previewBody := `{"surface":"web","revision":"` + rev + `","collaboration":{"mode":"required","policy_version":1}}`
	rec := send(http.MethodPost, "/agents/parent/collaboration-policy/preview", previewBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Nil(t, svc.updated, "preview must not write")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, types.CollaborationModeRequired, read.Data.View.Mode.Mode)
	require.Equal(t, int64(4), read.Data.View.MaxConcurrency.Value)
	require.Equal(t, int64(300), read.Data.View.TimeoutSeconds.Value)
	require.Equal(t, int64(120), read.Data.View.ModelCallLimit.Value)
	require.Equal(t, int64(5_000_000), read.Data.View.TokenLimit.Value)
	require.Equal(t, int64(900_000), read.Data.View.CostLimit.Value)
	require.Equal(t, "USD", read.Data.View.CostLimit.Currency)
	previewSignature := effectivePolicySignature(read.Data.View)

	putBody := `{"name":"parent","expected_revision":"` + rev + `","config":{"agent_mode":"smart-reasoning",` +
		`"collaboration":{"mode":"required","policy_version":1}}}`
	rec = send(http.MethodPut, "/agents/parent", putBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, svc.updated)
	// The real service persists CollaborationForUpdate(stored, requested);
	// resolving that saved value must match every preview field.
	saved := service.CollaborationForUpdate(stored, svc.updated.Config.Collaboration)
	resolution, err := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
		Surface: "web", Agent: saved,
	})
	require.NoError(t, err)
	require.Equal(t, previewSignature, effectivePolicySignature(resolution.View))

	// Explicitly clearing a quota with v1.4 metadata is previewed as unlimited
	// and produces the same cleared value when merged for save.
	clearBody := `{"surface":"web","revision":"` + rev + `","collaboration":{"mode":"auto","policy_version":1,` +
		`"policy_explicit":["mode","model_call_limit"]}}`
	rec = send(http.MethodPost, "/agents/parent/collaboration-policy/preview", clearBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	read.Data.View = types.CollaborationPolicyView{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, types.PolicyStateUnlimited, read.Data.View.ModelCallLimit.State)
	require.Zero(t, read.Data.View.ModelCallLimit.Value)
	merged := service.CollaborationForUpdate(stored, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, PolicyVersion: types.CollaborationPolicyVersion,
		PolicyExplicit: []string{types.CollaborationFieldMode, types.CollaborationFieldModelCallLimit},
	})
	cleared, err := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{Surface: "web", Agent: merged})
	require.NoError(t, err)
	require.Equal(t, effectivePolicySignature(read.Data.View), effectivePolicySignature(cleared.View))
}
