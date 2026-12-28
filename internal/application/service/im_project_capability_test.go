package service

import (
	"context"
	"testing"
	"time"

	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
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
		nonWorkspaceFileService{f.files}, filesvc.NewBackendScopedFileService("named", filesvc.NewLocalFileService(t.TempDir(), "")),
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
