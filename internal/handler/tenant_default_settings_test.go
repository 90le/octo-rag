package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type defaultSettingsModelsService struct {
	interfaces.ModelService
	models []*types.Model
}

func (s *defaultSettingsModelsService) ListModels(context.Context) ([]*types.Model, error) {
	return s.models, nil
}

type defaultSettingsTenantService struct {
	interfaces.TenantService
	saved *types.Tenant
}

func (s *defaultSettingsTenantService) SetDefaultSettings(_ context.Context, tenantID uint64, cfg *types.DefaultSettings) error {
	s.saved = &types.Tenant{ID: tenantID, DefaultSettings: cfg}
	return nil
}

func TestUpdateDefaultSettingsRepairsStaleSlotsIndividually(t *testing.T) {
	for _, tc := range []struct {
		name           string
		previous, next types.DefaultSettings
		wantError      string
	}{
		{
			name:     "clear chat while utility is still stale",
			previous: types.DefaultSettings{ChatModelID: "deleted", UtilityModelID: "deleted"},
			next:     types.DefaultSettings{UtilityModelID: "deleted"},
		},
		{
			name:     "replace chat while utility is still stale",
			previous: types.DefaultSettings{ChatModelID: "deleted", UtilityModelID: "deleted"},
			next:     types.DefaultSettings{ChatModelID: "chat", UtilityModelID: "deleted"},
		},
		{
			name:     "clear remaining stale utility",
			previous: types.DefaultSettings{ChatModelID: "chat", UtilityModelID: "deleted"},
			next:     types.DefaultSettings{ChatModelID: "chat"},
		},
		{
			name: "new missing selection is rejected",
			next: types.DefaultSettings{ChatModelID: "deleted"}, wantError: "model not found",
		},
		{
			name:      "cannot copy stale ID to a different slot",
			previous:  types.DefaultSettings{ChatModelID: "deleted"},
			next:      types.DefaultSettings{ChatModelID: "deleted", UtilityModelID: "deleted"},
			wantError: "model not found",
		},
		{name: "vision capable chat is accepted", next: types.DefaultSettings{VLMModelID: "vision-chat"}},
		{
			name: "text only chat cannot do vision", next: types.DefaultSettings{VLMModelID: "chat"},
			wantError: "must be a VLLM model",
		},
		{
			name: "inactive models cannot be selected", next: types.DefaultSettings{ChatModelID: "downloading"},
			wantError: "model is not active",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenants := &defaultSettingsTenantService{}
			h := &TenantHandler{service: tenants, modelService: &defaultSettingsModelsService{models: []*types.Model{
				{ID: "chat", Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive},
				{
					ID: "vision-chat", Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive,
					Parameters: types.ModelParameters{SupportsVision: true},
				},
				{ID: "downloading", Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusDownloading},
			}}}
			body, err := json.Marshal(tc.next)
			require.NoError(t, err)
			ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
			tenant := &types.Tenant{ID: 7, DefaultSettings: &tc.previous}
			ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPut, "/tenants/kv/default-settings", bytes.NewReader(body))
			c.Request = c.Request.WithContext(ctx)
			c.Request.Header.Set("Content-Type", "application/json")
			c.Params = gin.Params{{Key: "key", Value: "default-settings"}}
			h.UpdateTenantKV(c)
			assert.Equal(t, tc.previous, *tenant.DefaultSettings, "do not mutate request tenant")
			if tc.wantError != "" {
				require.NotEmpty(t, c.Errors)
				assert.Contains(t, c.Errors.Last().Error(), tc.wantError)
				assert.Nil(t, tenants.saved)
				return
			}
			require.Empty(t, c.Errors)
			assert.Equal(t, http.StatusOK, w.Code)
			require.NotNil(t, tenants.saved)
			assert.Equal(t, uint64(7), tenants.saved.ID)
			assert.Equal(t, tc.next, *tenants.saved.DefaultSettings)
		})
	}
}

func TestDefaultSettingsTenantKV(t *testing.T) {
	tenants := &defaultSettingsTenantService{}
	h := &TenantHandler{service: tenants, modelService: &defaultSettingsModelsService{}}
	request := func(method string, tenantID uint64, body string) (*gin.Context, *httptest.ResponseRecorder) {
		tenant := &types.Tenant{ID: 7, Name: "unrelated", DefaultSettings: &types.DefaultSettings{ChatModelID: " chat "}}
		ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenantID)
		ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequestWithContext(ctx, method, "/tenants/kv/default-settings", bytes.NewBufferString(body))
		c.Params = gin.Params{{Key: "key", Value: "default-settings"}}
		if method == http.MethodGet {
			h.GetTenantKV(c)
		} else {
			h.UpdateTenantKV(c)
		}
		return c, w
	}
	c, w := request(http.MethodGet, 7, "")
	require.Empty(t, c.Errors)
	assert.Equal(t, http.StatusOK, w.Code)
	want, err := json.Marshal(gin.H{"success": true, "data": types.DefaultSettings{ChatModelID: "chat"}})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), w.Body.String())

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		for _, id := range []uint64{0, 8} {
			c, w = request(method, id, "{}")
			require.NotEmpty(t, c.Errors)
			assert.Empty(t, w.Body.String())
		}
	}
	for _, body := range []string{"null", "[]", `{"unknown":true}`, "{} {}"} {
		c, _ = request(http.MethodPut, 7, body)
		require.NotEmpty(t, c.Errors)
		assert.Nil(t, tenants.saved)
	}
	c, _ = request(http.MethodPut, 7, "{}")
	require.Empty(t, c.Errors)
	require.NotNil(t, tenants.saved)
	assert.Equal(t, &types.DefaultSettings{}, tenants.saved.DefaultSettings)
}
