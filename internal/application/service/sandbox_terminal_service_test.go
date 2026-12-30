package service

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/background"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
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
	m.probes++
	if m.probeErr != nil {
		return m.probeErr
	}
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
	if m.destroyErr != nil {
		return m.destroyErr
	}
	m.running = false
	clear(m.files)
	m.stops++
	return nil
}

func (m *webTestManager) HasActiveTurn(context.Context, string) (bool, error) {
	return m.chat, m.turnErr
}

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
	require.Equal(t, ErrTerminalSaveDeferred, first.OnClose(ctx))
	require.Equal(t, ErrTerminalSaveDeferred, first.OnClose(ctx))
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
	require.Equal(t, ErrTerminalSaveDeferred, term.OnClose(ctx))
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
	m.files["/workspace/.octo-workspace-scope"] = workspaceScopeDigest(w.ws.scope)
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

func TestSandboxTerminalStaleReconnectConflict(t *testing.T) {
	for _, present := range []bool{true, false} {
		ctx, s, m, w := webToolsFixture(t)
		svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
		const file = "/workspace/notes.md"
		for _, v := range []string{"A", "B"} {
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte(v)))
		}
		m.running = true
		m.files["/workspace/.octo-workspace-scope"] = workspaceScopeDigest(w.ws.scope)
		if present {
			m.files[file] = "A"
		}
		term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
		require.NoError(t, err)
		m.files[file] = "C"
		require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrSandboxFileConflict)
		body, err := w.ReadSessionFile(ctx, webSID, file)
		require.NoError(t, err)
		require.Equal(t, "B", string(body))
		retry, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
		require.NoError(t, err)
		require.ErrorIs(t, retry.OnClose(ctx), sandbox.ErrSandboxFileConflict)
		retry, err = svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
		require.NoError(t, err)
		m.files[file] = "D"
		require.NoError(t, retry.OnClose(ctx))
		data, err := w.ReadSessionFile(ctx, webSID, file)
		require.NoError(t, err)
		require.Equal(t, "D", string(data))
	}
}

func TestSandboxTerminalActiveRefresh(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	const file = "/workspace/notes.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("old")))
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	webTool(ctx, t, tools.NewWriteSandboxFileTool(w, 0), `{"path":"fresh.md","content":"new"}`)
	webTool(ctx, t, tools.NewEditSandboxFileTool(w), `{"path":"notes.md","edits":[{"old_string":"old","new_string":"edited"}]}`)
	result, err := w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.NoError(t, err)
	require.Equal(t, "new/edited", result.Stdout)
	m.files[file] = "pty"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("chat")))
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	require.Equal(t, "pty", m.files[file])
	require.NoError(t, term.Session.Close())
	require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrSandboxFileConflict)
	require.Zero(t, m.stops)
	recovery, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	require.Equal(t, "pty", m.files[file])
	m.files[file] = "resolved"
	require.NoError(t, recovery.Session.Close())
	require.NoError(t, recovery.OnClose(ctx))
	require.Equal(t, 1, m.stops)
	data, err := w.ReadSessionFile(ctx, webSID, file)
	require.NoError(t, err)
	require.Equal(t, "resolved", string(data))
}

func TestSandboxTerminalReplicaLease(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	registry := background.NewMemoryActivityRegistry(nil)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
	require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("agent_config", nil).Error)
	first, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{}, "agent")
	require.NoError(t, err)
	ref := w.sessionRef()
	items, err := registry.List(ctx, ref)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "sandbox_terminal", items[0].Kind)
	// Replica B shares only the registry, never the local session counter.
	other := interfaces.BackgroundActivity{ID: "pty_replica_b", Kind: "sandbox_terminal", StartedAt: time.Now()}
	require.NoError(t, registry.Add(ctx, ref, other, time.Minute, 0))
	require.NoError(t, first.Session.Close())
	require.Equal(t, ErrTerminalSaveDeferred, first.OnClose(ctx))
	items, err = registry.List(ctx, ref)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, other.ID, items[0].ID)
	l := lockWebSession(webSID)
	stops := m.stops
	l.release(webSID)
	require.Zero(t, stops)
	require.NoError(t, registry.Remove(ctx, ref, other.ID))
	require.Eventually(t, func() bool {
		l := lockWebSession(webSID)
		defer l.release(webSID)
		return m.stops == 1
	}, 6*time.Second, 100*time.Millisecond)
}

type webUnavailableRegistry struct {
	interfaces.ActivityRegistry
	unavailable atomic.Bool
}

func (r *webUnavailableRegistry) List(ctx context.Context, ref interfaces.SessionRef) ([]interfaces.BackgroundActivity, error) {
	if r.unavailable.Load() {
		return nil, context.DeadlineExceeded
	}
	return r.ActivityRegistry.List(ctx, ref)
}

func TestSandboxTerminalRegistryLookupFailure(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	registry := &webUnavailableRegistry{ActivityRegistry: background.NewMemoryActivityRegistry(nil)}
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.files["/workspace/notes.md"] = "retain"
	registry.unavailable.Store(true)
	require.NoError(t, term.Session.Close())
	err = term.OnClose(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	l := lockWebSession(webSID)
	retained := m.running && m.stops == 0 && l.unsaved
	l.release(webSID)
	require.True(t, retained)
	registry.unavailable.Store(false)
	ref := interfaces.SessionRef{SessionID: webSID, TenantID: 7}
	live, err := registry.List(ctx, ref)
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, live[0].Kind)
	again, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	require.NoError(t, again.Session.Close())
	require.NoError(t, again.OnClose(ctx))
	require.Equal(t, 1, m.stops)
}

func TestSandboxTerminalChatOwnedConflict(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	const file = "/workspace/notes.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
	_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.NoError(t, err)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.files[file] = "terminal"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("chat")))
	require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrSandboxFileConflict)
	_, err = w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	require.Equal(t, "terminal", m.files[file])
	retry, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	require.ErrorIs(t, retry.OnClose(ctx), sandbox.ErrSandboxFileConflict)
	retry, err = svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.files[file] = "merged"
	require.NoError(t, retry.OnClose(ctx))
	data, err := w.ReadSessionFile(ctx, webSID, file)
	require.NoError(t, err)
	require.Equal(t, "merged", string(data))
	require.Zero(t, m.stops)
}

func TestSandboxTerminalLegacyTreePreserved(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	m.running = true
	const file = "/workspace/legacy.txt"
	m.files[file] = "original"
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	_, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	_, err = w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.Zero(t, m.stops+m.starts+m.writes+m.markers)
	require.Equal(t, map[string]string{file: "original"}, m.files)
}

func TestSandboxTerminalCloseAuthClassification(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		ctx, s, m, w := webToolsFixture(t)
		svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
		term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
		require.NoError(t, err)
		const file = "/workspace/new.md"
		m.files[file] = "draft"
		reason := context.DeadlineExceeded
		if revoked {
			reason = ErrTerminalAuthDenied
		}
		term.Reauthorize = func(context.Context) error { return reason }
		require.ErrorIs(t, term.OnClose(ctx), reason)
		head, err := w.ws.manifest(ctx, w.ws.scope, "")
		require.NoError(t, err)
		require.Nil(t, head)
		l := lockWebSession(webSID)
		unsaved := l.unsaved
		l.release(webSID)
		if revoked {
			require.Equal(t, 1, m.stops)
			require.False(t, unsaved)
			continue
		}
		require.True(t, unsaved)
		require.Zero(t, m.stops)
		require.Equal(t, "draft", m.files[file])
		retry, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
		require.NoError(t, err)
		require.NoError(t, retry.OnClose(ctx))
		data, err := w.ReadSessionFile(ctx, webSID, file)
		require.NoError(t, err)
		require.Equal(t, "draft", string(data))
		require.Equal(t, 1, m.stops)
	}
}

func TestSandboxTerminalActorLookupTimeout(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	const file = "/workspace/draft.md"
	m.files[file] = "keep"
	var fail atomic.Bool
	require.NoError(t, s.db.Callback().Query().Before("gorm:query").Register("test:workspace_lookup", func(tx *gorm.DB) {
		if fail.Load() && tx.Statement.Table == "tenant_members" {
			_ = tx.AddError(context.DeadlineExceeded)
		}
	}))
	fail.Store(true)
	err = term.OnClose(ctx)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrTerminalAuthDenied)
	require.Zero(t, m.stops)
	require.Equal(t, "keep", m.files[file])
	fail.Store(false)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
	retry, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	require.NoError(t, retry.OnClose(ctx))
	require.Equal(t, 1, m.stops)
}

func TestSandboxTerminalLostRecovery(t *testing.T) {
	for _, terminal := range []bool{true, false} {
		ctx, s, m, w := webToolsFixture(t)
		registry := background.NewMemoryActivityRegistry(nil)
		w.activity = registry
		svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
		const file = "/workspace/a.md"
		require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("saved")))
		term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
		require.NoError(t, err)
		m.files[file] = "unsaved"
		term.Reauthorize = func(context.Context) error { return context.DeadlineExceeded }
		require.Error(t, term.OnClose(ctx))
		for _, reason := range []error{sandbox.ErrSandboxPaused, context.DeadlineExceeded} {
			m.probeErr = reason
			require.ErrorIs(t, w.begin(ctx), reason)
			items, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
		}
		m.probeErr = nil
		m.running = false
		clear(m.files)
		if terminal {
			fresh, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			require.Equal(t, "saved", m.files[file])
			require.NoError(t, fresh.OnClose(ctx))
		} else {
			_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
			require.NoError(t, err)
			require.Equal(t, "saved", m.files[file])
		}
		items, err := registry.List(ctx, w.sessionRef())
		require.NoError(t, err)
		require.Empty(t, items)
	}
}

func TestSandboxTerminalReplicaRecovery(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	registry := background.NewMemoryActivityRegistry(nil)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
	a, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	// Replica B has separate local refs and shares only the registry and backend.
	b := svc.workspace.tools(ctx, webSID, m)
	local := &webLiveSession{}
	require.NoError(t, b.join(ctx, local, false))
	lease, err := b.registerTerminal(ctx)
	require.NoError(t, err)
	require.Equal(t, ErrTerminalSaveDeferred, a.OnClose(ctx))
	const file = "/workspace/notes.md"
	m.files[file] = "unsaved"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("chat")))
	require.ErrorIs(t, b.finishLocked(ctx, local, nil, lease), sandbox.ErrSandboxFileConflict)
	items, err := registry.List(ctx, b.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
	w.activity = registry
	require.ErrorIs(t, w.begin(ctx), ErrWorkspaceConflict)
	require.ErrorIs(t, (&SessionRewindService{activity: registry}).rejectIfBackgroundActive(ctx, &types.Session{ID: webSID, TenantID: 7}), ErrRewindSourceBusy)
	require.Never(t, func() bool { l := lockWebSession(webSID); defer l.release(webSID); return m.stops != 0 }, 2200*time.Millisecond, 100*time.Millisecond)
	recovery := local.recoveryLease
	require.NotNil(t, recovery)
	require.NoError(t, b.join(ctx, local, false))
	m.files[file] = "merged"
	require.NoError(t, b.finishLocked(ctx, local, nil, nil))
	select {
	case <-recovery.loss.Done():
	case <-time.After(time.Second):
		t.Fatal("renewal continued after conflict resolution")
	}
	require.Nil(t, local.recoveryLease)
	require.Empty(t, local.recoveryID)
	items, err = registry.List(ctx, b.sessionRef())
	require.NoError(t, err)
	require.Empty(t, items)
	require.Eventually(t, func() bool { l := lockWebSession(webSID); defer l.release(webSID); return m.stops == 1 }, 5*time.Second, 100*time.Millisecond)
}

type uncertainWebBinding struct {
	*webTestManager
	id    string
	found bool
}

func (m *uncertainWebBinding) BoundSandboxID(context.Context, string) (string, bool) {
	return m.id, m.found
}

func TestSandboxTerminalUncertainBinding(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		ctx, _, m, w := webToolsFixture(t)
		m.running = true
		mgr := &uncertainWebBinding{webTestManager: m}
		w.mgr = mgr
		w.activity = background.NewMemoryActivityRegistry(nil)
		l := &webLiveSession{owned: true, unsaved: true, binding: "sbx-1", scope: w.ws.scope}
		require.NoError(t, w.protectRecovery(ctx, l))
		require.False(t, w.clearLostUnsaved(ctx, l))
		require.True(t, l.unsaved)
		require.Equal(t, "sbx-1", l.binding)
		live, err := w.activity.List(ctx, w.sessionRef())
		require.NoError(t, err)
		require.Len(t, live, 1)
		require.ErrorIs(t, w.begin(ctx), ErrWorkspaceConflict)
		require.Zero(t, m.markers+m.writes)
		if replacement {
			mgr.id, mgr.found = "sbx-2", true
		} else {
			m.running = false
		}
		require.True(t, w.clearLostUnsaved(ctx, l))
		require.False(t, l.unsaved)
		live, err = w.activity.List(ctx, w.sessionRef())
		require.NoError(t, err)
		require.Empty(t, live)
	}
}

func TestSandboxTerminalFreshReconnect(t *testing.T) {
	for _, initial := range []any{nil, `{"agent_id":"old","agent_enabled":false,"model_id":"preserve","web_search_enabled":true}`} {
		ctx, s, m, _ := webToolsFixture(t)
		changes := map[string]any{"agent_config": initial}
		if initial == nil {
			changes["sandbox_config_id"] = ""
		}
		require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).Updates(changes).Error)
		service := func() *SandboxTerminalService {
			return NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
		}
		first, err := service().EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{}, "agent")
		require.NoError(t, err)
		second, err := service().OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
		require.NoError(t, err)
		require.Equal(t, 1, m.starts)
		var row types.Session
		require.NoError(t, s.db.First(&row, "id=?", webSID).Error)
		require.Equal(t, "agent", row.LastRequestState.AgentID)
		require.True(t, row.LastRequestState.AgentEnabled)
		if initial != nil {
			require.Equal(t, "preserve", row.LastRequestState.ModelID)
			require.True(t, row.LastRequestState.WebSearchEnabled)
		}
		require.Equal(t, ErrTerminalSaveDeferred, second.OnClose(ctx))
		require.NoError(t, first.OnClose(ctx))
	}
}

func TestSandboxTerminalRemoteTurnDoesNotHydrate(t *testing.T) {
	for _, mode := range []string{"sync", "turn", "lookup-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			const file = "/workspace/notes.md"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("saved")))
			// Keep replica A's counters independent of the terminal service on B.
			replica := &webLiveSession{}
			require.NoError(t, w.beginLocked(ctx, replica))
			if mode != "sync" {
				require.NoError(t, w.finishSyncLocked(ctx, replica, nil))
				m.chat = true
			}
			writes := m.writes + m.markers
			if mode == "lookup-error" {
				m.turnErr = context.DeadlineExceeded
			}
			var terminal *SessionTerminal
			m.duringExec = func() {
				m.files[file] = "in flight"
				svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
				term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
				if mode == "lookup-error" {
					require.ErrorIs(t, err, context.DeadlineExceeded)
				} else {
					require.NoError(t, err)
					terminal = term
					require.NoError(t, term.Session.Close())
				}
				require.Equal(t, "in flight", m.files[file])
				require.Equal(t, writes, m.writes+m.markers)
			}
			_, err := m.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
			require.NoError(t, err)
			if mode == "sync" {
				require.NoError(t, w.finishSyncLocked(ctx, replica, nil))
			}
			if terminal != nil {
				require.NoError(t, terminal.OnClose(ctx))
				require.Equal(t, "in flight", m.files[file])
				require.Equal(t, writes, m.writes+m.markers)
			}
			live, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Empty(t, live)
		})
	}
}

func TestSandboxTerminalForkAdoption(t *testing.T) {
	for _, mode := range []string{"terminal", "shell", "spoof", "mismatch", "agent-switch", "no-agent"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			fork := pendingForkBootstrap(rewindSHA1)
			if mode != "no-agent" {
				fork.SourceAgentID = w.ws.scope.AgentID
			}
			now := time.Now().UTC()
			fork.ConsumedAt = &now
			if mode != "spoof" {
				require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).Updates(map[string]any{"parent_session_id": "parent", "fork_bootstrap": fork}).Error)
			}
			const marker = "/workspace/.octo-workspace-scope"
			const file = "/workspace/notes.md"
			original := forkScopeMarkerForAgent(webSID, fork.SnapshotID, fork.CommitSHA, fork.SourceAgentID)
			if mode == "mismatch" {
				original = forkScopeMarkerForAgent("other", fork.SnapshotID, fork.CommitSHA, fork.SourceAgentID)
			}
			m.running = true
			m.files[file], m.files[marker] = "inherited", original
			m.beforeWrite = func(name, expected string) {
				require.Equal(t, marker, name)
				require.Equal(t, digestOf(original), expected)
			}
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
			if mode == "agent-switch" {
				other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "other", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
				require.NoError(t, s.db.Create(other).Error)
				turn := withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: other.ID, Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}})
				switched := svc.workspace.tools(turn, webSID, m)
				require.NotNil(t, switched.ws)
				require.False(t, switched.isTrustedForkMarker(turn, original))
				_, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{}, other.ID)
				require.ErrorIs(t, err, ErrWorkspaceConflict)
				head, err := switched.ws.manifest(turn, switched.ws.scope, "")
				require.NoError(t, err)
				require.Nil(t, head)
				require.Equal(t, original, m.files[marker])
				require.Zero(t, m.stops+m.markers)
			}
			if mode == "shell" {
				_, err := w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
				require.NoError(t, err)
			} else {
				term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
				if mode == "spoof" || mode == "mismatch" || mode == "no-agent" {
					require.ErrorIs(t, err, ErrWorkspaceConflict)
					require.Equal(t, original, m.files[marker])
					require.Zero(t, m.stops+m.markers)
					return
				}
				require.NoError(t, err)
				require.Equal(t, "inherited", m.files[file])
				m.files[file] = "edited"
				require.NoError(t, term.Session.Close())
				require.NoError(t, term.OnClose(ctx))
			}
			require.Equal(t, workspaceScopeDigest(w.ws.scope), m.files[marker])
			require.Zero(t, m.stops)
			data, err := w.ReadSessionFile(ctx, webSID, file)
			require.NoError(t, err)
			require.Equal(t, m.files[file], string(data))
		})
	}
}

type preparingTerminalManager struct {
	*webTestManager
	started   chan struct{}
	cancelled bool
	opens     int
	live      context.Context
}

func (m *preparingTerminalManager) SessionFileStore() sandbox.SessionFileStore             { return m }
func (m *preparingTerminalManager) SessionTerminalManager() sandbox.SessionTerminalManager { return m }
func (m *preparingTerminalManager) OpenSessionTerminal(ctx context.Context, sid string, opts sandbox.RemoteTerminalOptions) (sandbox.RemoteTerminalSession, error) {
	m.opens++
	m.live = ctx
	return m.webTestManager.OpenSessionTerminal(ctx, sid, opts)
}

func (m *preparingTerminalManager) BoundSandboxID(context.Context, string) (string, bool) {
	if !m.running {
		return "", false
	}
	if m.starts == 0 {
		return "original", true
	}
	return "replacement", true
}

func (m *preparingTerminalManager) WriteSessionWorkspaceFileIfMatch(ctx context.Context, sid, name string, data []byte, expected string) error {
	if m.started != nil && name == "/workspace/notes.md" {
		close(m.started)
		select {
		case <-ctx.Done():
			m.cancelled = true
			return ctx.Err()
		case <-time.After(2 * time.Second):
			return context.DeadlineExceeded
		}
	}
	return m.webTestManager.WriteSessionWorkspaceFileIfMatch(ctx, sid, name, data, expected)
}

type prepLeaseRegistry struct {
	interfaces.ActivityRegistry
	started chan struct{}
}

func (r prepLeaseRegistry) Renew(ctx context.Context, _ interfaces.SessionRef, _ string, _ time.Duration) (bool, error) {
	select {
	case <-r.started:
		return false, context.DeadlineExceeded
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func TestSandboxTerminalLossDuringHydration(t *testing.T) {
	ctx, agents, m, w := webToolsFixture(t)
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/notes.md", []byte("saved")))
	manager := &preparingTerminalManager{webTestManager: m, started: make(chan struct{})}
	registry := prepLeaseRegistry{background.NewMemoryActivityRegistry(nil), manager.started}
	svc := NewSandboxTerminalService(agents.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(agents.fileService, nil, nil, registry)
	svc.renewEvery = 10 * time.Millisecond
	_, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.True(t, manager.cancelled)
	require.Zero(t, manager.opens)
	live, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Empty(t, live)
}

type terminalPrepResolver struct{ manager sandbox.Manager }

func (r terminalPrepResolver) Resolve(context.Context, uint64, string) (sandbox.Manager, error) {
	return r.manager, nil
}

func TestSandboxTerminalRecycledBindingOwned(t *testing.T) {
	for _, registered := range []bool{false, true} {
		ctx, agents, m, w := webToolsFixture(t)
		m.running = true
		m.files["/workspace/"+webScopeFile] = workspaceScopeDigest(w.ws.scope)
		m.files["/workspace/private.md"] = "original"
		other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "new", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
		require.NoError(t, agents.db.Create(other).Error)
		manager := &preparingTerminalManager{webTestManager: m}
		var registry interfaces.ActivityRegistry
		if registered {
			registry = background.NewMemoryActivityRegistry(nil)
		}
		svc := NewSandboxTerminalService(agents.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(agents.fileService, nil, nil, registry)
		term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{}, other.ID)
		require.NoError(t, err)
		require.NoError(t, manager.live.Err())
		require.Equal(t, 1, m.stops)
		require.NotContains(t, m.files, "/workspace/private.md")
		l := lockWebSession(webSID)
		binding, owned := l.binding, l.owned
		l.release(webSID)
		require.True(t, owned)
		require.Equal(t, "replacement", binding)
		require.NoError(t, term.Session.Close())
		require.NoError(t, term.OnClose(ctx))
		require.ErrorIs(t, manager.live.Err(), context.Canceled)
		require.NoError(t, ctx.Err())
		require.Equal(t, 2, m.stops)
		require.False(t, m.running)
	}
}

func TestSandboxTerminalCrossReplicaPublication(t *testing.T) {
	for _, kind := range []string{"shell", interfaces.ActivityKindSandboxWorkspaceSync} {
		t.Run(kind, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			replica := &webLiveSession{}
			require.NoError(t, w.beginLocked(ctx, replica))
			var sibling *terminalPresence
			var err error
			if kind == interfaces.ActivityKindSandboxWorkspaceSync {
				// A second PTY can take responsibility for the final scan.
				sibling, err = w.registerTerminal(ctx, terminalBaseTitle(replica.base))
				require.NoError(t, err)
			}
			if kind == "shell" {
				require.NoError(t, registry.Add(ctx, w.sessionRef(), interfaces.BackgroundActivity{ID: "job", Kind: "shell"}, time.Minute, 0))
				// Status has already published the job, before the sweeper
				// removes its user-visible activity.
				require.NoError(t, w.finishSyncLocked(ctx, replica, nil))
			}
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
			term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			m.files["/workspace/part.txt"] = "partial"
			require.NoError(t, term.Session.Close())
			if sibling != nil {
				// The closing PTY must wait for the shell's exclusive
				// publication before deciding whether a sibling is live.
				delete(m.files, "/workspace/part.txt")
				m.files["/workspace/final.txt"] = "done"
				require.NoError(t, w.finishSyncLocked(ctx, replica, nil))
				m.files["/workspace/late.txt"] = "sibling edit"
			}
			closeErr := term.OnClose(ctx)
			if sibling != nil {
				require.Equal(t, ErrTerminalSaveDeferred, closeErr)
			} else {
				require.NoError(t, closeErr)
			}
			head, err := w.ws.manifest(ctx, w.ws.scope, "")
			require.NoError(t, err)
			live, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Zero(t, m.stops)
			if kind == "shell" {
				require.Len(t, live, 1)
				require.Equal(t, kind, live[0].Kind)
				require.NotNil(t, head)
				body, err := w.ReadSessionFile(ctx, webSID, "/workspace/part.txt")
				require.NoError(t, err)
				require.Equal(t, "partial", string(body))
				return
			}
			require.Len(t, live, 1)
			require.Equal(t, sibling.id, live[0].ID)
			require.NoError(t, sibling.release(ctx))
			require.Len(t, head.Files, 1)
			require.Equal(t, "final.txt", head.Files[0].Path)
		})
	}
}

func TestSandboxTerminalAbortedPeerKeepsRecovery(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	w.activity = background.NewMemoryActivityRegistry(nil)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, w.activity)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	w.shell = workspaceShellFunc(func(context.Context, string) (*sandbox.ExecuteResult, error) {
		m.files["/workspace/partial.tmp"] = "half"
		return &sandbox.ExecuteResult{Killed: true, ExitCode: 137}, nil
	})
	_, err = w.ExecShellCommand(ctx, webSID, "run", "", time.Minute, nil)
	require.NoError(t, err)
	check := func(active int) {
		l := lockWebSession(webSID)
		defer l.release(webSID)
		require.Equal(t, active, l.active)
		require.Equal(t, active > 0, l.aborted)
		require.True(t, l.unsaved)
	}
	check(1)
	require.NoError(t, term.Session.Close())
	require.ErrorIs(t, term.OnClose(ctx), ErrWorkspaceConflict)
	check(0)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
	items, err := w.activity.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
	require.Zero(t, m.stops)
}

func TestSandboxTerminalRevokedChatTree(t *testing.T) {
	for _, mode := range []string{"chat", "peer", "failed", "deferred"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			run := func() error { _, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil); return err }
			require.NoError(t, run())
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
			open := func() (*SessionTerminal, error) {
				return svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
			}
			term, err := open()
			require.NoError(t, err)
			var peer *SessionTerminal
			if mode == "peer" {
				peer, err = open()
				require.NoError(t, err)
			}
			if mode == "failed" {
				m.destroyErr = context.DeadlineExceeded
			}
			m.chat = mode == "deferred"
			m.files["/workspace/unauthorized.txt"] = "untrusted"
			term.Reauthorize = func(context.Context) error { return ErrTerminalAuthDenied }
			require.NoError(t, term.Session.Close())
			err = term.OnClose(ctx)
			require.ErrorIs(t, err, ErrTerminalAuthDenied)
			if peer != nil {
				require.Zero(t, m.stops)
				require.ErrorIs(t, run(), ErrWorkspaceConflict)
				require.NoError(t, peer.Session.Close())
				require.ErrorIs(t, peer.OnClose(ctx), ErrWorkspaceConflict)
			}
			if mode == "deferred" {
				require.ErrorIs(t, run(), ErrWorkspaceConflict)
				l := lockWebSession(webSID)
				m.chat = false
				l.release(webSID)
				require.Eventually(t, func() bool {
					l := lockWebSession(webSID)
					defer l.release(webSID)
					return !l.retry && m.stops == 1
				}, 5*time.Second, 25*time.Millisecond)
			}
			if mode == "failed" {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorIs(t, run(), ErrWorkspaceConflict)
				_, err = open()
				require.ErrorIs(t, err, ErrWorkspaceConflict)
				m.destroyErr = nil
				require.NoError(t, m.DestroySession(ctx, webSID)) // provider finally reaped it
			}
			require.Equal(t, 1, m.stops)
			require.NoError(t, run())
			head, err := w.ws.manifest(ctx, w.ws.scope, "")
			require.NoError(t, err)
			require.Nil(t, head)
		})
	}
}

func TestSandboxTerminalRecoverIndependentEdits(t *testing.T) {
	for _, mode := range []string{"untouched", "stale-edit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
			const a, b = "/workspace/a.md", "/workspace/b.md"
			for _, file := range []string{a, b} {
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("original")))
			}
			term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			m.files[a] = "terminal"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, b, []byte("web")))
			require.ErrorIs(t, term.OnClose(ctx), ErrWorkspaceConflict)
			retry, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			require.Equal(t, "original", m.files[b])
			wantA := "terminal"
			if mode == "stale-edit" {
				m.files[b] = "stale"
				require.ErrorIs(t, retry.OnClose(ctx), sandbox.ErrSandboxFileConflict)
				wantA = "original"
			} else {
				require.NoError(t, retry.OnClose(ctx))
			}
			for file, want := range map[string]string{a: wantA, b: "web"} {
				got, err := w.ReadSessionFile(ctx, webSID, file)
				require.NoError(t, err)
				require.Equal(t, want, string(got))
			}
		})
	}
}

func TestSandboxTerminalRecoveryRenewal(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	m.running = true
	clock := &shellLeaseClock{}
	registry := observedShellRegistry{ActivityRegistry: background.NewMemoryActivityRegistry(clock), renewed: make(chan string)}
	w.activity = registry
	w.recoveryRenewEvery = 10 * time.Millisecond
	l := lockWebSession(webSID)
	l.unsaved = true
	err := w.protectRecovery(ctx, l)
	id := l.recoveryID
	lease := l.recoveryLease
	l.release(webSID)
	require.NoError(t, err)
	for range 6 {
		clock.nanos.Add(int64(12 * time.Minute))
		select {
		case got := <-registry.renewed:
			require.Equal(t, id, got)
		case <-time.After(time.Second):
			t.Fatal("missing recovery renewal")
		}
		items, err := registry.List(ctx, w.sessionRef())
		require.NoError(t, err)
		require.Len(t, items, 1)
	}
	owner := &webLiveSession{owned: true, retry: true}
	require.NoError(t, w.reclaim(ctx, owner))
	require.True(t, owner.owned)
	require.Zero(t, m.stops)
	l = lockWebSession(webSID)
	m.running = false
	l.release(webSID)
	require.Eventually(t, func() bool {
		items, err := registry.List(ctx, w.sessionRef())
		return err == nil && len(items) == 0
	}, time.Second, 10*time.Millisecond)
	select {
	case <-lease.loss.Done():
	case <-time.After(time.Second):
		t.Fatal("recovery renewal did not stop")
	}
	l = lockWebSession(webSID)
	defer l.release(webSID)
	require.False(t, l.unsaved)
	require.Empty(t, l.recoveryID)
	require.Nil(t, l.recoveryLease)
}

func TestSandboxTerminalForeignRecoveryPreventsPublication(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	registry := background.NewMemoryActivityRegistry(nil)
	w.activity = registry
	remote := &webLiveSession{}
	require.NoError(t, w.beginLocked(ctx, remote))
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
	term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.files["/workspace/partial.txt"] = "unfinished"
	require.ErrorIs(t, w.finishSyncLocked(ctx, remote, context.Canceled), context.Canceled)
	defer func() { require.NoError(t, w.clearRecovery(ctx, remote)) }()
	require.True(t, remote.unsaved)
	require.NoError(t, term.Session.Close())
	require.ErrorIs(t, term.OnClose(ctx), ErrWorkspaceConflict)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
	items, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, remote.recoveryID, items[0].ID)
	require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
	require.Zero(t, m.stops)
}

type resumedTerminalManager struct {
	*webTestManager
	binding, after string
}

func (m *resumedTerminalManager) BoundSandboxID(context.Context, string) (string, bool) {
	return m.binding, m.binding != ""
}

func (m *resumedTerminalManager) ExecShellCommand(ctx context.Context, sid, cmd, dir string, limit time.Duration, env map[string]string) (*sandbox.ExecuteResult, error) {
	m.binding = m.after
	m.probeErr = nil
	return m.webTestManager.ExecShellCommand(ctx, sid, cmd, dir, limit, env)
}

func TestSandboxTerminalReplacedStoppedBinding(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		status        error
		stops         int
	}{
		{"sbx-stale", "sbx-fresh", sandbox.ErrSandboxStopped, 1},
		{"sbx-same", "sbx-same", sandbox.ErrSandboxPaused, 0},
	} {
		t.Run(tc.before, func(t *testing.T) {
			ctx, s, m, _ := webToolsFixture(t)
			m.probeErr = tc.status
			manager := &resumedTerminalManager{m, tc.before, tc.after}
			svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
			term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			l := lockWebSession(webSID)
			binding, owned := l.binding, l.owned
			l.release(webSID)
			require.NoError(t, term.Session.Close())
			require.NoError(t, term.OnClose(ctx))
			require.Equal(t, tc.after, binding)
			require.Equal(t, tc.stops, m.stops)
			require.Equal(t, tc.stops == 1, owned)
		})
	}
}

type sharedTurnManager struct {
	*resumedTerminalManager
	store       *sandbox.MemorySessionSandboxBindingStore
	states      []bool
	failRecheck bool
}

func (m *sharedTurnManager) HasActiveTurn(ctx context.Context, sid string) (bool, error) {
	active, _, err := m.store.TurnState(ctx, sandbox.SessionSandboxKey{TenantID: 7, SessionID: sid})
	m.states = append(m.states, active)
	if m.failRecheck && len(m.states) == 2 {
		return false, context.DeadlineExceeded
	}
	return active, err
}

func TestSandboxTerminalReplaceStoppedRecovery(t *testing.T) {
	for _, mode := range []string{"replace", "turn-error"} {
		t.Run(mode, func(t *testing.T) { testReplaceStoppedRecovery(t, mode == "turn-error") })
	}
}

func testReplaceStoppedRecovery(t *testing.T, failRecheck bool) {
	t.Helper()
	ctx, s, m, w := webToolsFixture(t)
	store := sandbox.NewMemorySessionSandboxBindingStore()
	registry := sandbox.NewMemoryActivityRegistry(store)
	manager := &sharedTurnManager{resumedTerminalManager: &resumedTerminalManager{m, "old", "old"}, store: store}
	svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
	const file = "/workspace/recover.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
	open := func() (*SessionTerminal, error) {
		return svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	}
	term, err := open()
	require.NoError(t, err)
	m.files[file] = "unsaved"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("committed")))
	require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrSandboxFileConflict)
	items, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "unsaved_old", items[0].ID)
	clear(m.files)
	m.running = false
	m.probeErr = sandbox.ErrSandboxStopped
	manager.after = "new"
	manager.states = nil
	manager.failRecheck = failRecheck
	term, err = open()
	require.Equal(t, []bool{true, false}, manager.states)
	if failRecheck {
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Nil(t, term)
		require.Empty(t, m.files)
		l := lockWebSession(webSID)
		defer l.release(webSID)
		require.Equal(t, "old", l.binding)
		return
	}
	require.NoError(t, err)
	require.Equal(t, "committed", m.files[file])
	l := lockWebSession(webSID)
	stale := l.unsaved || l.tainted || l.recoveryLease != nil || l.recoveryID != "" || l.binding != "new" || !l.owned
	l.release(webSID)
	require.False(t, stale)
	items, err = registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, interfaces.ActivityKindSandboxTerminal, items[0].Kind)
	require.NoError(t, term.OnClose(ctx))
	w.activity = registry
	_, err = w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.NoError(t, err)
	require.Equal(t, "committed", m.files[file])
}

type checkedResumeManager struct {
	*resumedTerminalManager
	failAt  int
	checks  int
	resumes int
}

func (m *checkedResumeManager) BoundSandboxIDChecked(ctx context.Context, sid string) (string, bool, error) {
	m.checks++
	if m.checks == m.failAt {
		return "", false, context.DeadlineExceeded
	}
	id, ok := m.resumedTerminalManager.BoundSandboxID(ctx, sid)
	return id, ok, nil
}

func (m *checkedResumeManager) BoundSandboxID(ctx context.Context, sid string) (string, bool) {
	id, ok, _ := m.BoundSandboxIDChecked(ctx, sid)
	return id, ok
}

func (m *checkedResumeManager) ExecShellCommand(ctx context.Context, sid, cmd, dir string, limit time.Duration, env map[string]string) (*sandbox.ExecuteResult, error) {
	m.resumes++
	return m.resumedTerminalManager.ExecShellCommand(ctx, sid, cmd, dir, limit, env)
}

func TestSandboxTerminalRecoveryBindingLookupFailure(t *testing.T) {
	for _, stage := range []string{"before", "after", "lost-probe"} {
		t.Run(stage, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			manager := &checkedResumeManager{resumedTerminalManager: &resumedTerminalManager{m, "sbx-1", "sbx-1"}}
			w.activity, w.mgr = registry, manager
			svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
			const file = "/workspace/recover.md"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
			m.running = true
			term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			m.files[file] = "unsaved"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("web")))
			require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrSandboxFileConflict)
			manager.checks, manager.failAt = 0, 1
			if stage == "lost-probe" {
				m.probeErr = sandbox.ErrNoLiveSessionSandbox
				l := lockWebSession(webSID)
				cleared := w.clearLostUnsaved(ctx, l)
				l.release(webSID)
				require.False(t, cleared)
			} else {
				m.probeErr = sandbox.ErrSandboxPaused
				if stage == "after" {
					manager.failAt = 2
				}
				term, err = svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
				if term != nil {
					_ = term.OnClose(ctx)
				}
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Equal(t, manager.failAt-1, manager.resumes)
			}
			require.Equal(t, "unsaved", m.files[file])
			l := lockWebSession(webSID)
			defer l.release(webSID)
			require.True(t, l.unsaved)
			require.False(t, l.owned)
			require.Equal(t, "sbx-1", l.binding)
			require.NotNil(t, l.recoveryLease)
			items, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, "unsaved_sbx-1", items[0].ID)
		})
	}
}

func TestSandboxTerminalLastCloseWaitsForSync(t *testing.T) {
	for _, mode := range []string{"save", "timeout", "peer-commit", "matching"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			const file = "/workspace/notes.md"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("initial")))
			_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
			require.NoError(t, err)
			peer, err := w.registerPresence(ctx, interfaces.ActivityKindSandboxWorkspaceSync, "peer_", 1)
			require.NoError(t, err)
			pty, err := w.registerTerminal(ctx)
			require.NoError(t, err)
			l := lockWebSession(webSID)
			err = w.join(ctx, l, false)
			l.release(webSID)
			require.NoError(t, err)
			switch mode {
			case "peer-commit":
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("peer")))
			case "matching":
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("late")))
			}
			m.files[file] = "late"
			call, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
			defer cancel()
			if mode != "timeout" {
				call = ctx
			}
			done := make(chan error, 1)
			go func() { done <- w.finishTerminal(call, nil, pty) }()
			select {
			case err := <-done:
				t.Fatalf("terminal released before peer sync settled: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			if mode != "timeout" {
				require.NoError(t, peer.release(ctx))
			}
			select {
			case err = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("terminal did not settle")
			}
			if mode == "timeout" {
				require.NoError(t, peer.release(ctx))
			}
			live, e := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, e)
			got, e := w.ReadSessionFile(ctx, webSID, file)
			require.NoError(t, e)
			if mode == "save" || mode == "matching" {
				require.NoError(t, err)
				require.Empty(t, live)
				require.Equal(t, "late", string(got))
				history, e := w.ListWorkspaceVersions(ctx, webSID, file, 10)
				require.NoError(t, e)
				require.Len(t, history, 2)
			} else {
				require.ErrorIs(t, err, ErrWorkspaceConflict)
				require.Len(t, live, 1)
				require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, live[0].Kind)
				require.NotEqual(t, "late", string(got))
				require.Equal(t, "late", m.files[file])
				l = lockWebSession(webSID)
				defer l.release(webSID)
				require.True(t, l.unsaved)
			}
		})
	}
}

func TestSandboxTerminalForeignAdoptionRollback(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	registry := background.NewMemoryActivityRegistry(nil)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
	other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "other", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
	require.NoError(t, s.db.Create(other).Error)
	m.running = true
	m.files["/workspace/"+webScopeFile] = workspaceScopeDigest(w.ws.scope)
	m.files["/workspace/a"] = "unsaved"
	recovery := interfaces.BackgroundActivity{ID: "unsaved_web", Kind: interfaces.ActivityKindSandboxTerminalRecovery, Title: recoveryScopeTitle(w.ws.scope)}
	require.NoError(t, registry.Add(ctx, w.sessionRef(), recovery, time.Minute, 0))
	_, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{}, other.ID)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	live, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, recovery.ID, live[0].ID)
	l := lockWebSession(webSID)
	poisoned := l.unsaved || l.recoveryID != "" || l.scope.AgentID != ""
	l.release(webSID)
	require.False(t, poisoned)
	term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	require.NoError(t, term.OnClose(ctx))
	data, err := w.ReadSessionFile(ctx, webSID, "/workspace/a")
	require.NoError(t, err)
	require.Equal(t, "unsaved", string(data))
}

func TestSandboxTerminalPeerResolvedRecovery(t *testing.T) {
	for _, mode := range []string{"begin", "open", "rewind", "renew", "owner"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			if mode == "renew" {
				w.recoveryRenewEvery = 25 * time.Millisecond
			}
			const file = "/workspace/a"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
			checkpoint := NewWorkspaceCheckpointer(nil).WithWorkspace(s.db, s.fileService, nil, nil).Checkpoint(ctx, webSID, "", "a1")
			require.NoError(t, w.begin(ctx))
			m.files[file] = "local"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("web")))
			require.ErrorIs(t, w.finish(ctx, nil), sandbox.ErrSandboxFileConflict)
			l := lockWebSession(webSID)
			l.owned = mode == "owner"
			id, p := l.recoveryID, l.recoveryLease
			l.release(webSID)
			require.NotEmpty(t, id)
			require.NotNil(t, p)
			peer := &webLiveSession{}
			items, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.NoError(t, w.adoptRecovery(peer, items[0]))
			require.NoError(t, w.join(ctx, peer, false))
			m.files[file] = "resolved"
			require.NoError(t, w.finishLocked(ctx, peer, nil, nil))
			live, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Empty(t, live)
			switch mode {
			case "owner":
				l = lockWebSession(webSID)
				err = l.reconcileRemoteRecovery(ctx, registry, w.sessionRef())
				scheduled := l.retry
				l.release(webSID)
				require.NoError(t, err)
				require.True(t, scheduled)
				require.Eventually(t, func() bool {
					webSessions.Lock()
					defer webSessions.Unlock()
					return webSessions.byID[webSID] == nil
				}, 5*time.Second, 20*time.Millisecond)
				require.False(t, l.owned)
				require.Equal(t, 1, m.stops)
				require.False(t, m.running)
			case "begin":
				other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "other", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
				require.NoError(t, s.db.Create(other).Error)
				turn := withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: other.ID, Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}})
				next := s.webWorkspaceDeps().tools(turn, webSID, m)
				next.activity = registry
				require.NoError(t, next.begin(turn))
				require.NoError(t, next.finish(turn, nil))
				require.NotContains(t, m.files, file)
			case "open":
				svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
				term, e := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
				require.NoError(t, e)
				l = lockWebSession(webSID)
				stale := l.unsaved || l.recoveryID != ""
				l.release(webSID)
				require.NoError(t, term.OnClose(ctx))
				require.False(t, stale)
			case "rewind":
				var source types.Session
				require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
				history := append(rewindCompletedTurn("u1", "a1", "", "", 0), rewindCompletedTurn("u2", "a2", "", "", time.Minute)...)
				for _, msg := range history {
					msg.SessionID = webSID
				}
				history[1].SandboxCheckpoint = checkpoint
				svc := NewSessionRewindService(newFakeSessionStore(&source), newFakeMessageStore(history), newFakeRewindPort(), nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
				svc.activity = registry
				_, e := svc.Rewind(ctx, 7, "operator", webSID, "a1")
				require.NoError(t, e)
			}
			select {
			case <-p.loss.Done():
			case <-time.After(time.Second):
				t.Fatal("local recovery did not stop")
			}
			require.Eventually(t, func() bool {
				l := lockWebSession(webSID)
				defer l.release(webSID)
				return !l.unsaved && !l.tainted && l.recoveryID == "" && l.recoveryLease == nil && l.base == nil && l.lookup == nil && l.unresolved == nil && l.staleAliases == nil
			}, time.Second, 10*time.Millisecond)
		})
	}
}

type simultaneousCloseRegistry struct {
	interfaces.ActivityRegistry
	reads atomic.Int32
	both  chan struct{}
}

func (r *simultaneousCloseRegistry) List(ctx context.Context, ref interfaces.SessionRef) ([]interfaces.BackgroundActivity, error) {
	items, err := r.ActivityRegistry.List(ctx, ref)
	// Both replicas see the same two PTYs on the first read.
	switch r.reads.Add(1) {
	case 1:
		select {
		case <-r.both:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	case 2:
		close(r.both)
	}
	return items, err
}

type countingTerminalStore struct {
	*webTestManager
	scans atomic.Int32
}

func (m *countingTerminalStore) ListSessionFiles(ctx context.Context, sid, path string) ([]sandbox.RemoteDirEntry, error) {
	m.scans.Add(1)
	return m.webTestManager.ListSessionFiles(ctx, sid, path)
}

func TestSandboxTerminalSimultaneousFinalClose(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	registry := background.NewMemoryActivityRegistry(nil)
	w.activity = registry
	left, right := &webLiveSession{}, &webLiveSession{}
	require.NoError(t, w.join(ctx, left, true))
	a, err := w.registerTerminal(ctx)
	require.NoError(t, err)
	require.NoError(t, w.join(ctx, right, false))
	b, err := w.registerTerminal(ctx)
	require.NoError(t, err)
	store := &countingTerminalStore{webTestManager: m}
	w.SessionFileStore = store
	w.activity = &simultaneousCloseRegistry{ActivityRegistry: registry, both: make(chan struct{})}
	m.files["/workspace/final"] = "saved"
	done := make(chan error, 2)
	go func() { done <- w.finishLocked(ctx, left, nil, a) }()
	go func() { done <- w.finishLocked(ctx, right, nil, b) }()
	deferred := 0
	for range 2 {
		select {
		case err := <-done:
			if IsTerminalSaveDeferredError(err) {
				deferred++
			} else {
				require.NoError(t, err)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("concurrent close stalled")
		}
	}
	require.Equal(t, 1, deferred)
	require.EqualValues(t, 1, store.scans.Load())
	got, err := w.ReadSessionFile(ctx, webSID, "/workspace/final")
	require.NoError(t, err)
	require.Equal(t, "saved", string(got))
	items, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Empty(t, items)
}

func TestSandboxTerminalPeerBaseline(t *testing.T) {
	for _, mode := range []string{"edit", "conflict", "empty"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			const file = "/workspace/a.md"
			if mode != "empty" {
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("v1")))
			}
			first := &webLiveSession{}
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
			lease, joined, err := svc.joinTerminal(ctx, w, first, true)
			require.NoError(t, err)
			require.True(t, joined)
			title := terminalBaseTitle(first.base)
			m.files[file] = "v2"
			if mode == "conflict" {
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("v3")))
			}
			term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			require.Equal(t, ErrTerminalSaveDeferred, w.finishLocked(ctx, first, nil, lease))
			items, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			// A third replica sees only B, so the original baseline must
			// travel with B's registration even after A is gone.
			third := &webLiveSession{}
			last, joined, err := svc.joinTerminal(ctx, w, third, false)
			require.NoError(t, err)
			require.True(t, joined)
			require.Nil(t, third.lookup)
			require.Equal(t, title, terminalBaseTitle(third.base))
			require.NoError(t, term.Session.Close())
			require.Equal(t, ErrTerminalSaveDeferred, term.OnClose(ctx))
			err = w.finishLocked(ctx, third, nil, last)
			defer func() { require.NoError(t, w.clearRecovery(ctx, third)) }()
			if mode == "conflict" {
				require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
				live, e := registry.List(ctx, w.sessionRef())
				require.NoError(t, e)
				require.Len(t, live, 1)
				require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, live[0].Kind)
				require.Equal(t, "v2", m.files[file])
			} else {
				require.NoError(t, err)
			}
			got, err := w.ReadSessionFile(ctx, webSID, file)
			require.NoError(t, err)
			if mode == "conflict" {
				require.Equal(t, "v3", string(got))
			} else {
				require.Equal(t, "v2", string(got))
			}
			require.Equal(t, title, items[0].Title)
		})
	}
}

func TestSandboxTerminalPublishesUpdatedBaseline(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	registry := background.NewMemoryActivityRegistry(nil)
	w.activity = registry
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	initial, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/direct", []byte("chat")))
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.NoError(t, err)
	direct, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	afterHydration, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, afterHydration, 1)
	require.Equal(t, "base:"+direct.RevisionID, afterHydration[0].Title)
	m.duringExec = func() { m.files["/workspace/inline"] = "done" }
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.NoError(t, err)
	current, err := registry.List(ctx, w.sessionRef())
	require.NoError(t, err)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.NoError(t, term.OnClose(ctx))
	require.Len(t, initial, 1)
	require.Equal(t, "base:", initial[0].Title)
	require.Len(t, current, 1)
	require.Equal(t, "base:"+head.RevisionID, current[0].Title)
}

func TestSandboxTerminalLookupHandoff(t *testing.T) {
	for _, mode := range []string{"clean", "dirty", "missing", "shell"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
			const file = "/workspace/a.md"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("v1")))
			_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
			require.NoError(t, err)
			var shell *terminalPresence
			switch mode {
			case "dirty":
				m.files["/workspace/extra"] = "unknown"
			case "missing":
				delete(m.files, file)
			case "shell":
				shell, err = w.registerPresence(ctx, interfaces.ActivityKindSandboxWorkspaceSync, "sync_", 1)
				require.NoError(t, err)
			}
			first, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			if shell != nil {
				require.NoError(t, shell.release(ctx))
			}
			m.files["/workspace/edit"] = "v2"
			items, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			second := &webLiveSession{}
			peer, joined, err := svc.joinTerminal(ctx, w, second, false)
			if mode == "clean" {
				require.NoError(t, err)
				require.True(t, joined)
				require.Equal(t, ErrTerminalSaveDeferred, first.OnClose(ctx))
				require.NoError(t, w.finishLocked(ctx, second, nil, peer))
			} else {
				if err == nil {
					require.NoError(t, peer.release(ctx))
				}
				require.ErrorIs(t, err, ErrWorkspaceConflict)
				require.False(t, joined)
				sibling, e := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
				require.NoError(t, e)
				require.Equal(t, ErrTerminalSaveDeferred, sibling.OnClose(ctx))
				require.NoError(t, first.OnClose(ctx))
			}
			data, err := w.ReadSessionFile(ctx, webSID, "/workspace/edit")
			require.NoError(t, err)
			require.Equal(t, "v2", string(data))
			if mode == "clean" {
				require.NotEmpty(t, items[0].Title)
			} else {
				require.Empty(t, items[0].Title)
			}
		})
	}
}

func TestSandboxTerminalExpiredRecovery(t *testing.T) {
	for _, mode := range []string{"shell", "rewind", "unverifiable", "renew"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			if mode == "renew" {
				w.recoveryRenewEvery = 25 * time.Millisecond
			}
			const file = "/workspace/notes.md"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
			cp := NewWorkspaceCheckpointer(nil).WithWorkspace(s.db, s.fileService, nil, nil).Checkpoint(ctx, webSID, "", "a1")
			require.NoError(t, w.begin(ctx))
			m.files[file] = "unsaved"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("web")))
			require.ErrorIs(t, w.finish(ctx, nil), sandbox.ErrSandboxFileConflict)
			l := lockWebSession(webSID)
			id := l.recoveryID
			l.release(webSID)
			require.NotEmpty(t, id)
			require.NoError(t, registry.Remove(ctx, w.sessionRef(), id))
			switch mode {
			case "rewind":
				var source types.Session
				require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
				history := append(rewindCompletedTurn("u1", "a1", "", "", 0), rewindCompletedTurn("u2", "a2", "", "", time.Minute)...)
				for _, msg := range history {
					msg.SessionID = webSID
				}
				history[1].SandboxCheckpoint = cp
				msgs := newFakeMessageStore(history)
				svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, newFakeRewindPort(), nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
				svc.activity = registry
				_, err := svc.Rewind(ctx, 7, "operator", webSID, "a1")
				require.ErrorIs(t, err, ErrRewindSourceBusy)
				require.Len(t, msgs.messages, 4)
			case "renew":
				require.Eventually(t, func() bool { items, e := registry.List(ctx, w.sessionRef()); return e == nil && len(items) == 1 }, time.Second, 10*time.Millisecond)
			default:
				if mode == "unverifiable" {
					m.probeErr = context.DeadlineExceeded
				}
				_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
				require.Error(t, err)
			}
			l = lockWebSession(webSID)
			defer l.release(webSID)
			require.True(t, l.unsaved)
			require.Equal(t, "unsaved", m.files[file])
			live, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, live, 1)
			require.Equal(t, id, live[0].ID)
			require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, live[0].Kind)
		})
	}
}

func TestSandboxTerminalOversizeRecovery(t *testing.T) {
	const file = "/workspace/tracked.md"
	oversized := strings.Repeat("x", sandbox.IMMaxProjectFileBytes+1)
	for _, mode := range []string{"same", "remote"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			registry := background.NewMemoryActivityRegistry(nil)
			w.activity = registry
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, registry)
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
			if mode == "same" {
				term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
				require.NoError(t, err)
				m.files[file] = oversized
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("web")))
				require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrIMProjectCapacity)
			} else {
				remote := &webLiveSession{}
				require.NoError(t, w.beginLocked(ctx, remote))
				m.files[file] = oversized
				require.ErrorIs(t, w.finishSyncLocked(ctx, remote, nil), sandbox.ErrIMProjectCapacity)
				defer func() { require.NoError(t, w.clearRecovery(ctx, remote)) }()
			}
			open := func() *SessionTerminal {
				term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
				require.NoError(t, err)
				return term
			}
			term := open()
			require.True(t, term.PendingRecovery)
			require.Equal(t, len(oversized), len(m.files[file]))
			require.NoError(t, term.Session.Close())
			require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrIMProjectCapacity)
			l := lockWebSession(webSID)
			retained := l.unsaved && l.recoveryLease != nil
			l.release(webSID)
			require.True(t, retained)
			items, err := registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
			require.Zero(t, m.stops)
			term = open()
			m.files[file] = "repaired"
			require.NoError(t, term.Session.Close())
			require.NoError(t, term.OnClose(ctx))
			got, err := w.ReadSessionFile(ctx, webSID, file)
			require.NoError(t, err)
			require.Equal(t, "repaired", string(got))
			items, err = registry.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Empty(t, items)
		})
	}
}

func TestSandboxTerminalReclaimTransientFailure(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	manager := &resumedTerminalManager{m, "", "owned"}
	svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.files["/workspace/saved.md"] = "saved"
	m.destroyErr = context.DeadlineExceeded
	require.NoError(t, term.Session.Close())
	err = term.OnClose(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, IsTerminalReclaimOnlyError(err))
	data, err := w.ReadSessionFile(ctx, webSID, "/workspace/saved.md")
	require.NoError(t, err)
	require.Equal(t, "saved", string(data))
	l := lockWebSession(webSID)
	owned, binding, retry := l.owned, l.binding, l.retry
	m.destroyErr = nil
	l.release(webSID)
	require.True(t, owned)
	require.Equal(t, "owned", binding)
	require.True(t, retry)
	require.Eventually(t, func() bool {
		webSessions.Lock()
		defer webSessions.Unlock()
		return webSessions.byID[webSID] == nil
	}, 5*time.Second, 25*time.Millisecond)
	require.Equal(t, 1, m.stops)
	require.False(t, m.running)
}

type retryBindingManager struct {
	*webTestManager
	attempts    int
	replacement bool
}

func (m *retryBindingManager) BoundSandboxIDChecked(context.Context, string) (string, bool, error) {
	m.attempts++
	if m.attempts <= 6 {
		return "", false, context.DeadlineExceeded
	}
	if m.replacement {
		return "new", true, nil
	}
	return "original", true, nil
}

func TestSandboxTerminalReclaimBackoff(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			m := &retryBindingManager{webTestManager: &webTestManager{running: true}, replacement: replacement}
			w := &webWorkspaceTools{mgr: m, sid: t.Name()}
			live := lockWebSession(w.sid)
			live.owned, live.binding = true, "original"
			err := w.reclaim(ctx, live)
			live.release(w.sid)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			for i, seconds := range []int{2, 4, 8, 16, 30, 30} {
				time.Sleep(time.Duration(seconds)*time.Second - time.Millisecond)
				synctest.Wait()
				require.Equal(t, i+1, m.attempts)
				time.Sleep(time.Millisecond)
				synctest.Wait()
				require.Equal(t, i+2, m.attempts)
			}
			require.Equal(t, replacement, m.running)
			require.False(t, live.owned)
			require.Zero(t, live.reclaimDelay)
			webSessions.Lock()
			_, retained := webSessions.byID[w.sid]
			webSessions.Unlock()
			require.False(t, retained)
		})
	}
}

func TestSandboxTerminalLookupPinnedAcrossKnowledgeQA(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	m.running = true
	m.files["/workspace/"+webScopeFile] = workspaceScopeDigest(w.ws.scope)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	m.files["/workspace/note.md"] = "terminal"
	require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("agent_config", `{"agent_enabled":false}`).Error)
	require.NotNil(t, term.Reauthorize)
	require.NoError(t, term.Reauthorize(ctx))
	require.NoError(t, term.Session.Close())
	require.NoError(t, term.OnClose(ctx))
	require.Zero(t, m.stops)
	call := withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: "agent", Pin: SandboxPin{TenantID: 7, ConfigID: "cfg"}})
	data, err := w.ReadSessionFile(call, webSID, "/workspace/note.md")
	require.NoError(t, err)
	require.Equal(t, "terminal", string(data))
}

type failedRecoveryRegistry struct {
	interfaces.ActivityRegistry
	fail     atomic.Bool
	renewals atomic.Int32
}

func (r *failedRecoveryRegistry) Add(ctx context.Context, ref interfaces.SessionRef, a interfaces.BackgroundActivity, ttl time.Duration, capPerKind int) error {
	if a.Kind == interfaces.ActivityKindSandboxTerminalRecovery && r.fail.Load() {
		return context.DeadlineExceeded
	}
	return r.ActivityRegistry.Add(ctx, ref, a, ttl, capPerKind)
}

func (r *failedRecoveryRegistry) Renew(ctx context.Context, ref interfaces.SessionRef, id string, ttl time.Duration) (bool, error) {
	if strings.HasPrefix(id, "close_") || strings.HasPrefix(id, "sync_") {
		r.renewals.Add(1)
	}
	return r.ActivityRegistry.Renew(ctx, ref, id, ttl)
}

func TestSandboxTerminalRetainsSyncUntilRecoveryRegistered(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	reg := &failedRecoveryRegistry{ActivityRegistry: background.NewMemoryActivityRegistry(nil)}
	reg.fail.Store(true)
	w.activity, w.recoveryRenewEvery = reg, 15*time.Millisecond
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{})
	term, err := svc.workspaceTerminal(ctx, w, sandbox.RemoteTerminalOptions{AllowResume: true})
	require.NoError(t, err)
	m.files["/workspace/oversize"] = "draft"
	require.NoError(t, term.Session.Close())
	err = term.OnClose(ctx)
	require.ErrorIs(t, err, sandbox.ErrIMProjectCapacity)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	items, err := reg.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, interfaces.ActivityKindSandboxWorkspaceSync, items[0].Kind)
	require.Eventually(t, func() bool { return reg.renewals.Load() >= 2 }, time.Second, 5*time.Millisecond)
	_, err = w.registerPresence(ctx, interfaces.ActivityKindSandboxWorkspaceSync, "peer_", 1)
	require.ErrorIs(t, err, interfaces.ErrActivityLimit)
	reg.fail.Store(false)
	require.Eventually(t, func() bool {
		leases, e := reg.List(ctx, w.sessionRef())
		return e == nil && len(leases) == 1 && leases[0].Kind == interfaces.ActivityKindSandboxTerminalRecovery
	}, 2*time.Second, 5*time.Millisecond)
	require.Zero(t, m.stops)
	require.Equal(t, "draft", m.files["/workspace/oversize"])
}

func TestSandboxTerminalPostProvisionLookupFailure(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		probe               error
		stops               int
	}{
		{"fresh", "", "created", sandbox.ErrNoLiveSessionSandbox, 1},
		{"replacement", "old", "created", sandbox.ErrSandboxStopped, 1},
		{"resumed", "same", "same", sandbox.ErrSandboxPaused, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, m, _ := webToolsFixture(t)
			m.probeErr = tc.probe
			manager := &checkedResumeManager{resumedTerminalManager: &resumedTerminalManager{m, tc.before, tc.after}, failAt: 2}
			svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
			term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.Nil(t, term)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Equal(t, 1, manager.resumes)
			l := lockWebSession(webSID)
			owned, retry := l.owned, l.retry
			l.release(webSID)
			require.True(t, retry)
			if tc.name == "fresh" {
				require.True(t, owned)
			}
			require.Eventually(t, func() bool {
				webSessions.Lock()
				defer webSessions.Unlock()
				return webSessions.byID[webSID] == nil
			}, 5*time.Second, 20*time.Millisecond)
			require.Greater(t, manager.checks, 2)
			require.Equal(t, tc.stops, m.stops)
			require.Equal(t, tc.stops == 0, m.running)
		})
	}
}

func TestSandboxTerminalUnconfirmedCloseRetainsRecovery(t *testing.T) {
	for _, mode := range []string{"partial", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, w.activity)
			term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			if mode == "partial" {
				m.files["/workspace/unfinished.md"] = "partial"
			}
			require.NoError(t, term.Session.Close())
			require.ErrorIs(t, term.OnClose(WithTerminalCloseError(ctx, context.DeadlineExceeded)), context.DeadlineExceeded)
			require.ErrorIs(t, term.OnClose(ctx), context.DeadlineExceeded)
			require.Zero(t, m.stops)
			head, err := w.ws.manifest(ctx, w.ws.scope, "")
			require.NoError(t, err)
			require.Nil(t, head)
			items, err := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
			l := lockWebSession(webSID)
			defer l.release(webSID)
			require.True(t, l.unsaved)
			require.True(t, l.owned)
		})
	}
}

type failedPreJoinManager struct{ *resumedTerminalManager }

func (m *failedPreJoinManager) RequireRunningSessionSandbox(ctx context.Context, sid string) error {
	if m.running {
		return context.DeadlineExceeded
	}
	return m.webTestManager.RequireRunningSessionSandbox(ctx, sid)
}

func TestSandboxTerminalPreJoinFailureReclaimsProvision(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	manager := &failedPreJoinManager{&resumedTerminalManager{m, "", "created"}}
	svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	m.destroyErr = context.DeadlineExceeded
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.Nil(t, term)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	l := lockWebSession(webSID)
	owned, binding, retry := l.owned, l.binding, l.retry
	m.destroyErr = nil
	l.release(webSID)
	require.True(t, owned)
	require.True(t, retry)
	require.Equal(t, "created", binding)
	require.Eventually(t, func() bool {
		webSessions.Lock()
		defer webSessions.Unlock()
		return webSessions.byID[webSID] == nil
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, 1, m.stops)
	require.False(t, m.running)
}

func TestSandboxTerminalPeerShellBaseline(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	reg := background.NewMemoryActivityRegistry(nil)
	w.activity = reg
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, reg)
	const file = "/workspace/shared.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("first")))
	// Replica A holds only its own local live session. B uses the regular execution path.
	owner := &webLiveSession{}
	pty, joined, err := svc.joinTerminal(ctx, w, owner, true)
	require.NoError(t, err)
	require.True(t, joined)
	defer func() { require.NoError(t, pty.release(ctx)) }()
	before := owner.base.RevisionID
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("direct")))
	checkTitle := func(rev string) {
		items, e := reg.List(ctx, w.sessionRef())
		require.NoError(t, e)
		for _, item := range items {
			if item.ID == pty.id {
				require.Equal(t, "base:"+rev, item.Title)
				return
			}
		}
		t.Fatal("peer terminal missing")
	}
	checkTitle(before)
	m.files["/workspace/terminal.md"] = "unsaved"
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	m.duringExec = func() {
		checkTitle(head.RevisionID)
		require.Equal(t, "direct", m.files[file])
		require.Equal(t, "unsaved", m.files["/workspace/terminal.md"])
		m.files["/workspace/shell.md"] = "written"
	}
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.NoError(t, err)
	head, err = w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	checkTitle(head.RevisionID)
	m.files["/workspace/last.md"] = "late"
	require.NoError(t, w.finishLocked(ctx, owner, nil, pty))
	for name, want := range map[string]string{"last": "late", "shell": "written", "terminal": "unsaved", "shared": "direct"} {
		data, e := w.ReadSessionFile(ctx, webSID, "/workspace/"+name+".md")
		require.NoError(t, e)
		require.Equal(t, want, string(data))
	}
	require.Zero(t, m.stops)
}

func TestSandboxTerminalRepairRecoveryMarker(t *testing.T) {
	for _, mode := range []string{"local-missing", "local-corrupt", "peer-missing", "peer-corrupt"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			manager := &resumedTerminalManager{m, "original", "original"}
			reg := background.NewMemoryActivityRegistry(nil)
			svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, reg)
			w.activity, w.mgr = reg, manager
			m.running = true
			const marker = "/workspace/" + webScopeFile
			const file = "/workspace/recover.md"
			var closeTerm func() error
			if strings.HasPrefix(mode, "peer") {
				remote := &webLiveSession{binding: "original"}
				lease, joined, err := svc.joinTerminal(ctx, w, remote, true)
				require.NoError(t, err)
				require.True(t, joined)
				closeTerm = func() error { return w.finishLocked(ctx, remote, nil, lease) }
				defer func() { require.NoError(t, w.clearRecovery(ctx, remote)) }()
			} else {
				term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
				require.NoError(t, err)
				closeTerm = func() error { require.NoError(t, term.Session.Close()); return term.OnClose(ctx) }
			}
			m.files[file] = "unfinished"
			delete(m.files, marker)
			expected := sandbox.AtomicCreateOnly
			if strings.HasSuffix(mode, "corrupt") {
				m.files[marker] = "broken"
				expected = digestOf("broken")
			}
			require.ErrorIs(t, closeTerm(), ErrWorkspaceConflict)
			items, err := reg.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, "scope:"+workspaceScopeDigest(w.ws.scope), items[0].Title)
			require.Equal(t, "unsaved_original", items[0].ID)
			var observed string
			m.beforeWrite = func(file, digest string) {
				if file == marker {
					observed = digest
				}
			}
			retry, err := svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			require.True(t, retry.PendingRecovery)
			require.Equal(t, expected, observed)
			require.Equal(t, workspaceScopeDigest(w.ws.scope), m.files[marker])
			require.Equal(t, "unfinished", m.files[file])
			m.files[file] = "fixed"
			require.NoError(t, retry.Session.Close())
			require.NoError(t, retry.OnClose(ctx))
			got, err := w.ReadSessionFile(ctx, webSID, file)
			require.NoError(t, err)
			require.Equal(t, "fixed", string(got))
			items, err = reg.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Empty(t, items)
		})
	}
}

func TestSandboxTerminalRecoveryScopeGuard(t *testing.T) {
	for _, mode := range []string{"unknown", "replaced", "foreign-scope", "foreign-marker", "marker-race", "missing-title"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			manager := &resumedTerminalManager{m, "original", "original"}
			m.running = true
			reg := background.NewMemoryActivityRegistry(nil)
			svc := NewSandboxTerminalService(s.sandboxPinner, terminalPrepResolver{manager}, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, reg)
			item := interfaces.BackgroundActivity{ID: "unsaved_original", Kind: interfaces.ActivityKindSandboxTerminalRecovery, Title: recoveryScopeTitle(w.ws.scope)}
			const marker = "/workspace/" + webScopeFile
			switch mode {
			case "unknown":
				item.ID = "unsaved_web"
			case "replaced":
				manager.binding = "replacement"
			case "foreign-scope":
				item.Title = "scope:" + digestOf("other")
			case "missing-title":
				item.Title = ""
			case "foreign-marker":
				m.files[marker] = digestOf("other")
			case "marker-race":
				m.beforeWrite = func(_, _ string) { m.files[marker] = digestOf("other") }
			}
			require.NoError(t, reg.Add(ctx, w.sessionRef(), item, time.Minute, 0))
			_, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.ErrorIs(t, err, ErrWorkspaceConflict)
			require.Zero(t, m.markers+m.stops+m.starts)
			if mode == "foreign-marker" || mode == "marker-race" {
				require.Equal(t, digestOf("other"), m.files[marker])
			} else {
				require.NotContains(t, m.files, marker)
			}
			items, err := reg.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, item.ID, items[0].ID)
		})
	}
}
