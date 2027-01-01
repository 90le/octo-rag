package sandbox

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const (
	// dockerWarmPoolLabel marks containers pre-created by the warm pool so
	// shutdown cleanup and diagnostics can distinguish them from bound sessions.
	dockerWarmPoolLabel = "com.weknora.sandbox.warm-pool"

	// maxDockerWarmPoolSize caps idle pre-warmed containers per client so memory
	// overhead stays strictly bounded.
	maxDockerWarmPoolSize = 4

	// dockerWarmPoolProvisionTimeout bounds a single background warm container
	// creation so a stuck daemon cannot stall pool shutdown.
	dockerWarmPoolProvisionTimeout = 30 * time.Second

	// dockerImageCacheTTL avoids repeating ImageInspect RPCs on every Create for
	// an image already verified on this daemon.
	dockerImageCacheTTL = 5 * time.Minute
)

func clampWarmPoolSize(n int) int {
	if n <= 0 {
		return 0
	}
	if n > maxDockerWarmPoolSize {
		return maxDockerWarmPoolSize
	}
	return n
}

// dockerImageVerifyCache caches recent successful ImageInspect checks per image
// name to avoid redundant Docker daemon round trips on every Create.
type dockerImageVerifyCache struct {
	mu      sync.RWMutex
	entries map[string]time.Time
}

func (c *dockerImageVerifyCache) has(image string, now time.Time) bool {
	if c == nil || image == "" {
		return false
	}
	c.mu.RLock()
	exp, ok := c.entries[image]
	c.mu.RUnlock()
	return ok && now.Before(exp)
}

func (c *dockerImageVerifyCache) mark(image string, now time.Time) {
	if c == nil || image == "" {
		return
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]time.Time)
	}
	c.entries[image] = now.Add(dockerImageCacheTTL)
	c.mu.Unlock()
}

func (c *dockerImageVerifyCache) forget(image string) {
	if c == nil || image == "" {
		return
	}
	c.mu.Lock()
	delete(c.entries, image)
	c.mu.Unlock()
}

// dockerWarmPool maintains a small, opt-in pool of clean offline (`network=none`)
// containers for stateless/ephemeral Docker sandbox requests. Session-bound and
// IM containers carry immutable per-session/policy Docker labels and therefore
// never borrow from this pool.
type dockerWarmPool struct {
	owner    *DockerRemoteClient
	size     int
	ready    chan string
	refillCh chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	closed   atomic.Bool
	wg       sync.WaitGroup
}

func newDockerWarmPool(owner *DockerRemoteClient, size int) *dockerWarmPool {
	size = clampWarmPoolSize(size)
	if owner == nil || size <= 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &dockerWarmPool{
		owner:    owner,
		size:     size,
		ready:    make(chan string, size),
		refillCh: make(chan struct{}, 1),
		ctx:      ctx,
		cancel:   cancel,
	}
	p.wg.Add(1)
	go p.refillLoop()
	p.triggerRefill()
	return p
}

func (p *dockerWarmPool) triggerRefill() {
	if p == nil || p.closed.Load() {
		return
	}
	select {
	case p.refillCh <- struct{}{}:
	default:
	}
}

func (p *dockerWarmPool) refillLoop() {
	defer p.wg.Done()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-p.refillCh:
			for len(p.ready) < p.size {
				if p.ctx.Err() != nil || p.closed.Load() {
					return
				}
				id, err := p.provisionOne(p.ctx)
				if err != nil {
					// Back off briefly on daemon failure; the next acquire or
					// timer will retry without busy-spinning.
					select {
					case <-p.ctx.Done():
						return
					case <-time.After(2 * time.Second):
					}
					break
				}
				if p.closed.Load() {
					p.owner.removeQuietly(p.ctx, id)
					return
				}
				select {
				case p.ready <- id:
				default:
					p.owner.removeQuietly(p.ctx, id)
				}
			}
		}
	}
}

func (p *dockerWarmPool) provisionOne(parent context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(parent, dockerWarmPoolProvisionTimeout)
	defer cancel()

	image := p.owner.settings.Image
	if err := p.owner.ensureImage(ctx, image); err != nil {
		return "", err
	}
	labels := dockerContainerLabels(nil)
	labels[dockerWarmPoolLabel] = "true"
	labels[dockerIdleTTLLabel] = strconv.Itoa(int(p.owner.settings.IdleTTL.Seconds()))

	offline := false
	created, err := p.owner.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Image: image,
		Config: &container.Config{
			User:       dockerSandboxPID1User,
			Entrypoint: dockerSandboxEntrypoint,
			Cmd:        []string{},
			WorkingDir: SessionWorkspaceRoot,
			Labels:     labels,
		},
		HostConfig: p.owner.hostConfig(RemoteNetworkPolicy{AllowInternetAccess: &offline}),
	})
	if err != nil {
		return "", err
	}
	if err := p.owner.startQueued(ctx, created.ID, "WarmPool"); err != nil {
		p.owner.removeQuietly(ctx, created.ID)
		return "", err
	}
	if err := p.owner.waitUntilRunning(ctx, created.ID, "WarmPool"); err != nil {
		p.owner.removeQuietly(ctx, created.ID)
		return "", err
	}
	return created.ID, nil
}

// acquire returns a verified running pre-warmed container without blocking.
// Returns ("", false) immediately when the pool is empty so callers fall back
// to ordinary cold ContainerCreate.
func (p *dockerWarmPool) acquire(ctx context.Context) (string, bool) {
	if p == nil || p.closed.Load() {
		return "", false
	}
	for {
		select {
		case id := <-p.ready:
			p.triggerRefill()
			inspected, err := p.owner.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
			if err != nil || inspected.Container.State == nil ||
				(!inspected.Container.State.Running && !strings.EqualFold(string(inspected.Container.State.Status), "running")) {
				p.owner.removeQuietly(ctx, id)
				continue
			}
			return id, true
		default:
			p.triggerRefill()
			return "", false
		}
	}
}

// close stops background replenishment and removes every parked container.
func (p *dockerWarmPool) close(ctx context.Context) {
	if p == nil || !p.closed.CompareAndSwap(false, true) {
		return
	}
	p.cancel()
	p.wg.Wait()
	cleanupCtx := context.WithoutCancel(ctx)
	for {
		select {
		case id := <-p.ready:
			p.owner.removeQuietly(cleanupCtx, id)
		default:
			return
		}
	}
}

// canUseWarmPool enforces strict eligibility: only stateless, offline,
// default-image containers with no custom env, metadata, or volume mounts may
// borrow from the warm pool. Session-bound and IM containers always create
// fresh containers carrying their immutable tenant/session/policy labels.
func (c *DockerRemoteClient) canUseWarmPool(req RemoteCreateRequest, image string) bool {
	if c == nil || c.warmPool == nil {
		return false
	}
	if image != c.settings.Image {
		return false
	}
	if len(req.VolumeMounts) > 0 || len(req.Metadata) > 0 || len(req.EnvVars) > 0 {
		return false
	}
	return strings.EqualFold(c.networkMode(req.Network), "none")
}
