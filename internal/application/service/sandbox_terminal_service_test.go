package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// Opening the terminal panel issues a GET, and a GET must not create billable
// infrastructure. OpenSessionTerminal is the path a page load and a background
// reconnect take, so it must stop at "no live sandbox". A confirmed click
// without a resolved sandbox config ID stays lookup-only as well.
func TestOpenSessionTerminalNeverReachesProvisioning(t *testing.T) {
	svc := NewSandboxTerminalService(nil, nil, nil, nil, HostSandboxManager{})
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(42))

	_, err := svc.OpenSessionTerminal(ctx, "sess-1", sandbox.RemoteTerminalOptions{})
	require.ErrorIs(t, err, sandbox.ErrNoLiveSessionSandbox)

	_, err = svc.EnsureSessionTerminal(ctx, "sess-1", SandboxPin{}, sandbox.RemoteTerminalOptions{})
	require.ErrorIs(t, err, sandbox.ErrNoLiveSessionSandbox)
}

type webTestPTY struct{ sandbox.RemoteTerminalSession }

func (*webTestPTY) Close() error                                                 { return nil }
func (m *webTestManager) SessionTerminalManager() sandbox.SessionTerminalManager { return m }
func (m *webTestManager) RequireRunningSessionSandbox(context.Context, string) error {
	if !m.running {
		return sandbox.ErrNoLiveSessionSandbox
	}
	return nil
}

func (m *webTestManager) OpenSessionTerminal(_ context.Context, _ string, _ sandbox.RemoteTerminalOptions) (sandbox.RemoteTerminalSession, error) {
	if !m.running {
		return nil, sandbox.ErrNoLiveSessionSandbox
	}
	return &webTestPTY{}, nil
}

func (m *webTestManager) DestroySession(context.Context, string) error {
	m.running = false
	m.stops++
	return nil
}
func (m *webTestManager) HasActiveTurn(context.Context, string) (bool, error) { return m.chat, nil }

func TestSandboxTerminalWorkspaceLifecycle(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	service := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	const file = "/workspace/notes.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("start")))
	opts := sandbox.RemoteTerminalOptions{}
	_, err := service.OpenSessionTerminal(ctx, webSID, opts)
	require.ErrorIs(t, err, sandbox.ErrNoLiveSessionSandbox)
	require.Zero(t, m.starts+m.writes)
	first, err := service.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, opts)
	require.NoError(t, err)
	require.Equal(t, "start", m.files[file])
	m.files[file] = "edited"
	second, err := service.OpenSessionTerminal(ctx, webSID, opts)
	require.NoError(t, err)
	require.Equal(t, 1, m.starts)
	require.Equal(t, 1, m.writes)
	require.NoError(t, first.Session.Close())
	require.NoError(t, first.OnClose(ctx))
	require.NoError(t, first.OnClose(ctx))
	require.Zero(t, m.stops)
	require.NoError(t, second.Session.Close())
	require.NoError(t, second.OnClose(ctx))
	require.Equal(t, 1, m.stops)
	history, err := w.ListWorkspaceVersions(ctx, webSID, file, 10)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, digestOf("edited"), history[0].SHA256)
}

func TestSandboxTerminalWorkspaceRevoked(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.files["/workspace/new.txt"] = "private"
	member := s.db.Model(&types.TenantMember{}).Where("tenant_id=?", 7)
	require.NoError(t, member.Update("status", "revoked").Error)
	require.NoError(t, term.Session.Close())
	require.Error(t, term.OnClose(ctx))
	require.Equal(t, 1, m.stops)
	require.NoError(t, member.Update("status", types.TenantMemberStatusActive).Error)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
}

func TestSandboxTerminalActiveChat(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	require.NoError(t, w.begin(ctx))
	require.NoError(t, term.Session.Close())
	require.NoError(t, term.OnClose(ctx))
	require.Zero(t, m.stops)
	require.NoError(t, w.finish(ctx, nil))
	require.Equal(t, 1, m.stops)
}

func TestSandboxTerminalLookupPreservesChatEdit(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	const file = "/workspace/notes.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("chat")))
	m.running = true
	m.files[file] = "older"
	term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	require.NoError(t, term.Session.Close())
	require.NoError(t, term.OnClose(ctx))
	require.Zero(t, m.starts+m.writes+m.stops)
	body, err := w.ReadSessionFile(ctx, webSID, file)
	require.NoError(t, err)
	require.Equal(t, "chat", string(body))
}

func TestSandboxTerminalManagerTurnLease(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.chat = true
	require.NoError(t, term.Session.Close())
	require.NoError(t, term.OnClose(ctx))
	l := lockWebSession(webSID)
	stops := m.stops
	m.chat = false
	l.release(webSID)
	require.Zero(t, stops)
	require.Eventually(t, func() bool {
		l := lockWebSession(webSID)
		defer l.release(webSID)
		return m.stops == 1
	}, 6*time.Second, 100*time.Millisecond)
}
