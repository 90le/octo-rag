package session

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

type managedSendBackend struct {
	repository.TenantSandboxConfigRepository
	sandbox.Manager
	calls           []string
	holds, releases int
}

func (b *managedSendBackend) GetByID(_ context.Context, tenant uint64, id string) (*types.TenantSandboxConfigEntity, error) {
	profile := "office"
	if id == "B" {
		profile = "data"
	}
	return &types.TenantSandboxConfigEntity{ID: id, TenantID: tenant, SandboxType: "docker", Config: &types.TenantSandboxConfig{
		SandboxType: "docker", ManagedProfile: profile, Docker: &types.DockerSandboxConfig{Image: "approved@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	}}, nil
}

func (b *managedSendBackend) Resolve(_ context.Context, _ uint64, id string) (sandbox.Manager, error) {
	b.calls = append(b.calls, id)
	return b, nil
}

func (*managedSendBackend) WorkspaceScriptsDisabled(context.Context, uint64) (bool, error) {
	return false, nil
}
func (*managedSendBackend) GetType() sandbox.SandboxType { return sandbox.SandboxTypeDocker }
func (b *managedSendBackend) BeginSessionTurn(ctx context.Context, _ string) (context.Context, func(), error) {
	b.holds++
	return ctx, func() { b.releases++ }, nil
}

func TestManagedSandboxHTTPSendLease(t *testing.T) {
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	require.NoError(t, db.AutoMigrate(&types.Session{}))
	require.NoError(t, db.Exec("CREATE TABLE im_channel_sessions (session_id TEXT,platform TEXT)").Error)
	require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{"id": "s", "tenant_id": uint64(7), "user_id": "owner", "owner_auth_source": types.AuthSourceWeb}).Error)
	b := &managedSendBackend{}
	pinner := service.NewSessionSandboxPinner(db)
	h := &Handler{sessionService: service.NewSessionService(&config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, b, pinner, b, service.HostSandboxManager{}, nil, b, nil, service.NewSessionBusyGate(), nil)}
	ctx := context.WithValue(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), types.UserIDContextKey, "owner")
	ctx = types.WithPrincipalAuthSource(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"}), types.AuthSourceWeb)
	req := &qaRequestContext{
		ctx: ctx, sessionID: "s", session: &types.Session{ID: "s", TenantID: 7, UserID: "owner", OwnerAuthSource: types.AuthSourceWeb},
		customAgent:      &types.CustomAgent{ID: "agent", TenantID: 7, CreatedBy: "owner", Config: types.CustomAgentConfig{SandboxConfigID: "A", ManagedSandbox: &types.ManagedSandboxSelection{Profile: "data", CandidateIDs: []string{"B"}}}},
		assistantMessage: &types.Message{ID: "answer"},
	}
	_, release, ok := h.holdQATurn(ctx, req)
	require.True(t, ok)
	defer release()
	require.True(t, req.buildQARequest().TurnLeaseHeld)
	require.Equal(t, []string{"B"}, b.calls)
	require.Equal(t, 1, b.holds)
	pin, err := pinner.Read(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, "B", pin.ConfigID)
	require.Equal(t, "A", req.customAgent.Config.SandboxConfigID)
	release()
	require.Equal(t, 1, b.releases)
}
