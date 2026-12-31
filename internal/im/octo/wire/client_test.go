package wire

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestConnectionCancellationClosesSocketBeforeAuthentication(t *testing.T) {
	t.Parallel()
	connected := make(chan struct{})
	closed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		h, _, _, err := Next(data)
		if err != nil || h != 0x10 {
			return
		}
		close(connected)
		_, _, _ = c.ReadMessage()
		close(closed)
	}))
	defer server.Close()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runConnection(ctx, c, Credentials{UID: "bot", Token: "im-test"}, func(context.Context, *Message) error { t.Error("dispatched before authentication"); return nil })
	}()
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("no connect packet")
	}
	cancel()
	select {
	case err = <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runner did not cancel")
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("socket leaked")
	}
}

func TestRejectUntrustedSocketOrigins(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"ws://im.deepminer.com.cn/ws", "wss://evil.test/ws", "wss://im.deepminer.com.cn.evil.test/ws", "wss://user@im.deepminer.com.cn/ws", "wss://im.deepminer.com.cn:444/ws"} {
		err := RunConnection(context.Background(), Credentials{UID: "bot", Token: "test", URL: address}, func(context.Context, *Message) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "untrusted") {
			t.Fatalf("accepted %s: %v", address, err)
		}
	}
}

type wsTestPeer struct {
	conn *websocket.Conn
	key  []byte
	iv   []byte
	mu   sync.Mutex
}

func (p *wsTestPeer) sendRaw(data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conn.WriteMessage(websocket.BinaryMessage, data)
}

func (p *wsTestPeer) sendRecv(id uint64, seq uint32, sender, channel string, chType byte, payloadJSON string) error {
	plain := []byte(payloadJSON)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(p.key)
	if err != nil {
		return err
	}
	ciphertext := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, p.iv).CryptBlocks(ciphertext, plain)
	recv := &bytes.Buffer{}
	recv.WriteByte(0)
	_ = putString(recv, "key")
	_ = putString(recv, sender)
	_ = putString(recv, channel)
	recv.WriteByte(chType)
	_ = binary.Write(recv, binary.BigEndian, uint32(0))
	_ = putString(recv, "client")
	_ = binary.Write(recv, binary.BigEndian, id)
	_ = binary.Write(recv, binary.BigEndian, seq)
	_ = binary.Write(recv, binary.BigEndian, uint32(1234))
	recv.WriteString(base64.StdEncoding.EncodeToString(ciphertext))
	return p.sendRaw(frame(0x50, recv.Bytes()))
}

func startAuthenticatedWSTestServer(t *testing.T, onPeer func(*wsTestPeer, <-chan uint64, <-chan struct{})) (*websocket.Conn, func()) {
	t.Helper()
	acks := make(chan uint64, 32)
	pongs := make(chan struct{}, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		h, body, _, err := Next(data)
		if err != nil || h != 0x10 {
			return
		}
		d := &decoder{r: bytes.NewReader(body)}
		_, _, _, _, _, _ = d.u8(), d.u8(), d.str(), d.str(), d.str(), d.u64()
		clientPubBytes, err := base64.StdEncoding.DecodeString(d.str())
		if err != nil {
			return
		}
		serverKey, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return
		}
		clientPub, err := ecdh.X25519().NewPublicKey(clientPubBytes)
		if err != nil {
			return
		}
		secret, err := serverKey.ECDH(clientPub)
		if err != nil {
			return
		}
		hash := md5.Sum([]byte(base64.StdEncoding.EncodeToString(secret)))
		key := []byte(hex.EncodeToString(hash[:])[:16])
		iv := []byte("1234567890123456")

		ack := &bytes.Buffer{}
		ack.WriteByte(4)
		_ = binary.Write(ack, binary.BigEndian, uint64(0))
		ack.WriteByte(1)
		_ = putString(ack, base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()))
		_ = putString(ack, string(iv))
		_ = binary.Write(ack, binary.BigEndian, uint64(7))
		if err := c.WriteMessage(websocket.BinaryMessage, frame(0x21, ack.Bytes())); err != nil {
			return
		}

		peer := &wsTestPeer{conn: c, key: key, iv: iv}
		go func() {
			defer close(acks)
			buf := []byte{}
			for {
				_, raw, rErr := c.ReadMessage()
				if rErr != nil {
					return
				}
				buf = append(buf, raw...)
				for len(buf) > 0 {
					fh, fb, n, pErr := Next(buf)
					if pErr != nil || n == 0 {
						break
					}
					switch fh >> 4 {
					case 6: // RECVACK
						if len(fb) >= 8 {
							acks <- binary.BigEndian.Uint64(fb[:8])
						}
					case 8: // PONG
						select {
						case pongs <- struct{}{}:
						default:
						}
					}
					buf = buf[n:]
				}
			}
		}()
		onPeer(peer, acks, pongs)
	}))
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	return client, func() {
		_ = client.Close()
		server.Close()
	}
}

func TestNonBlockingWSReadLoopAndRelayWakeupFastPath(t *testing.T) {
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	wakeupDispatched := make(chan struct{})
	otherDispatched := make(chan struct{})
	peerReady := make(chan *wsTestPeer, 1)
	var acksCh <-chan uint64
	var pongsCh <-chan struct{}
	peerDone := make(chan struct{})

	client, cleanup := startAuthenticatedWSTestServer(t, func(peer *wsTestPeer, acks <-chan uint64, pongs <-chan struct{}) {
		acksCh = acks
		pongsCh = pongs
		peerReady <- peer
		<-peerDone
	})
	defer func() {
		close(peerDone)
		cleanup()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	connDone := make(chan error, 1)
	go func() {
		connDone <- runConnection(ctx, client, Credentials{UID: "bot", Token: "im-test"}, func(callCtx context.Context, m *Message) error {
			switch m.ID {
			case "1001":
				close(slowStarted)
				select {
				case <-releaseSlow:
					return nil
				case <-callCtx.Done():
					return callCtx.Err()
				}
			case "1002":
				close(wakeupDispatched)
				return nil
			case "1003":
				close(otherDispatched)
				return nil
			default:
				return nil
			}
		}, func() { close(ready) })
	}()

	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("connection never became ready")
	}
	peer := <-peerReady

	// 1. Send slow human QA message in subarea grp____100.
	if err := peer.sendRecv(1001, 1, "alice", "grp____100", 5, `{"type":1,"content":"slow auth"}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow dispatch never started")
	}

	// 2. While alice's slow HTTP auth is blocked, PING must receive PONG immediately.
	pingStart := time.Now()
	if err := peer.sendRaw([]byte{0x70}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pongsCh:
		if time.Since(pingStart) > 200*time.Millisecond {
			t.Fatalf("WS read loop blocked during slow auth: pong took %v", time.Since(pingStart))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PONG blocked behind slow dispatch")
	}

	// 3. Relay wakeup (*_bot in the SAME subarea grp____100) must bypass slow alice auth.
	wakeStart := time.Now()
	if err := peer.sendRecv(1002, 2, "expert_bot", "grp____100", 5, `{"type":1,"content":"reply"}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wakeupDispatched:
		if time.Since(wakeStart) > 200*time.Millisecond {
			t.Fatalf("relay wakeup was head-of-line blocked: took %v", time.Since(wakeStart))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay wakeup head-of-line blocked by slow user auth")
	}

	// 4. Another user channel also processes concurrently without waiting on alice.
	if err := peer.sendRecv(1003, 1, "bob", "grp2", 2, `{"type":1,"content":"fast"}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-otherDispatched:
	case <-time.After(2 * time.Second):
		t.Fatal("other channel blocked by slow auth")
	}

	// Verify RECVACKs arrive for 1002 and 1003, and NEVER for 1001 before releaseSlow!
	got := map[uint64]bool{}
	for len(got) < 2 {
		select {
		case id := <-acksCh:
			if id == 1001 {
				t.Fatal("Invariant #11 violated: RECVACK sent for 1001 before durable accept returned")
			}
			got[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for fast RECVACKs, got=%v", got)
		}
	}
	if !got[1002] || !got[1003] {
		t.Fatalf("expected RECVACKs for 1002 and 1003, got=%v", got)
	}

	// 5. Release alice's slow auth; only now may RECVACK 1001 be sent.
	close(releaseSlow)
	select {
	case id := <-acksCh:
		if id != 1001 {
			t.Fatalf("expected RECVACK 1001, got %d", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RECVACK 1001 not sent after slow dispatch succeeded")
	}
	cancel()
	<-connDone
}

func TestWSPerChannelFIFOOrderingAndFailedDispatchNeverAcks(t *testing.T) {
	var (
		mu       sync.Mutex
		order    []string
		firstBlk = make(chan struct{})
		release  = make(chan struct{})
	)
	peerReady := make(chan *wsTestPeer, 1)
	var acksCh <-chan uint64
	peerDone := make(chan struct{})

	client, cleanup := startAuthenticatedWSTestServer(t, func(peer *wsTestPeer, acks <-chan uint64, _ <-chan struct{}) {
		acksCh = acks
		peerReady <- peer
		<-peerDone
	})
	defer func() {
		close(peerDone)
		cleanup()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	connDone := make(chan error, 1)
	go func() {
		connDone <- runConnection(ctx, client, Credentials{UID: "bot", Token: "im-test"}, func(_ context.Context, m *Message) error {
			if m.ID == "2001" {
				close(firstBlk)
				<-release
			}
			mu.Lock()
			order = append(order, m.ID)
			mu.Unlock()
			if m.ID == "2003" {
				return errors.New("durable insert failed")
			}
			return nil
		}, func() { close(ready) })
	}()

	<-ready
	peer := <-peerReady
	for i, id := range []uint64{2001, 2002, 2003} {
		if err := peer.sendRecv(id, uint32(i+1), "alice", "same-chan", 2, `{"type":1,"content":"hi"}`); err != nil {
			t.Fatal(err)
		}
	}
	<-firstBlk
	time.Sleep(30 * time.Millisecond)
	close(release)

	err := <-connDone
	if err == nil || !strings.Contains(err.Error(), "octo inbound was not accepted") {
		t.Fatalf("expected inbound rejection error, got %v", err)
	}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	if strings.Join(gotOrder, ",") != "2001,2002,2003" {
		t.Fatalf("per-channel FIFO broken: got %v", gotOrder)
	}
	// Close the client side so the server reader drains all buffered RECVACK
	// frames before EOF closes acksCh, then verify 2001/2002 were ACKed and
	// 2003 was NEVER acknowledged.
	_ = client.Close()
	acked := map[uint64]bool{}
	drainTimer := time.NewTimer(2 * time.Second)
	defer drainTimer.Stop()
	for {
		select {
		case id, ok := <-acksCh:
			if !ok {
				goto doneDrain
			}
			acked[id] = true
		case <-drainTimer.C:
			t.Fatalf("timed out waiting for server reader to drain ACKs, got %v", acked)
		}
	}
doneDrain:
	if acked[2003] {
		t.Fatal("Invariant #11 violated: failed message 2003 was acknowledged")
	}
	if !acked[2001] || !acked[2002] {
		t.Fatalf("expected 2001 and 2002 to be acknowledged, got %v", acked)
	}
}

func TestWSStrictPongDetectsMissingPongEvenWithIncomingFrames(t *testing.T) {
	origRead := wsReadDeadline
	origHB := wsHeartbeatInterval
	wsReadDeadline = 2 * time.Second
	wsHeartbeatInterval = 80 * time.Millisecond
	t.Cleanup(func() {
		wsReadDeadline = origRead
		wsHeartbeatInterval = origHB
	})

	peerReady := make(chan *wsTestPeer, 1)
	peerDone := make(chan struct{})
	client, cleanup := startAuthenticatedWSTestServer(t, func(peer *wsTestPeer, _ <-chan uint64, _ <-chan struct{}) {
		peerReady <- peer
		<-peerDone
	})
	defer func() {
		close(peerDone)
		cleanup()
	}()

	var stats ConnectionStats
	var received atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	connDone := make(chan error, 1)
	go func() {
		connDone <- runConnectionWithStats(ctx, client, Credentials{UID: "bot", Token: "im-test"}, &stats, func(_ context.Context, _ *Message) error {
			received.Add(1)
			return nil
		}, func() { close(ready) })
	}()

	<-ready
	peer := <-peerReady

	// Keep sending valid RECV frames (NO 0x80 PONG). Unlike the old any-frame
	// deadline refresh, strict awaitingPong must detect the dead heartbeat path.
	stopFeed := make(chan struct{})
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		for i := 1; i <= 10; i++ {
			select {
			case <-stopFeed:
				return
			case <-time.After(35 * time.Millisecond):
			}
			if err := peer.sendRecv(uint64(3000+i), uint32(i), "alice", "grp", 2, `{"type":1,"content":"keepalive"}`); err != nil {
				return
			}
		}
	}()

	select {
	case err := <-connDone:
		close(stopFeed)
		<-feedDone
		if !errors.Is(err, ErrHeartbeatTimeout) {
			t.Fatalf("expected ErrHeartbeatTimeout when 0x80 PONG is missing, got %v", err)
		}
	case <-time.After(2 * time.Second):
		close(stopFeed)
		<-feedDone
		t.Fatal("missing 0x80 PONG was masked by incoming RECV frames")
	}
	if stats.HeartbeatFailures.Load() != 1 {
		t.Fatalf("expected 1 heartbeat failure, got %d", stats.HeartbeatFailures.Load())
	}
	if stats.LastFrameUnixNano.Load() == 0 || received.Load() == 0 {
		t.Fatalf("expected incoming RECV frames to be observed before heartbeat timeout")
	}
}

func TestWSExplicitPongKeepsConnectionAlive(t *testing.T) {
	origRead := wsReadDeadline
	origHB := wsHeartbeatInterval
	wsReadDeadline = 500 * time.Millisecond
	wsHeartbeatInterval = 70 * time.Millisecond
	t.Cleanup(func() {
		wsReadDeadline = origRead
		wsHeartbeatInterval = origHB
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		h, body, _, err := Next(data)
		if err != nil || h != 0x10 {
			return
		}
		d := &decoder{r: bytes.NewReader(body)}
		_, _, _, _, _, _ = d.u8(), d.u8(), d.str(), d.str(), d.str(), d.u64()
		clientPubBytes, _ := base64.StdEncoding.DecodeString(d.str())
		serverKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
		clientPub, _ := ecdh.X25519().NewPublicKey(clientPubBytes)
		_, _ = serverKey.ECDH(clientPub)

		ack := &bytes.Buffer{}
		ack.WriteByte(4)
		_ = binary.Write(ack, binary.BigEndian, uint64(0))
		ack.WriteByte(1)
		_ = putString(ack, base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()))
		_ = putString(ack, "1234567890123456")
		_ = binary.Write(ack, binary.BigEndian, uint64(7))
		if err := c.WriteMessage(websocket.BinaryMessage, frame(0x21, ack.Bytes())); err != nil {
			return
		}
		for {
			_, raw, rErr := c.ReadMessage()
			if rErr != nil {
				return
			}
			for len(raw) > 0 {
				fh, _, n, pErr := Next(raw)
				if pErr != nil || n == 0 {
					break
				}
				if fh>>4 == 7 {
					_ = c.WriteMessage(websocket.BinaryMessage, []byte{0x80})
				}
				raw = raw[n:]
			}
		}
	}))
	defer server.Close()

	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	var stats ConnectionStats
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	connDone := make(chan error, 1)
	go func() {
		connDone <- runConnectionWithStats(ctx, client, Credentials{UID: "bot", Token: "im-test"}, &stats, func(_ context.Context, _ *Message) error {
			return nil
		}, func() { close(ready) })
	}()
	<-ready
	time.Sleep(280 * time.Millisecond)
	select {
	case err := <-connDone:
		cancel()
		t.Fatalf("connection closed despite explicit 0x80 PONG replies: %v", err)
	default:
	}
	if stats.LastPongUnixNano.Load() == 0 {
		cancel()
		t.Fatal("expected LastPongUnixNano to be updated")
	}
	cancel()
	if err := <-connDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on clean stop, got %v", err)
	}
}

func TestWSIntakeTimeoutBreaksStalledLaneWithoutAckAndCancelsFast(t *testing.T) {
	origTimeout := wsIntakeDispatchTimeout
	wsIntakeDispatchTimeout = 100 * time.Millisecond
	t.Cleanup(func() { wsIntakeDispatchTimeout = origTimeout })

	t.Run("stalled uncancelable dispatch times out without RECVACK", func(t *testing.T) {
		peerReady := make(chan *wsTestPeer, 1)
		var acksCh <-chan uint64
		peerDone := make(chan struct{})
		releaseHung := make(chan struct{})
		defer close(releaseHung)

		client, cleanup := startAuthenticatedWSTestServer(t, func(peer *wsTestPeer, acks <-chan uint64, _ <-chan struct{}) {
			acksCh = acks
			peerReady <- peer
			<-peerDone
		})
		defer func() {
			close(peerDone)
			cleanup()
		}()

		var stats ConnectionStats
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ready := make(chan struct{})
		connDone := make(chan error, 1)
		go func() {
			connDone <- runConnectionWithStats(ctx, client, Credentials{UID: "bot", Token: "im-test"}, &stats, func(_ context.Context, _ *Message) error {
				<-releaseHung // deliberately ignores ctx cancellation
				return nil
			}, func() { close(ready) })
		}()
		<-ready
		peer := <-peerReady
		if err := peer.sendRecv(4001, 1, "alice", "alice", 1, `{"type":1,"content":"hang"}`); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		select {
		case err := <-connDone:
			if !errors.Is(err, ErrIntakeTimeout) {
				t.Fatalf("expected ErrIntakeTimeout, got %v", err)
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("intake timeout breaker took too long: %v", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("stalled uncancelable lane did not time out")
		}
		_ = client.Close()
		for id := range acksCh {
			if id == 4001 {
				t.Fatal("Invariant #11 violated: timed-out message 4001 was acknowledged")
			}
		}
		if stats.IntakeTimeouts.Load() != 1 {
			t.Fatalf("expected 1 intake timeout, got %d", stats.IntakeTimeouts.Load())
		}
	})

	t.Run("cancel exits promptly even when dispatch ignores ctx", func(t *testing.T) {
		wsIntakeDispatchTimeout = 5 * time.Second
		peerReady := make(chan *wsTestPeer, 1)
		peerDone := make(chan struct{})
		started := make(chan struct{})
		releaseHung := make(chan struct{})
		defer close(releaseHung)

		client, cleanup := startAuthenticatedWSTestServer(t, func(peer *wsTestPeer, _ <-chan uint64, _ <-chan struct{}) {
			peerReady <- peer
			<-peerDone
		})
		defer func() {
			close(peerDone)
			cleanup()
		}()

		ctx, cancel := context.WithCancel(context.Background())
		ready := make(chan struct{})
		connDone := make(chan error, 1)
		go func() {
			connDone <- runConnection(ctx, client, Credentials{UID: "bot", Token: "im-test"}, func(_ context.Context, _ *Message) error {
				close(started)
				<-releaseHung // deliberately ignores ctx cancellation
				return nil
			}, func() { close(ready) })
		}()
		<-ready
		peer := <-peerReady
		if err := peer.sendRecv(4002, 1, "alice", "alice", 1, `{"type":1,"content":"hang"}`); err != nil {
			t.Fatal(err)
		}
		<-started
		cancelStart := time.Now()
		cancel()
		select {
		case err := <-connDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if elapsed := time.Since(cancelStart); elapsed > 500*time.Millisecond {
				t.Fatalf("shutdown stalled waiting for uncancelable dispatch: %v", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("shutdown hung")
		}
	})
}

func TestWSRandomDeviceIDGeneratedPerConnection(t *testing.T) {
	seen := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		h, body, _, err := Next(data)
		if err != nil || h != 0x10 {
			return
		}
		d := &decoder{r: bytes.NewReader(body)}
		_, _ = d.u8(), d.u8()
		seen <- d.str()
		_, _, _ = c.ReadMessage()
	}))
	defer server.Close()

	ids := make([]string, 0, 2)
	for range 2 {
		client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- runConnection(ctx, client, Credentials{UID: "bot", Token: "im-test"}, func(context.Context, *Message) error { return nil })
		}()
		id := <-seen
		cancel()
		<-done
		_ = client.Close()
		if id == "" || !strings.HasSuffix(id, "W") {
			t.Fatalf("expected random device ID ending in W, got %q", id)
		}
		ids = append(ids, id)
	}
	if ids[0] == ids[1] {
		t.Fatalf("expected distinct random device IDs across connections, both were %q", ids[0])
	}
}
