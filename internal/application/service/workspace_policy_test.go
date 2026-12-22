package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
)

type workspaceConfigFixture struct {
	*fakeConfigRepo
	db *gorm.DB
}

func (r *workspaceConfigFixture) GormDB() *gorm.DB { return r.db }

func workspacePolicyDB(t *testing.T) (*TenantSandboxConfigService, *workspaceConfigFixture) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "workspace.db")+"?_busy_timeout=5000&_journal_mode=WAL"), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	sql, err := os.ReadFile("../../../migrations/sqlite/000098_workspace_policies.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(sql)).Error)
	repo := &workspaceConfigFixture{db: db, fakeConfigRepo: &fakeConfigRepo{entity: &types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Name: "office", Config: &types.TenantSandboxConfig{SandboxType: "docker"}}}}
	return &TenantSandboxConfigService{repo: repo}, repo
}

func workspacePolicyCtx(tenant uint64, role types.TenantRole) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenant)
	ctx = context.WithValue(ctx, types.UserIDContextKey, "operator")
	return context.WithValue(ctx, types.TenantRoleContextKey, role)
}

func policyPatch(rev int64, patch string) *WorkspacePolicyEdit {
	return &WorkspacePolicyEdit{Revision: &rev, Patch: json.RawMessage(patch), Reason: "test update"}
}

func TestWorkspacePolicyResolution(t *testing.T) {
	s, repo := workspacePolicyDB(t)
	admin := workspacePolicyCtx(7, types.TenantRoleAdmin)
	viewer := workspacePolicyCtx(7, types.TenantRoleViewer)
	in := WorkspacePolicyInput{SessionTenant: 7, Pin: SandboxPin{ConfigID: "cfg"}, Channel: "im", Supported: true, Isolated: true, Authorized: true, Writable: true, FileDelivery: true, StorageRemaining: 2000}
	resolve := func(ctx context.Context) WorkspaceDecision {
		d, err := s.ResolveWorkspacePolicy(ctx, in)
		require.NoError(t, err)
		return d
	}
	require.False(t, resolve(admin).CanRead)
	for _, edit := range []*WorkspacePolicyEdit{nil, policyPatch(0, `{"enabled":true}`)} {
		_, err := s.WorkspacePolicySettings(viewer, 7, "", edit)
		require.Error(t, err)
		_, err = s.WorkspacePolicySettings(admin, 8, "", edit)
		require.Error(t, err)
	}
	for _, patch := range []string{`{"versions":-1}`, `{"x":true}`, `null`, `{"web":1}`, `{"idle_days":999999}`} {
		_, err := s.WorkspacePolicySettings(admin, 7, "", policyPatch(0, patch))
		require.Error(t, err)
	}
	v, err := s.WorkspacePolicySettings(admin, 7, "", policyPatch(0, `{"enabled":true,"im":true,"session_bytes":1000}`))
	require.NoError(t, err)
	require.True(t, v.Preview["im"].Allowed)
	require.False(t, v.Preview["web"].Allowed)
	require.True(t, resolve(admin).CanWrite)
	require.False(t, resolve(viewer).CanWrite)
	require.True(t, resolve(viewer).CanRead)
	v, err = s.WorkspacePolicySettings(admin, 7, "cfg", policyPatch(1, `{"session_bytes":3000,"im":false,"web":true}`))
	require.NoError(t, err)
	require.False(t, v.Preview["web"].Allowed)
	require.False(t, v.Preview["im"].Allowed)
	require.Equal(t, int64(1000), v.Preview["im"].Limits["session_bytes"])
	require.Equal(t, "sandbox", resolve(admin).DeniedBy)
	_, err = s.WorkspacePolicySettings(admin, 7, "cfg", policyPatch(2, `{"im":null,"session_bytes":500}`))
	require.NoError(t, err)
	in.SessionUsed = 450
	d := resolve(admin)
	require.Equal(t, int64(50), d.Remaining)
	require.Equal(t, "sandbox", d.Sources["session_bytes"])
	_, err = s.WorkspacePolicySettings(admin, 7, "", policyPatch(3, `{"session_bytes":400}`))
	require.NoError(t, err)
	d = resolve(admin)
	require.True(t, d.CanRead)
	require.True(t, d.CanCleanup)
	require.False(t, d.CanWrite)
	require.False(t, d.CanRestoreHistory)
	require.Equal(t, int64(0), d.Remaining)
	in.SessionUsed = 0
	hard := int64(0)
	in.HardLimits.FileBytes = &hard
	require.False(t, resolve(admin).CanWrite)
	in.HardLimits.FileBytes = nil
	in.FileDelivery = false
	require.False(t, resolve(admin).CanRead)
	in.FileDelivery = true
	in.SandboxOnly = true
	require.False(t, resolve(admin).CanRead)
	in.SandboxOnly = false
	shorten := policyPatch(4, `{"idle_days":7}`)
	_, err = s.WorkspacePolicySettings(admin, 7, "", shorten)
	require.Error(t, err)
	shorten.ConfirmShorterRetention = true
	v, err = s.WorkspacePolicySettings(admin, 7, "", shorten)
	require.NoError(t, err)
	require.Equal(t, int64(7), v.Preview["im"].Limits["idle_days"])
	repo.policy = &types.TenantSandboxConfigEntity{Name: types.SandboxWorkspacePolicyConfigName}
	require.Equal(t, "scripts_disabled", resolve(admin).DeniedBy)
	repo.policy = nil
	require.NoError(t, repo.db.Exec("DROP TABLE workspace_policies").Error)
	d, err = s.ResolveWorkspacePolicy(admin, in)
	require.ErrorIs(t, err, ErrWorkspacePolicyUnavailable)
	require.False(t, d.CanRead)
}

func TestWorkspacePolicyBorrowedConfig(t *testing.T) {
	s, repo := workspacePolicyDB(t)
	ctx := workspacePolicyCtx(7, types.TenantRoleAdmin)
	lender := workspacePolicyCtx(8, types.TenantRoleOwner)
	repo.entity.TenantID = 8
	in := WorkspacePolicyInput{SessionTenant: 7, Pin: SandboxPin{ConfigID: "cfg", TenantID: 8}, Channel: "web", Supported: true, Isolated: true, Authorized: true, Writable: true, StorageRemaining: 5000}
	_, err := s.WorkspacePolicySettings(ctx, 7, "", policyPatch(0, `{"enabled":true,"web":true,"user_bytes":100}`))
	require.NoError(t, err)
	_, err = s.WorkspacePolicySettings(ctx, 7, "cfg", policyPatch(1, `{"enabled":true}`))
	require.Error(t, err)
	d, err := s.ResolveWorkspacePolicy(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "provider", d.DeniedBy)
	_, err = s.WorkspacePolicySettings(lender, 8, "", policyPatch(0, `{"enabled":true,"web":true,"user_bytes":70}`))
	require.NoError(t, err)
	_, err = s.WorkspacePolicySettings(lender, 8, "cfg", policyPatch(1, `{"user_bytes":40}`))
	require.NoError(t, err)
	in.UserUsed = 13
	d, err = s.ResolveWorkspacePolicy(ctx, in)
	require.NoError(t, err)
	require.Equal(t, uint64(7), d.OwnerTenant)
	require.Equal(t, int64(27), d.Remaining)
	require.Equal(t, int64(2), d.ProviderRevision)
	in.Channel = "im"
	in.FileDelivery = true
	d, err = s.ResolveWorkspacePolicy(ctx, in)
	require.NoError(t, err)
	require.False(t, d.CanRead)
}

func TestWorkspacePolicyConcurrentSave(t *testing.T) {
	s, _ := workspacePolicyDB(t)
	ctx := workspacePolicyCtx(7, types.TenantRoleAdmin)
	for revision := int64(0); revision < 2; revision++ {
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for _, patch := range []string{`{"im":true}`, `{"web":true}`} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := s.WorkspacePolicySettings(ctx, 7, "", policyPatch(revision, patch))
				results <- err
			}()
		}
		wg.Wait()
		close(results)
		conflicts := 0
		for err := range results {
			if err != nil {
				var appErr *apperrors.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, apperrors.NewConflictError("").Code, appErr.Code)
				conflicts++
			}
		}
		require.Equal(t, 1, conflicts)
		v, err := s.WorkspacePolicySettings(ctx, 7, "", nil)
		require.NoError(t, err)
		require.Equal(t, revision+1, v.Revision)
	}
}
