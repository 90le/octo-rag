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
	"time"

	"github.com/gorilla/websocket"
)

// Tunable WebSocket timing and bounded intake parameters. Exposed as package
// vars so local protocol tests can exercise fast dead-connection detection and
// backpressure without sleeping tens of seconds.
var (
	wsConnectReadDeadline = 15 * time.Second
	wsHeartbeatInterval   = 30 * time.Second
	wsReadDeadline        = 45 * time.Second
	wsWriteDeadline       = 10 * time.Second

	wsNormalIntakeWorkers  = 8
	wsFastIntakeWorkers    = 8
	wsChannelQueueCapacity = 64
	wsIntakeEnqueueTimeout = 5 * time.Second
)

// Credentials is obtained from the authenticated Octo register API, not a message.
// DeviceID is optional; when set it gives the WuKongIM session a stable client
// identifier across reconnects instead of a fresh random ID every time.
type Credentials struct{ UID, Token, URL, DeviceID string }

// RunConnection runs one authenticated connection. The caller owns reconnect and
// registration refresh. Dispatch must durably accept/queue a message before it
// returns nil. An error closes the connection without acknowledging that message.
// This layer does not execute an Agent, decide KB access, or log message bodies.
func RunConnection(ctx context.Context, creds Credentials, dispatch func(context.Context, *Message) error, onReady ...func()) error {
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
	return runConnection(ctx, conn, creds, dispatch, onReady...)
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
	ctx            context.Context
	dispatch       func(context.Context, *Message) error
	writeAck       func(*Message) error
	onError        func(error)
	queueCap       int
	enqueueTimeout time.Duration

	sem   chan struct{}
	mu    sync.Mutex
	lanes map[string]*wsIntakeLane
	wg    sync.WaitGroup
}

type wsIntakeLane struct {
	queue  []*Message
	active bool
}

func newWSIntakePool(
	ctx context.Context,
	workers int,
	dispatch func(context.Context, *Message) error,
	writeAck func(*Message) error,
	onError func(error),
) *wsIntakePool {
	if workers <= 0 {
		workers = 1
	}
	return &wsIntakePool{
		ctx:            ctx,
		dispatch:       dispatch,
		writeAck:       writeAck,
		onError:        onError,
		queueCap:       wsChannelQueueCapacity,
		enqueueTimeout: wsIntakeEnqueueTimeout,
		sem:            make(chan struct{}, workers),
		lanes:          make(map[string]*wsIntakeLane),
	}
}

func (p *wsIntakePool) enqueue(laneKey string, msg *Message) error {
	deadline := time.NewTimer(p.enqueueTimeout)
	defer deadline.Stop()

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
			lane.queue = append(lane.queue, msg)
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
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (p *wsIntakePool) drainLane(laneKey string, lane *wsIntakeLane) {
	defer p.wg.Done()
	for {
		p.mu.Lock()
		if p.ctx.Err() != nil || len(lane.queue) == 0 {
			lane.active = false
			if len(lane.queue) == 0 || p.ctx.Err() != nil {
				lane.queue = nil
				delete(p.lanes, laneKey)
			}
			p.mu.Unlock()
			return
		}
		msg := lane.queue[0]
		lane.queue[0] = nil
		lane.queue = lane.queue[1:]
		p.mu.Unlock()

		select {
		case p.sem <- struct{}{}:
		case <-p.ctx.Done():
			p.mu.Lock()
			lane.active = false
			lane.queue = nil
			delete(p.lanes, laneKey)
			p.mu.Unlock()
			return
		}

		err := p.processOne(msg)
		<-p.sem
		if err != nil {
			if p.ctx.Err() == nil {
				p.onError(err)
			}
			p.mu.Lock()
			lane.active = false
			lane.queue = nil
			delete(p.lanes, laneKey)
			p.mu.Unlock()
			return
		}
	}
}

func (p *wsIntakePool) processOne(msg *Message) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if err := p.dispatch(p.ctx, msg); err != nil {
		return errors.New("octo inbound was not accepted")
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
		errMu       sync.Mutex
		asyncErr    error
		failOnce    sync.Once
		readRefresh = func() {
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
		return nil
	}

	normalIntake := newWSIntakePool(connCtx, wsNormalIntakeWorkers, dispatch, writeAck, recordAsyncErr)
	fastIntake := newWSIntakePool(connCtx, wsFastIntakeWorkers, dispatch, writeAck, recordAsyncErr)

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
			if ready {
				// Any valid incoming frame proves the socket is alive.
				readRefresh()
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
