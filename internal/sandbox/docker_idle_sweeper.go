// Idle reclamation for the docker backend.
//
// Every other backend gets this for free. Cube and E2B are told an idle
// timeout at creation and the provider pauses or kills the sandbox when it
// elapses, which is why SessionBoundManager never reaps anything itself. The
// Docker daemon has no such concept: a container runs until something stops
// it. Without a sweep, one abandoned session pins its memory and CPU share on
// the host forever.
//
// The sweep needs to know when a sandbox was last used, and Docker exposes no
// exec timestamps. Labels cannot help either — they are immutable after
// create. Track host activity and supplement it with the exec marker where
// writable. IM containers have a read-only root and a volatile workspace.
//
// Idle containers are stopped rather than deleted: their files and session
// binding survive, and Connect starts the same container on the next use.

package sandbox

import (
	"context"
	"log"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// dockerIdleTTLLabel records the TTL each container was created with, so a
// sweep triggered by one workspace config never applies its own TTL to a
// container belonging to another.
const dockerIdleTTLLabel = "com.weknora.sandbox.idle-ttl-seconds"

// dockerSweepMinInterval bounds how often one daemon is swept, no matter how
// many requests trigger it. Sweeping is a list plus one stat per container;
// cheap, but not free enough to run on every execution.
const dockerSweepMinInterval = time.Minute

// dockerSweepBudget bounds one sweep so a wedged daemon cannot leave a
// goroutine hanging around forever.
const dockerSweepBudget = 2 * time.Minute

// dockerSweepThrottle records the last sweep per daemon endpoint. It is
// process-wide because the adapter is rebuilt per request; per-instance state
// would throttle nothing.
var dockerSweepThrottle = struct {
	mu   sync.Mutex
	last map[string]time.Time
}{last: make(map[string]time.Time)}

// dockerIdleSweeper reclaims containers that have not executed anything for
// longer than their TTL.
type dockerIdleSweeper struct {
	client   *DockerRemoteClient
	ttl      time.Duration
	scope    map[string]string
	scopeKey string

	// now is injected by tests.
	now func() time.Time
}

func newDockerIdleSweeper(cli *DockerRemoteClient, ttl time.Duration) *dockerIdleSweeper {
	return &dockerIdleSweeper{client: cli, ttl: ttl, now: time.Now}
}

// trigger runs a sweep in the background unless one ran recently. It detaches
// from the caller's context so finishing the request does not abort the sweep,
// and it never reports failures upward: reclaiming storage must not turn a
// working execution into an error.
func (s *dockerIdleSweeper) trigger(ctx context.Context) {
	if s == nil || s.client == nil {
		return
	}
	if !s.claimSweep() {
		return
	}
	go func() {
		// Drop the chat-trace parent: Engine API list/stat/delete from a
		// sweep must not appear as siblings of agent.round after the tool
		// that triggered the sweep has already finished its span.
		sweepCtx, cancel := context.WithTimeout(
			logger.CloneContextWithoutTrace(ctx), dockerSweepBudget,
		)
		defer cancel()
		if reclaimed, err := s.sweep(sweepCtx); err != nil {
			log.Printf("[sandbox] docker idle sweep failed: %v", err)
		} else if reclaimed > 0 {
			log.Printf("[sandbox] docker idle sweep reclaimed %d container(s)", reclaimed)
		}
	}()
}

// claimSweep reports whether this caller won the right to sweep now.
func (s *dockerIdleSweeper) claimSweep() bool {
	key := s.client.settings.Endpoint.key() + "\x00" + s.scopeKey
	now := s.now()
	dockerSweepThrottle.mu.Lock()
	defer dockerSweepThrottle.mu.Unlock()
	if last, ok := dockerSweepThrottle.last[key]; ok &&
		now.Sub(last) < dockerSweepMinInterval {
		return false
	}
	dockerSweepThrottle.last[key] = now
	return true
}

// sweep stops idle managed containers without removing their files.
func (s *dockerIdleSweeper) sweep(ctx context.Context) (int, error) {
	s.client.pruneStaleActivity(s.now(), s.ttl)
	summaries, err := s.client.List(ctx, RemoteListFilter{Metadata: s.scope})
	if err != nil {
		return 0, err
	}
	reclaimed := 0
	for _, summary := range summaries {
		select {
		case <-ctx.Done():
			return reclaimed, ctx.Err()
		default:
		}
		if summary.State != RemoteStateRunning || !metadataMatches(summary.Metadata, s.scope) ||
			IsIMSandboxMetadata(summary.Metadata) {
			continue
		}
		release, ok := s.client.tryReapContainer(summary.ID)
		if !ok {
			continue
		}
		stopped, err := s.stopIfIdle(ctx, summary)
		release()
		if err != nil {
			log.Printf("[sandbox] docker idle sweep: stop %s: %v", summary.ID, err)
			continue
		}
		if stopped {
			reclaimed++
		}
	}
	return reclaimed, nil
}

// stopIfIdle is called with the exclusive usage guard. Unknown state and any
// running Docker exec fail safe, including a PTY opened by another client.
func (s *dockerIdleSweeper) stopIfIdle(ctx context.Context, summary RemoteSandboxSummary) (bool, error) {
	if !s.isIdle(ctx, summary) {
		return false, nil
	}
	inspected, err := s.client.api.ContainerInspect(ctx, summary.ID, client.ContainerInspectOptions{})
	if err != nil {
		return false, err
	}
	if inspected.Container.State == nil || inspected.Container.State.Status != "running" {
		return false, nil
	}
	for _, execID := range inspected.Container.ExecIDs {
		result, err := s.client.api.ExecInspect(ctx, execID, client.ExecInspectOptions{})
		if err != nil {
			return false, err
		}
		if result.Running {
			return false, nil
		}
	}
	// Docker execs can leave detached child processes behind. Only stop a
	// container whose process tree is exactly the idle init + sleep loop.
	top, err := s.client.api.ContainerTop(ctx, summary.ID, client.ContainerTopOptions{
		Arguments: []string{"-eo", "pid,ppid,comm"},
	})
	if err != nil {
		return false, err
	}
	if !dockerOnlyIdleProcesses(top) {
		return false, nil
	}
	if !s.isIdle(ctx, summary) {
		return false, nil
	}
	_, err = s.client.api.ContainerStop(ctx, summary.ID, client.ContainerStopOptions{})
	return err == nil, err
}

func dockerOnlyIdleProcesses(top client.ContainerTopResult) bool {
	pid, ppid, command := -1, -1, -1
	for i, title := range top.Titles {
		switch strings.ToUpper(strings.TrimSpace(title)) {
		case "PID":
			pid = i
		case "PPID":
			ppid = i
		case "COMMAND", "COMM", "CMD":
			command = i
		}
	}
	if pid < 0 || ppid < 0 || command < 0 || len(top.Processes) == 0 || len(top.Processes) > 2 {
		return false
	}
	var initPID, sleepPPID string
	for _, row := range top.Processes {
		if pid >= len(row) || ppid >= len(row) || command >= len(row) {
			return false
		}
		switch filepath.Base(row[command]) {
		case "docker-init", "tini":
			if initPID != "" {
				return false
			}
			initPID = row[pid]
		case "sleep":
			if sleepPPID != "" {
				return false
			}
			sleepPPID = row[ppid]
		default:
			return false
		}
	}
	if sleepPPID == "" {
		return false
	}
	return len(top.Processes) == 1 || (initPID != "" && sleepPPID == initPID)
}

// isIdle decides whether one container has gone unused for longer than the
// TTL it was created with.
func (s *dockerIdleSweeper) isIdle(ctx context.Context, summary RemoteSandboxSummary) bool {
	return s.client.isIdleOlderThan(ctx, summary, s.ttlFor(summary), s.now())
}

// ttlFor prefers the TTL stamped on the container at creation over this
// client's own configuration.
func (s *dockerIdleSweeper) ttlFor(summary RemoteSandboxSummary) time.Duration {
	if raw, ok := summary.Metadata[dockerIdleTTLLabel]; ok {
		if seconds, err := strconv.Atoi(raw); err == nil {
			return time.Duration(seconds) * time.Second
		}
	}
	return s.ttl
}

// containerLastActivity returns the latest observed activity or start time.
//
// The marker lives inside the container and has to be writable by the account
// the execs run as, so its mtime is attacker-influenced: a script can
// `touch -d` it. A marker too far in the future or an unreadable marker is
// treated as unknown activity, so a possibly live session is not stopped.
func (c *DockerRemoteClient) containerLastActivity(
	ctx context.Context,
	summary RemoteSandboxSummary,
	now time.Time,
) time.Time {
	stat, err := c.api.ContainerStatPath(ctx, summary.ID,
		client.ContainerStatPathOptions{Path: dockerActivityMarker})
	if err != nil && !cerrdefs.IsNotFound(err) {
		return time.Time{}
	}
	last := summary.StartedAt.UTC()
	if host := c.lastActivity(summary.ID); host.After(last) {
		last = host
	}
	if err == nil {
		if stat.Stat.Mtime.IsZero() {
			return time.Time{}
		}
		marker := stat.Stat.Mtime.UTC()
		if marker.After(now.UTC().Add(dockerActivityClockSkew)) {
			return time.Time{}
		}
		if marker.After(last) {
			last = marker
		}
	}
	return last
}

func (c *DockerRemoteClient) isIdleOlderThan(
	ctx context.Context,
	summary RemoteSandboxSummary,
	ttl time.Duration,
	now time.Time,
) bool {
	if ttl <= 0 {
		return false
	}
	lastUsed := c.containerLastActivity(ctx, summary, now)
	if lastUsed.IsZero() {
		// Neither a marker nor a creation timestamp: treating that as idle
		// would risk deleting a sandbox that is merely unreadable right now.
		return false
	}
	return now.UTC().Sub(lastUsed) > ttl
}

func (c *DockerRemoteClient) effectiveDefaultIdleTTL() time.Duration {
	if c != nil && c.settings.IdleTTL > 0 {
		return c.settings.IdleTTL
	}
	return DefaultDockerIdleTTL
}

func (c *DockerRemoteClient) containerIdleTTL(summary RemoteSandboxSummary, fallback time.Duration) time.Duration {
	if raw, ok := summary.Metadata[dockerIdleTTLLabel]; ok {
		if seconds, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	if fallback > 0 {
		return fallback
	}
	return c.effectiveDefaultIdleTTL()
}

const minOrphanIMIdleCutoff = 30 * time.Minute

func dockerSnapshotMatches(candidate, target string) bool {
	c := strings.TrimSpace(candidate)
	t := strings.TrimSpace(target)
	if c == "" || t == "" {
		return false
	}
	return c == t || dockerCanonicalSnapshotID(c) == dockerCanonicalSnapshotID(t)
}

func sessionKeyFromMetadata(metadata map[string]string) (SessionSandboxKey, bool) {
	rawTenant := strings.TrimSpace(metadata[remoteMetadataTenantID])
	rawSession := strings.TrimSpace(metadata[remoteMetadataSessionID])
	if rawTenant == "" || rawSession == "" {
		return SessionSandboxKey{}, false
	}
	tenantID, err := strconv.ParseUint(rawTenant, 10, 64)
	if err != nil || tenantID == 0 {
		return SessionSandboxKey{}, false
	}
	key := SessionSandboxKey{TenantID: tenantID, SessionID: rawSession}
	if err := key.Validate(); err != nil {
		return SessionSandboxKey{}, false
	}
	return key, true
}

// reapStoppedContainersForSnapshot removes exited Web session containers
// pinned to snapshotID once their exit timestamp is strictly older than the
// container's idle TTL. It deliberately ignores created, paused, running, IM,
// and shared user-machine containers.
func (c *DockerRemoteClient) reapStoppedContainersForSnapshot(
	ctx context.Context,
	scope map[string]string,
	snapshotID string,
	bindings SessionSandboxBindingStore,
	now func() time.Time,
) (int, error) {
	targetSnapshot := strings.TrimSpace(snapshotID)
	if c == nil || targetSnapshot == "" {
		return 0, nil
	}
	if now == nil {
		now = time.Now
	}
	summaries, err := c.List(ctx, RemoteListFilter{Metadata: scope})
	if err != nil {
		return 0, err
	}
	baseIdleTTL := c.effectiveDefaultIdleTTL()
	reaped := 0
	for _, summary := range summaries {
		select {
		case <-ctx.Done():
			return reaped, ctx.Err()
		default:
		}
		if summary.ID == "" || !metadataMatches(summary.Metadata, scope) {
			continue
		}
		if !dockerSnapshotMatches(summary.TemplateID, targetSnapshot) {
			continue
		}
		if IsIMSandboxMetadata(summary.Metadata) || summary.Metadata[remoteMetadataAllocation] == MetadataAllocationUser {
			continue
		}
		if summary.State == RemoteStateRunning {
			continue
		}

		key, hasKey := sessionKeyFromMetadata(summary.Metadata)
		reapOne := func(workCtx context.Context) (bool, error) {
			release, ok := c.tryReapContainer(summary.ID)
			if !ok {
				return false, nil
			}
			defer release()

			inspected, err := c.api.ContainerInspect(workCtx, summary.ID, client.ContainerInspectOptions{})
			if err != nil {
				if cerrdefs.IsNotFound(err) {
					return false, nil
				}
				return false, err
			}
			if inspected.Container.Config != nil {
				labels := inspected.Container.Config.Labels
				if IsIMSandboxMetadata(labels) || labels[remoteMetadataAllocation] == MetadataAllocationUser {
					return false, nil
				}
				if !metadataMatches(dockerSandboxMetadata(labels), scope) {
					return false, nil
				}
				if img := strings.TrimSpace(inspected.Container.Config.Image); img != "" && !dockerSnapshotMatches(img, targetSnapshot) {
					return false, nil
				}
			}
			state := inspected.Container.State
			if state == nil || !strings.EqualFold(string(state.Status), "exited") {
				return false, nil
			}
			if len(inspected.Container.ExecIDs) != 0 {
				return false, nil
			}
			finishedAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(state.FinishedAt))
			if err != nil || finishedAt.IsZero() || finishedAt.Year() <= 1 {
				return false, nil
			}
			ttl := c.containerIdleTTL(summary, baseIdleTTL)
			if now().UTC().Sub(finishedAt.UTC()) <= ttl {
				return false, nil
			}
			if _, err := c.api.ContainerRemove(workCtx, summary.ID, client.ContainerRemoveOptions{
				Force:         false,
				RemoveVolumes: true,
			}); err != nil {
				if cerrdefs.IsNotFound(err) {
					return false, nil
				}
				return false, err
			}
			c.forgetActivity(summary.ID)
			if hasKey && bindings != nil {
				if _, delErr := bindings.DeleteIfMatch(workCtx, key, SandboxTypeDocker, summary.ID); delErr != nil {
					log.Printf("[sandbox] delete binding for reaped container %s (%s): %v", summary.ID, key, delErr)
				}
			}
			return true, nil
		}

		var (
			removed bool
			reapErr error
		)
		if hasKey && bindings != nil {
			reapErr = bindings.WithLifecycleLock(ctx, key, func(lockCtx context.Context) error {
				var err error
				removed, err = reapOne(lockCtx)
				return err
			})
		} else {
			removed, reapErr = reapOne(ctx)
		}
		if reapErr != nil {
			log.Printf("[sandbox] reap stopped container %s for snapshot %s: %v", summary.ID, targetSnapshot, reapErr)
			continue
		}
		if removed {
			reaped++
		}
	}
	return reaped, nil
}

// reapStaleRunningContainers non-destructively stops orphaned IM containers
// and long-idle zombie Web containers (including those holding detached
// subprocesses) when no active turn or background activity exists.
func (c *DockerRemoteClient) reapStaleRunningContainers(
	ctx context.Context,
	scope map[string]string,
	zombieCutoff time.Duration,
	bindings SessionSandboxBindingStore,
	now func() time.Time,
) (int, error) {
	if c == nil {
		return 0, nil
	}
	if now == nil {
		now = time.Now
	}
	c.pruneStaleActivity(now(), zombieCutoff)
	summaries, err := c.List(ctx, RemoteListFilter{
		Metadata: scope,
		States:   []RemoteSandboxState{RemoteStateRunning},
	})
	if err != nil {
		return 0, err
	}
	baseIdleTTL := c.effectiveDefaultIdleTTL()
	reclaimed := 0
	for _, summary := range summaries {
		select {
		case <-ctx.Done():
			return reclaimed, ctx.Err()
		default:
		}
		if summary.ID == "" || summary.State != RemoteStateRunning || !metadataMatches(summary.Metadata, scope) {
			continue
		}
		if summary.Metadata[remoteMetadataAllocation] == MetadataAllocationUser {
			continue
		}

		ttl := c.containerIdleTTL(summary, baseIdleTTL)
		var (
			stopped bool
			stopErr error
		)
		if IsIMSandboxMetadata(summary.Metadata) {
			cutoff := ttl
			if cutoff < minOrphanIMIdleCutoff {
				cutoff = minOrphanIMIdleCutoff
			}
			stopped, stopErr = c.stopOrphanIMIfIdle(ctx, summary, scope, cutoff, now)
		} else {
			cutoff := zombieCutoff
			fourTTL := time.Duration(math.MaxInt64)
			if ttl <= math.MaxInt64/4 {
				fourTTL = 4 * ttl
			}
			if fourTTL > cutoff {
				cutoff = fourTTL
			}
			stopped, stopErr = c.stopZombieWebIfIdle(ctx, summary, scope, cutoff, bindings, now)
		}
		if stopErr != nil {
			log.Printf("[sandbox] reap stale running container %s: %v", summary.ID, stopErr)
			continue
		}
		if stopped {
			reclaimed++
		}
	}
	return reclaimed, nil
}

func (c *DockerRemoteClient) stopOrphanIMIfIdle(
	ctx context.Context,
	summary RemoteSandboxSummary,
	scope map[string]string,
	cutoff time.Duration,
	now func() time.Time,
) (bool, error) {
	// IM containers carry a hashed imPhysicalKey in remoteMetadataSessionID, so
	// WithLifecycleLock on that hash would not exclude an active IM turn lock.
	// Check before inspection and allow a new turn to pin during Docker RPCs.
	if c.isIMContainerActive(summary.ID) || !c.isIdleOlderThan(ctx, summary, cutoff, now()) {
		return false, nil
	}
	inspected, err := c.api.ContainerInspect(ctx, summary.ID, client.ContainerInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if inspected.Container.State == nil || !strings.EqualFold(string(inspected.Container.State.Status), "running") {
		return false, nil
	}
	if len(inspected.Container.ExecIDs) != 0 {
		return false, nil
	}
	if inspected.Container.Config != nil {
		labels := inspected.Container.Config.Labels
		if !IsIMSandboxMetadata(labels) || labels[remoteMetadataAllocation] == MetadataAllocationUser ||
			!metadataMatches(dockerSandboxMetadata(labels), scope) {
			return false, nil
		}
	}
	// List only supplies Created. A restarted container has a new tmpfs
	// and may not yet have any activity visible to this process.
	started, err := time.Parse(time.RFC3339Nano, inspected.Container.State.StartedAt)
	if err == nil && started.After(summary.StartedAt) {
		summary.StartedAt = started.UTC()
	}
	if c.isIMContainerActive(summary.ID) || !c.isIdleOlderThan(ctx, summary, cutoff, now()) {
		return false, nil
	}
	top, err := c.api.ContainerTop(ctx, summary.ID, client.ContainerTopOptions{
		Arguments: []string{"-eo", "pid,ppid,comm"},
	})
	if err != nil {
		return false, err
	}
	if !dockerOnlyIdleProcesses(top) {
		return false, nil
	}
	at := now()
	last := c.containerLastActivity(ctx, summary, at)
	if last.IsZero() || at.Sub(last) <= cutoff {
		return false, nil
	}
	// The exclusive lease closes the gap between the last pin check and
	// ContainerStop. Never wait for an admitted operation or turn.
	release, ok := c.tryReapContainer(summary.ID)
	if !ok {
		return false, nil
	}
	defer release()
	if c.isIMContainerActive(summary.ID) || c.lastActivity(summary.ID).After(last) {
		return false, nil
	}
	return c.stopStaleContainer(ctx, summary.ID, "im_orphan", at.Sub(last), cutoff)
}

func (c *DockerRemoteClient) stopZombieWebIfIdle(
	ctx context.Context,
	summary RemoteSandboxSummary,
	scope map[string]string,
	cutoff time.Duration,
	bindings SessionSandboxBindingStore,
	now func() time.Time,
) (bool, error) {
	leaser, ok := bindings.(sessionTurnLeaseStore)
	if !ok || bindings == nil {
		return false, nil
	}
	key, ok := sessionKeyFromMetadata(summary.Metadata)
	if !ok {
		return false, nil
	}
	release, ok := c.tryReapContainer(summary.ID)
	if !ok {
		return false, nil
	}
	defer release()

	if !c.isIdleOlderThan(ctx, summary, cutoff, now()) {
		return false, nil
	}
	active, _, err := leaser.TurnState(ctx, key)
	if err != nil || active {
		return false, nil
	}
	inspected, err := c.api.ContainerInspect(ctx, summary.ID, client.ContainerInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if inspected.Container.State == nil || !strings.EqualFold(string(inspected.Container.State.Status), "running") {
		return false, nil
	}
	if len(inspected.Container.ExecIDs) != 0 {
		return false, nil
	}
	if inspected.Container.Config != nil {
		labels := inspected.Container.Config.Labels
		if IsIMSandboxMetadata(labels) || labels[remoteMetadataAllocation] == MetadataAllocationUser ||
			!metadataMatches(dockerSandboxMetadata(labels), scope) {
			return false, nil
		}
	}
	at := now()
	last := c.containerLastActivity(ctx, summary, at)
	if last.IsZero() || at.Sub(last) <= cutoff {
		return false, nil
	}
	active, _, err = leaser.TurnState(ctx, key)
	if err != nil || active {
		return false, nil
	}
	return c.stopStaleContainer(ctx, summary.ID, "web_zombie", at.Sub(last), cutoff)
}

// stopStaleContainer runs under the exclusive usage lease.
func (c *DockerRemoteClient) stopStaleContainer(
	ctx context.Context, id, mode string, idle, cutoff time.Duration,
) (bool, error) {
	if _, err := c.api.ContainerStop(ctx, id, client.ContainerStopOptions{}); err != nil {
		return false, err
	}
	log.Printf("[sandbox] stopped container id=%.12s mode=%s idle=%s cutoff=%s", id, mode, idle, cutoff)
	return true, nil
}

// dockerActivityClockSkew is how far ahead of WeKnora the daemon's clock may
// run before a marker is treated as forged. The marker is stamped by the
// daemon host while the comparison happens here, and the two are not
// necessarily the same machine.
const dockerActivityClockSkew = 2 * time.Minute
