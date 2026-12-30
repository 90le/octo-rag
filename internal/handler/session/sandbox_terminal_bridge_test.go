package session

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/sandbox"
)

// fakeTerminalSession is a RemoteTerminalSession that never produces output,
// so a test controls exactly when the bridge ends.
type fakeTerminalSession struct {
	out         chan sandbox.RemoteTerminalEvent
	pid         uint32
	idle        time.Duration
	pending     bool
	closeErr    error
	onClose     func(context.Context) error
	reauthorize func(context.Context) error
	closes      atomic.Int32
}

func newFakeTerminalSession() *fakeTerminalSession {
	return &fakeTerminalSession{out: make(chan sandbox.RemoteTerminalEvent), pid: 4321}
}

func (s *fakeTerminalSession) Output() <-chan sandbox.RemoteTerminalEvent { return s.out }
func (s *fakeTerminalSession) PID() uint32                                { return s.pid }
func (s *fakeTerminalSession) Write(context.Context, []byte) error        { return nil }
func (s *fakeTerminalSession) Resize(context.Context, uint32, uint32) error {
	return nil
}

func (s *fakeTerminalSession) Close() error {
	// The real adapters make Close idempotent; mirror that and record the
	// call so a test can assert the PTY was released.
	if s.closes.Add(1) == 1 {
		close(s.out)
	}
	return s.closeErr
}

// serveTerminalBridge stands up a real WebSocket endpoint driven by
// terminalBridge and dials it, so tests exercise the actual protocol rather
// than the bridge's internals.
func serveTerminalBridge(
	t *testing.T,
	pty *fakeTerminalSession,
	authCheck func(context.Context) error,
) *websocket.Conn {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := terminalUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		bridge := &terminalBridge{
			conn:     conn,
			ctx:      ctx,
			cancel:   cancel,
			session:  "sess-1",
			terminal: &service.SessionTerminal{Session: pty, Backend: "fake", OnClose: pty.onClose, PendingRecovery: pty.pending, Reauthorize: pty.reauthorize},
			// Idle disconnect off: these tests are about the auth watcher.
			idleDisconnect: pty.idle,
		}
		if authCheck != nil {
			bridge.bindAuthCheck(authCheck)
		}
		bridge.run()
	}))
	t.Cleanup(server.Close)

	client, _, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http"), nil,
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func readTerminalFrame(t *testing.T, conn *websocket.Conn) terminalControlFrame {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, payload, err := conn.ReadMessage()
	require.NoError(t, err)
	var frame terminalControlFrame
	require.NoError(t, json.Unmarshal(payload, &frame))
	return frame
}

func TestTerminalBridgeReadyAdvertisesReattachability(t *testing.T) {
	for name, tc := range map[string]struct {
		pid  uint32
		want bool
	}{
		"envd PTY with a pid":       {pid: 4321, want: true},
		"docker exec without a pid": {pid: 0, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			pty := newFakeTerminalSession()
			pty.pid = tc.pid
			client := serveTerminalBridge(t, pty, nil)

			ready := readTerminalFrame(t, client)
			require.Equal(t, "ready", ready.Type)
			require.NotNil(t, ready.Reattachable,
				"ready must always say whether a reconnect resumes the shell")
			require.Equal(t, tc.want, *ready.Reattachable)
		})
	}
}

func TestTerminalBridgeTearsDownWhenAuthIsRevoked(t *testing.T) {
	prev := terminalAuthRecheckInterval
	terminalAuthRecheckInterval = 20 * time.Millisecond
	t.Cleanup(func() { terminalAuthRecheckInterval = prev })

	pty := newFakeTerminalSession()
	client := serveTerminalBridge(t, pty, func(context.Context) error {
		return service.ErrTerminalAuthDenied
	})

	require.Equal(t, "ready", readTerminalFrame(t, client).Type)

	errFrame := readTerminalFrame(t, client)
	require.Equal(t, "error", errFrame.Type)
	require.Equal(t, terminalErrAuth, errFrame.Code)

	// The socket must actually close, and the PTY must be released with it.
	require.NoError(t, client.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, _, err := client.ReadMessage()
	require.Error(t, err, "server must close the socket after revoking auth")
	require.Eventually(t, func() bool {
		return pty.closes.Load() > 0
	}, 2*time.Second, 10*time.Millisecond, "PTY must be closed on auth teardown")
}

// The counterpart to the service-level fail-open tests: a lookup that merely
// failed must leave the terminal running so a database hiccup does not
// disconnect every open session at once.
func TestTerminalBridgeSurvivesTransientAuthLookupFailure(t *testing.T) {
	prev := terminalAuthRecheckInterval
	terminalAuthRecheckInterval = 10 * time.Millisecond
	t.Cleanup(func() { terminalAuthRecheckInterval = prev })

	var checks atomic.Int32
	pty := newFakeTerminalSession()
	client := serveTerminalBridge(t, pty, func(context.Context) error {
		checks.Add(1)
		return errors.New("db down")
	})

	require.Equal(t, "ready", readTerminalFrame(t, client).Type)

	require.Eventually(t, func() bool {
		return checks.Load() >= 3
	}, 2*time.Second, 10*time.Millisecond, "watcher must keep retrying")

	// Nothing further should have been sent, and the PTY is still live.
	require.NoError(t, client.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
	_, _, err := client.ReadMessage()
	require.Error(t, err)
	netErr, ok := err.(interface{ Timeout() bool })
	require.True(t, ok && netErr.Timeout(),
		"expected a read timeout (terminal still open), got %v", err)
	require.Zero(t, pty.closes.Load())
}

func TestTerminalBridgeCloseHook(t *testing.T) {
	pty := newFakeTerminalSession()
	var called atomic.Int32
	pty.onClose = func(ctx context.Context) error {
		_, bounded := ctx.Deadline()
		if bounded && ctx.Err() == nil && pty.closes.Load() == 1 {
			called.Add(1)
		}
		return nil
	}
	client := serveTerminalBridge(t, pty, nil)
	require.Equal(t, "ready", readTerminalFrame(t, client).Type)
	require.NoError(t, client.Close())
	require.Eventually(t, func() bool { return called.Load() == 1 }, time.Second, 10*time.Millisecond)
}

func TestTerminalBridgeIdleHook(t *testing.T) {
	pty := newFakeTerminalSession()
	pty.idle = 50 * time.Millisecond
	done := make(chan bool, 1)
	pty.onClose = func(ctx context.Context) error { done <- ctx.Err() == nil && pty.closes.Load() == 1; return nil }
	client := serveTerminalBridge(t, pty, nil)
	require.Equal(t, "ready", readTerminalFrame(t, client).Type)
	require.Equal(t, terminalErrIdle, readTerminalFrame(t, client).Code)
	require.Equal(t, "workspace_saved", readTerminalFrame(t, client).Type)
	select {
	case ok := <-done:
		require.True(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("idle did not invoke close hook")
	}
}

func TestTerminalBridgeSaveFailureBeforeClose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		want   string
		reason string
		idle   bool
	}{
		{"conflict", sandbox.ErrSandboxFileConflict, "conflict", "save_conflict", false},
		{"handoff-error", errors.Join(service.ErrTerminalSaveDeferred, sandbox.ErrSandboxFileConflict), "conflict", "save_conflict", false},
		{"mixed", errors.Join(sandbox.ErrSandboxFileConflict, &service.TerminalReclaimError{Err: context.DeadlineExceeded}), "conflict", "save_conflict", false},
		{"capacity", sandbox.ErrIMProjectCapacity, "limit", "capacity_exceeded", false},
		{"access", service.ErrTerminalAuthDenied, "revoked", "auth_revoked", false},
		{"idle", errors.New("sensitive failure detail"), "reconnect", "save_unconfirmed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pty := newFakeTerminalSession()
			if tc.idle {
				pty.idle = 50 * time.Millisecond
			}
			pty.onClose = func(context.Context) error {
				if pty.closes.Load() != 1 {
					return errors.New("premature hook")
				}
				return tc.err
			}
			conn := serveTerminalBridge(t, pty, nil)
			require.Equal(t, "ready", readTerminalFrame(t, conn).Type)
			if tc.idle {
				require.Equal(t, terminalErrIdle, readTerminalFrame(t, conn).Code)
			} else {
				pty.out <- sandbox.RemoteTerminalEvent{Exited: true}
				require.Equal(t, "exited", readTerminalFrame(t, conn).Type)
			}
			frame := readTerminalFrame(t, conn)
			require.Equal(t, "error", frame.Type)
			require.Equal(t, "workspace_save_failed", frame.Code)
			require.Equal(t, tc.reason, frame.Reason)
			require.Contains(t, strings.ToLower(frame.Message), tc.want)
			require.NotContains(t, frame.Message, "sensitive")
			_, _, err := conn.ReadMessage()
			require.Error(t, err)
			require.EqualValues(t, 1, pty.closes.Load())
		})
	}
}

func TestTerminalBridgePendingRecovery(t *testing.T) {
	pty := newFakeTerminalSession()
	pty.pending = true
	conn := serveTerminalBridge(t, pty, nil)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	var frame map[string]any
	require.NoError(t, conn.ReadJSON(&frame))
	require.Equal(t, "ready", frame["type"])
	require.Equal(t, true, frame["pending_recovery"])
}

func TestTerminalBridgeWorkspaceGrantRevoked(t *testing.T) {
	prev := terminalAuthRecheckInterval
	terminalAuthRecheckInterval = 20 * time.Millisecond
	t.Cleanup(func() { terminalAuthRecheckInterval = prev })
	pty := newFakeTerminalSession()
	var checks atomic.Int32
	pty.reauthorize = func(context.Context) error {
		if checks.Add(1) == 1 {
			return context.DeadlineExceeded
		}
		return service.ErrTerminalAuthDenied
	}
	client := serveTerminalBridge(t, pty, func(context.Context) error { return nil })
	require.Equal(t, "ready", readTerminalFrame(t, client).Type)
	require.Equal(t, terminalErrAuth, readTerminalFrame(t, client).Code)
	require.EqualValues(t, 2, checks.Load())
	_, _, err := client.ReadMessage()
	require.True(t, websocket.IsCloseError(err, websocket.ClosePolicyViolation))
	require.EqualValues(t, 1, pty.closes.Load())
}

func TestTerminalBridgeReclaimOnlyDoesNotReportSaveFailure(t *testing.T) {
	pty := newFakeTerminalSession()
	pty.onClose = func(context.Context) error { return &service.TerminalReclaimError{Err: context.DeadlineExceeded} }
	conn := serveTerminalBridge(t, pty, nil)
	require.Equal(t, "ready", readTerminalFrame(t, conn).Type)
	pty.out <- sandbox.RemoteTerminalEvent{Exited: true}
	require.Equal(t, "exited", readTerminalFrame(t, conn).Type)
	require.Equal(t, "workspace_saved", readTerminalFrame(t, conn).Type)
	_, payload, err := conn.ReadMessage()
	require.Error(t, err, "unexpected frame: %s", payload)
	require.True(t, websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure))
}

func TestTerminalBridgeCloseResult(t *testing.T) {
	for _, mode := range []string{"clean", "unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			pty := newFakeTerminalSession()
			pty.pending = true
			if mode == "unconfirmed" {
				pty.closeErr = context.DeadlineExceeded
			}
			seen := make(chan error, 1)
			pty.onClose = func(ctx context.Context) error {
				err := service.TerminalCloseError(ctx)
				seen <- err
				return err
			}
			conn := serveTerminalBridge(t, pty, nil)
			require.True(t, readTerminalFrame(t, conn).PendingRecovery)
			pty.out <- sandbox.RemoteTerminalEvent{Exited: true}
			require.Equal(t, "exited", readTerminalFrame(t, conn).Type)
			result := readTerminalFrame(t, conn)
			require.ErrorIs(t, <-seen, pty.closeErr)
			if mode == "clean" {
				require.Equal(t, "workspace_saved", result.Type)
			} else {
				require.Equal(t, "error", result.Type)
				require.Equal(t, "workspace_save_failed", result.Code)
				require.Equal(t, "save_unconfirmed", result.Reason)
			}
			_, _, err := conn.ReadMessage()
			require.Error(t, err)
		})
	}
}

func TestTerminalBridgeDeferredSaveHasNoOutcomeFrame(t *testing.T) {
	pty := newFakeTerminalSession()
	pty.pending = true
	pty.onClose = func(context.Context) error { return service.ErrTerminalSaveDeferred }
	conn := serveTerminalBridge(t, pty, nil)
	require.True(t, readTerminalFrame(t, conn).PendingRecovery)
	pty.out <- sandbox.RemoteTerminalEvent{Exited: true}
	require.Equal(t, "exited", readTerminalFrame(t, conn).Type)
	_, payload, err := conn.ReadMessage()
	require.Error(t, err, "unexpected outcome: %s", payload)
	require.True(t, websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure))
}
