package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestKnowledgeBaseIMVisibility(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	require.NoError(t, db.AutoMigrate(&types.KnowledgeBase{}))
	repo := repository.NewKnowledgeBaseRepository(db)
	svc := newPR3KBService(newFakeKBRepo(), &fakeRegistry{registered: map[string]struct{}{}}, &fakeOwnership{})
	svc.repo = repo
	ctx := ctxWithTenant(1)
	admin := context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin)
	foreign := types.WithExecutionTenant(types.WithCaller(ctx, types.Caller{TenantID: 2, Role: types.TenantRoleOwner}), 1)
	checkError := func(err error, status int) {
		t.Helper()
		app, ok := apperrors.IsAppError(err)
		require.True(t, ok, "%v", err)
		require.Equal(t, status, app.HTTPCode)
	}
	_, err = svc.CreateKnowledgeBase(admin, &types.KnowledgeBase{Name: "invalid", IMVisibility: "world"})
	checkError(err, http.StatusBadRequest)
	_, err = svc.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "unauthorized", IMVisibility: "tenant_public"})
	checkError(err, http.StatusForbidden)
	_, err = svc.CreateKnowledgeBase(admin, &types.KnowledgeBase{Name: "temporary", IsTemporary: true, IMVisibility: " Tenant_Public "})
	checkError(err, http.StatusBadRequest)
	tmp, err := svc.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "temporary", IsTemporary: true})
	require.NoError(t, err)
	next := "tenant_public"
	_, err = svc.UpdateKnowledgeBase(admin, tmp.ID, tmp.Name, "", &types.KnowledgeBaseConfig{IMVisibility: &next}, nil)
	checkError(err, http.StatusBadRequest)
	kb, err := svc.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "default"})
	require.NoError(t, err)
	require.Equal(t, "restricted", kb.IMVisibility)
	require.Nil(t, kb.IMVisibilityUpdatedAt)
	pub, err := svc.CreateKnowledgeBase(admin, &types.KnowledgeBase{Name: "public", IMVisibility: " Tenant_Public "})
	require.NoError(t, err)
	require.Equal(t, "tenant_public", pub.IMVisibility)
	require.NotNil(t, pub.IMVisibilityUpdatedAt)
	require.True(t, pub.IMVisibilityUpdatedAt.Equal(pub.CreatedAt))
	require.ErrorIs(t, svc.DeleteKnowledgeBase(admin, pub.ID), repository.ErrKnowledgeBaseTenantPublic)
	duplicate, err := cloneKnowledgeBaseConfiguration(pub)
	require.NoError(t, err)
	require.Equal(t, "restricted", duplicate.IMVisibility)
	require.Nil(t, duplicate.IMVisibilityUpdatedAt)
	update := func(c context.Context, value string) error {
		_, e := svc.UpdateKnowledgeBase(c, kb.ID, "changed", "", &types.KnowledgeBaseConfig{IMVisibility: &value}, nil)
		return e
	}
	for _, invalid := range []string{"all", " "} {
		checkError(update(admin, invalid), http.StatusBadRequest)
	}
	checkError(update(ctx, "tenant_public"), http.StatusForbidden)
	checkError(update(foreign, "tenant_public"), http.StatusForbidden)
	before := time.Now()
	require.NoError(t, update(admin, " TENANT_PUBLIC "))
	published, err := repo.GetKnowledgeBaseByID(admin, kb.ID)
	require.NoError(t, err)
	require.NotNil(t, published.IMVisibilityUpdatedAt)
	require.False(t, published.IMVisibilityUpdatedAt.Before(before))
	first := *published.IMVisibilityUpdatedAt
	require.NoError(t, update(admin, "tenant_public"))
	require.NoError(t, repo.UpdateKnowledgeBaseGeneratedProfile(admin, kb.ID, nil))
	stale, err := svc.UpdateKnowledgeBase(ctx, kb.ID, "rename", "", nil, nil)
	require.NoError(t, err)
	require.Equal(t, "tenant_public", stale.IMVisibility)
	require.NotNil(t, stale.IMVisibilityUpdatedAt)
	require.True(t, stale.IMVisibilityUpdatedAt.Equal(first))
	require.NoError(t, update(admin, "restricted"))
	require.NoError(t, repo.UpdateKnowledgeBase(ctx, stale))
	saved, err := repo.GetKnowledgeBaseByID(ctx, kb.ID)
	require.NoError(t, err)
	require.NotNil(t, saved.IMVisibilityUpdatedAt)
	require.True(t, saved.IMVisibilityUpdatedAt.After(first))
	require.Equal(t, "restricted", saved.IMVisibility, "a stale save must not restore a revoked grant")
}
