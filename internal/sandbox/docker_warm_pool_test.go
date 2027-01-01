package sandbox

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type warmPoolCountingEngine struct {
	mu sync.Mutex
	*fakeDockerEngine
	createCalls  atomic.Int32
	inspectImage atomic.Int32
	removeCalls  atomic.Int32
	failOnce404  atomic.Bool
}

func (e *warmPoolCountingEngine) ImageInspect(
	ctx context.Context, image string, opts ...client.ImageInspectOption,
) (client.ImageInspectResult, error) {
	e.inspectImage.Add(1)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fakeDockerEngine.ImageInspect(ctx, image, opts...)
}

func (e *warmPoolCountingEngine) ImagePull(
	ctx context.Context, ref string, opts client.ImagePullOptions,
) (client.ImagePullResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fakeDockerEngine.ImagePull(ctx, ref, opts)
}

func (e *warmPoolCountingEngine) ContainerCreate(
	ctx context.Context, opts client.ContainerCreateOptions,
) (client.ContainerCreateResult, error) {
	seq := e.createCalls.Add(1)
	if e.failOnce404.CompareAndSwap(true, false) {
		return client.ContainerCreateResult{}, cerrdefs.ErrNotFound
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.fakeDockerEngine.createdID = fmt.Sprintf("warm-%d", seq)
	return e.fakeDockerEngine.ContainerCreate(ctx, opts)
}

func (e *warmPoolCountingEngine) ContainerInspect(
	ctx context.Context, id string, opts client.ContainerInspectOptions,
) (client.ContainerInspectResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	res, err := e.fakeDockerEngine.ContainerInspect(ctx, id, opts)
	if err == nil && res.Container.State != nil {
		cp := *res.Container.State
		res.Container.State = &cp
	}
	return res, err
}

func (e *warmPoolCountingEngine) ContainerStart(
	ctx context.Context, id string, opts client.ContainerStartOptions,
) (client.ContainerStartResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	res, err := e.fakeDockerEngine.ContainerStart(ctx, id, opts)
	if err == nil {
		if found, ok := e.fakeDockerEngine.inspect[id]; ok && found.State != nil {
			cp := *found.State
			cp.Running = true
			found.State = &cp
			e.fakeDockerEngine.inspect[id] = found
		}
	}
	return res, err
}

var _ = (*container.State)(nil)

func (e *warmPoolCountingEngine) ContainerList(
	ctx context.Context, opts client.ContainerListOptions,
) (client.ContainerListResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fakeDockerEngine.ContainerList(ctx, opts)
}

func (e *warmPoolCountingEngine) ContainerRemove(
	ctx context.Context, id string, opts client.ContainerRemoveOptions,
) (client.ContainerRemoveResult, error) {
	e.removeCalls.Add(1)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fakeDockerEngine.ContainerRemove(ctx, id, opts)
}

func TestDockerWarmPoolZeroDefaultPreservesZeroDocker(t *testing.T) {
	eng := &warmPoolCountingEngine{fakeDockerEngine: newFakeDockerEngine()}
	c := newDockerRemoteClientWithAPI(eng, dockerRuntimeSettings{
		Image:        "weknora-sandbox:latest",
		NetworkMode:  "none",
		IdleTTL:      time.Minute,
		WarmPoolSize: 0,
	})
	defer func() { _ = c.Close(context.Background()) }()

	assert.Nil(t, c.warmPool)
	assert.Zero(t, eng.createCalls.Load(), "default WarmPoolSize=0 must never pre-create containers")
}

func TestDockerWarmPoolAcquireReplenishAndClose(t *testing.T) {
	eng := &warmPoolCountingEngine{fakeDockerEngine: newFakeDockerEngine()}
	eng.imagePresent["weknora-sandbox:latest"] = true

	c := newDockerRemoteClientWithAPI(eng, dockerRuntimeSettings{
		Image:        "weknora-sandbox:latest",
		NetworkMode:  "none",
		IdleTTL:      time.Minute,
		WarmPoolSize: 2,
	})

	require.Eventually(t, func() bool {
		return len(c.warmPool.ready) == 2
	}, 3*time.Second, 10*time.Millisecond, "warm pool should pre-create 2 running containers")

	// Snapshot the IDs currently parked in the warm pool.
	eng.mu.Lock()
	prewarmedIDs := make(map[string]bool, len(eng.inspect))
	for id := range eng.inspect {
		prewarmedIDs[id] = true
	}
	eng.mu.Unlock()
	require.Len(t, prewarmedIDs, 2)

	offline := false
	start := time.Now()
	handle, err := c.Create(context.Background(), RemoteCreateRequest{
		Network: RemoteNetworkPolicy{AllowInternetAccess: &offline},
	})
	require.NoError(t, err)
	require.NotNil(t, handle)
	assert.Less(t, time.Since(start), 500*time.Millisecond)
	assert.True(t, prewarmedIDs[handle.ID()],
		"eligible stateless offline Create must acquire a pre-warmed container (got %s)", handle.ID())

	// Pool replenishes back to 2 in the background.
	require.Eventually(t, func() bool {
		return len(c.warmPool.ready) == 2
	}, 3*time.Second, 10*time.Millisecond)

	// Close gracefully removes all parked containers without leaking them.
	require.NoError(t, c.Close(context.Background()))
	assert.Equal(t, 0, len(c.warmPool.ready))
	assert.GreaterOrEqual(t, eng.removeCalls.Load(), int32(2))
}

func TestDockerWarmPoolSkipsSessionIMAndNetworkRequests(t *testing.T) {
	eng := &warmPoolCountingEngine{fakeDockerEngine: newFakeDockerEngine()}
	eng.imagePresent["weknora-sandbox:latest"] = true

	c := newDockerRemoteClientWithAPI(eng, dockerRuntimeSettings{
		Image:        "weknora-sandbox:latest",
		NetworkMode:  "bridge",
		IdleTTL:      time.Minute,
		WarmPoolSize: 1,
	})
	defer func() { _ = c.Close(context.Background()) }()

	require.Eventually(t, func() bool {
		return len(c.warmPool.ready) == 1
	}, 3*time.Second, 10*time.Millisecond)

	offline := false
	online := true
	cases := []struct {
		name string
		req  RemoteCreateRequest
	}{
		{
			name: "session metadata",
			req: RemoteCreateRequest{
				Metadata: map[string]string{remoteMetadataSessionID: "sess-1", remoteMetadataTenantID: "7"},
				Network:  RemoteNetworkPolicy{AllowInternetAccess: &offline},
			},
		},
		{
			name: "IM policy metadata",
			req: RemoteCreateRequest{
				Metadata: map[string]string{remoteMetadataIMPolicy: "policy-1"},
				Network:  RemoteNetworkPolicy{AllowInternetAccess: &offline},
			},
		},
		{
			name: "custom env vars",
			req: RemoteCreateRequest{
				EnvVars: map[string]string{"FOO": "bar"},
				Network: RemoteNetworkPolicy{AllowInternetAccess: &offline},
			},
		},
		{
			name: "internet enabled",
			req: RemoteCreateRequest{
				Network: RemoteNetworkPolicy{AllowInternetAccess: &online},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := eng.createCalls.Load()
			h, err := c.Create(context.Background(), tc.req)
			require.NoError(t, err)
			require.NotNil(t, h)
			assert.Equal(t, before+1, eng.createCalls.Load(),
				"%s must bypass warm pool and run full ContainerCreate with its own labels/config", tc.name)
			assert.Equal(t, 1, len(c.warmPool.ready), "parked warm container must remain untouched")
		})
	}
}

func TestDockerEnsureImageCachesInspectAndInvalidatesOnMissing(t *testing.T) {
	eng := &warmPoolCountingEngine{fakeDockerEngine: newFakeDockerEngine()}
	eng.imagePresent["weknora-sandbox:latest"] = true

	c := newDockerRemoteClientWithAPI(eng, dockerRuntimeSettings{
		Image:       "weknora-sandbox:latest",
		NetworkMode: "none",
		IdleTTL:     time.Minute,
	})
	defer func() { _ = c.Close(context.Background()) }()

	offline := false
	req := RemoteCreateRequest{
		Metadata: map[string]string{remoteMetadataSessionID: "s1"},
		Network:  RemoteNetworkPolicy{AllowInternetAccess: &offline},
	}
	_, err := c.Create(context.Background(), req)
	require.NoError(t, err)
	_, err = c.Create(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, int32(1), eng.inspectImage.Load(), "second Create within TTL should hit verified image cache")

	// Simulate external `docker rmi`: 404 from ContainerCreate invalidates cache and re-verifies.
	eng.failOnce404.Store(true)
	_, err = c.Create(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, int32(2), eng.inspectImage.Load(), "NotFound on ContainerCreate must invalidate cache and re-inspect image")
}
