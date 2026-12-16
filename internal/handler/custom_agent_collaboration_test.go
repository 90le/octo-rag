package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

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
