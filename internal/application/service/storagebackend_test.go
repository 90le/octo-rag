package service_test

import (
	"context"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestStorageBackendResolverScopesPathsAndTenant(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.StorageBackend{}))
	repo := repository.NewStorageBackendRepository(db)
	backend := &types.StorageBackend{TenantID: 7, Name: "Local A", Provider: "local", Config: types.StorageBackendConfig{}, LegacyAlias: true}
	require.NoError(t, repo.Create(context.Background(), backend))

	resolver := service.NewStorageBackendService(repo, db)
	svc, provider, err := resolver.ResolveFileService(context.Background(), &types.Tenant{ID: 7}, backend.ID, "local", t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, "local", provider)

	path, err := svc.SaveBytes(context.Background(), []byte("scoped"), 7, "exports/a.txt", false)
	require.NoError(t, err)
	assert.Contains(t, path, "storage://"+backend.ID+"/local://")
	reader, err := svc.GetFile(context.Background(), path)
	require.NoError(t, err)
	defer func() { require.NoError(t, reader.Close()) }()
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "scoped", string(data))

	_, _, err = resolver.ResolveFileService(context.Background(), &types.Tenant{ID: 8}, backend.ID, "local", t.TempDir())
	require.Error(t, err)
}

func TestResolveFileServiceUsesWorkspaceDefaultForStubTenant(t *testing.T) {
	t.Setenv("STORAGE_TYPE", "local")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Tenant{}, &types.StorageBackend{}))

	tenantRepo := repository.NewTenantRepository(db)
	storageRepo := repository.NewStorageBackendRepository(db)
	tenant, err := service.NewTenantService(tenantRepo, storageRepo, nil).CreateTenant(
		context.Background(), &types.Tenant{Name: "workspace"})
	require.NoError(t, err)
	require.NotNil(t, tenant.DefaultStorageBackendID)

	resolver := service.NewStorageBackendService(storageRepo, db)
	svc, provider, err := resolver.ResolveFileService(
		context.Background(), &types.Tenant{ID: tenant.ID}, "", "", t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, "local", provider)

	path, err := svc.SaveBytes(context.Background(), []byte("skill"), tenant.ID, "tenant-skills/sk.zip", false)
	require.NoError(t, err)
	assert.Contains(t, path, "storage://"+*tenant.DefaultStorageBackendID+"/")
}

func TestResolveFileServiceFallsBackToEnvWhenWorkspaceHasNoBackend(t *testing.T) {
	t.Setenv("STORAGE_TYPE", "local")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Tenant{}, &types.StorageBackend{}))
	require.NoError(t, db.Create(&types.Tenant{ID: 9, Name: "legacy"}).Error)

	resolver := service.NewStorageBackendService(repository.NewStorageBackendRepository(db), db)
	svc, provider, err := resolver.ResolveFileService(
		context.Background(), &types.Tenant{ID: 9}, "", "", t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, "local", provider)
	require.NotNil(t, svc)
}

func TestRetiredStorageBackendCannotBecomeDefaultOrResolve(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Tenant{}, &types.StorageBackend{}))
	repo := repository.NewStorageBackendRepository(db)
	svc := service.NewStorageBackendService(repo, db)
	tenant := &types.Tenant{ID: 7, Name: "workspace"}
	require.NoError(t, db.Create(tenant).Error)
	for _, provider := range []string{"minio", "cos", "tos", "oss", "obs", "ks3"} {
		row := &types.StorageBackend{ID: provider, TenantID: tenant.ID, Name: provider, Provider: provider, Status: types.StorageBackendStatusActive}
		require.NoError(t, repo.Create(t.Context(), row))
		require.ErrorContains(t, svc.Test(t.Context(), row), "unsupported storage provider")
		require.ErrorContains(t, svc.SetDefault(t.Context(), tenant.ID, row.ID), "unsupported storage provider")
		for _, id := range []string{row.ID, ""} {
			resolved, err := svc.ResolveBackend(t.Context(), tenant, id, provider)
			require.ErrorContains(t, err, "unsupported storage provider")
			require.Nil(t, resolved)
			driver, _, err := svc.ResolveFileService(t.Context(), tenant, id, provider, t.TempDir())
			require.ErrorContains(t, err, "unsupported storage provider")
			require.Nil(t, driver)
		}
	}
}
