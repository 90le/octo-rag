package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCollaborationChannelPreviewMatchesSaveReadback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("SYSTEM_AES_KEY", testHandlerAESKey)
	const agentID = "parent"
	_, imSvc, db := setupIMHandlerTestEnv(t, 7, agentID)
	updated := time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC)
	const channelID = "octo-policy-channel"
	credentials := `{"account_id":"account","bot_uid":"bot","collaboration":{"policy_version":1,"mode":"auto",` +
		`"max_concurrency":2,"timeout_seconds":1800,"policy_explicit":["mode","max_concurrency","timeout_seconds"]}}`
	require.NoError(t, db.Exec(`INSERT INTO im_channels (
		id, tenant_id, agent_id, platform, name, enabled, mode, output_mode, locale,
		knowledge_base_id, bot_identity, session_mode, credentials, created_at, updated_at)
		VALUES (?, ?, ?, 'octo', 'policy', 0, 'websocket', 'full', '', '', 'octo:bot', 'user', ?, ?, ?)`,
		channelID, 7, agentID, credentials, updated, updated).Error)

	agent := &types.CustomAgent{
		ID: agentID, Name: "parent", TenantID: 7, CreatedBy: "creator",
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 0,
				PolicyVersion: types.CollaborationPolicyVersion,
				PolicyExplicit: []string{
					types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
					types.CollaborationFieldTimeoutSeconds,
				},
			},
		},
	}
	svc := &asrAgentService{existing: agent}
	h := &CustomAgentHandler{service: svc, imService: imSvc, models: &stubAgentModelLookup{}}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.GET("/agents/:id/collaboration-policy", h.GetCollaborationPolicy)
	router.POST("/agents/:id/collaboration-policy/preview", h.PreviewCollaborationPolicy)
	send := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(req.Context(), types.TenantIDContextKey, uint64(7))
		ctx = context.WithValue(ctx, types.UserIDContextKey, "admin")
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	type policyResponse struct {
		Data struct {
			Revision        string                        `json:"revision"`
			ChannelRevision string                        `json:"channel_revision"`
			View            types.CollaborationPolicyView `json:"view"`
		} `json:"data"`
	}
	var read policyResponse
	rec := send(http.MethodGet, "/agents/"+agentID+"/collaboration-policy?surface=im&channel_id="+channelID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, updated.Format(time.RFC3339Nano), read.Data.ChannelRevision)
	require.Equal(t, int64(2), read.Data.View.MaxConcurrency.Value)
	require.Equal(t, int64(1800), read.Data.View.TimeoutSeconds.Value)

	// A partial channel draft must not drop the stored concurrency/timeout.
	patch := `{"mode":"required"}`
	previewBody := `{"surface":"im","channel_id":"` + channelID + `","revision":"` + read.Data.Revision +
		`","channel_collaboration":` + patch + `}`
	rec = send(http.MethodPost, "/agents/"+agentID+"/collaboration-policy/preview", previewBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var preview policyResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &preview))
	require.Equal(t, types.CollaborationModeRequired, preview.Data.View.Mode.Mode)
	require.Equal(t, int64(2), preview.Data.View.MaxConcurrency.Value)
	require.Equal(t, int64(1800), preview.Data.View.TimeoutSeconds.Value)
	require.Equal(t, updated.Format(time.RFC3339Nano), preview.Data.ChannelRevision)
	previewSignature := effectivePolicySignature(preview.Data.View)

	// The database is untouched by preview.
	current, err := imSvc.GetChannelByIDAndTenant(channelID, 7)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeAuto, im.OctoTeamPolicyFor(current).Mode)
	require.Equal(t, 2, im.OctoTeamPolicyFor(current).MaxConcurrency)
	require.Equal(t, 1800, im.OctoTeamPolicyFor(current).TimeoutSeconds)

	// Octo channels cannot persist agent quotas/members; preview must reject
	// them just like PrepareOctoTeamSave rejects them on write.
	for _, invalid := range []string{
		`{"mode":"auto","model_call_limit":5}`, `{"members":[]}`,
		`{"mode":"auto","token_limit":1000}`, `{"mode":"auto","cost_limit_micros":10}`,
	} {
		body := `{"surface":"im","channel_id":"` + channelID + `","channel_collaboration":` + invalid + `}`
		rec = send(http.MethodPost, "/agents/"+agentID+"/collaboration-policy/preview", body)
		require.Equal(t, http.StatusBadRequest, rec.Code, invalid, rec.Body.String())
	}

	// Persist through the identical PrepareOctoTeamSave patch path used by
	// PUT /im-channels/:id, then compare the readback policy with the preview.
	next := *current
	next.Credentials = im.Credentials(`{"collaboration":` + patch + `}`)
	require.NoError(t, im.PrepareOctoTeamSave(current, &next))
	require.NoError(t, imSvc.UpdateChannelIfUnchanged(&next, read.Data.ChannelRevision))
	saved, err := imSvc.GetChannelByIDAndTenant(channelID, 7)
	require.NoError(t, err)
	savedTeam := im.OctoTeamPolicyFor(saved)
	require.Equal(t, types.CollaborationModeRequired, savedTeam.Mode)
	require.Equal(t, 2, savedTeam.MaxConcurrency)
	require.Equal(t, 1800, savedTeam.TimeoutSeconds)

	rec = send(http.MethodGet, "/agents/"+agentID+"/collaboration-policy?surface=im&channel_id="+channelID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, previewSignature, effectivePolicySignature(read.Data.View),
		"channel preview must equal the saved policy readback field by field")
}
