package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

type imBindingFixture struct {
	ctx    context.Context
	key    SessionSandboxKey
	mgr    *SessionBoundManager
	engine *imBindingEngine
}

type imBindingEngine struct {
	*imFixtureEngine
	executed  []string
	casDigest string
}

func (e *imBindingEngine) ContainerCreate(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	e.createdID = "web"
	if options.Config.Labels[remoteMetadataIMPolicy] != "" {
		e.createdID = fmt.Sprintf("im-%d", len(e.created)+1)
	}
	return e.imFixtureEngine.ContainerCreate(ctx, options)
}

func (e *imBindingEngine) ExecCreate(ctx context.Context, id string, opts client.ExecCreateOptions) (client.ExecCreateResult, error) {
	e.executed = append(e.executed, id)
	e.execStdout = "im content"
	if slices.Contains(opts.Cmd, atomicWorkspaceHelper) && slices.Contains(opts.Cmd, "/usr/local/bin/python3") {
		e.execStdout = e.casDigest
	}
	if id == "web" {
		e.execStdout = "private Web content"
	}
	return e.fakeDockerEngine.ExecCreate(ctx, id, opts)
}

// IM placement is not a second SQL session. Both the initial lookup and the
// post-create existence check must use the trusted, original session ID.
type imOriginalSession struct{ key SessionSandboxKey }

func (s imOriginalSession) SessionExists(_ context.Context, key SessionSandboxKey) (bool, error) {
	if key != s.key {
		return false, errors.New("checked a physical sandbox address instead of the session")
	}
	return true, nil
}

func newIMBindingFixture(t *testing.T) *imBindingFixture {
	t.Helper()
	key := SessionSandboxKey{TenantID: 7, SessionID: "session"}
	imageID, policy := "sha256:"+strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv(IMTrustedImageEnv, imageID)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, key.TenantID)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ctx = types.WithSessionID(ctx, key.SessionID)
	ctx = types.WithIMSandboxPolicy(ctx, policy)
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID: key.SessionID, TenantID: key.TenantID, ConfigID: "cfg", AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	})
	engine := &imBindingEngine{imFixtureEngine: &imFixtureEngine{fakeDockerEngine: newFakeDockerEngine(), imageID: imageID}}
	f := &imBindingFixture{ctx: ctx, key: key, engine: engine}
	f.mgr = f.resolve(t, true)
	return f
}

func (f *imBindingFixture) resolve(t *testing.T, im bool) *SessionBoundManager {
	t.Helper()
	cfg := &Config{
		Type: SandboxTypeDocker, DockerImage: f.engine.imageID, DockerNetworkMode: "none",
		DockerCPULimit: IMMaxCPU, DockerMemoryBytes: IMMaxMemoryBytes,
		DockerPidsLimit: IMMaxPIDs, DefaultTimeout: IMMaxCommandTime,
	}
	settings, err := dockerSettingsFromConfig(cfg)
	require.NoError(t, err)
	settings.IdleTTL = 0
	docker := newDockerRemoteClientWithAPI(f.engine, settings)
	if im {
		docker.restrictToIM()
	}
	var store SessionSandboxBindingStore = NewMemorySessionSandboxBindingStore()
	if f.mgr != nil {
		store = f.mgr.bindings
	}
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config: cfg, Client: docker, Store: store,
		Checker: imOriginalSession{f.key}, ConfigID: "cfg", ConfigTenantID: f.key.TenantID,
		SkipHealthProbe: true, IMDiskVerifier: imTestDiskVerifier{},
	})
	require.NoError(t, err)
	if im {
		mgr.lifecycle.createRequest.Metadata = map[string]string{remoteMetadataIMPolicy: types.IMSandboxPolicyFromContext(f.ctx)}
	}
	return mgr
}

func (f *imBindingFixture) bindOrdinary(t *testing.T, key SessionSandboxKey) SessionSandboxBinding {
	t.Helper()
	binding := f.mgr.lifecycle.newBinding(key, "web", "web-image", "", time.Now())
	labels := f.mgr.lifecycle.metadata(key)
	labels[dockerManagedLabel] = "true"
	f.engine.inspect["web"] = container.InspectResponse{
		ID: "web", Image: "web-image",
		Config: &container.Config{Image: "web-image", Labels: labels},
		State:  &container.State{Running: true, Status: "running"},
	}
	created, err := f.mgr.bindings.Create(f.ctx, key, binding)
	require.NoError(t, err)
	require.True(t, created)
	return binding
}

func TestIMBindingQuiesceNeverStopsOrdinaryDocker(t *testing.T) {
	f := newIMBindingFixture(t)
	before := f.bindOrdinary(t, f.key)
	_, err := f.mgr.QuiesceIMSession(f.ctx, f.key.SessionID, func(context.Context) error { return nil })
	require.Empty(t, f.engine.stopped, "Web container must not be stopped by IM preparation")
	require.Empty(t, f.engine.removed)
	require.Empty(t, f.engine.started)
	require.Empty(t, f.engine.execOptions)
	require.True(t, f.engine.inspect["web"].State.Running)
	after, readErr := f.mgr.bindings.Get(f.ctx, f.key)
	require.NoError(t, readErr)
	require.Equal(t, &before, after)
	require.ErrorIs(t, err, ErrIMSandboxNotFound)
}

func TestIMBindingEmptyAddressCreatesNoWebBinding(t *testing.T) {
	f := newIMBindingFixture(t)
	id, err := f.mgr.EnsureIMSession(f.ctx, f.key.SessionID, true)
	require.NoError(t, err)
	require.NotEmpty(t, id)
	original, err := f.mgr.bindings.Get(f.ctx, f.key)
	require.NoError(t, err)
	require.Nil(t, original, "new IM work must not reserve the ordinary Web address")
	require.NotEqual(t, f.key.SessionID, f.engine.inspect[id].Config.Labels[remoteMetadataSessionID])
}

func TestIMBindingBothOrdersKeepWebFilesAndExecutionSeparate(t *testing.T) {
	for _, webFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("web_first=%t", webFirst), func(t *testing.T) {
			f := newIMBindingFixture(t)
			imStore, webStore := newTwoRedisBindingTestStores(t)
			f.mgr.bindings, f.mgr.lifecycle.bindings = imStore, imStore
			web := f.resolve(t, false)
			web.bindings, web.lifecycle.bindings = webStore, webStore
			webCtx := context.WithValue(t.Context(), types.TenantIDContextKey, f.key.TenantID)
			sid := f.key.SessionID
			startWeb := func() {
				h, err := web.resolveSession(webCtx, sid)
				require.NoError(t, err)
				require.Equal(t, "web", h.ID())
			}
			if webFirst {
				startWeb()
			}
			prepared, err := f.mgr.PrepareIMBinding(f.ctx, sid, webFirst)
			require.NoError(t, err)
			_, err = f.mgr.QuiesceIMSession(prepared, sid, nil)
			require.ErrorIs(t, err, ErrIMSandboxNotFound)
			require.Empty(t, f.engine.stopped)
			id, err := f.mgr.EnsureIMSession(prepared, sid, true)
			require.NoError(t, err)
			require.NotEqual(t, "web", id)
			require.Equal(t, imPhysicalKey(f.key).SessionID, f.engine.inspect[id].Config.Labels[remoteMetadataSessionID])
			if !webFirst {
				// Even a provider returning unrelated objects in List must not
				// cause Web adoption or duplicate cleanup of the IM container.
				f.engine.list = []container.Summary{{ID: id, State: "running", Labels: f.engine.inspect[id].Config.Labels}}
				startWeb()
			}
			before, err := f.mgr.bindings.Get(webCtx, f.key)
			require.NoError(t, err)
			require.Equal(t, "web", before.SandboxID)
			require.Len(t, f.engine.created, 2)

			// Reconstruct the manager as the resolver does for each operation.
			m := f.resolve(t, true)
			safe := WithIMExpectedSandbox(prepared, sid, id)
			require.Error(t, web.StopIMSession(safe, sid, id))
			result, err := m.ExecIMShell(safe, sid, id, "echo ok", SessionWorkspaceRoot, time.Second, nil)
			require.NoError(t, err)
			require.Equal(t, "im content", result.Stdout)
			data, err := m.ReadSessionFileBounded(safe, sid, "/workspace/output/report.txt", 1024)
			require.NoError(t, err)
			require.Equal(t, "im content", string(data))
			require.NoError(t, m.WriteSessionInputFile(safe, sid, SessionInputRoot+"/input.txt", []byte("im data")))
			require.NotEmpty(t, f.engine.executed)
			for _, target := range f.engine.executed {
				require.Equal(t, id, target)
			}
			wrong := WithIMExpectedSandbox(prepared, sid, "web")
			_, err = m.ReadSessionFileBounded(wrong, sid, "/workspace/output/report.txt", 1024)
			require.Error(t, err)
			require.Error(t, m.StopIMSession(wrong, sid, "web"))
			require.Error(t, m.DestroySession(prepared, sid))
			bound, ok := m.BoundSandboxID(safe, sid)
			require.True(t, ok)
			require.Equal(t, id, bound)
			require.NoError(t, m.StopIMSession(safe, sid, id))
			require.Equal(t, []string{id}, f.engine.stopped)
			_, err = web.dockerClient.Connect(webCtx, RemoteConnectRequest{SandboxID: id})
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			require.Len(t, f.engine.started, 2, "a Web client may not resume the stopped IM container")
			after, err := web.bindings.Get(webCtx, f.key)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Equal(t, "running", string(f.engine.inspect["web"].State.Status))
			require.Empty(t, f.engine.removed)
			require.NotContains(t, f.engine.executed, "web")
			data, err = web.ReadSessionFileBounded(webCtx, sid, "/workspace/output/report.txt", 1024)
			require.NoError(t, err)
			require.Equal(t, "private Web content", string(data))
			again, err := m.PrepareIMBinding(f.ctx, sid, true)
			require.NoError(t, err)
			previous, err := m.EnsureIMSession(again, sid, false)
			require.NoError(t, err)
			require.Equal(t, id, previous)
		})
	}
}

func TestIMBindingConcurrentManagersPreserveBothAddresses(t *testing.T) {
	f := newIMBindingFixture(t)
	other := f.resolve(t, true)
	web := f.resolve(t, false)
	webCtx := context.WithValue(t.Context(), types.TenantIDContextKey, f.key.TenantID)
	type result struct {
		im  bool
		id  string
		err error
	}
	const count = 12
	results := make(chan result, count)
	for i := range count {
		go func() {
			if i%3 == 0 {
				h, err := web.resolveSession(webCtx, f.key.SessionID)
				if err != nil {
					results <- result{err: err}
					return
				}
				results <- result{id: h.ID()}
				return
			}
			m := f.mgr
			if i%3 == 1 {
				m = other
			}
			ctx, err := m.PrepareIMBinding(f.ctx, f.key.SessionID, true)
			if err != nil {
				results <- result{err: err}
				return
			}
			id, err := m.EnsureIMSession(ctx, f.key.SessionID, true)
			results <- result{im: true, id: id, err: err}
		}()
	}
	var shared string
	for range count {
		r := <-results
		require.NoError(t, r.err)
		if r.im {
			if shared == "" {
				shared = r.id
			}
			require.NotEmpty(t, r.id)
			require.NotEqual(t, "web", r.id)
			require.Equal(t, shared, r.id)
		} else {
			require.Equal(t, "web", r.id)
		}
	}
	require.Len(t, f.engine.created, 2)
	require.Empty(t, f.engine.stopped)
	require.Empty(t, f.engine.removed)
}

func TestIMBindingLegacyAndOrphanQuiesce(t *testing.T) {
	for _, pinned := range []bool{true, false} {
		t.Run(fmt.Sprintf("pinned=%t", pinned), func(t *testing.T) {
			f := newIMBindingFixture(t)
			h, err := f.mgr.lifecycle.createAndBind(f.ctx, f.key)
			require.NoError(t, err)
			ctx, err := f.mgr.PrepareIMBinding(f.ctx, f.key.SessionID, pinned)
			require.NoError(t, err)
			require.Empty(t, f.engine.stopped)
			id, err := f.mgr.QuiesceIMSession(ctx, f.key.SessionID, nil)
			require.NoError(t, err)
			require.Equal(t, h.ID(), id)
			require.Equal(t, []string{h.ID()}, f.engine.stopped)
			id, err = f.mgr.EnsureIMSession(ctx, f.key.SessionID, true)
			if pinned {
				require.NoError(t, err)
				require.Equal(t, h.ID(), id)
			} else {
				require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			}
			child, err := f.mgr.bindings.Get(f.ctx, imPhysicalKey(f.key))
			require.NoError(t, err)
			require.Nil(t, child)
			require.Empty(t, f.engine.removed)
		})
	}
}

func TestCarryIMBindingContextOnlyForwardsBinding(t *testing.T) {
	type secret struct{}
	a := &imAddress{config: "cfg"}
	src := context.WithValue(context.Background(), imAddressKey{}, a)
	src = types.WithIMSandboxPolicy(src, "policy")
	src = context.WithValue(src, secret{}, "sender")
	src = types.WithIMSandboxGrant(src, types.IMSandboxGrant{SessionID: "parent", TenantID: 1, ConfigID: "cfg", Revalidate: func(context.Context) error { return nil }})
	dst := CarryIMBindingContext(types.WithSessionID(context.Background(), "child"), src)
	require.Same(t, a, dst.Value(imAddressKey{}))
	require.Equal(t, "policy", types.IMSandboxPolicyFromContext(dst))
	require.Nil(t, dst.Value(secret{}))
	_, ok := types.IMSandboxGrantFromContext(dst)
	require.False(t, ok)
	id, _ := types.SessionIDFromContext(dst)
	require.Equal(t, "child", id)
}
