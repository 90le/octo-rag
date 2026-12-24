package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
)

type workspaceConfigFixture struct {
	*fakeConfigRepo
	disabledTenant uint64
	db             *gorm.DB
}

func (r *workspaceConfigFixture) GormDB() *gorm.DB { return r.db }

func (r *workspaceConfigFixture) ListByTenant(ctx context.Context, tenant uint64) ([]*types.TenantSandboxConfigEntity, error) {
	if tenant == r.disabledTenant {
		return []*types.TenantSandboxConfigEntity{{TenantID: tenant, Name: types.SandboxWorkspacePolicyConfigName}}, nil
	}
	return r.fakeConfigRepo.ListByTenant(ctx, tenant)
}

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
	in.Project = true
	require.True(t, resolve(admin).CanRead, "project capability must not require file delivery")
	require.True(t, resolve(admin).CanWrite)
	in.nativeWriter = true
	viewerCtx := context.WithValue(workspacePolicyCtx(7, types.TenantRoleViewer), types.SessionTenantIDContextKey, uint64(7))
	require.True(t, resolve(viewerCtx).CanWrite, "project-only synthetic IM writer must be allowed")
	in.nativeWriter = false
	in.Project = false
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

func TestIMProjectPolicyAllowsProjectWithoutDelivery(t *testing.T) {
	s, _ := workspacePolicyDB(t)
	admin := workspacePolicyCtx(7, types.TenantRoleAdmin)
	_, err := s.WorkspacePolicySettings(admin, 7, "", policyPatch(0, `{"enabled":true,"im":true}`))
	require.NoError(t, err)
	in := WorkspacePolicyInput{
		SessionTenant: 7, Pin: SandboxPin{ConfigID: "cfg"}, Channel: "im",
		Supported: true, Isolated: true, Authorized: true, Writable: true,
		StorageRemaining: 2000,
	}
	d, err := s.ResolveWorkspacePolicy(admin, in)
	require.NoError(t, err)
	require.False(t, d.CanRead, "delivery-only policy is not a project capability")
	in.Project = true
	d, err = s.ResolveWorkspacePolicy(admin, in)
	require.NoError(t, err)
	require.True(t, d.CanRead)
	require.True(t, d.CanWrite)
	in.nativeWriter = true
	viewer := context.WithValue(workspacePolicyCtx(7, types.TenantRoleViewer), types.SessionTenantIDContextKey, uint64(7))
	d, err = s.ResolveWorkspacePolicy(viewer, in)
	require.NoError(t, err)
	require.True(t, d.CanWrite, "the synthetic IM project writer needs a project path, not delivery")
}

func TestWorkspacePolicyBorrowedConfig(t *testing.T) {
	s, repo := workspacePolicyDB(t)
	ctx := workspacePolicyCtx(7, types.TenantRoleAdmin)
	lender := workspacePolicyCtx(8, types.TenantRoleOwner)
	repo.entity.TenantID = 8
	require.NoError(t, repo.db.AutoMigrate(&types.TenantMember{}))
	member := types.TenantMember{TenantID: 7, UserID: "operator", Role: types.TenantRoleContributor, Status: types.TenantMemberStatusActive}
	require.NoError(t, repo.db.Create(&member).Error)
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
	require.True(t, d.CanWrite)
	borrowed := context.WithValue(lender, types.SessionTenantIDContextKey, uint64(7))
	resolve := func(request context.Context) WorkspaceDecision {
		result, err := s.ResolveWorkspacePolicy(request, in)
		require.NoError(t, err)
		return result
	}
	require.True(t, resolve(borrowed).CanWrite)
	require.Equal(t, uint64(7), resolve(borrowed).OwnerTenant)
	require.Equal(t, int64(27), resolve(borrowed).Remaining)
	_, err = s.WorkspacePolicySettings(borrowed, 8, "", nil)
	require.Error(t, err)
	for _, id := range []uint64{7, 8} {
		repo.disabledTenant = id
		require.Equal(t, "scripts_disabled", resolve(borrowed).DeniedBy)
	}
	repo.disabledTenant = 0
	third := context.WithValue(workspacePolicyCtx(9, types.TenantRoleOwner), types.SessionTenantIDContextKey, uint64(7))
	require.Equal(t, "tenant", resolve(third).DeniedBy)
	in.Pin.TenantID = 9
	require.Equal(t, "tenant", resolve(borrowed).DeniedBy)
	in.Pin.TenantID = 8
	readOnly := context.WithValue(borrowed, types.TenantRoleContextKey, types.TenantRoleViewer)
	require.False(t, resolve(readOnly).CanWrite)
	require.NoError(t, repo.db.Model(&member).Update("role", types.TenantRoleViewer).Error)
	d = resolve(borrowed)
	require.True(t, d.CanRead)
	require.False(t, d.CanWrite)
	require.False(t, d.CanCleanup)
	require.False(t, d.CanRestoreHistory)
	require.NoError(t, repo.db.Model(&member).Update("status", types.TenantMemberStatusSuspended).Error)
	require.Equal(t, "membership", resolve(borrowed).DeniedBy)
	in.Channel = "im"
	in.FileDelivery = true
	d, err = s.ResolveWorkspacePolicy(ctx, in)
	require.NoError(t, err)
	require.False(t, d.CanRead)
}

func TestWorkspacePolicyHonorsCordonLease(t *testing.T) {
	s, repo := workspacePolicyDB(t)
	ctx := workspacePolicyCtx(7, types.TenantRoleAdmin)
	_, err := s.WorkspacePolicySettings(ctx, 7, "", policyPatch(0, `{"enabled":true,"web":true}`))
	require.NoError(t, err)
	in := WorkspacePolicyInput{SessionTenant: 7, Pin: SandboxPin{ConfigID: "cfg"}, Channel: "web", Supported: true, Isolated: true, Authorized: true, Writable: true, StorageRemaining: 20}
	now := time.Now()
	repo.entity.CordonedAt = &now
	patch := policyPatch(1, `{"file_bytes":10}`)
	for _, edit := range []*WorkspacePolicyEdit{nil, patch} {
		_, err = s.WorkspacePolicySettings(ctx, 7, "cfg", edit)
		require.Error(t, err)
	}
	d, err := s.ResolveWorkspacePolicy(ctx, in)
	require.ErrorIs(t, err, ErrWorkspacePolicyUnavailable)
	require.False(t, d.CanRead)
	expired := now.Add(-types.SandboxCordonLease - time.Second)
	repo.entity.CordonedAt = &expired
	v, err := s.WorkspacePolicySettings(ctx, 7, "cfg", nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), v.Revision)
	_, err = s.WorkspacePolicySettings(ctx, 7, "cfg", patch)
	require.NoError(t, err)
	d, err = s.ResolveWorkspacePolicy(ctx, in)
	require.NoError(t, err)
	require.True(t, d.CanWrite)
	require.Equal(t, int64(10), d.Limits["file_bytes"])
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

func TestWorkspacePolicyPreviewDoesNotSave(t *testing.T) {
	s, repo := workspacePolicyDB(t)
	admin := workspacePolicyCtx(7, types.TenantRoleAdmin)
	edit := policyPatch(0, `{"enabled":true,"im":true,"web":true,"idle_days":5,"file_bytes":123}`)
	edit.PreviewOnly = true
	view, err := s.WorkspacePolicySettings(admin, 7, "", edit)
	require.NoError(t, err)
	require.True(t, view.ShorterRetention)
	require.True(t, view.Preview["im"].Allowed)
	require.Equal(t, int64(123), view.Preview["im"].Limits["file_bytes"])
	require.Equal(t, "workspace", view.Preview["web"].Sources["file_bytes"])
	current, err := s.WorkspacePolicySettings(admin, 7, "", nil)
	require.NoError(t, err)
	require.Zero(t, current.Revision)
	require.Nil(t, current.Defaults.Enabled)
	require.False(t, current.Preview["im"].Allowed)
	_, err = s.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleViewer), 7, "", edit)
	require.Error(t, err)
	_, err = s.WorkspacePolicySettings(admin, 7, "", policyPatch(0, `{"enabled":true,"web":true,"im":true}`))
	require.NoError(t, err)
	_, err = s.WorkspacePolicySettings(admin, 7, "", edit)
	require.Error(t, err)
	repo.entity.Config.SandboxType = "e2b"
	current, err = s.WorkspacePolicySettings(admin, 7, "cfg", nil)
	require.NoError(t, err)
	require.Equal(t, "e2b", current.Backend)
	require.Equal(t, "backend", current.Preview["im"].DeniedBy)
	require.True(t, current.Preview["web"].Allowed)
}

func TestWorkspacePolicyScopeBoundToRead(t *testing.T) {
	s, _ := workspacePolicyDB(t)
	admin := workspacePolicyCtx(7, types.TenantRoleAdmin)
	otherTenant := workspacePolicyCtx(8, types.TenantRoleAdmin)
	otherUser := context.WithValue(admin, types.UserIDContextKey, "other")
	view, err := s.WorkspacePolicySettings(admin, 7, "", nil)
	require.NoError(t, err)
	require.Equal(t, &WorkspacePolicyScope{Tenant: "7", Actor: "operator"}, view.Scope)
	edit := policyPatch(0, `{"enabled":true}`)
	edit.ExpectedScope = view.Scope
	for _, preview := range []bool{true, false} {
		edit.PreviewOnly = preview
		for _, tc := range []struct {
			ctx    context.Context
			tenant uint64
			config string
		}{{otherTenant, 8, ""}, {otherUser, 7, ""}, {admin, 7, "cfg"}} {
			_, err = s.WorkspacePolicySettings(tc.ctx, tc.tenant, tc.config, edit)
			var appErr *apperrors.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, 403, appErr.HTTPCode)
		}
		check, err := s.WorkspacePolicySettings(otherTenant, 8, "", nil)
		require.NoError(t, err)
		require.Zero(t, check.Revision)
		result, err := s.WorkspacePolicySettings(admin, 7, "", edit)
		require.NoError(t, err)
		require.Equal(t, view.Scope, result.Scope)
		if preview {
			edit.PreviewToken = result.PreviewToken
		}
	}
	current, err := s.WorkspacePolicySettings(admin, 7, "", nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), current.Revision)
}

func TestWorkspacePreviewDetectsScriptAndBackendDrift(t *testing.T) {
	s, repo := workspacePolicyDB(t)
	ctx := workspacePolicyCtx(7, types.TenantRoleAdmin)
	read, err := s.WorkspacePolicySettings(ctx, 7, "cfg", nil)
	require.NoError(t, err)
	edit := policyPatch(0, `{"web":true}`)
	edit.ExpectedScope = read.Scope
	edit.PreviewOnly = true
	preview, err := s.WorkspacePolicySettings(ctx, 7, "cfg", edit)
	require.NoError(t, err)
	require.NotEmpty(t, preview.PreviewToken)
	edit.PreviewOnly = false
	conflict := func() {
		_, err := s.WorkspacePolicySettings(ctx, 7, "cfg", edit)
		var appErr *apperrors.AppError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, 409, appErr.HTTPCode)
	}
	conflict()
	edit.PreviewToken = preview.PreviewToken
	repo.disabledTenant = 7
	conflict()
	repo.disabledTenant = 0
	repo.entity.UpdatedAt = time.Now()
	conflict()
	repo.entity.UpdatedAt = time.Time{}
	repo.entity.Config.SandboxType = "e2b"
	conflict()
	repo.entity.Config.SandboxType = "docker"
	edit.Patch = json.RawMessage(`{"im":true}`)
	conflict()
	edit.Patch = json.RawMessage(`{"web":true}`)
	saved, err := s.WorkspacePolicySettings(ctx, 7, "cfg", edit)
	require.NoError(t, err)
	require.Equal(t, int64(1), saved.Revision)
}
