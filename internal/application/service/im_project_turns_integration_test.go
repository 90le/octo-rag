//go:build docker_integration

package service

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type imProjectDockerChecker struct {
	tenant  uint64
	session string
}

func (c imProjectDockerChecker) SessionExists(_ context.Context, key sandbox.SessionSandboxKey) (bool, error) {
	return c.tenant == key.TenantID && c.session == key.SessionID, nil
}

type imProjectDockerLoader struct {
	config *types.TenantSandboxConfig
}

func (l imProjectDockerLoader) Load(context.Context, uint64, string) (sandbox.ResolvedTenantSandboxConfig, error) {
	return sandbox.ResolvedTenantSandboxConfig{Found: true, Config: l.config}, nil
}

func projectDockerFence(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject {
		return types.ErrIMSandboxDenied
	}
	return grant.Revalidate(ctx)
}

func TestDockerIMProjectTurnManagerIntegration(t *testing.T) {
	image := strings.TrimSpace(os.Getenv("DOCKER_INTEGRATION_IMAGE"))
	cleanImage := strings.TrimSpace(os.Getenv(sandbox.IMTrustedImageEnv))
	if image == "" || cleanImage == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("Docker project integration requires DOCKER_INTEGRATION_IMAGE and OCTO_IM_SANDBOX_CLEAN_IMAGE_ID")
		}
		t.Skip("Docker integration image is not configured")
	}
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	cfg := sandbox.DefaultConfig()
	cfg.Type = sandbox.SandboxTypeDocker
	cfg.DockerImage = image
	cfg.DockerHost = strings.TrimSpace(os.Getenv("DOCKER_INTEGRATION_HOST"))
	cfg.DefaultTimeout = 2 * time.Minute

	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-project"})
	ctx := actor.ctx
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowProject = true, true
	ctx = types.WithIMSandboxGrant(ctx, grant)
	identity, ok := types.IMWorkspaceIdentityFromContext(ctx)
	require.True(t, ok)
	identity.Project = true
	ctx = types.WithIMWorkspaceIdentity(ctx, identity)
	ctx = types.WithSandboxTenantID(ctx, 7)
	pinner := NewSessionSandboxPinner(f.db)
	validated, err := validateIMSandboxPin(ctx, pinner, actor.session, false)
	require.NoError(t, err)
	ctx, err = validated.withBaseline(ctx)
	require.NoError(t, err)
	ctx = types.WithIMSandboxPolicy(ctx, strings.Repeat("a", 64))
	ctx = context.WithValue(ctx, imSandboxFreshTurnKey{}, true)

	resolver, err := sandbox.NewTenantSandboxResolver(sandbox.TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: sandbox.NewDisabledManager(),
		Store:   sandbox.NewMemorySessionSandboxBindingStore(),
		Checker: imProjectDockerChecker{tenant: 7, session: actor.session},
		Loader: imProjectDockerLoader{config: &types.TenantSandboxConfig{
			SandboxType: "docker",
			Docker:      &types.DockerSandboxConfig{Image: image, Host: cfg.DockerHost, NetworkMode: "none"},
		}},
	})
	require.NoError(t, err)
	manager := NewIMProjectTurnManager(
		f.db, f.files, nil, pinner, resolver, sandbox.NewDisabledManager(), f.policy, nil,
	)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if resolved, err := resolver.Resolve(cleanup, 7, "cfg-7"); err == nil {
			if backend, ok := resolved.(*sandbox.SessionBoundManager); ok {
				_ = backend.DestroySession(cleanup, actor.session)
			}
		}
	}()

	// A legacy pin has no stored owner yet. The production resolver must bind
	// the session tenant before workspace admission compares physical pins.
	guard, _, pin, err := manager.guard(ctx)
	require.NoError(t, err)
	store, scope, err := EnsureIMWorkspaceProject(ctx, f.db, f.files, nil, manager.admission(f.files, pin))
	require.NoError(t, err)
	first, err := manager.Begin(ctx, IMProjectTurnStart{
		TurnID: "turn-1", LeaseID: "lease-1", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	ctx = first.Apply(ctx)
	result, err := guard.ExecShellCommand(
		ctx, actor.session, "mkdir -p /workspace/project && printf 'first' > /workspace/project/note.txt",
		"/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	manifest, changed, err := first.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "first", func() string {
		var out bytes.Buffer
		require.NoError(t, store.StageFile(ctx, scope, manifest.RevisionID, manifest.Files[0].FileID, &out))
		return out.String()
	}())

	// The same session, config and policy receive a clean working copy on the
	// next turn after the old container was stopped and quiesced.
	ctx2 := actor.ctx
	grant2, _ := types.IMSandboxGrantFromContext(ctx2)
	grant2.AllowShell, grant2.AllowProject = true, true
	grant2.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx2 = types.WithIMSandboxGrant(ctx2, grant2)
	identity2, _ := types.IMWorkspaceIdentityFromContext(ctx2)
	identity2.Project = true
	ctx2 = types.WithIMWorkspaceIdentity(ctx2, identity2)
	ctx2 = types.WithSandboxTenantID(ctx2, 7)
	ctx2 = types.WithIMSandboxPolicy(ctx2, strings.Repeat("a", 64))
	validated2, err := validateIMSandboxPin(ctx2, pinner, actor.session, false)
	require.NoError(t, err)
	ctx2, err = validated2.withBaseline(ctx2)
	require.NoError(t, err)
	ctx2, err = prepareIMSandboxBinding(ctx2, pinner, resolver, actor.session)
	require.NoError(t, err)
	ctx2 = context.WithValue(ctx2, imSandboxFreshTurnKey{}, true)

	second, err := manager.Begin(ctx2, IMProjectTurnStart{
		TurnID: "turn-2", LeaseID: "lease-2", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	ctx2 = second.Apply(ctx2)
	guard2, _, _, err := manager.guard(ctx2)
	require.NoError(t, err)
	result, err = guard2.ExecShellCommand(
		ctx2, actor.session, "printf 'second' > /workspace/project/note.txt",
		"/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	manifest2, changed, err := second.Finish(ctx2)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotEqual(t, manifest.RevisionID, manifest2.RevisionID)
	require.Equal(t, "second", func() string {
		var out bytes.Buffer
		require.NoError(t, store.StageFile(ctx2, scope, manifest2.RevisionID, manifest2.Files[0].FileID, &out))
		return out.String()
	}())

	// Re-entering the already committed assistant turn must report the durable
	// receipt before touching a container, model or new revision.
	replayed, err := manager.Begin(ctx2, IMProjectTurnStart{
		TurnID: "turn-2", LeaseID: "lease-replay", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	require.True(t, replayed.AlreadyExecuted())
	head, err := store.Read(ctx2, scope, "")
	require.NoError(t, err)
	require.Equal(t, manifest2.RevisionID, head.RevisionID)

	// Removing a restored base file must preserve the old revision rather than
	// producing an implicit deletion.
	ctx3 := actor.ctx
	grant3, _ := types.IMSandboxGrantFromContext(ctx3)
	grant3.AllowShell, grant3.AllowProject = true, true
	grant3.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx3 = types.WithIMSandboxGrant(ctx3, grant3)
	identity3, _ := types.IMWorkspaceIdentityFromContext(ctx3)
	identity3.Project = true
	ctx3 = types.WithIMWorkspaceIdentity(ctx3, identity3)
	ctx3 = types.WithSandboxTenantID(ctx3, 7)
	ctx3 = types.WithIMSandboxPolicy(ctx3, strings.Repeat("a", 64))
	validated3, err := validateIMSandboxPin(ctx3, pinner, actor.session, false)
	require.NoError(t, err)
	ctx3, err = validated3.withBaseline(ctx3)
	require.NoError(t, err)
	ctx3, err = prepareIMSandboxBinding(ctx3, pinner, resolver, actor.session)
	require.NoError(t, err)
	ctx3 = context.WithValue(ctx3, imSandboxFreshTurnKey{}, true)
	third, err := manager.Begin(ctx3, IMProjectTurnStart{
		TurnID: "turn-3", LeaseID: "lease-3", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	ctx3 = third.Apply(ctx3)
	guard3, _, _, err := manager.guard(ctx3)
	require.NoError(t, err)
	result, err = guard3.ExecShellCommand(
		ctx3, actor.session, "rm -- /workspace/project/note.txt",
		"/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	_, _, err = third.Finish(ctx3)
	require.Error(t, err)
	head, err := store.Read(ctx3, scope, "")
	require.NoError(t, err)
	require.Equal(t, manifest2.RevisionID, head.RevisionID)
}
