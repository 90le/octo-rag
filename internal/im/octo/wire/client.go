package wire

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Tunable WebSocket timing and bounded intake parameters. Exposed as package
// vars so local protocol tests can exercise fast dead-connection detection and
// backpressure without sleeping tens of seconds.
var (
	wsConnectReadDeadline   = 15 * time.Second
	wsHeartbeatInterval     = 10 * time.Second
	wsReadDeadline          = 30 * time.Second
	wsWriteDeadline         = 10 * time.Second
	wsIntakeDispatchTimeout = 15 * time.Second

	wsNormalIntakeWorkers  = 8
	wsFastIntakeWorkers    = 8
	wsChannelQueueCapacity = 64
	wsIntakeEnqueueTimeout = 500 * time.Millisecond

	// ErrHeartbeatTimeout is returned when a connection fails to receive an
	// explicit 0x80 PONG before the next ping interval elapses.
	ErrHeartbeatTimeout = errors.New("octo heartbeat timeout")
	// ErrIntakeTimeout is returned when a single inbound dispatch exceeds
	// wsIntakeDispatchTimeout without completing. No RECVACK is emitted.
	ErrIntakeTimeout = errors.New("octo inbound intake timed out")
)

// ConnectionStats records wait-free, body-free transport health indicators.
type ConnectionStats struct {
	LastFrameUnixNano atomic.Int64
	LastPongUnixNano  atomic.Int64
	LastAckUnixNano   atomic.Int64
	HeartbeatFailures atomic.Int64
	IntakeTimeouts    atomic.Int64
	IntakeQueueDepth  atomic.Int64
	ReconnectCount    atomic.Int64

	oldestMu    sync.RWMutex
	oldestProbe func() int64
}

func (s *ConnectionStats) setOldestProbe(fn func() int64) {
	if s == nil {
		return
	}
	s.oldestMu.Lock()
	s.oldestProbe = fn
	s.oldestMu.Unlock()
}

// IntakeOldestWaitMs returns the age in milliseconds of the oldest queued
// inbound frame across the active connection's intake pools.
func (s *ConnectionStats) IntakeOldestWaitMs() int64 {
	if s == nil {
		return 0
	}
	s.oldestMu.RLock()
	fn := s.oldestProbe
	s.oldestMu.RUnlock()
	if fn == nil {
		return 0
	}
	return fn()
}

// Credentials is obtained from the authenticated Octo register API, not a message.
// DeviceID is optional; when empty a fresh random identifier ending in "W" is
// generated for every connection so stale session slots do not collide.
type Credentials struct{ UID, Token, URL, DeviceID string }

// RunConnection runs one authenticated connection. The caller owns reconnect and
// registration refresh. Dispatch must durably accept/queue a message before it
// returns nil. An error closes the connection without acknowledging that message.
// This layer does not execute an Agent, decide KB access, or log message bodies.
func RunConnection(ctx context.Context, creds Credentials, dispatch func(context.Context, *Message) error, onReady ...func()) error {
	return RunConnectionWithStats(ctx, creds, nil, dispatch, onReady...)
}

// RunConnectionWithStats behaves identically to RunConnection while updating
// optional body-free transport metrics in stats.
func RunConnectionWithStats(ctx context.Context, creds Credentials, stats *ConnectionStats, dispatch func(context.Context, *Message) error, onReady ...func()) error {
	if dispatch == nil || creds.UID == "" || creds.Token == "" {
		return errors.New("Octo connection requires identity and dispatch")
	}
	u, err := url.Parse(creds.URL)
	if err != nil || u.Scheme != "wss" || u.Hostname() != "im.deepminer.com.cn" || (u.Port() != "" && u.Port() != "443") || u.User != nil || u.Fragment != "" {
		return errors.New("untrusted Octo WebSocket URL")
	}
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: http.ProxyFromEnvironment}
	conn, resp, err := dialer.DialContext(ctx, creds.URL, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return errors.New("Octo WebSocket connection failed")
	}
	return runConnectionWithStats(ctx, conn, creds, stats, dispatch, onReady...)
}

// isRelayWakeupFrame identifies bot messages arriving in a subarea (channel
// type 5). These packets may wake active relay waiters and must use a fast
// intake pool isolated from slow human QA authorization HTTP calls.
func isRelayWakeupFrame(msg *Message) bool {
	return msg != nil && msg.ChannelType == 5 && strings.HasSuffix(msg.Sender, "_bot")
}

// wsIntakePool runs bounded per-channel-ordered intake workers so the single
// WebSocket read goroutine never blocks on HTTP auth or database persistence.
// RECVACK is sent strictly after dispatch returns nil (Invariant #11).
type wsIntakePool struct {
	ctx             context.Context
	dispatch        func(context.Context, *Message) error
	writeAck        func(*Message) error
	onError         func(error)
	stats           *ConnectionStats
	queueCap        int
	enqueueTimeout  time.Duration
	dispatchTimeout time.Duration

	sem   chan struct{}
	mu    sync.Mutex
	lanes map[string]*wsIntakeLane
	wg    sync.WaitGroup
}

type wsIntakeItem struct {
	msg        *Message
	enqueuedAt time.Time
}

type wsIntakeLane struct {
	queue  []wsIntakeItem
	active bool
}

func newWSIntakePool(
	ctx context.Context,
	workers int,
	stats *ConnectionStats,
	dispatch func(context.Context, *Message) error,
	writeAck func(*Message) error,
	onError func(error),
) *wsIntakePool {
	if workers <= 0 {
		workers = 1
	}
	return &wsIntakePool{
		ctx:             ctx,
		dispatch:        dispatch,
		writeAck:        writeAck,
		onError:         onError,
		stats:           stats,
		queueCap:        wsChannelQueueCapacity,
		enqueueTimeout:  wsIntakeEnqueueTimeout,
		dispatchTimeout: wsIntakeDispatchTimeout,
		sem:             make(chan struct{}, workers),
		lanes:           make(map[string]*wsIntakeLane),
	}
}

func (p *wsIntakePool) oldestWaitMs(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var oldest time.Time
	for _, lane := range p.lanes {
		if len(lane.queue) == 0 {
			continue
		}
		ts := lane.queue[0].enqueuedAt
		if oldest.IsZero() || ts.Before(oldest) {
			oldest = ts
		}
	}
	if oldest.IsZero() {
		return 0
	}
	ms := now.Sub(oldest).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

func (p *wsIntakePool) dropQueueLocked(laneKey string, lane *wsIntakeLane) {
	if n := len(lane.queue); n > 0 && p.stats != nil {
		p.stats.IntakeQueueDepth.Add(-int64(n))
	}
	lane.active = false
	lane.queue = nil
	delete(p.lanes, laneKey)
}

func (p *wsIntakePool) enqueue(laneKey string, msg *Message) error {
	deadline := time.NewTimer(p.enqueueTimeout)
	defer deadline.Stop()
	retry := time.NewTicker(5 * time.Millisecond)
	defer retry.Stop()

	for {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		lane := p.lanes[laneKey]
		if lane == nil {
			lane = &wsIntakeLane{}
			p.lanes[laneKey] = lane
		}
		if len(lane.queue) < p.queueCap {
			lane.queue = append(lane.queue, wsIntakeItem{msg: msg, enqueuedAt: time.Now()})
			if p.stats != nil {
				p.stats.IntakeQueueDepth.Add(1)
			}
			if !lane.active {
				lane.active = true
				p.wg.Add(1)
				go p.drainLane(laneKey, lane)
			}
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()

		select {
		case <-p.ctx.Done():
			return p.ctx.Err()
		case <-deadline.C:
			return errors.New("octo inbound intake queue full")
		case <-retry.C:
		}
	}
}

func (p *wsIntakePool) drainLane(laneKey string, lane *wsIntakeLane) {
	defer p.wg.Done()
	for {
		p.mu.Lock()
		if p.ctx.Err() != nil || len(lane.queue) == 0 {
			p.dropQueueLocked(laneKey, lane)
			p.mu.Unlock()
			return
		}
		item := lane.queue[0]
		lane.queue[0] = wsIntakeItem{}
		lane.queue = lane.queue[1:]
		if p.stats != nil {
			p.stats.IntakeQueueDepth.Add(-1)
		}
		p.mu.Unlock()

		select {
		case p.sem <- struct{}{}:
		case <-p.ctx.Done():
			p.mu.Lock()
			p.dropQueueLocked(laneKey, lane)
			p.mu.Unlock()
			return
		}

		err := p.processOne(item.msg)
		<-p.sem
		if err != nil {
			if p.ctx.Err() == nil {
				p.onError(err)
			}
			p.mu.Lock()
			p.dropQueueLocked(laneKey, lane)
			p.mu.Unlock()
			return
		}
	}
}

func (p *wsIntakePool) processOne(msg *Message) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	msgCtx, cancel := context.WithTimeout(p.ctx, p.dispatchTimeout)
	defer cancel()

	// Guard dispatch behind a select so a hung or context-ignoring call cannot
	// wedge this lane or stall channel shutdown past the timeout. No RECVACK is
	// ever written unless dispatch explicitly returns nil before cancellation.
	done := make(chan error, 1)
	go func() {
		done <- p.dispatch(msgCtx, msg)
	}()

	select {
	case err := <-done:
		if err != nil {
			return errors.New("octo inbound was not accepted")
		}
	case <-msgCtx.Done():
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		if p.stats != nil {
			p.stats.IntakeTimeouts.Add(1)
		}
		return fmt.Errorf("%w (channel_type=%d)", ErrIntakeTimeout, msg.ChannelType)
	}
	if err := p.ctx.Err(); err != nil {
		return err
	}
	return p.writeAck(msg)
}

func (p *wsIntakePool) wait(maxWait time.Duration) {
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

// runConnection owns an already-upgraded socket. Kept separate for local
// protocol/lifecycle tests; public callers cannot override the approved WSS host.
func runConnection(ctx context.Context, conn *websocket.Conn, creds Credentials, dispatch func(context.Context, *Message) error, onReady ...func()) error {
	return runConnectionWithStats(ctx, conn, creds, nil, dispatch, onReady...)
}

func runConnectionWithStats(ctx context.Context, conn *websocket.Conn, creds Credentials, stats *ConnectionStats, dispatch func(context.Context, *Message) error, onReady ...func()) error {
	defer conn.Close()
	connectDeadline := wsConnectReadDeadline
	heartbeatInterval := wsHeartbeatInterval
	readDeadline := wsReadDeadline
	writeDeadline := wsWriteDeadline

	conn.SetReadLimit(MaxPacket)
	_ = conn.SetReadDeadline(time.Now().Add(connectDeadline))
	var writes sync.Mutex
	write := func(data []byte) error {
		writes.Lock()
		defer writes.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(writeDeadline))
		return conn.WriteMessage(websocket.BinaryMessage, data)
	}
	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	var (
		errMu        sync.Mutex
		asyncErr     error
		failOnce     sync.Once
		awaitingPong atomic.Bool
		readRefresh  = func() {
			_ = conn.SetReadDeadline(time.Now().Add(readDeadline))
		}
	)
	recordAsyncErr := func(err error) {
		if err == nil {
			return
		}
		failOnce.Do(func() {
			errMu.Lock()
			asyncErr = err
			errMu.Unlock()
			cancelConn()
			_ = conn.Close()
		})
	}
	getAsyncErr := func() error {
		errMu.Lock()
		defer errMu.Unlock()
		return asyncErr
	}

	writeAck := func(message *Message) error {
		ack, ackErr := Acknowledge(message)
		if ackErr != nil {
			return ackErr
		}
		if err := write(ack); err != nil {
			return errors.New("octo acknowledgment failed")
		}
		if stats != nil {
			stats.LastAckUnixNano.Store(time.Now().UnixNano())
		}
		return nil
	}

	normalIntake := newWSIntakePool(connCtx, wsNormalIntakeWorkers, stats, dispatch, writeAck, recordAsyncErr)
	fastIntake := newWSIntakePool(connCtx, wsFastIntakeWorkers, stats, dispatch, writeAck, recordAsyncErr)
	if stats != nil {
		stats.setOldestProbe(func() int64 {
			now := time.Now()
			return max(normalIntake.oldestWaitMs(now), fastIntake.oldestWaitMs(now))
		})
	}

	done := make(chan struct{})
	var hbWG sync.WaitGroup
	defer func() {
		cancelConn()
		close(done)
		hbWG.Wait()
		waitBudget := 500 * time.Millisecond
		if ctx.Err() != nil {
			waitBudget = 2 * time.Second
		}
		normalIntake.wait(waitBudget)
		fastIntake.wait(waitBudget)
		if stats != nil {
			stats.setOldestProbe(nil)
		}
	}()
	go func() {
		select {
		case <-connCtx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	s, err := NewSession()
	if err != nil {
		return err
	}
	deviceID := creds.DeviceID
	if deviceID == "" {
		device := make([]byte, 16)
		if _, err = rand.Read(device); err != nil {
			return err
		}
		deviceID = hex.EncodeToString(device) + "W"
	}
	packet, err := s.Connect(creds.UID, creds.Token, deviceID, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	if err = write(packet); err != nil {
		return errors.New("Octo connect write failed")
	}
	buffer := []byte{}
	ready := false
	for {
		kind, data, readErr := conn.ReadMessage()
		if readErr != nil {
			if err := getAsyncErr(); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("Octo connection closed")
		}
		if kind != websocket.BinaryMessage {
			return ErrProtocol
		}
		if len(buffer)+len(data) > MaxPacket+5 {
			return ErrProtocol
		}
		buffer = append(buffer, data...)
		for len(buffer) > 0 {
			header, body, n, parseErr := Next(buffer)
			if parseErr != nil {
				return parseErr
			}
			if n == 0 {
				break
			}
			if ready && stats != nil {
				stats.LastFrameUnixNano.Store(time.Now().UnixNano())
			}
			switch header >> 4 {
			case 2:
				if err = s.Accept(header, body); err != nil {
					return err
				}
				ready = true
				for _, notify := range onReady {
					if notify != nil {
						notify()
					}
				}
				readRefresh()
				hbWG.Add(1)
				go func() {
					defer hbWG.Done()
					timer := time.NewTicker(heartbeatInterval)
					defer timer.Stop()
					for {
						select {
						case <-done:
							return
						case <-connCtx.Done():
							return
						case <-timer.C:
							// Match dsh-channel-octo: require an explicit 0x80 PONG
							// before the next tick; arbitrary frames never prove liveness.
							if awaitingPong.Load() {
								if stats != nil {
									stats.HeartbeatFailures.Add(1)
								}
								recordAsyncErr(ErrHeartbeatTimeout)
								return
							}
							awaitingPong.Store(true)
							if write([]byte{0x70}) != nil {
								_ = conn.Close()
								return
							}
						}
					}
				}()
			case 8:
				if !ready {
					return ErrProtocol
				}
				awaitingPong.Store(false)
				if stats != nil {
					stats.LastPongUnixNano.Store(time.Now().UnixNano())
				}
				readRefresh()
			case 7:
				if err = write([]byte{0x80}); err != nil {
					return errors.New("Octo pong failed")
				}
			case 5:
				message, recvErr := s.Receive(body)
				if recvErr != nil {
					return recvErr
				}
				laneKey := fmt.Sprintf("%d:%s", message.ChannelType, message.Channel)
				var enqueueErr error
				if isRelayWakeupFrame(message) {
					enqueueErr = fastIntake.enqueue(laneKey, message)
				} else {
					enqueueErr = normalIntake.enqueue(laneKey, message)
				}
				if enqueueErr != nil {
					if err := getAsyncErr(); err != nil {
						return err
					}
					if ctx.Err() != nil {
						return ctx.Err()
					}
					return enqueueErr
				}
			case 9:
				return DecodeDisconnect(body)
			default:
				if !ready {
					return ErrProtocol
				}
			}
			buffer = buffer[n:]
		}
	}
}
