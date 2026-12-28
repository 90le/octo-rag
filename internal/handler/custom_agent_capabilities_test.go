package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type previewWorkspacePolicy struct {
	managedSandboxLookup
	tenant   uint64
	disabled bool
	err      error
}

func (p *previewWorkspacePolicy) WorkspaceScriptsDisabled(_ context.Context, tenant uint64) (bool, error) {
	p.tenant = tenant
	return p.disabled, p.err
}

func TestAgentCapabilityPreviewReadsOnlyVerifiedGrants(t *testing.T) {
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	a := &types.CustomAgent{ID: "entry", CreatedBy: "owner", TenantID: 7, Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, MCPSelectionMode: "all", WebSearchEnabled: true,
		SkillsSelectionMode: "selected", SelectedSkills: []string{"brief"},
	}}
	skills := &fakeUsableSkillListerWithGrants{grants: []service.SkillGrantView{
		{Name: "brief", AgentID: a.ID, Execution: "prompt", Selected: true, Active: true},
	}}
	backends := managedSandboxLookup{}
	h := &CustomAgentHandler{service: &savingAgentService{stored: a}, usableSkills: skills, sandboxConfigs: backends}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/agents/:id/effective-capabilities", h.GetEffectiveCapabilities)
	preview := func(q string, status int) types.EffectiveCapabilities {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/agents/entry/effective-capabilities?"+q, nil)
		ctx := types.WithExecutionTenant(req.Context(), 7)
		ctx = types.WithCaller(ctx, types.Caller{UserID: "owner", TenantID: 7, Role: types.TenantRoleContributor})
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
		ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(ctx))
		require.Equal(t, status, rec.Code, rec.Body.String())
		var out struct{ Data types.EffectiveCapabilities }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		return out.Data
	}
	web := preview("", http.StatusOK)
	require.True(t, web.CollaborationEnabled)
	require.True(t, web.SkillsEnabled)
	require.False(t, web.SandboxEnabled)
	require.Equal(t, uint64(7), skills.grantTenant)
	require.Equal(t, a.ID, skills.grantAgent)
	skills.grants[0].Active = false
	require.False(t, preview("channel=web&active_prompt_skill=true", http.StatusOK).SkillsEnabled)
	a.Config.SandboxConfigID = "base"
	for _, tc := range []struct {
		name     string
		disabled bool
		err      error
	}{
		{"disabled", true, nil}, {"lookup failure", false, errors.New("backend unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := &previewWorkspacePolicy{managedSandboxLookup: backends, disabled: tc.disabled, err: tc.err}
			h.sandboxConfigs = policy
			defer func() { h.sandboxConfigs = backends; skills.grants[0].Active = false }()
			for _, channel := range []string{"web", "api"} {
				skills.grants[0].Active = false
				denied := preview("channel="+channel, http.StatusOK)
				require.Equal(t, uint64(7), policy.tenant)
				require.False(t, denied.SandboxEnabled || denied.FileDeliveryEnabled || denied.SkillsEnabled)
				skills.grants[0].Active = true
				prompt := preview("channel="+channel, http.StatusOK)
				require.True(t, prompt.SkillsEnabled)
				require.False(t, prompt.SandboxEnabled || prompt.FileDeliveryEnabled)
			}
		})
	}
	a.Config.ManagedSandbox = &types.ManagedSandboxSelection{Profile: "data", CandidateIDs: []string{"candidate"}}
	require.False(t, preview("channel=web", http.StatusOK).SandboxEnabled)
	for _, id := range []string{"base", "candidate"} {
		backends[id] = &types.TenantSandboxConfigEntity{TenantID: 7, ID: id, SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker", ManagedProfile: "data", Docker: &types.DockerSandboxConfig{Image: "approved@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}
	}
	require.True(t, preview("channel=web", http.StatusOK).SandboxEnabled)
	backends["candidate"].TenantID = 8
	require.False(t, preview("channel=web", http.StatusOK).SandboxEnabled)
	octo := preview("channel=im&im_allow_sandbox_shell=true", http.StatusOK)
	require.False(t, octo.SandboxEnabled || octo.WebSearchEnabled || octo.MCPEnabled || octo.CollaborationEnabled)
	adapter := preview("channel=im&im_platform=feishu", http.StatusOK)
	require.True(t, adapter.WebSearchEnabled && adapter.MCPEnabled && adapter.SandboxEnabled)
	require.False(t, adapter.FileDeliveryEnabled || adapter.CollaborationEnabled)
	preview("channel=im&im_platform=unknown", http.StatusBadRequest)
	preview("channel=web&im_platform=feishu", http.StatusBadRequest)
	embedded := preview("channel=embed&allow_web_search=true", http.StatusOK)
	require.False(t, embedded.WebSearchEnabled || embedded.SandboxEnabled || embedded.SkillsEnabled || embedded.CollaborationEnabled)
	require.True(t, embedded.MCPEnabled)
}
