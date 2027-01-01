package octo

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
)

const (
	asyncDispatchWorkers     = 8
	asyncDispatchQueueCap    = 64
	recentDMPeerMaxEntries   = 128
	diagThrottleInterval     = time.Minute
	restHeartbeatInterval    = 30 * time.Second
	restHeartbeatTimeout     = 5 * time.Second
	kickExpBackoffBase       = time.Second
	kickExpBackoffMax        = 30 * time.Second
	kickHealthyResetDuration = 30 * time.Second
)

// RuntimeDiagnostics exposes a body-free snapshot of WebSocket transport and
// intake queue health for read-only inspection and tests.
type RuntimeDiagnostics struct {
	LastFrameAt           time.Time
	LastPongAt            time.Time
	LastAckAt             time.Time
	LastAcceptedAt        time.Time
	LastDropAt            time.Time
	LastDropReason        string
	HeartbeatFailures     int64
	RESTHeartbeatFailures int64
	IntakeTimeouts        int64
	IntakeQueueDepth      int64
	IntakeOldestWaitMs    int64
	ExecQueueDepth        int64
	ReconnectCount        int64
}

func unixNanoTime(ns int64) time.Time {
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// RuntimeDiagnostics returns a wait-free, body-free health snapshot for this
// Octo adapter without touching the database or external APIs.
func (a *Adapter) RuntimeDiagnostics() RuntimeDiagnostics {
	if a == nil {
		return RuntimeDiagnostics{}
	}
	reason, _ := a.lastDropReason.Load().(string)
	a.execPoolMu.Lock()
	pool := a.execPool
	a.execPoolMu.Unlock()
	var execDepth int64
	if pool != nil {
		execDepth = pool.depth.Load()
	}
	return RuntimeDiagnostics{
		LastFrameAt:           unixNanoTime(a.wsStats.LastFrameUnixNano.Load()),
		LastPongAt:            unixNanoTime(a.wsStats.LastPongUnixNano.Load()),
		LastAckAt:             unixNanoTime(a.wsStats.LastAckUnixNano.Load()),
		LastAcceptedAt:        unixNanoTime(a.lastAcceptedNano.Load()),
		LastDropAt:            unixNanoTime(a.lastDropNano.Load()),
		LastDropReason:        reason,
		HeartbeatFailures:     a.wsStats.HeartbeatFailures.Load(),
		RESTHeartbeatFailures: a.restHeartbeatFailures.Load(),
		IntakeTimeouts:        a.wsStats.IntakeTimeouts.Load(),
		IntakeQueueDepth:      a.wsStats.IntakeQueueDepth.Load(),
		IntakeOldestWaitMs:    a.wsStats.IntakeOldestWaitMs(),
		ExecQueueDepth:        execDepth,
		ReconnectCount:        a.wsStats.ReconnectCount.Load(),
	}
}

func (a *Adapter) recordInboundDrop(ctx context.Context, reason string, chatType im.ChatType) {
	if a == nil || reason == "" {
		return
	}
	a.lastDropNano.Store(time.Now().UnixNano())
	a.lastDropReason.Store(reason)
	key := reason + ":" + string(chatType)
	a.dropDiagMu.Lock()
	if a.dropDiagAt == nil {
		a.dropDiagAt = make(map[string]time.Time)
	}
	shouldLog := time.Since(a.dropDiagAt[key]) >= diagThrottleInterval
	if shouldLog {
		a.dropDiagAt[key] = time.Now()
	}
	a.dropDiagMu.Unlock()
	if shouldLog {
		logger.Warnf(ctx, "[IM] Octo inbound dropped: channel=%s reason=%s chat_type=%s", a.channelID, reason, chatType)
	}
}

func (a *Adapter) warnHeartbeatFailure(ctx context.Context) {
	if a == nil {
		return
	}
	a.restHeartbeatFailures.Add(1)
	a.dropDiagMu.Lock()
	if a.dropDiagAt == nil {
		a.dropDiagAt = make(map[string]time.Time)
	}
	shouldLog := time.Since(a.dropDiagAt["rest_heartbeat"]) >= diagThrottleInterval
	if shouldLog {
		a.dropDiagAt["rest_heartbeat"] = time.Now()
	}
	a.dropDiagMu.Unlock()
	if shouldLog {
		logger.Warnf(ctx, "[IM] Octo REST heartbeat failed: channel=%s err_code=heartbeat_unavailable", a.channelID)
	}
}

// InvalidateCachesOnReconnect clears short-lived adapter caches after a WS
// reconnect so subsequent admissions and renders observe fresh platform state.
func (a *Adapter) InvalidateCachesOnReconnect() {
	if a == nil {
		return
	}
	a.cardProfile.invalidate()
	a.scopeDocs.clear()
	a.InvalidateRelayDiscoveryCache()
	a.profileMu.Lock()
	a.profileCache = nil
	a.profileMu.Unlock()
}

func (a *Adapter) reconnectSyncChan() <-chan struct{} {
	a.reconnectSyncMu.Lock()
	defer a.reconnectSyncMu.Unlock()
	if a.reconnectSyncCh == nil {
		a.reconnectSyncCh = make(chan struct{}, 1)
	}
	return a.reconnectSyncCh
}

func (a *Adapter) triggerReconnectSync() {
	a.reconnectSyncMu.Lock()
	if a.reconnectSyncCh == nil {
		a.reconnectSyncCh = make(chan struct{}, 1)
	}
	ch := a.reconnectSyncCh
	a.reconnectSyncMu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (a *Adapter) rememberRecentDMPeer(uid string) {
	if a == nil || uid == "" || uid == a.uid {
		return
	}
	now := time.Now()
	a.recentDMMu.Lock()
	defer a.recentDMMu.Unlock()
	if a.recentDMPeers == nil {
		a.recentDMPeers = make(map[string]time.Time)
	}
	if _, exists := a.recentDMPeers[uid]; !exists && len(a.recentDMPeers) >= recentDMPeerMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, at := range a.recentDMPeers {
			if oldestKey == "" || at.Before(oldestAt) {
				oldestKey, oldestAt = k, at
			}
		}
		if oldestKey != "" {
			delete(a.recentDMPeers, oldestKey)
		}
	}
	a.recentDMPeers[uid] = now
	if a.redisClient() != nil {
		go a.persistRecentDMPeer(uid, now)
	}
}

func (a *Adapter) snapshotRecentDMPeers() []string {
	if a == nil {
		return nil
	}
	a.recentDMMu.Lock()
	defer a.recentDMMu.Unlock()
	if len(a.recentDMPeers) == 0 {
		return nil
	}
	type peerEntry struct {
		uid string
		at  time.Time
	}
	entries := make([]peerEntry, 0, len(a.recentDMPeers))
	for uid, at := range a.recentDMPeers {
		entries = append(entries, peerEntry{uid: uid, at: at})
	}
	slices.SortFunc(entries, func(x, y peerEntry) int {
		if x.at.After(y.at) {
			return -1
		}
		if x.at.Before(y.at) {
			return 1
		}
		return 0
	})
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.uid)
	}
	return out
}

func (a *Adapter) waitAsyncDispatch(maxWait time.Duration) {
	if a == nil || maxWait <= 0 {
		return
	}
	a.execPoolMu.Lock()
	pool := a.execPool
	a.execPoolMu.Unlock()
	if pool != nil {
		pool.wait(maxWait)
	}
}

func (a *Adapter) asyncDispatch() *asyncDispatchPool {
	a.execPoolMu.Lock()
	defer a.execPoolMu.Unlock()
	if a.execPool == nil {
		a.execPool = newAsyncDispatchPool(asyncDispatchWorkers, asyncDispatchQueueCap)
	}
	return a.execPool
}

func intakeLaneKey(msg *im.IncomingMessage) string {
	if msg == nil {
		return ""
	}
	if msg.ChatType == im.ChatTypeDirect {
		return "1:" + msg.UserID
	}
	return "2:" + msg.ChatID
}

// asyncDispatchPool runs post-persistence HandleMessage handoffs strictly in
// FIFO order per conversation lane without blocking the WS intake pool or
// delaying RECVACK (Invariant #11). Slots are reserved BEFORE the inbox row is
// inserted so a full queue never leaves an unacked orphan row.
type asyncDispatchPool struct {
	mu       sync.Mutex
	lanes    map[string]*asyncDispatchLane
	sem      chan struct{}
	queueCap int
	depth    atomic.Int64
	wg       sync.WaitGroup
}

type asyncDispatchItem struct {
	ctx context.Context
	fn  func()
}

type asyncDispatchLane struct {
	queue    []asyncDispatchItem
	active   bool
	reserved int
}

type asyncDispatchReservation struct {
	pool    *asyncDispatchPool
	laneKey string
	lane    *asyncDispatchLane
	done    atomic.Bool
}

func newAsyncDispatchPool(workers, queueCap int) *asyncDispatchPool {
	if workers <= 0 {
		workers = 1
	}
	if queueCap <= 0 {
		queueCap = asyncDispatchQueueCap
	}
	return &asyncDispatchPool{
		lanes:    make(map[string]*asyncDispatchLane),
		sem:      make(chan struct{}, workers),
		queueCap: queueCap,
	}
}

func (p *asyncDispatchPool) reserve(laneKey string) (*asyncDispatchReservation, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	lane := p.lanes[laneKey]
	if lane == nil {
		lane = &asyncDispatchLane{}
		p.lanes[laneKey] = lane
	}
	if len(lane.queue)+lane.reserved >= p.queueCap {
		if !lane.active && len(lane.queue) == 0 && lane.reserved == 0 {
			delete(p.lanes, laneKey)
		}
		return nil, false
	}
	lane.reserved++
	return &asyncDispatchReservation{pool: p, laneKey: laneKey, lane: lane}, true
}

func (r *asyncDispatchReservation) release() {
	if r == nil || !r.done.CompareAndSwap(false, true) {
		return
	}
	p := r.pool
	p.mu.Lock()
	if r.lane.reserved > 0 {
		r.lane.reserved--
	}
	if !r.lane.active && len(r.lane.queue) == 0 && r.lane.reserved == 0 {
		delete(p.lanes, r.laneKey)
	}
	p.mu.Unlock()
}

func (r *asyncDispatchReservation) commit(execCtx context.Context, fn func()) {
	if r == nil || !r.done.CompareAndSwap(false, true) {
		return
	}
	p := r.pool
	p.mu.Lock()
	if r.lane.reserved > 0 {
		r.lane.reserved--
	}
	if fn == nil || (execCtx != nil && execCtx.Err() != nil) {
		if !r.lane.active && len(r.lane.queue) == 0 && r.lane.reserved == 0 {
			delete(p.lanes, r.laneKey)
		}
		p.mu.Unlock()
		return
	}
	r.lane.queue = append(r.lane.queue, asyncDispatchItem{ctx: execCtx, fn: fn})
	p.depth.Add(1)
	if !r.lane.active {
		r.lane.active = true
		p.wg.Add(1)
		go p.drainLane(r.laneKey, r.lane)
	}
	p.mu.Unlock()
}

func (p *asyncDispatchPool) wait(maxWait time.Duration) {
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (p *asyncDispatchPool) drainLane(laneKey string, lane *asyncDispatchLane) {
	defer p.wg.Done()
	for {
		p.mu.Lock()
		if len(lane.queue) == 0 {
			lane.active = false
			if lane.reserved == 0 {
				delete(p.lanes, laneKey)
			}
			p.mu.Unlock()
			return
		}
		item := lane.queue[0]
		lane.queue[0] = asyncDispatchItem{}
		lane.queue = lane.queue[1:]
		p.depth.Add(-1)
		p.mu.Unlock()

		if item.ctx != nil && item.ctx.Err() != nil {
			continue
		}
		if item.ctx != nil {
			select {
			case p.sem <- struct{}{}:
			case <-item.ctx.Done():
				continue
			}
		} else {
			p.sem <- struct{}{}
		}
		p.runItem(item)
	}
}

func (p *asyncDispatchPool) runItem(item asyncDispatchItem) {
	defer func() { <-p.sem }()
	if item.ctx == nil || item.ctx.Err() == nil {
		item.fn()
	}
}
