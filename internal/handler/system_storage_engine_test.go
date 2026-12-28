package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/storageallowlist"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeStorageBackendRepo is a minimal StorageBackendRepository used to exercise
// GetStorageEngineStatus' multi-instance awareness without a database.
type fakeStorageBackendRepo struct{ backends []*types.StorageBackend }

func (f *fakeStorageBackendRepo) Create(context.Context, *types.StorageBackend) error {
	return nil
}

func (f *fakeStorageBackendRepo) GetByID(context.Context, uint64, string) (*types.StorageBackend, error) {
	return nil, nil
}

func (f *fakeStorageBackendRepo) List(context.Context, uint64) ([]*types.StorageBackend, error) {
	return f.backends, nil
}
func (f *fakeStorageBackendRepo) Update(context.Context, *types.StorageBackend) error { return nil }
func (f *fakeStorageBackendRepo) Delete(context.Context, uint64, string) error        { return nil }
func (f *fakeStorageBackendRepo) FindLegacyAlias(context.Context, uint64, string) (*types.StorageBackend, error) {
	return nil, nil
}

func TestGetStorageEngineStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name     string
		tenantS3 *types.S3EngineConfig
		status   string
		wantS3   bool
	}{
		{"no configuration", nil, "", false},
		{"active backend", nil, types.StorageBackendStatusActive, true},
		{"disabled backend", nil, types.StorageBackendStatusDisabled, false},
		{"tenant configuration", &types.S3EngineConfig{Region: "us-east-1", BucketName: "bucket"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(storageallowlist.AllowListEnv, "s3,obs,cos")
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/system/storage-engine-status", nil)
			c.Set(types.TenantInfoContextKey.String(), &types.Tenant{ID: 42, StorageEngineConfig: &types.StorageEngineConfig{S3: tc.tenantS3}})
			h := &SystemHandler{storageBackendRepo: &fakeStorageBackendRepo{backends: []*types.StorageBackend{
				{Provider: "cos", Status: types.StorageBackendStatusActive},
				{Provider: "s3", Status: tc.status},
			}}}
			h.GetStorageEngineStatus(c)
			require.Equal(t, http.StatusOK, w.Code)
			var resp struct {
				Data GetStorageEngineStatusResponse `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, []string{"s3"}, resp.Data.AllowedProviders)
			require.Len(t, resp.Data.Engines, 2)
			local, s3 := resp.Data.Engines[0], resp.Data.Engines[1]
			assert.Equal(t, "local", local.Name)
			assert.True(t, local.Available)
			assert.False(t, local.Allowed)
			assert.Equal(t, "s3", s3.Name)
			assert.True(t, s3.Allowed)
			assert.Equal(t, tc.wantS3, s3.Available)
		})
	}
}

func TestCheckStorageEngineRejectsRetiredProviders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(storageallowlist.AllowListEnv, "local")
	for _, provider := range []string{"minio", "cos", "tos", "oss", "obs", "ks3", "unknown", "", "s3", "local"} {
		t.Run(provider, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/system/storage-engine-check", strings.NewReader(`{"provider":"`+provider+`"}`))
			new(SystemHandler).CheckStorageEngine(c)
			switch provider {
			case "s3":
				assert.Equal(t, http.StatusForbidden, w.Code)
			case "local":
				assert.Equal(t, http.StatusOK, w.Code)
				assert.Contains(t, w.Body.String(), `"ok":true`)
			default:
				assert.Equal(t, http.StatusBadRequest, w.Code)
				assert.NotContains(t, w.Body.String(), `"ok":true`)
			}
		})
	}
}
