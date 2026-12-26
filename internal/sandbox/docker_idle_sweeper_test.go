package sandbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
)

// newSweeperFixture wires a sweeper over a fake daemon holding the given
// containers, with the activity marker of each one set from markers.
func newSweeperFixture(
	t *testing.T,
	ttl time.Duration,
	now time.Time,
	containers []container.Summary,
) (*dockerIdleSweeper, *fakeDockerEngine) {
	t.Helper()
	engine := newFakeDockerEngine()
	engine.list = containers
	for _, item := range containers {
		engine.inspect[item.ID] = container.InspectResponse{ID: item.ID, State: &container.State{Status: item.State}}
	}
	docker := newTestDockerClient(t, engine)
	sweeper := newDockerIdleSweeper(docker, ttl)
	sweeper.now = func() time.Time { return now }
	return sweeper, engine
}

func TestDockerIdleSweeperReclaimsOnlyIdleContainers(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, 30*time.Minute, now, []container.Summary{
		{
			ID: "busy", State: "running", Created: now.Add(-4 * time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
		{
			ID: "idle", State: "running", Created: now.Add(-4 * time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	// The marker is what every exec touches; its mtime is the only record of
	// when a sandbox was last used.
	engine.statResult[dockerActivityMarker] = container.PathStat{Mtime: now.Add(-2 * time.Minute)}

	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed, "a recently used sandbox must survive")
	require.Empty(t, engine.stopped)

	engine.statResult[dockerActivityMarker] = container.PathStat{Mtime: now.Add(-90 * time.Minute)}
	reclaimed, err = sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, reclaimed)
	require.ElementsMatch(t, []string{"busy", "idle"}, engine.stopped)
	require.Empty(t, engine.removed, "idle workspaces must not be deleted")
}

func TestDockerIdleSweeperLeavesIMTurnContainerAlone(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, time.Minute, now, []container.Summary{{
		ID: "im-turn", State: "running", Created: now.Add(-time.Hour).Unix(),
		Labels: map[string]string{dockerManagedLabel: "true", remoteMetadataIMPolicy: "policy"},
	}})
	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed)
	require.Empty(t, engine.stopped)
}

// A sandbox that has never executed anything has no marker, so its creation
// time decides. Without this a freshly created container would look infinitely
// idle and be deleted out from under the session that just created it.
func TestDockerIdleSweeperFallsBackToCreationTime(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, 30*time.Minute, now, []container.Summary{
		{
			ID: "fresh", State: "running", Created: now.Add(-time.Minute).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})

	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed)
	require.Empty(t, engine.stopped)
}

// The marker has to be writable by the account the execs run as, so a script
// can backdate or postdate it. Postdating is the dangerous direction: a
// single `touch -d 2099-01-01` would otherwise exempt the container from
// reclamation forever.
func TestDockerIdleSweeperRejectsFutureActivityMarker(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, 30*time.Minute, now, []container.Summary{
		{
			ID: "forged", State: "running", Created: now.Add(-4 * time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	engine.statResult[dockerActivityMarker] = container.PathStat{
		Mtime: now.Add(100 * 365 * 24 * time.Hour),
	}

	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed, "uncertain activity must not stop a live workspace")
	require.Empty(t, engine.stopped)
}

// A daemon on another host may run slightly ahead of WeKnora. That must not be
// mistaken for tampering, or every sandbox on that daemon would be judged by
// its start time alone and reclaimed mid-session.
func TestDockerIdleSweeperToleratesSmallClockSkew(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, 30*time.Minute, now, []container.Summary{
		{
			ID: "skewed", State: "running", Created: now.Add(-4 * time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	engine.statResult[dockerActivityMarker] = container.PathStat{
		Mtime: now.Add(dockerActivityClockSkew / 2),
	}

	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed)
	require.Empty(t, engine.stopped)
}

// Listing plus one stat per container is slow enough on a busy daemon that a
// session can be resumed in between. Deleting then would destroy a sandbox the
// user is working in, so the decision is re-taken right before the delete.
func TestDockerIdleSweeperRechecksActivityBeforeDeleting(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, 30*time.Minute, now, []container.Summary{
		{
			ID: "resumed", State: "running", Created: now.Add(-4 * time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	calls := 0
	engine.statHook = func(path string) (container.PathStat, bool) {
		if path != dockerActivityMarker {
			return container.PathStat{}, false
		}
		calls++
		if calls == 1 {
			return container.PathStat{Mtime: now.Add(-2 * time.Hour)}, true
		}
		return container.PathStat{Mtime: now.Add(-time.Second)}, true
	}

	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed)
	require.Empty(t, engine.stopped, "a sandbox used since the listing must survive")
	require.Equal(t, 2, calls)
}

// Each container carries the TTL it was created with, so a sweep triggered by
// one workspace config cannot apply its own TTL to another config's sandboxes.
func TestDockerIdleSweeperHonoursPerContainerTTL(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, time.Minute, now, []container.Summary{
		{
			ID: "long-ttl", State: "running", Created: now.Add(-2 * time.Hour).Unix(),
			Labels: map[string]string{
				dockerManagedLabel: "true",
				dockerIdleTTLLabel: "86400",
			},
		},
	})
	engine.statResult[dockerActivityMarker] = container.PathStat{Mtime: now.Add(-2 * time.Hour)}

	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed)
	require.Empty(t, engine.stopped)
}

// The sweep runs off the back of ordinary requests, so it must not turn into a
// list-plus-stat storm when a workspace is busy.
func TestDockerIdleSweeperThrottlesPerDaemon(t *testing.T) {
	now := time.Now().UTC()
	sweeper, _ := newSweeperFixture(t, time.Minute, now, nil)
	dockerSweepThrottle.mu.Lock()
	delete(dockerSweepThrottle.last, sweeper.client.settings.Endpoint.key()+"\x00")
	dockerSweepThrottle.mu.Unlock()

	require.True(t, sweeper.claimSweep(), "the first caller sweeps")
	require.False(t, sweeper.claimSweep(), "a second caller in the same minute does not")

	sweeper.now = func() time.Time { return now.Add(2 * dockerSweepMinInterval) }
	require.True(t, sweeper.claimSweep(), "the throttle expires")
}

// A container the daemon refuses to delete must not abort the pass: the rest
// of the idle set still has to be reclaimed.
func TestDockerIdleSweeperContinuesAfterStopFailure(t *testing.T) {
	now := time.Now().UTC()
	sweeper, engine := newSweeperFixture(t, time.Minute, now, []container.Summary{
		{
			ID: "wedged", State: "running", Created: now.Add(-2 * time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
		{
			ID: "reclaimable", State: "running", Created: now.Add(-2 * time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	engine.stopErr = context.DeadlineExceeded

	reclaimed, err := sweeper.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, reclaimed)
	require.Len(t, engine.stopped, 2, "every candidate is attempted")
}

func TestDockerIdleSweeperDoesNotStopActiveOrForeignSessions(t *testing.T) {
	now := time.Now().UTC()
	owned := map[string]string{dockerManagedLabel: "true", remoteMetadataTenantID: "7", remoteMetadataConfigID: "cfg"}
	foreign := map[string]string{dockerManagedLabel: "true", remoteMetadataTenantID: "8", remoteMetadataConfigID: "cfg"}
	s, engine := newSweeperFixture(t, time.Minute, now, []container.Summary{
		{ID: "in-use", State: "running", Created: now.Add(-time.Hour).Unix(), Labels: owned},
		{ID: "running-exec", State: "running", Created: now.Add(-time.Hour).Unix(), Labels: owned},
		{ID: "foreign", State: "running", Created: now.Add(-time.Hour).Unix(), Labels: foreign},
	})
	s.scope = map[string]string{remoteMetadataTenantID: "7", remoteMetadataConfigID: "cfg"}
	engine.statResult[dockerActivityMarker] = container.PathStat{Mtime: now.Add(-time.Hour)}
	busy := engine.inspect["running-exec"]
	busy.ExecIDs = []string{"exec-1"}
	engine.inspect["running-exec"] = busy
	engine.execInspectRunning.Store(1)
	release := s.client.useContainer("in-use")
	n, err := s.sweep(context.Background())
	release()
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, engine.stopped)
	require.Empty(t, engine.removed)
}

func TestDockerIdleSweeperSkipsUnreadableActivity(t *testing.T) {
	now := time.Now().UTC()
	s, engine := newSweeperFixture(t, time.Minute, now, []container.Summary{
		{
			ID: "unknown", State: "running", Created: now.Add(-time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	engine.statErr = context.DeadlineExceeded
	n, err := s.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, engine.stopped)
}

func TestDockerIdleSweeperSkipsZeroActivityTimestamp(t *testing.T) {
	now := time.Now().UTC()
	s, engine := newSweeperFixture(t, time.Minute, now, []container.Summary{
		{
			ID: "unknown", State: "running", Created: now.Add(-time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	engine.statResult[dockerActivityMarker] = container.PathStat{}
	n, err := s.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, engine.stopped)
}

func TestDockerIdleSweeperPreservesDetachedProcesses(t *testing.T) {
	now := time.Now().UTC()
	s, engine := newSweeperFixture(t, time.Minute, now, []container.Summary{
		{
			ID: "worker", State: "running", Created: now.Add(-time.Hour).Unix(),
			Labels: map[string]string{dockerManagedLabel: "true"},
		},
	})
	engine.statResult[dockerActivityMarker] = container.PathStat{Mtime: now.Add(-time.Hour)}
	engine.topResult.Processes = append(engine.topResult.Processes, []string{"3", "1", "python3"})
	n, err := s.sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, engine.stopped)
}

type reaperTestEngine struct {
	*fakeDockerEngine
	mu            sync.Mutex
	removeOpts    map[string]client.ContainerRemoveOptions
	perIDStat     map[string]container.PathStat
	perIDStatHook map[string]func(int) (container.PathStat, bool)
	statCalls     map[string]int
	perIDTop      map[string]client.ContainerTopResult
}

func newReaperTestEngine() *reaperTestEngine {
	return &reaperTestEngine{
		fakeDockerEngine: newFakeDockerEngine(),
		removeOpts:       make(map[string]client.ContainerRemoveOptions),
		perIDStat:        make(map[string]container.PathStat),
		perIDStatHook:    make(map[string]func(int) (container.PathStat, bool)),
		statCalls:        make(map[string]int),
		perIDTop:         make(map[string]client.ContainerTopResult),
	}
}

func (e *reaperTestEngine) ContainerRemove(
	ctx context.Context, id string, options client.ContainerRemoveOptions,
) (client.ContainerRemoveResult, error) {
	e.mu.Lock()
	e.removeOpts[id] = options
	e.mu.Unlock()
	return e.fakeDockerEngine.ContainerRemove(ctx, id, options)
}

func (e *reaperTestEngine) ContainerStatPath(
	ctx context.Context, id string, options client.ContainerStatPathOptions,
) (client.ContainerStatPathResult, error) {
	e.mu.Lock()
	e.statCalls[id]++
	call := e.statCalls[id]
	hook := e.perIDStatHook[id]
	stat, ok := e.perIDStat[id]
	e.mu.Unlock()
	if hook != nil {
		if hooked, hit := hook(call); hit {
			return client.ContainerStatPathResult{Stat: hooked}, nil
		}
	}
	if ok {
		return client.ContainerStatPathResult{Stat: stat}, nil
	}
	return e.fakeDockerEngine.ContainerStatPath(ctx, id, options)
}

func (e *reaperTestEngine) ContainerTop(
	ctx context.Context, id string, options client.ContainerTopOptions,
) (client.ContainerTopResult, error) {
	e.mu.Lock()
	top, ok := e.perIDTop[id]
	e.mu.Unlock()
	if ok {
		return top, nil
	}
	return e.fakeDockerEngine.ContainerTop(ctx, id, options)
}

type recordingBindingStore struct {
	*MemorySessionSandboxBindingStore
	mu              sync.Mutex
	lockCalls       []SessionSandboxKey
	deleteCalls     []string
	turnStateErr    error
	overrideActive  *bool
	turnStateCalled int
}

func newRecordingBindingStore() *recordingBindingStore {
	return &recordingBindingStore{MemorySessionSandboxBindingStore: NewMemorySessionSandboxBindingStore()}
}

func (s *recordingBindingStore) WithLifecycleLock(
	ctx context.Context, key SessionSandboxKey, fn func(context.Context) error,
) error {
	s.mu.Lock()
	s.lockCalls = append(s.lockCalls, key)
	s.mu.Unlock()
	return s.MemorySessionSandboxBindingStore.WithLifecycleLock(ctx, key, fn)
}

func (s *recordingBindingStore) DeleteIfMatch(
	ctx context.Context, key SessionSandboxKey, provider RemoteProvider, sandboxID string,
) (bool, error) {
	s.mu.Lock()
	s.deleteCalls = append(s.deleteCalls, sandboxID)
	s.mu.Unlock()
	return s.MemorySessionSandboxBindingStore.DeleteIfMatch(ctx, key, provider, sandboxID)
}

func (s *recordingBindingStore) TurnState(ctx context.Context, key SessionSandboxKey) (bool, bool, error) {
	s.mu.Lock()
	s.turnStateCalled++
	err := s.turnStateErr
	override := s.overrideActive
	s.mu.Unlock()
	if err != nil {
		return false, false, err
	}
	if override != nil {
		return *override, false, nil
	}
	return s.MemorySessionSandboxBindingStore.TurnState(ctx, key)
}

type nonLeasingBindingStore struct {
	inner SessionSandboxBindingStore
}

func (s *nonLeasingBindingStore) Get(ctx context.Context, key SessionSandboxKey) (*SessionSandboxBinding, error) {
	return s.inner.Get(ctx, key)
}

func (s *nonLeasingBindingStore) Create(
	ctx context.Context, key SessionSandboxKey, b SessionSandboxBinding,
) (bool, error) {
	return s.inner.Create(ctx, key, b)
}

func (s *nonLeasingBindingStore) DeleteIfMatch(
	ctx context.Context, key SessionSandboxKey, p RemoteProvider, id string,
) (bool, error) {
	return s.inner.DeleteIfMatch(ctx, key, p, id)
}

func (s *nonLeasingBindingStore) ReplaceTrafficTokenIfMatch(
	ctx context.Context, key SessionSandboxKey, expected SessionSandboxBinding, token string,
) (bool, error) {
	return s.inner.ReplaceTrafficTokenIfMatch(ctx, key, expected, token)
}

func (s *nonLeasingBindingStore) WithLifecycleLock(
	ctx context.Context, key SessionSandboxKey, fn func(context.Context) error,
) error {
	return s.inner.WithLifecycleLock(ctx, key, fn)
}

func (s *nonLeasingBindingStore) InvalidateByConfig(ctx context.Context, tenantID uint64, configID string) (int, error) {
	return s.inner.InvalidateByConfig(ctx, tenantID, configID)
}

func newTestDockerSessionManager(
	t *testing.T,
	engine dockerEngineAPI,
	idleTTL time.Duration,
	tenantID uint64,
	configID string,
	store SessionSandboxBindingStore,
	now time.Time,
) *SessionBoundManager {
	t.Helper()
	settings, err := dockerSettingsFromConfig(&Config{
		Type:        SandboxTypeDocker,
		DockerImage: "weknora/sandbox:test",
	})
	require.NoError(t, err)
	settings.IdleTTL = idleTTL
	docker := newDockerRemoteClientWithAPI(engine, settings)
	cfg := DefaultConfig()
	cfg.Type = SandboxTypeDocker
	cfg.DockerImage = "weknora/sandbox:test"
	if idleTTL > 0 {
		cfg.DockerIdleTTL = idleTTL
	}
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          docker,
		Store:           store,
		Checker:         PermissiveSessionExistenceChecker{},
		ConfigTenantID:  tenantID,
		ConfigID:        configID,
		SkipHealthProbe: true,
	})
	require.NoError(t, err)
	mgr.lifecycle.now = func() time.Time { return now }
	return mgr
}

func TestReapStoppedContainersForSnapshotGuardsAndZeroIdleTTL(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	// Nil and empty-snapshot guards.
	var nilMgr *SessionBoundManager
	n, err := nilMgr.ReapStoppedContainersForSnapshot(ctx, "weknora-skill/snap-1")
	require.NoError(t, err)
	require.Zero(t, n)

	engine := newReaperTestEngine()
	store := newRecordingBindingStore()
	// IdleTTL == 0 leaves dockerClient.sweeper == nil; reaping must still work
	// using DefaultDockerIdleTTL (30m) and tenant/config scope from manager.
	mgr := newTestDockerSessionManager(t, engine, 0, 7, "cfg-1", store, now)
	require.Nil(t, mgr.dockerClient.sweeper)

	n, err = mgr.ReapStoppedContainersForSnapshot(ctx, "  ")
	require.NoError(t, err)
	require.Zero(t, n)

	snap := "weknora-skill/cfg1-g1"
	owned := func(session string) map[string]string {
		return map[string]string{
			dockerManagedLabel:      "true",
			remoteMetadataTenantID:  "7",
			remoteMetadataConfigID:  "cfg-1",
			remoteMetadataSessionID: session,
		}
	}
	oldExit := now.Add(-DefaultDockerIdleTTL - time.Minute).Format(time.RFC3339Nano)
	exactBoundaryExit := now.Add(-DefaultDockerIdleTTL).Format(time.RFC3339Nano)
	recentExit := now.Add(-5 * time.Minute).Format(time.RFC3339Nano)

	engine.list = []container.Summary{
		{ID: "old-exited", Image: snap, State: "exited", Labels: owned("sess-old")},
		{ID: "old-exited-latest", Image: snap + ":latest", State: "exited", Labels: owned("sess-latest")},
		{ID: "created-state", Image: snap, State: "created", Labels: owned("sess-created")},
		{ID: "paused-state", Image: snap, State: "paused", Labels: owned("sess-paused")},
		{ID: "running-state", Image: snap, State: "running", Labels: owned("sess-running")},
		{ID: "zero-finished-empty", Image: snap, State: "exited", Labels: owned("sess-zero-empty")},
		{ID: "zero-finished-epoch", Image: snap, State: "exited", Labels: owned("sess-zero-epoch")},
		{ID: "boundary-exited", Image: snap, State: "exited", Labels: owned("sess-boundary")},
		{ID: "recent-exited", Image: snap, State: "exited", Labels: owned("sess-recent")},
		{ID: "busy-exec", Image: snap, State: "exited", Labels: owned("sess-exec")},
		{
			ID: "im-policy", Image: snap, State: "exited",
			Labels: map[string]string{
				dockerManagedLabel:      "true",
				remoteMetadataTenantID:  "7",
				remoteMetadataConfigID:  "cfg-1",
				remoteMetadataSessionID: "sess-im",
				remoteMetadataIMPolicy:  "policy-hash",
			},
		},
		{
			ID: "user-machine", Image: snap, State: "exited",
			Labels: map[string]string{
				dockerManagedLabel:       "true",
				remoteMetadataTenantID:   "7",
				remoteMetadataConfigID:   "cfg-1",
				remoteMetadataAllocation: MetadataAllocationUser,
			},
		},
		{ID: "other-snap", Image: "weknora-skill/cfg1-g2", State: "exited", Labels: owned("sess-other-snap")},
		{
			ID: "foreign-tenant", Image: snap, State: "exited",
			Labels: map[string]string{
				dockerManagedLabel:      "true",
				remoteMetadataTenantID:  "8",
				remoteMetadataConfigID:  "cfg-1",
				remoteMetadataSessionID: "sess-foreign",
			},
		},
		{
			ID: "foreign-config", Image: snap, State: "exited",
			Labels: map[string]string{
				dockerManagedLabel:      "true",
				remoteMetadataTenantID:  "7",
				remoteMetadataConfigID:  "cfg-2",
				remoteMetadataSessionID: "sess-other-cfg",
			},
		},
	}

	inspectFor := func(id, status, finishedAt string, execIDs []string, labels map[string]string, img string) {
		engine.inspect[id] = container.InspectResponse{
			ID:      id,
			ExecIDs: execIDs,
			Config:  &container.Config{Image: img, Labels: labels},
			State:   &container.State{Status: container.ContainerState(status), FinishedAt: finishedAt},
		}
	}
	for _, s := range engine.list {
		switch s.ID {
		case "old-exited", "old-exited-latest", "im-policy", "user-machine", "other-snap", "foreign-tenant", "foreign-config":
			inspectFor(s.ID, "exited", oldExit, nil, s.Labels, s.Image)
		case "created-state":
			inspectFor(s.ID, "created", oldExit, nil, s.Labels, s.Image)
		case "paused-state":
			inspectFor(s.ID, "paused", oldExit, nil, s.Labels, s.Image)
		case "running-state":
			inspectFor(s.ID, "running", oldExit, nil, s.Labels, s.Image)
		case "zero-finished-empty":
			inspectFor(s.ID, "exited", "", nil, s.Labels, s.Image)
		case "zero-finished-epoch":
			inspectFor(s.ID, "exited", "0001-01-01T00:00:00Z", nil, s.Labels, s.Image)
		case "boundary-exited":
			inspectFor(s.ID, "exited", exactBoundaryExit, nil, s.Labels, s.Image)
		case "recent-exited":
			inspectFor(s.ID, "exited", recentExit, nil, s.Labels, s.Image)
		case "busy-exec":
			inspectFor(s.ID, "exited", oldExit, []string{"exec-1"}, s.Labels, s.Image)
		}
	}

	// Pre-populate bindings for old-exited (matching) and old-exited-latest (pointing to newer container).
	_, err = store.Create(ctx, SessionSandboxKey{TenantID: 7, SessionID: "sess-old"}, SessionSandboxBinding{
		Version: SessionSandboxBindingVersion, Provider: SandboxTypeDocker, TenantID: 7, SessionID: "sess-old",
		SandboxID: "old-exited", TemplateID: snap, CreatedAt: now.Add(-2 * time.Hour), ConfigID: "cfg-1",
	})
	require.NoError(t, err)
	_, err = store.Create(ctx, SessionSandboxKey{TenantID: 7, SessionID: "sess-latest"}, SessionSandboxBinding{
		Version: SessionSandboxBindingVersion, Provider: SandboxTypeDocker, TenantID: 7, SessionID: "sess-latest",
		SandboxID: "replacement-container", TemplateID: "weknora-skill/cfg1-g2", CreatedAt: now.Add(-time.Minute), ConfigID: "cfg-1",
	})
	require.NoError(t, err)

	reaped, err := mgr.ReapStoppedContainersForSnapshot(ctx, snap)
	require.NoError(t, err)
	require.Equal(t, 2, reaped)
	require.ElementsMatch(t, []string{"old-exited", "old-exited-latest"}, engine.removed)

	for _, id := range []string{"old-exited", "old-exited-latest"} {
		opts := engine.removeOpts[id]
		require.False(t, opts.Force, "must not force-remove %s", id)
		require.True(t, opts.RemoveVolumes, "must remove volumes for %s", id)
	}

	bOld, err := store.Get(ctx, SessionSandboxKey{TenantID: 7, SessionID: "sess-old"})
	require.NoError(t, err)
	require.Nil(t, bOld, "matching binding must be deleted")

	bLatest, err := store.Get(ctx, SessionSandboxKey{TenantID: 7, SessionID: "sess-latest"})
	require.NoError(t, err)
	require.NotNil(t, bLatest, "non-matching binding must survive DeleteIfMatch")
	require.Equal(t, "replacement-container", bLatest.SandboxID)

	store.mu.Lock()
	require.Contains(t, store.lockCalls, SessionSandboxKey{TenantID: 7, SessionID: "sess-old"})
	require.Contains(t, store.lockCalls, SessionSandboxKey{TenantID: 7, SessionID: "sess-latest"})
	require.ElementsMatch(t, []string{"old-exited", "old-exited-latest"}, store.deleteCalls)
	store.mu.Unlock()
}

func TestReapStaleRunningContainersIMAndWeb(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	engine := newReaperTestEngine()
	store := newRecordingBindingStore()
	// IdleTTL = 10m -> IM cutoff = max(10m, 30m) = 30m; Web cutoff = max(40m, 2h) = 2h.
	mgr := newTestDockerSessionManager(t, engine, 10*time.Minute, 7, "cfg-1", store, now)

	imKey := imPhysicalKey(SessionSandboxKey{TenantID: 7, SessionID: "im-chat-1"})
	imLabels := func(policy string) map[string]string {
		return map[string]string{
			dockerManagedLabel:      "true",
			remoteMetadataTenantID:  "7",
			remoteMetadataConfigID:  "cfg-1",
			remoteMetadataSessionID: imKey.SessionID,
			remoteMetadataIMPolicy:  policy,
		}
	}
	webLabels := func(sessionID string) map[string]string {
		return map[string]string{
			dockerManagedLabel:      "true",
			remoteMetadataTenantID:  "7",
			remoteMetadataConfigID:  "cfg-1",
			remoteMetadataSessionID: sessionID,
		}
	}

	engine.list = []container.Summary{
		{ID: "im-orphan-idle", State: "running", Created: now.Add(-3 * time.Hour).Unix(), Labels: imLabels("p1")},
		{ID: "im-too-recent", State: "running", Created: now.Add(-3 * time.Hour).Unix(), Labels: imLabels("p1")},
		{ID: "im-live-exec", State: "running", Created: now.Add(-3 * time.Hour).Unix(), Labels: imLabels("p1")},
		{ID: "im-busy-proc", State: "running", Created: now.Add(-3 * time.Hour).Unix(), Labels: imLabels("p1")},
		{ID: "web-zombie-detached", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-zombie")},
		{ID: "web-active-turn", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-turn")},
		{ID: "web-active-bg", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-bg")},
		{ID: "web-live-exec", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-exec")},
		{ID: "web-below-cutoff", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-fresh")},
		{ID: "web-resumed-before-stop", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-resumed")},
		{
			ID: "user-shared", State: "running", Created: now.Add(-5 * time.Hour).Unix(),
			Labels: map[string]string{
				dockerManagedLabel:       "true",
				remoteMetadataTenantID:   "7",
				remoteMetadataConfigID:   "cfg-1",
				remoteMetadataAllocation: MetadataAllocationUser,
			},
		},
	}

	for _, s := range engine.list {
		resp := container.InspectResponse{
			ID:     s.ID,
			Config: &container.Config{Labels: s.Labels},
			State:  &container.State{Status: "running"},
		}
		if s.ID == "im-live-exec" || s.ID == "web-live-exec" {
			resp.ExecIDs = []string{"exec-live"}
		}
		engine.inspect[s.ID] = resp
	}

	detachedTop := client.ContainerTopResult{
		Titles: []string{"PID", "PPID", "COMMAND"},
		Processes: [][]string{
			{"1", "0", "docker-init"},
			{"2", "1", "sleep"},
			{"42", "1", "node"},
		},
	}
	engine.perIDTop["im-busy-proc"] = detachedTop
	engine.perIDTop["web-zombie-detached"] = detachedTop

	engine.perIDStat["im-orphan-idle"] = container.PathStat{Mtime: now.Add(-35 * time.Minute)}
	engine.perIDStat["im-too-recent"] = container.PathStat{Mtime: now.Add(-20 * time.Minute)}
	engine.perIDStat["im-live-exec"] = container.PathStat{Mtime: now.Add(-2 * time.Hour)}
	engine.perIDStat["im-busy-proc"] = container.PathStat{Mtime: now.Add(-2 * time.Hour)}

	engine.perIDStat["web-zombie-detached"] = container.PathStat{Mtime: now.Add(-3 * time.Hour)}
	engine.perIDStat["web-active-turn"] = container.PathStat{Mtime: now.Add(-3 * time.Hour)}
	engine.perIDStat["web-active-bg"] = container.PathStat{Mtime: now.Add(-3 * time.Hour)}
	engine.perIDStat["web-live-exec"] = container.PathStat{Mtime: now.Add(-3 * time.Hour)}
	engine.perIDStat["web-below-cutoff"] = container.PathStat{Mtime: now.Add(-90 * time.Minute)}
	engine.perIDStatHook["web-resumed-before-stop"] = func(call int) (container.PathStat, bool) {
		if call == 1 {
			return container.PathStat{Mtime: now.Add(-3 * time.Hour)}, true
		}
		return container.PathStat{Mtime: now.Add(-time.Second)}, true
	}
	engine.perIDStat["user-shared"] = container.PathStat{Mtime: now.Add(-10 * time.Hour)}

	require.NoError(t, store.BeginTurn(ctx, SessionSandboxKey{TenantID: 7, SessionID: "sess-turn"}))
	activityReg := NewMemoryActivityRegistry(store.MemorySessionSandboxBindingStore)
	require.NoError(t, activityReg.Add(
		ctx,
		interfaces.SessionRef{TenantID: 7, SessionID: "sess-bg"},
		interfaces.BackgroundActivity{ID: "sj_1"},
		10*time.Minute,
		0,
	))

	reclaimed, err := mgr.ReapStaleRunningContainers(ctx, 2*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 2, reclaimed)
	require.ElementsMatch(t, []string{"im-orphan-idle", "web-zombie-detached"}, engine.stopped)
	require.Empty(t, engine.removed, "stale running containers must only be stopped, never removed")

	store.mu.Lock()
	for _, lockKey := range store.lockCalls {
		require.NotEqual(t, imKey, lockKey, "must NOT acquire WithLifecycleLock on hashed imPhysicalKey")
	}
	store.mu.Unlock()

	// Fail-closed checks for TurnState error and non-sessionTurnLeaseStore binding store.
	t.Run("turn state error fails closed", func(t *testing.T) {
		errEngine := newReaperTestEngine()
		errEngine.list = []container.Summary{
			{ID: "web-zombie", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-err")},
		}
		errEngine.inspect["web-zombie"] = container.InspectResponse{
			ID: "web-zombie", Config: &container.Config{Labels: webLabels("sess-err")}, State: &container.State{Status: "running"},
		}
		errEngine.perIDStat["web-zombie"] = container.PathStat{Mtime: now.Add(-3 * time.Hour)}

		errStore := newRecordingBindingStore()
		errStore.turnStateErr = errors.New("redis unavailable")
		errMgr := newTestDockerSessionManager(t, errEngine, 10*time.Minute, 7, "cfg-1", errStore, now)

		n, err := errMgr.ReapStaleRunningContainers(ctx, 2*time.Hour)
		require.NoError(t, err)
		require.Zero(t, n)
		require.Empty(t, errEngine.stopped)
	})

	t.Run("binding store without sessionTurnLeaseStore fails closed", func(t *testing.T) {
		plainEngine := newReaperTestEngine()
		plainEngine.list = []container.Summary{
			{ID: "web-zombie", State: "running", Created: now.Add(-5 * time.Hour).Unix(), Labels: webLabels("sess-plain")},
		}
		plainEngine.inspect["web-zombie"] = container.InspectResponse{
			ID: "web-zombie", Config: &container.Config{Labels: webLabels("sess-plain")}, State: &container.State{Status: "running"},
		}
		plainEngine.perIDStat["web-zombie"] = container.PathStat{Mtime: now.Add(-3 * time.Hour)}

		plainStore := &nonLeasingBindingStore{inner: NewMemorySessionSandboxBindingStore()}
		plainMgr := newTestDockerSessionManager(t, plainEngine, 10*time.Minute, 7, "cfg-1", plainStore, now)

		n, err := plainMgr.ReapStaleRunningContainers(ctx, 2*time.Hour)
		require.NoError(t, err)
		require.Zero(t, n)
		require.Empty(t, plainEngine.stopped)
	})
}
