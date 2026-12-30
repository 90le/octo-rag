// Package service opens existing session terminals on lookup and provisions
// a pinned sandbox only on explicit terminal requests.
package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types/interfaces"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// ErrTerminalSaveDeferred means another live holder is responsible for saving.
var ErrTerminalSaveDeferred = errors.New("terminal workspace save deferred to another holder")

// IsTerminalSaveDeferredError recognizes only a clean handoff. A joined
// error can also carry a failed lease release and must reach the client.
func IsTerminalSaveDeferredError(err error) bool {
	return err == ErrTerminalSaveDeferred
}

// TerminalReclaimError reports a cleanup failure after a successful save.
type TerminalReclaimError struct{ Err error }

func (e *TerminalReclaimError) Error() string { return "terminal reclaim: " + e.Err.Error() }
func (e *TerminalReclaimError) Unwrap() error { return e.Err }

// IsTerminalReclaimOnlyError reports whether only cleanup failed after saving.
// A joined error could also include a failed save or lost lease.
func IsTerminalReclaimOnlyError(err error) bool {
	var reclaim *TerminalReclaimError
	return errors.As(err, &reclaim) && err == reclaim
}

type terminalCloseErrorKey struct{}

// WithTerminalCloseError carries an unconfirmed PTY shutdown into OnClose.
func WithTerminalCloseError(ctx context.Context, err error) context.Context {
	if err == nil {
		return ctx
	}
	return context.WithValue(ctx, terminalCloseErrorKey{}, err)
}

// TerminalCloseError returns the provider's shutdown error, if any.
func TerminalCloseError(ctx context.Context) error {
	err, _ := ctx.Value(terminalCloseErrorKey{}).(error)
	return err
}

// SessionTerminal bundles an opened PTY with the backend that serves it, so
// the WebSocket layer can include the backend in its ready frame.
type SessionTerminal struct {
	Session sandbox.RemoteTerminalSession
	Backend string
	// PendingRecovery means the PTY opened on retained, unsaved files.
	PendingRecovery bool
	// IdleDisconnect is how long the bridge should wait without PTY
	// activity before closing the socket. Always a positive duration.
	IdleDisconnect time.Duration
	// OnClose runs after the provider PTY closes. Reauthorize refreshes
	// the ticket in addition to manifest admission on the closing request.
	OnClose     func(context.Context) error
	Reauthorize func(context.Context) error
}

// SandboxTerminalService opens interactive terminals on session sandboxes.
type SandboxTerminalService struct {
	pinner   *SessionSandboxPinner
	resolver sandbox.TenantSandboxResolver
	fallback sandbox.Manager
	policy   WorkspaceSandboxPolicy
	// desktop is Lite: remote pins and configs are never resolved there.
	desktop    bool
	workspace  webWorkspaceDeps
	renewEvery time.Duration
}

// NewSandboxTerminalService wires the terminal service. All dependencies
// are optional individually; with no pinner the service reports "no live
// sandbox" for every session.
func NewSandboxTerminalService(
	pinner *SessionSandboxPinner,
	resolver sandbox.TenantSandboxResolver,
	fallback sandbox.Manager,
	policy WorkspaceSandboxPolicy,
	host HostSandboxManager,
) *SandboxTerminalService {
	return &SandboxTerminalService{
		pinner:   pinner,
		resolver: resolver,
		fallback: fallback,
		policy:   policy,
		desktop:  host.Desktop,
	}
}

// WithWorkspace enables the same storage and authorization as Web chat.
func (s *SandboxTerminalService) WithWorkspace(files interfaces.FileService, resolver interfaces.StorageBackendResolver, shares access.SharedAgentFileLookup, registry ...interfaces.ActivityRegistry) *SandboxTerminalService {
	if s.pinner != nil {
		s.workspace = webWorkspaceDeps{db: s.pinner.db, files: files, resolver: resolver, shares: shares}
		if len(registry) > 0 {
			s.workspace.activity = registry[0]
		}
	}
	return s
}

// OpenSessionTerminal attaches to the session's currently bound sandbox
// without ever creating or resuming one. This is the path a panel open and
// an automatic reconnect take: a running sandbox is attached, a bound
// sandbox that is not confirmed running reports ErrSandboxPaused, and a
// missing one reports ErrNoLiveSessionSandbox. Opening a panel must not
// conjure or wake a microVM.
//
// The WebSocket handler turns those errors into SANDBOX_PAUSED /
// SANDBOX_NOT_BOUND frames the UI answers with an explicit button. That
// confirmed click is what calls EnsureSessionTerminal.
//
// Error contract (the WebSocket handler maps these onto protocol error
// frames):
//   - sandbox.ErrNoLiveSessionSandbox — the session has no bound sandbox.
//   - sandbox.ErrSandboxPaused — the bound sandbox is paused; resume needs
//     an explicit click (EnsureSessionTerminal with AllowResume).
//   - ErrTerminalUnsupported — the resolved backend cannot stream PTYs
//     (Docker, disabled manager).
//   - any other error — resolution or provider failure.
func (s *SandboxTerminalService) OpenSessionTerminal(
	ctx context.Context,
	sessionID string,
	opts sandbox.RemoteTerminalOptions,
) (*SessionTerminal, error) {
	opts.AllowResume = false
	mgr, _, err := s.resolveSessionManager(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if web := s.workspace.tools(ctx, sessionID, mgr); web != nil {
		return s.workspaceTerminal(ctx, web, opts)
	}
	return s.openOnManager(ctx, mgr, sessionID, opts)
}

// resolveSessionManager mirrors ArtifactCollector.sessionSource: pin first,
// never the agent's current choice.
func (s *SandboxTerminalService) resolveSessionManager(
	ctx context.Context,
	sessionID string,
) (sandbox.Manager, SandboxPin, error) {
	allowed, err := s.pinner.webSandboxAllowed(ctx, sessionID)
	if err != nil {
		return nil, SandboxPin{}, err
	}
	if !allowed {
		// ErrNoLiveSessionSandbox would invite the create/resume branch.
		return nil, SandboxPin{}, ErrTerminalAuthDenied
	}
	if s.pinner == nil || s.desktop {
		return nil, SandboxPin{}, sandbox.ErrNoLiveSessionSandbox
	}
	pin, err := s.pinner.Read(ctx, sessionID)
	if err != nil {
		return nil, SandboxPin{}, err
	}
	if pin.IsZero() {
		return nil, SandboxPin{}, sandbox.ErrNoLiveSessionSandbox
	}
	// The workspace comes from the pin, not from the request: a shared agent's
	// sandbox lives on its owner's config, and this call runs from a panel
	// open, where the request tenant is the session owner.
	sessionTenantID, _ := types.TenantIDFromContext(ctx)
	mgr, err := resolveTenantSandboxForConfig(
		ctx, s.resolver, s.fallback, pin.TenantOr(sessionTenantID), pin.ConfigID, s.policy,
	)
	if err != nil {
		return nil, pin, err
	}
	if mgr == nil {
		return nil, pin, sandbox.ErrNoLiveSessionSandbox
	}
	return mgr, pin, nil
}

// EnsureSessionTerminal opens a PTY on the session's sandbox, provisioning
// one when the session has none and the caller supplies a sandbox config ID.
//
// Only call this for a confirmed user action. It creates and bills real
// infrastructure, so the lookup-only OpenSessionTerminal is what a page load
// or a background reconnect must use.
//
// Provisioning reuses the exact chat-flow path — the resolved agent's sandbox
// config, the workspace kill switch, and the pin claim in
// resolveSandboxForExecution — so a terminal-created sandbox is
// indistinguishable from one created by a conversation turn. The WebSocket
// handler must resolve the agent the same way a chat turn does (own agent
// or shared agent from another workspace) and pass that agent's config AND
// the workspace that owns it here: a shared agent's config does not exist in
// the caller's own workspace.
// A no-op shell command drives the lazy creation, which also seeds the
// workspace layout.
//
// With a zero provision pin the call stays lookup-only and reports
// sandbox.ErrNoLiveSessionSandbox, which the WebSocket handler maps onto
// the SANDBOX_NOT_BOUND guidance frame.
func (s *SandboxTerminalService) EnsureSessionTerminal(
	ctx context.Context,
	sessionID string,
	provision SandboxPin,
	opts sandbox.RemoteTerminalOptions, resolvedAgent ...string,
) (*SessionTerminal, error) {
	mgr, existingPin, err := s.resolveSessionManager(ctx, sessionID)
	pin := provision
	if err == nil {
		pin = existingPin
	}
	if len(resolvedAgent) > 0 && resolvedAgent[0] != "" && !pin.IsZero() {
		pin.TenantID = pin.TenantOr(webOwner(ctx))
		ctx = withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: sessionID, AgentID: resolvedAgent[0], Pin: pin})
	}
	opts.AllowResume = true
	if err == nil {
		if web := s.workspace.tools(ctx, sessionID, mgr); web != nil {
			return s.workspaceTerminal(ctx, web, opts)
		}
		terminal, terr := s.openOnManager(ctx, mgr, sessionID, opts)
		if terr == nil {
			return terminal, nil
		}
		// The pin names the config but the sandbox itself is gone
		// (reclaimed out of band). Resume of a paused instance already
		// happened above via AllowResume. Rebuild only when there is
		// nothing left to connect to.
		if errors.Is(terr, sandbox.ErrNoLiveSessionSandbox) {
			if perr := s.provisionOnManager(ctx, mgr, sessionID); perr == nil {
				if terminal, retryErr := s.openOnManager(ctx, mgr, sessionID, opts); retryErr == nil {
					return terminal, nil
				} else {
					terr = retryErr
				}
			}
		}
		return nil, terr
	}
	if !errors.Is(err, sandbox.ErrNoLiveSessionSandbox) || provision.IsZero() {
		return nil, err
	}

	// provision.TenantID owns provision.ConfigID; for a shared agent that is
	// the lending workspace, which the WebSocket handler resolved alongside the
	// config. Falling back to the request tenant keeps own-agent callers (and
	// any caller that has no agent context) on their own workspace.
	sessionTenantID, _ := types.TenantIDFromContext(ctx)
	mgr, _, err = resolveSandboxForExecution(
		ctx, s.resolver, s.fallback, s.pinner,
		provision.TenantOr(sessionTenantID), sessionID, provision.ConfigID, s.policy,
		withLiteDesktop(s.desktop),
	)
	if err != nil {
		return nil, err
	}
	if mgr == nil || mgr.GetType() == sandbox.SandboxTypeDisabled {
		return nil, sandbox.ErrNoLiveSessionSandbox
	}

	if web := s.workspace.tools(ctx, sessionID, mgr); web != nil {
		return s.workspaceTerminal(ctx, web, opts)
	}
	// Drive the lazy session-sandbox creation with a no-op command. This
	// provisions the sandbox AND pins it, exactly like the first agent turn
	// would.
	if err := s.provisionOnManager(ctx, mgr, sessionID); err != nil {
		return nil, err
	}

	return s.openOnManager(ctx, mgr, sessionID, opts)
}

// provisionOnManager drives the manager's lazy session-sandbox creation with
// a no-op shell command. The command both provisions the sandbox and seeds the
// workspace layout, matching what the first agent turn does.
func (s *SandboxTerminalService) provisionOnManager(
	ctx context.Context,
	mgr sandbox.Manager,
	sessionID string,
) error {
	executor, ok := mgr.(sandbox.SessionShellExecutor)
	if !ok {
		// No shell executor means the backend cannot provision (Docker as a
		// session backend, disabled manager): report "no live sandbox"
		// rather than a confusing provisioning failure.
		return sandbox.ErrNoLiveSessionSandbox
	}
	if _, err := executor.ExecShellCommand(ctx, sessionID, "true", "", 60*time.Second, nil); err != nil {
		logger.Warnf(ctx, "[sandbox-terminal] provision sandbox for session %s failed: %v", sessionID, err)
		return err
	}
	return nil
}

// openOnManager opens a terminal on an already-resolved manager.
func (s *SandboxTerminalService) openOnManager(
	ctx context.Context,
	mgr sandbox.Manager,
	sessionID string,
	opts sandbox.RemoteTerminalOptions,
) (*SessionTerminal, error) {
	terminal, ok := terminalManagerFromManager(mgr)
	if !ok {
		logger.Warnf(ctx,
			"[sandbox-terminal] backend %s does not support terminals (session %s)",
			mgr.GetType(), sessionID)
		return nil, ErrTerminalUnsupported
	}
	session, err := terminal.OpenSessionTerminal(ctx, sessionID, opts)
	if err != nil {
		return nil, err
	}
	return &SessionTerminal{
		Session:        session,
		Backend:        string(mgr.GetType()),
		IdleDisconnect: terminalIdleDisconnectFromManager(mgr),
	}, nil
}

func terminalIdleDisconnectFromManager(mgr sandbox.Manager) time.Duration {
	type idleSource interface {
		TerminalIdleDisconnect() time.Duration
	}
	if src, ok := mgr.(idleSource); ok {
		return src.TerminalIdleDisconnect()
	}
	return sandbox.DefaultTerminalIdleDisconnect
}

// terminalManagerFromManager narrows a manager to its terminal capability.
func terminalManagerFromManager(mgr sandbox.Manager) (sandbox.SessionTerminalManager, bool) {
	provider, ok := mgr.(sandbox.SessionTerminalProvider)
	if !ok {
		return nil, false
	}
	terminal := provider.SessionTerminalManager()
	if terminal == nil {
		return nil, false
	}
	return terminal, true
}

// ErrTerminalUnsupported reports that the session's sandbox backend cannot
// serve interactive terminals. Same sentinel as sandbox.ErrTerminalUnsupported
// so errors.Is matches either name.
var ErrTerminalUnsupported = sandbox.ErrTerminalUnsupported

type webBinding interface {
	BoundSandboxID(context.Context, string) (string, bool)
}

func boundSandboxIDChecked(ctx context.Context, mgr any, sid string) (string, bool, error) {
	if checked, ok := mgr.(checkedBoundSandbox); ok {
		return checked.BoundSandboxIDChecked(ctx, sid)
	}
	if legacy, ok := mgr.(webBinding); ok {
		id, found := legacy.BoundSandboxID(ctx, sid)
		return id, found, nil
	}
	return "", false, nil
}

func terminalHasActiveTurn(ctx context.Context, mgr any, sid string) (bool, error) {
	if checker, ok := mgr.(interface {
		HasActiveTurn(context.Context, string) (bool, error)
	}); ok {
		return checker.HasActiveTurn(ctx, sid)
	}
	return false, nil
}

// Do not silently turn a recovery reconnect into adoption of a different
// running container. A stopped sandbox still follows the explicit resume path.
func (w *webWorkspaceTools) checkTerminalRecovery(ctx context.Context, l *webLiveSession) (bool, error) {
	if l.scope != w.ws.scope {
		return false, ErrWorkspaceConflict
	}
	if l.binding != "" && w.requireRunning(ctx) == nil {
		id, found, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
		if err != nil || !found || id != l.binding {
			return false, errors.Join(ErrWorkspaceConflict, err)
		}
		return false, nil
	}
	return w.clearLostUnsaved(ctx, l), nil
}

func (s *SandboxTerminalService) workspaceTerminal(ctx context.Context, w *webWorkspaceTools, opts sandbox.RemoteTerminalOptions) (opened *SessionTerminal, openErr error) {
	l := lockWebSession(w.sid)
	defer l.release(w.sid)
	if w.ws == nil {
		return nil, ErrTerminalAuthDenied
	}
	var err error
	ctx, err = w.caller(ctx, w.sid)
	if err != nil {
		return nil, ErrTerminalAuthDenied
	}
	if _, ok := terminalManagerFromManager(w.mgr); !ok {
		return nil, ErrTerminalUnsupported
	}
	if err := l.reconcileRemoteRecovery(ctx, w.activity, w.sessionRef()); err != nil {
		return nil, err
	}
	if err := w.resolvePendingProvision(ctx, l); err != nil {
		return nil, err
	}
	if l.recoveryFallback != nil {
		// Do not wait on our own close lease while holding the retry lock.
		return nil, ErrWorkspaceConflict
	}
	adoptedRemote := false
	defer func() {
		if adoptedRemote {
			l.forgetRecovery(ctx)
			l.scope, l.binding = WorkspaceScope{}, ""
		}
	}()
	// A different replica may already have a PTY on this tree. Attach to
	// its live bytes without rehydrating over uncommitted edits.
	if l.active == 0 && l.unsaved {
		if _, err := w.checkTerminalRecovery(ctx, l); err != nil {
			return nil, err
		}
	}
	activeTurn, err := terminalHasActiveTurn(ctx, w.mgr, w.sid)
	if err != nil {
		return nil, err
	}
	hydrate := opts.AllowResume && !activeTurn && !l.unsaved
	if l.active == 0 && w.activity != nil {
		items, lookupErr := w.activity.List(ctx, w.sessionRef())
		if lookupErr != nil {
			return nil, lookupErr
		}
		for _, item := range items {
			if item.Kind == interfaces.ActivityKindSandboxTerminalRecovery && !l.unsaved && !l.tainted {
				if err := w.adoptRecovery(l, item); err != nil {
					return nil, err
				}
				adoptedRemote = true
				cleared, err := w.checkTerminalRecovery(ctx, l)
				if err != nil {
					return nil, err
				}
				if cleared {
					adoptedRemote = false
					continue
				}
			}
			hydrate = false
		}
	}
	// Cover all failed opens, including binding and scope probes before
	// join. An unresolved provision already owns a checked retry.
	defer func() {
		if openErr != nil && l.active == 0 && l.owned && !l.unsaved && l.pendingProvision == nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			openErr = errors.Join(openErr, w.reclaim(cleanup, l))
		}
	}()
	if l.active == 0 {
		var running error
		if check, ok := w.mgr.(interface {
			RequireRunningSessionSandbox(context.Context, string) error
		}); ok {
			running = check.RequireRunningSessionSandbox(ctx, w.sid)
		} else if opts.AllowResume {
			running = sandbox.ErrNoLiveSessionSandbox
		}
		if running != nil {
			if !opts.AllowResume || (!hydrate && errors.Is(running, sandbox.ErrNoLiveSessionSandbox)) {
				return nil, running
			}
			if !errors.Is(running, sandbox.ErrNoLiveSessionSandbox) && !errors.Is(running, sandbox.ErrSandboxPaused) {
				return nil, running
			}
			beforeID, beforeFound, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
			if err != nil {
				return nil, err
			}
			if err := s.provisionOnManager(ctx, w.mgr, w.sid); err != nil {
				return nil, err
			}
			// A fresh provision is ours immediately. A resume may instead
			// have reused a chat-owned sandbox. Preserve the pre-provision
			// observation until a checked read can distinguish the two.
			l.owned = l.owned || errors.Is(running, sandbox.ErrNoLiveSessionSandbox)
			afterID, afterFound, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
			if err != nil {
				l.pendingProvision = &terminalProvision{beforeID: beforeID, beforeFound: beforeFound}
				w.retryReclaim(ctx, l)
				return nil, err
			}
			replaced := afterFound && afterID != "" && (!beforeFound || afterID != beforeID)
			if replaced && (l.unsaved || l.tainted || l.recoveryID != "") {
				// Retain the old binding until cleanup and all admission
				// probes succeed. TurnState also counts the recovery lease.
				if err := l.clearRecovery(ctx, w.activity, w.sessionRef()); err != nil {
					return nil, err
				}
				activeTurn, err = terminalHasActiveTurn(ctx, w.mgr, w.sid)
				if err != nil {
					return nil, err
				}
				hydrate = opts.AllowResume && !activeTurn
				if hydrate && w.activity != nil {
					items, err := w.activity.List(ctx, w.sessionRef())
					if err != nil {
						return nil, err
					}
					hydrate = len(items) == 0
				}
				l.unsaved, l.tainted = false, false
				l.base, l.lookup, l.unresolved, l.staleAliases = nil, nil, nil, nil
			}
			if afterFound {
				l.binding = afterID
			}
			l.owned = l.owned || replaced
		}
	}
	if l.binding == "" && !l.unsaved {
		id, found, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
		if err != nil {
			return nil, err
		}
		if found {
			l.binding = id
		}
	}
	if hydrate {
		recycled, err := w.recycleBeforeLease(ctx, l)
		if err != nil {
			return nil, err
		}
		if recycled && opts.AllowResume {
			l.owned = true
		}
	}
	lease, joined, err := s.joinTerminal(ctx, w, l, hydrate)
	prepCtx, stopPrep := lease.guard(ctx)
	// The provider also uses the dial context for the live stream. Transfer
	// its cancellation to closeOnce only after the full handoff succeeds.
	handedOff := false
	defer func() {
		if !handedOff {
			stopPrep()
		}
	}()
	var term *SessionTerminal
	boundTurn := w.turn
	if err == nil && (boundTurn.AgentID == "" || boundTurn.Pin.IsZero()) {
		// A lookup-only reconnect resolves its agent from the session once.
		// Later Q&A choices must not change this PTY's workspace identity.
		boundTurn.SessionID, boundTurn.AgentID = w.sid, w.ws.scope.AgentID
		boundTurn.Pin, err = NewSessionSandboxPinner(w.ws.store.db).Read(prepCtx, w.sid)
		if err == nil && boundTurn.Pin.IsZero() {
			err = ErrTerminalAuthDenied
		}
		boundTurn.Pin.TenantID = boundTurn.Pin.TenantOr(w.ws.scope.TenantID)
	}
	if err == nil {
		if l.binding == "" {
			l.binding, _, err = boundSandboxIDChecked(prepCtx, w.mgr, w.sid)
		}
		if err == nil {
			err = w.verifyScope(prepCtx)
		}
		if err == nil {
			term, err = s.openOnManager(prepCtx, w.mgr, w.sid, opts)
		}
		if err == nil && opts.AllowResume && w.turn.AgentID != "" {
			err = w.rememberTerminalAgent(prepCtx)
		}
	}
	if lease != nil && lease.lost.Load() {
		err = ErrWorkspaceConflict
	}
	if err != nil {
		if term != nil {
			_ = term.Session.Close()
		}
		if joined {
			l.active--
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return nil, errors.Join(err, lease.release(cleanup))
	}
	var stopClose func() bool
	if lease != nil {
		if l.terminals == nil {
			l.terminals = make(map[*terminalPresence]struct{})
		}
		l.terminals[lease] = struct{}{}
		stopClose = context.AfterFunc(lease.loss, func() { _ = term.Session.Close() })
	}
	// The access policy and sync-back both re-read live grants under the
	// original identity, even when the caller only supplies a ticket context.
	ctx = withWebWorkspaceTurn(ctx, boundTurn)
	previous := term.Reauthorize
	term.Reauthorize = func(call context.Context) error {
		if previous != nil {
			if err := previous(call); err != nil {
				return err
			}
		}
		call = withWebWorkspaceTurn(WithSessionWorkspaceShares(types.WithSessionID(webOwnerContext(call), w.sid), w.shares), boundTurn)
		actor, err := sessionWorkspaceAccess(call).actor(call, w.ws.store.db.WithContext(call), w.ws.scope.ProjectID)
		if errors.Is(err, errWorkspaceActorDenied) || (err == nil && actor.scope != w.ws.scope) {
			return ErrTerminalAuthDenied
		}
		return err
	}
	term.PendingRecovery = l.unsaved
	handedOff = true
	adoptedRemote = false
	var closeOnce sync.Once
	var closeResult error
	term.OnClose = func(closeCtx context.Context) error {
		closeOnce.Do(func() {
			if stopClose != nil {
				stopClose()
			}
			stopPrep()
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			closeErr := TerminalCloseError(closeCtx)
			call = WithTerminalCloseError(call, closeErr)
			denied := errors.Join(term.Reauthorize(call), closeErr)
			closeResult = w.finishTerminal(call, denied, lease)
		})
		return closeResult
	}
	return term, nil
}

func terminalBaseTitle(m *WorkspaceManifest) string {
	if m == nil {
		return "base:"
	}
	return "base:" + m.RevisionID
}

func parseTerminalBaseTitle(title string) (string, bool) {
	rev, ok := strings.CutPrefix(title, "base:")
	return rev, ok && (rev == "" || workspaceID(rev))
}

func (l *webLiveSession) hasTerminal(id string) bool {
	for p := range l.terminals {
		if p.id == id {
			return true
		}
	}
	return false
}

// The lease title identifies a revision in this authorized workspace,
// never a digest inferred from a potentially dirty container.
func (w *webWorkspaceTools) loadTerminalBase(ctx context.Context, l *webLiveSession, title string) error {
	rev, ok := parseTerminalBaseTitle(title)
	if !ok {
		return ErrWorkspaceConflict
	}
	if terminalBaseTitle(l.base) == title {
		return nil
	}
	if rev == "" {
		return ErrWorkspaceConflict
	}
	base, err := w.ws.manifest(ctx, w.ws.scope, rev)
	if err != nil || base == nil || base.RevisionID != rev || (l.base != nil && base.Sequence <= l.base.Sequence) {
		return errors.Join(ErrWorkspaceConflict, err)
	}
	l.base = base
	return nil
}

func (w *webWorkspaceTools) reloadTerminalBase(ctx context.Context, l *webLiveSession, pty *terminalPresence) error {
	items, err := w.activity.List(ctx, w.sessionRef())
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Kind == interfaces.ActivityKindSandboxTerminal && item.ID == pty.id {
			if item.Title == "" || l.unsaved || l.lookup != nil {
				return nil
			}
			return w.loadTerminalBase(ctx, l, item.Title)
		}
	}
	return ErrWorkspaceConflict
}

func (w *webWorkspaceTools) refreshTerminalBases(ctx context.Context, l *webLiveSession) error {
	if w.activity == nil || l.lookup != nil || l.unsaved {
		return nil
	}
	for p := range l.terminals {
		if p.lost.Load() {
			return ErrWorkspaceConflict
		}
	}
	items, err := w.activity.List(ctx, w.sessionRef())
	if err != nil {
		return err
	}
	title := terminalBaseTitle(l.base)
	for _, item := range items {
		if item.Kind != interfaces.ActivityKindSandboxTerminal || item.Title == "" || item.Title == title {
			continue
		}
		if _, ok := parseTerminalBaseTitle(item.Title); !ok {
			return ErrWorkspaceConflict
		}
		item.Title = title
		if err := w.activity.Add(ctx, w.sessionRef(), item, terminalLeaseTTL, 0); err != nil {
			return err
		}
	}
	return nil
}

func (p *terminalPresence) publishBase(ctx context.Context, base *WorkspaceManifest) error {
	if p.lost.Load() {
		return ErrWorkspaceConflict
	}
	item := interfaces.BackgroundActivity{ID: p.id, Kind: interfaces.ActivityKindSandboxTerminal, Title: terminalBaseTitle(base), StartedAt: time.Now().UTC()}
	return p.registry.Add(ctx, p.ref, item, p.ttl, 0)
}

// Serialize initial hydration and baseline publication with other opens and
// final closes. A long-running shell permits an immediate lookup-only attach.
func (w *webWorkspaceTools) claimTerminalOpen(ctx context.Context, l *webLiveSession) (*terminalPresence, error) {
	if w.activity == nil {
		return nil, nil
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		p, err := w.registerPresence(wait, interfaces.ActivityKindSandboxWorkspaceSync, "open_", 1)
		if !errors.Is(err, interfaces.ErrActivityLimit) {
			return p, err
		}
		items, err := w.activity.List(wait, w.sessionRef())
		if err != nil {
			return nil, err
		}
		var changing, emptyPeer, syncing bool
		for _, item := range items {
			switch item.Kind {
			case interfaces.ActivityKindSandboxWorkspaceSync:
				syncing = true
				changing = strings.HasPrefix(item.ID, "open_") || strings.HasPrefix(item.ID, "close_")
			case interfaces.ActivityKindSandboxTerminal:
				emptyPeer = emptyPeer || (item.Title == "" && !l.hasTerminal(item.ID))
			}
		}
		if syncing && !changing && !emptyPeer {
			return nil, nil
		}
		select {
		case <-wait.Done():
			return nil, errors.Join(ErrWorkspaceConflict, wait.Err())
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func (s *SandboxTerminalService) joinTerminal(ctx context.Context, w *webWorkspaceTools, l *webLiveSession, hydrate bool) (pty *terminalPresence, joined bool, err error) {
	if w.activity == nil {
		err = w.join(ctx, l, hydrate)
		return nil, err == nil, err
	}
	openSync, err := w.claimTerminalOpen(ctx, l)
	if err != nil {
		return nil, false, err
	}
	start := func(p *terminalPresence) {
		p.renewEvery = s.renewEvery
		go p.maintain(context.WithoutCancel(ctx), nil)
	}
	guard := openSync
	if openSync != nil {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			err = errors.Join(err, openSync.release(cleanup))
			if openSync.lost.Load() {
				err = errors.Join(err, ErrWorkspaceConflict)
			}
		}()
	} else {
		// Reserve the PTY before scanning a tree held by a shell.
		hydrate = false
		pty, err = w.registerTerminal(ctx)
		if err != nil {
			return nil, false, err
		}
		guard = pty
	}
	start(guard)
	call, stop := guard.guard(ctx)
	defer stop()
	items, err := w.activity.List(call, w.sessionRef())
	if err != nil {
		return pty, false, err
	}
	var title string
	for _, item := range items {
		if item.ID == guard.id {
			continue
		}
		hydrate = false
		if item.Kind == interfaces.ActivityKindSandboxTerminalRecovery && (item.ID != l.recoveryID || item.Title != recoveryScopeTitle(w.ws.scope)) {
			return pty, false, ErrWorkspaceConflict
		}
		if item.Kind == interfaces.ActivityKindSandboxTerminal {
			if _, ok := parseTerminalBaseTitle(item.Title); !ok {
				// Only a sibling in this process shares the lookup digests.
				if !l.hasTerminal(item.ID) {
					return pty, false, ErrWorkspaceConflict
				}
			} else if !l.unsaved {
				if title != "" && title != item.Title {
					return pty, false, ErrWorkspaceConflict
				}
				title = item.Title
			}
		}
	}
	if err = w.joinWithTerminalBase(call, l, hydrate, title, openSync != nil); err != nil {
		return pty, false, err
	}
	if l.lookup == nil && !l.unsaved && (openSync != nil || title != "") {
		title = terminalBaseTitle(l.base)
	} else {
		title = ""
	}
	if pty == nil {
		pty, err = w.registerTerminal(call, title)
		if err == nil {
			start(pty)
		}
	} else if title != "" {
		err = pty.publishBase(call, l.base)
	}
	return pty, true, err
}

// Reconnect has no agent argument. Only remember a successfully opened,
// authorized PTY, and retain the other input-bar selections on the row.
func (w *webWorkspaceTools) rememberTerminalAgent(ctx context.Context) error {
	scope := w.ws.scope
	return w.ws.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row types.Session
		q := tx.Model(&types.Session{}).Where("id=? AND tenant_id=? AND user_id=? AND owner_auth_source=?", scope.SessionID, scope.TenantID, scope.Subject, types.AuthSourceWeb)
		if err := q.Session(&gorm.Session{}).Clauses(clause.Locking{Strength: "UPDATE"}).Select("agent_config", "sandbox_config_id", "sandbox_config_tenant_id", "tenant_id").Take(&row).Error; err != nil {
			return err
		}
		if row.SandboxConfigID != w.turn.Pin.ConfigID || row.SandboxConfigOwner() != w.turn.Pin.TenantID {
			return ErrTerminalAuthDenied
		}
		state := row.LastRequestState
		if state == nil {
			state = &types.SessionLastRequestState{}
		}
		if state.AgentEnabled && state.AgentID == scope.AgentID {
			return nil
		}
		state.AgentEnabled, state.AgentID = true, scope.AgentID
		return q.UpdateColumn("agent_config", state).Error
	})
}

const (
	terminalLeaseTTL = 90 * time.Second
	recoveryLeaseTTL = 30 * time.Minute
)

type terminalPresence struct {
	stopOnce      sync.Once
	releaseOnce   sync.Once
	releaseErr    error
	ttl           time.Duration
	checkRecovery func(context.Context)
	renewEvery    time.Duration
	registry      interfaces.ActivityRegistry
	ref           interfaces.SessionRef
	id            string
	stop          chan struct{}
	lost          atomic.Bool
	retained      atomic.Bool
	loss          context.Context
	cancelLoss    context.CancelFunc
}

func (w *webWorkspaceTools) sessionRef() interfaces.SessionRef {
	return interfaces.SessionRef{TenantID: w.ws.scope.TenantID, SessionID: w.sid}
}

func (w *webWorkspaceTools) registerTerminal(ctx context.Context, titles ...string) (*terminalPresence, error) {
	if w.activity == nil {
		return nil, nil
	}
	var title string
	if len(titles) > 0 {
		title = titles[0]
	}
	return w.addPresence(ctx, interfaces.ActivityKindSandboxTerminal, "pty_"+uuid.NewString(), title, terminalLeaseTTL, 0)
}

func (w *webWorkspaceTools) registerPresence(ctx context.Context, kind, prefix string, capPerKind int) (*terminalPresence, error) {
	if w.activity == nil {
		return nil, nil
	}
	return w.addPresence(ctx, kind, prefix+uuid.NewString(), "", terminalLeaseTTL, capPerKind)
}

func (w *webWorkspaceTools) addPresence(ctx context.Context, kind, id, title string, ttl time.Duration, capPerKind int) (*terminalPresence, error) {
	p := &terminalPresence{registry: w.activity, ref: w.sessionRef(), id: id, ttl: ttl, stop: make(chan struct{})}
	item := interfaces.BackgroundActivity{ID: p.id, Kind: kind, Title: title, StartedAt: time.Now().UTC()}
	if err := w.activity.Add(ctx, p.ref, item, ttl, capPerKind); err != nil {
		return nil, err
	}
	p.loss, p.cancelLoss = context.WithCancel(context.Background())
	return p, nil
}

// guard registers each local operation separately. Losing the shared lease
// cancels every running command, while one caller stopping cannot cancel peers.
func (p *terminalPresence) guard(ctx context.Context) (context.Context, func()) {
	if p == nil {
		// A local-only PTY still needs an independent lifetime on close.
		return context.WithCancel(ctx)
	}
	run, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.loss, cancel)
	if p.lost.Load() {
		cancel()
	}
	return run, func() { stop(); cancel() }
}

func (p *terminalPresence) renew(ctx context.Context, onLost func()) bool {
	call, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	found, err := p.registry.Renew(call, p.ref, p.id, p.ttl)
	if err != nil && p.retained.Load() {
		// A transient registry outage must not stop the handoff retry.
		return true
	}
	if p.checkRecovery != nil {
		// A transient registry failure does not resolve a retained tree.
		// Retry on the next tick, but never recreate a remotely removed ID.
		if err != nil {
			logger.Warnf(ctx, "[workspace] recovery renewal failed: %v", err)
			return true
		}
		if found {
			p.checkRecovery(call)
		}
	}
	if err == nil && found {
		return true
	}
	select {
	case <-p.stop:
		return false
	default:
	}
	if p.lost.CompareAndSwap(false, true) {
		p.cancelLoss()
		logger.Warnf(ctx, "[workspace] activity lease lost: %v", err)
		if onLost != nil {
			onLost()
		}
	}
	return false
}

func (p *terminalPresence) maintain(ctx context.Context, onLost func()) {
	interval := p.renewEvery
	if interval <= 0 {
		interval = p.ttl / 3
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-tick.C:
			if !p.renew(ctx, onLost) {
				return
			}
		}
	}
}

func (p *terminalPresence) release(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.releaseOnce.Do(func() {
		p.stopRenewal()
		p.releaseErr = p.registry.Remove(ctx, p.ref, p.id)
	})
	return p.releaseErr
}

func (p *terminalPresence) stopRenewal() { p.stopOnce.Do(func() { close(p.stop) }) }

const (
	reclaimInterval = 2 * time.Second
	maxReclaimDelay = 30 * time.Second
)

func (w *webWorkspaceTools) reclaim(ctx context.Context, l *webLiveSession) error {
	err := w.destroyIdle(ctx, l.binding, "")
	// Legacy binding readers can report absence on a lookup error. Keep
	// quarantine until the original tree is confirmed gone, even on retries.
	if _, bound := w.mgr.(webBinding); bound && err == nil && l.tainted && !w.clearLostUnsaved(ctx, l) {
		err = ErrWorkspaceConflict
	}
	switch {
	case err == nil:
		l.owned, l.tainted, l.staleAliases, l.reclaimDelay = false, false, nil, 0
		return nil
	case errors.Is(err, ErrTerminalUnsupported):
		l.owned, l.reclaimDelay = false, 0
		return err
	case errors.Is(err, sandbox.ErrSessionTurnActive), errors.Is(err, sandbox.ErrSessionWorkActive), errors.Is(err, sandbox.ErrSessionRewindLocked):
		w.retryReclaim(ctx, l)
		return nil
	default:
		if !l.retry {
			l.reclaimDelay = min(maxReclaimDelay, max(reclaimInterval, 2*l.reclaimDelay))
		}
		w.retryReclaim(ctx, l)
		return err
	}
}

// The binding store checks the lease set atomically with the rewind lock.
// The explicit registry check covers other implementations and lookup errors.
func (w *webWorkspaceTools) destroyIdle(ctx context.Context, binding, foreignMarker string) error {
	if w.activity != nil {
		items, err := w.activity.List(ctx, w.sessionRef())
		if err != nil {
			return err
		}
		if len(items) > 0 {
			return sandbox.ErrSessionWorkActive
		}
	}
	destroy, ok := w.mgr.(sandbox.SessionDestroyer)
	if !ok {
		return ErrTerminalUnsupported
	}
	if locker, ok := w.mgr.(interface {
		TryLockRewind(context.Context, string) (func(), error)
	}); ok {
		unlock, err := locker.TryLockRewind(ctx, w.sid)
		if err != nil {
			return err
		}
		defer unlock()
	}
	active, err := terminalHasActiveTurn(ctx, w.mgr, w.sid)
	if err != nil {
		return err
	}
	if active {
		return sandbox.ErrSessionTurnActive
	}
	_, checked := w.mgr.(checkedBoundSandbox)
	if _, legacy := w.mgr.(webBinding); checked || legacy {
		id, found, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
		if err != nil {
			return err
		}
		if !found || (binding != "" && id != binding) {
			return nil
		}
	}
	// Recheck under the exclusive lock. A replacement or an untagged
	// tree must survive even if the earlier probe saw a foreign marker.
	if foreignMarker != "" {
		current, err := w.readScope(ctx)
		if err != nil || current != foreignMarker || current == workspaceScopeDigest(w.ws.scope) {
			return ErrWorkspaceConflict
		}
	}
	return destroy.DestroySession(ctx, w.sid)
}

type terminalProvision struct {
	beforeID    string
	beforeFound bool
}

// Caller holds the session lock. Do not overwrite a retained recovery
// binding until the provider confirms the original tree is gone.
func (w *webWorkspaceTools) resolvePendingProvision(ctx context.Context, l *webLiveSession) error {
	p := l.pendingProvision
	if p == nil {
		return nil
	}
	id, found, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
	if err != nil {
		return err
	}
	if !found || id == "" {
		l.pendingProvision = nil
		l.owned = false
		return nil
	}
	replaced := !p.beforeFound || p.beforeID != id
	if replaced && (l.unsaved || l.tainted) && !w.clearLostUnsaved(ctx, l) {
		return ErrWorkspaceConflict
	}
	l.owned = l.owned || replaced
	l.binding = id
	l.pendingProvision = nil
	return nil
}

// A chat turn may hold the manager's lease beyond its last tool call.
// Retry only while the original binding is still owned and no PTY rejoined.
func (w *webWorkspaceTools) retryReclaim(ctx context.Context, l *webLiveSession) {
	if l.retry {
		return
	}
	l.retry = true
	time.AfterFunc(max(reclaimInterval, l.reclaimDelay), func() {
		live := lockWebSession(w.sid)
		defer live.release(w.sid) // prunes the entry once reclamation succeeds
		if live != l {
			return
		}
		live.retry = false
		if live.active != 0 {
			return
		}
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := w.resolvePendingProvision(call, live); err != nil {
			live.reclaimDelay = min(maxReclaimDelay, max(reclaimInterval, 2*live.reclaimDelay))
			w.retryReclaim(call, live)
			return
		}
		if !live.owned || live.unsaved {
			return
		}
		if err := w.reclaim(call, live); err != nil {
			logger.Warnf(call, "[sandbox-terminal] deferred release failed: %v", err)
		}
	})
}
