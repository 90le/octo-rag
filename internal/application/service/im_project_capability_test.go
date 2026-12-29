package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"
)

func imProjectCapabilityFixture(t *testing.T) (*imWorkspaceTestFixture, IMProjectCapabilityInput) {
	t.Helper()
	f := newIMWorkspaceTestFixture(t)
	require.NoError(t, f.db.Exec(`CREATE TABLE im_channels (
		id TEXT PRIMARY KEY, tenant_id INTEGER, platform TEXT, enabled BOOLEAN,
		agent_id TEXT, deleted_at DATETIME
	)`).Error)
	require.NoError(t, f.db.Exec(
		`INSERT INTO im_channels(id,tenant_id,platform,enabled,agent_id,deleted_at) VALUES ('channel-7',7,'octo',1,'agent-a',NULL)`,
	).Error)
	return f, IMProjectCapabilityInput{
		TenantID: 7, ChannelID: "channel-7", AgentID: "agent-a", FileDelivery: true,
	}
}

type projectStorageResolver struct {
	interfaces.StorageBackendResolver
	files interfaces.FileService
}

func (r projectStorageResolver) ResolveFileService(_ context.Context, tenant *types.Tenant, id, provider, base string) (interfaces.FileService, string, error) {
	if tenant.ID != 7 || id != "" || provider != "" || base != "" {
		return nil, "", ErrWorkspaceUnavailable
	}
	return r.files, "", nil
}

func TestIMProjectCapabilityChecksActiveStorage(t *testing.T) {
	f, in := imProjectCapabilityFixture(t)
	ctx := t.Context()
	in.Files = f.files
	require.True(t, ResolveIMProjectCapability(ctx, f.db, f.policy, in))
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group", ProjectOnly: true})
	for _, backend := range []interfaces.FileService{
		nonWorkspaceFileService{f.files}, filesvc.NewBackendScopedFileService("named-s3", filesvc.NewDummyFileService()),
	} {
		in.StorageResolver = projectStorageResolver{files: backend}
		require.False(t, ResolveIMProjectCapability(ctx, f.db, f.policy, in))
	}
	_, err := ResolveIMWorkspaceProject(actor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	in.StorageResolver = projectStorageResolver{files: f.files}
	require.True(t, ResolveIMProjectCapability(ctx, f.db, f.policy, in))
	_, _, err = EnsureIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	_, _, err = EnsureIMWorkspaceProject(actor.ctx, f.db, nonWorkspaceFileService{f.files}, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestResolveIMProjectCapabilityUsesServerPolicyAndExplicitDelivery(t *testing.T) {
	f, in := imProjectCapabilityFixture(t)
	require.True(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in))

	in.FileDelivery = false
	require.False(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in),
		"first-release issuance must require the explicit file-delivery channel gate")
	in.FileDelivery = true

	// Channel membership/authorization is an admission prerequisite, not a
	// project capability inferred from Shell or Skills. A disabled channel
	// must fail closed even when the agent has sandbox switches enabled.
	require.NoError(t, f.db.Exec(`UPDATE im_channels SET enabled=0 WHERE id='channel-7'`).Error)
	require.False(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in))
	require.NoError(t, f.db.Exec(`UPDATE im_channels SET enabled=1 WHERE id='channel-7'`).Error)

	// Workspace policy controls the IM channel independently.
	_, err := f.policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "",
		policyPatch(1, `{"im":false}`))
	require.NoError(t, err)
	require.False(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in))
	rev := int64(2)
	_, err = f.policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "",
		policyPatch(rev, `{"im":true}`))
	require.NoError(t, err)
	require.True(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in))

	// Docker isolation and the workspace script kill switch are required.
	now := time.Now().UTC()
	require.NoError(t, f.db.Model(&types.TenantSandboxConfigEntity{}).
		Where("tenant_id=? AND id=?", 7, "cfg-7").Update("cordoned_at", now).Error)
	require.False(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in))
	require.NoError(t, f.db.Model(&types.TenantSandboxConfigEntity{}).
		Where("tenant_id=? AND id=?", 7, "cfg-7").Update("cordoned_at", nil).Error)
	require.NoError(t, f.policy.SetWorkspaceScriptsDisabled(context.Background(), 7, true))
	require.False(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in))
	require.NoError(t, f.policy.SetWorkspaceScriptsDisabled(context.Background(), 7, false))

	require.NoError(t, f.db.Model(&types.TenantSandboxConfigEntity{}).
		Where("tenant_id=? AND id=?", 7, "cfg-7").Updates(map[string]any{
		"sandbox_type": "cube",
		"config":       &types.TenantSandboxConfig{SandboxType: "cube"},
	}).Error)
	require.False(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, in))

	// A different tenant cannot borrow the channel or config.
	wrongTenant := in
	wrongTenant.TenantID = 8
	require.False(t, ResolveIMProjectCapability(context.Background(), f.db, f.policy, wrongTenant))
}

func TestIMProjectCapabilityNamedBackends(t *testing.T) {
	f, in, resolver := namedProjectFixture(t)
	in.Files = f.files // A failed resolution must never fall back to env local.
	for _, catalog := range []bool{true, false} {
		if !catalog {
			resolver = NewStorageBackendService(resolver.repo, f.db)
		}
		in.StorageResolver = resolver
		for _, id := range []string{"backend-a", "named-s3", "disabled", "other-tenant"} {
			setProjectDefault(t, f, id)
			require.Equal(t, id == "backend-a", ResolveIMProjectCapability(t.Context(), f.db, f.policy, in),
				"backend=%s catalog=%t", id, catalog)
		}
	}
}

type projectStorageProbe struct {
	interfaces.FileService
	workspaceDriver
	free     int64
	writeErr error
}

func (p projectStorageProbe) WorkspaceWritable(context.Context) error { return p.writeErr }

func (p projectStorageProbe) WorkspaceFreeBytes(context.Context) (int64, error) {
	return p.free, nil
}

func TestIMProjectCapabilityDenialLogs(t *testing.T) {
	f, in := imProjectCapabilityFixture(t)
	log, hook := logtest.NewNullLogger()
	ctx := context.WithValue(t.Context(), types.LoggerContextKey, logrus.NewEntry(log))
	check := func(input IMProjectCapabilityInput, reason string) {
		t.Helper()
		hook.Reset()
		require.False(t, ResolveIMProjectCapability(ctx, f.db, f.policy, input))
		entry := hook.LastEntry()
		require.NotNil(t, entry)
		require.Equal(t, logrus.InfoLevel, entry.Level)
		require.Equal(t, "[IM][Project] capability denied: reason="+reason, entry.Message)
	}
	bad := in
	bad.ChannelID = " private/input"
	check(bad, "invalid_input")
	bad.ChannelID = "unlisted-channel"
	check(bad, "channel_unavailable")
	bad = in
	bad.FileDelivery = false
	check(bad, "file_delivery_disabled")
	bad = in
	bad.StorageResolver = projectStorageResolver{}
	check(bad, "storage_resolve_failed")
	bad.StorageResolver = projectStorageResolver{files: filesvc.NewBackendScopedFileService("private-storage", filesvc.NewDummyFileService())}
	check(bad, "storage_unsupported")

	probe := projectStorageProbe{FileService: f.files, workspaceDriver: f.files.(workspaceDriver)}
	bad = in
	bad.Files = &probe
	// Zero free space must not revoke live revalidation during an active turn commit.
	require.True(t, ResolveIMProjectCapability(ctx, f.db, f.policy, bad))
	probe.free = -1
	check(bad, "storage_unavailable")
	probe.free = 1024
	require.True(t, ResolveIMProjectCapability(ctx, f.db, f.policy, bad))
	probe.writeErr = &os.PathError{Op: "access", Path: f.root, Err: os.ErrPermission}
	check(bad, "storage_unavailable")
	require.Len(t, hook.AllEntries(), 1)

	require.NoError(t, f.policy.SetWorkspaceScriptsDisabled(ctx, 7, true))
	check(in, "policy_denied denied_by=scripts_disabled")
}

func TestIMProjectCapabilityRequiresReachableNamedRoot(t *testing.T) {
	f, in, resolver := namedProjectFixture(t)
	config := types.StorageBackendConfig{PathPrefix: "uninitialized-prefix"}
	require.NoError(t, f.db.Model(&types.StorageBackend{}).Where("id = ?", "backend-a").Update("config", config).Error)
	root := filepath.Join(f.root, config.PathPrefix)
	log, hook := logtest.NewNullLogger()
	ctx := context.WithValue(t.Context(), types.LoggerContextKey, logrus.NewEntry(log))
	require.False(t, ResolveIMProjectCapability(ctx, f.db, f.policy, in))
	require.NotNil(t, hook.LastEntry())
	require.Equal(t, "[IM][Project] capability denied: reason=storage_unavailable", hook.LastEntry().Message)
	require.NoDirExists(t, root)

	require.NoError(t, os.WriteFile(root, []byte("not a directory"), 0o600))
	// Some platforms reject a file in the capacity probe itself. Also use
	// the parent directory's capacity to isolate the connectivity check.
	files := namedProjectFiles(t, resolver, "")
	withCapacity := in
	withCapacity.StorageResolver = projectStorageResolver{files: struct {
		interfaces.FileService
		workspaceDriver
		imWorkspaceFreeBytes
	}{files, files.(workspaceDriver), f.files.(imWorkspaceFreeBytes)}}
	for _, input := range []IMProjectCapabilityInput{in, withCapacity} {
		hook.Reset()
		require.False(t, ResolveIMProjectCapability(ctx, f.db, f.policy, input))
		require.NotNil(t, hook.LastEntry())
		require.Equal(t, "[IM][Project] capability denied: reason=storage_unavailable", hook.LastEntry().Message)
	}
	require.NoError(t, os.Remove(root))

	require.NoError(t, os.Mkdir(root, 0o700))
	require.True(t, ResolveIMProjectCapability(ctx, f.db, f.policy, in))
	require.NoFileExists(t, filepath.Join(root, ".octo-workspace-volume"))
}
