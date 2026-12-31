package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type webWorkspaceDeps struct {
	db       *gorm.DB
	files    interfaces.FileService
	resolver interfaces.StorageBackendResolver
	shares   access.SharedAgentFileLookup
	activity interfaces.ActivityRegistry
}

// NewWebAgentService adds live share resolution without changing the existing constructors.
func NewWebAgentService(deps AgentServiceDeps, shares interfaces.AgentShareService, activity interfaces.ActivityRegistry) interfaces.AgentService {
	s := NewAgentServiceFromDeps(deps).(*agentService)
	s.workspaceShares = shares
	s.workspaceActivity = activity
	return s
}

func (s *agentService) webTools(ctx context.Context, sid string, cfg *types.AgentConfig, mgr sandbox.Manager) *webWorkspaceTools {
	if s.hostDesktop || cfg == nil || cfg.SkillInstallMode() || types.HasIMKnowledgeScope(ctx) || types.IsIMSandboxTurn(ctx) {
		return nil
	}
	// AgentQA records the resolved agent here even when operations tools
	// are disabled. Delegated tools stay bound to the parent's workspace.
	if types.SharedSandboxSessionIDFromContext(ctx) != "" {
		saved, err := delegatedConfigFromBinding(ctx)
		turn := webTurnIdentity{SessionID: sid}
		if err == nil && saved != nil {
			turn.AgentID = saved.delegatingParentAgentID()
			turn.Pin = saved.ParentPin
			if turn.Pin.IsZero() && s.sandboxPinner != nil {
				turn.Pin, err = s.sandboxPinner.Read(ctx, sid)
			}
			turn.Pin.TenantID = turn.Pin.TenantOr(webOwner(ctx))
		}
		if err != nil || !workspaceID(turn.AgentID) || turn.Pin.IsZero() {
			turn.AgentID = ""
		}
		ctx = withWebWorkspaceTurn(ctx, turn)
	} else if source, ok := childSourceFromContext(ctx); ok && source.Agent != nil {
		pin := SandboxPin{ConfigID: cfg.SandboxConfigID, TenantID: source.Agent.TenantID}
		if setup := s.setupSandbox(ctx, sid, cfg.SandboxConfigID, false); setup != nil && !setup.pin.IsZero() {
			pin = setup.pin
		}
		pin.TenantID = pin.TenantOr(webOwner(ctx))
		ctx = withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: sid, AgentID: source.Agent.ID, Pin: pin})
	}
	return s.webWorkspaceDeps().tools(ctx, sid, mgr)
}

func (s *agentService) webWorkspaceDeps() webWorkspaceDeps {
	return webWorkspaceDeps{db: s.db, files: s.fileService, resolver: s.storageResolver, shares: s.workspaceShares, activity: s.workspaceActivity}
}

type webWorkspaceTools struct {
	sandbox.SessionFileStore
	inputPrune         *sessionInputPrune
	recoveryRenewEvery time.Duration
	turn               webTurnIdentity
	layout             sandbox.WorkspaceLayout
	activity           interfaces.ActivityRegistry
	mgr                sandbox.Manager
	shell              sandbox.SessionShellExecutor
	sid                string
	ws                 *SessionWorkspaceService
	shares             access.SharedAgentFileLookup
}

func (d webWorkspaceDeps) enabledForTenant(ctx context.Context, tenant uint64) bool {
	enabled, err := d.workspaceEligibility(ctx, tenant)
	return err == nil && enabled
}

// Ineligible providers retain their normal backend. An indeterminate policy
// must not expose a raw file store to persistent workspace tool callers.
func (d webWorkspaceDeps) workspaceEligibility(ctx context.Context, tenant uint64) (bool, error) {
	if d.db == nil || tenant == 0 {
		return false, nil
	}
	// A non-nil but uninitialized DB cannot establish tenant policy.
	if d.db.Config == nil || d.db.Statement == nil {
		return false, ErrWorkspacePolicyUnavailable
	}
	policy := TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(d.db)}
	settings, _, err := policy.loadWorkspaceSettings(ctx, tenant)
	if err != nil {
		return false, err
	}
	if !settings.Defaults.allows("web", false) {
		return false, nil
	}
	fs := d.files
	if d.resolver != nil {
		live, provider, err := d.resolver.ResolveFileService(ctx, &types.Tenant{ID: tenant}, "", "", "")
		if provider != "" && provider != "local" {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		fs = live
	}
	driver, ok := fs.(workspaceDriver)
	if fs == nil {
		return false, ErrWorkspaceUnavailable
	}
	if !ok || !driver.SupportsWorkspaceObjects() {
		return false, nil
	}
	return true, nil
}

// Only opt into manifest storage for the ordinary, isolated remote layout.
// Once selected, failed admission must never fall back to the raw filesystem.
func (d webWorkspaceDeps) tools(ctx context.Context, sid string, mgr sandbox.Manager) *webWorkspaceTools {
	if d.db == nil || mgr == nil || mgr.GetType() == sandbox.SandboxTypeHost || mgr.GetType() == sandbox.SandboxTypeDisabled {
		return nil
	}
	if !types.HasDirectWebPrincipal(ctx) {
		return nil
	}
	store := sessionSandboxFileStore(mgr)
	if store == nil {
		return nil
	}
	turn, _ := webWorkspaceTurnFromContext(ctx)
	w := &webWorkspaceTools{turn: turn, layout: sandbox.RemoteWorkspaceLayout(), activity: d.activity, SessionFileStore: store, mgr: mgr, shell: sessionSandboxShellExecutor(mgr), sid: sid, shares: d.shares}
	w.inputPrune, _ = ctx.Value(sessionInputPruneKey{}).(*sessionInputPrune)
	if provider, ok := mgr.(sandbox.SessionWorkspaceLayoutProvider); ok {
		layout, err := provider.SessionWorkspaceLayout(ctx, sid)
		if err != nil {
			return w
		}
		w.layout = layout.Normalized()
		if !isolatedWebLayout(w.layout) {
			return nil
		}
	}
	ctx = webOwnerContext(ctx)
	enabled, err := d.workspaceEligibility(ctx, webOwner(ctx))
	if err != nil {
		return w
	}
	if !enabled {
		return nil
	}
	call, err := w.caller(ctx, sid)
	if err == nil {
		w.ws, _, err = OpenSessionWorkspace(call, d.db, d.files, d.resolver)
	}
	if err != nil {
		logger.Warnf(ctx, "[workspace] web admission failed: %v", err)
	}
	return w
}

// The server's delegation binding and the shared filesystem route must agree.
// Change only the IO context, retaining the worker's access level and cancellation.
func (w *webWorkspaceTools) caller(ctx context.Context, sid string) (context.Context, error) {
	if sid != w.sid || sid == "" || types.CheckSharedSandboxCaller(ctx) != nil || agentSandboxBlocked(ctx) {
		return nil, ErrWorkspaceUnavailable
	}
	active, _ := types.SessionIDFromContext(ctx)
	parent := types.SharedSandboxSessionIDFromContext(ctx)
	if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
		caller := types.CallerFromContext(ctx)
		if b.Closing || parent != sid || b.Scope.SessionID != sid || b.Scope.UserID != caller.UserID || b.Scope.TenantID != caller.TenantID ||
			(active != sid && active != b.Child.Member.SessionID) {
			return nil, ErrWorkspaceUnavailable
		}
		if w.ws != nil {
			if err := w.requireRunning(ctx); err == nil {
				if stat, statErr := w.SessionFileStore.StatSessionFile(ctx, sid, w.layout.Root+"/"+webScopeFile); statErr == nil && stat != nil {
					if err := w.verifyScope(ctx); err != nil {
						return nil, err
					}
				} else if statErr != nil && !sandbox.IsRemoteNotFound(statErr) && !errors.Is(statErr, os.ErrNotExist) {
					return nil, statErr
				}
			} else if !errors.Is(err, sandbox.ErrNoLiveSessionSandbox) && !errors.Is(err, sandbox.ErrSandboxPaused) {
				return nil, err
			}
		}
		ctx = collaboration.WithBinding(ctx, nil)
	} else if active != sid || parent != "" {
		return nil, ErrWorkspaceUnavailable
	}
	ctx = webOwnerContext(ctx)
	if w.turn.SessionID != "" {
		ctx = withWebWorkspaceTurn(ctx, w.turn)
	}
	return WithSessionWorkspaceShares(types.WithSessionID(ctx, sid), w.shares), nil
}

type webRevisionKey struct{}

func (w *webWorkspaceTools) WithWorkspaceRevision(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, webRevisionKey{}, id)
}

const webScopeFile = ".octo-workspace-scope"

func (w *webWorkspaceTools) SessionWorkspaceLayout(_ context.Context, sid string) (sandbox.WorkspaceLayout, error) {
	if sid != w.sid {
		return sandbox.WorkspaceLayout{}, ErrWorkspaceUnavailable
	}
	return w.layout, nil
}

func (w *webWorkspaceTools) outputPath(file string) bool {
	output := w.layout.OutputDir
	return strings.HasPrefix(output, w.layout.Root+"/") && (file == output || strings.HasPrefix(file, output+"/"))
}

func (*webWorkspaceTools) UnifiedWorkspacePaths() bool { return true }

// Physical legacy project files are user data even before a scope exists.
func (w *webWorkspaceTools) isLegacyPopulated(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	switch first {
	case "input", "output", ".skills", "tmp", webScopeFile:
		return false
	}
	return !strings.HasPrefix(rel, webRestorePrefix) && !w.outputPath(w.layout.Root+"/"+rel) &&
		!strings.Contains("/"+rel+"/", "/.git/")
}

func (w *webWorkspaceTools) excluded(rel string) bool {
	// Disk exclusions are case-sensitive. A case variant is user data,
	// but cannot be committed as a portable manifest path.
	return workspace.LegacyProjectPrefix(rel) || !w.isLegacyPopulated(rel) || !w.isLegacyPopulated(strings.ToLower(rel))
}

func (w *webWorkspaceTools) webPath(file string) (string, bool, error) {
	if file != path.Clean(file) || strings.Contains(file, "\\") {
		return "", false, ErrWorkspaceManifest
	}
	if file == sandbox.SessionWorkspaceRoot {
		return "", true, nil
	}
	rel, ok := strings.CutPrefix(file, sandbox.SessionWorkspaceRoot+"/")
	if !ok {
		return "", false, nil
	}
	if rel == webScopeFile || strings.HasPrefix(rel, webScopeFile+"/") || strings.HasPrefix(rel, webRestorePrefix) {
		return "", false, ErrWorkspaceManifest
	}
	if w.outputPath(file) {
		return "", false, nil
	}
	first, _, _ := strings.Cut(rel, "/")
	switch first {
	case "input", "output", ".skills", "tmp":
		return "", false, nil
	case "project":
		if file == projectRoot {
			return "", true, nil
		}
	}
	rel, err := workspace.IMWorkspaceRelative(file)
	if err != nil || w.excluded(rel) || !restorableProjectPath(rel) {
		return "", false, ErrWorkspaceManifest
	}
	return rel, true, nil
}

func (w *webWorkspaceTools) route(ctx context.Context, sid, file string) (context.Context, string, bool, error) {
	call, err := w.caller(ctx, sid)
	if err != nil || w.ws == nil {
		return nil, "", false, ErrWorkspaceUnavailable
	}
	rel, persistent, err := w.webPath(file)
	if !persistent && ctx.Value(webRevisionKey{}) != nil {
		return nil, "", false, ErrWorkspaceManifest
	}
	// Temporary reads use lookup-only backend methods, so retain live
	// admission independently of the mutating operation's join.
	if err == nil && !persistent {
		_, err = w.ws.manifest(call, w.ws.scope, "")
	}
	return call, rel, persistent, err
}

func (w *webWorkspaceTools) ListSessionFiles(ctx context.Context, sid, dir string) (out []sandbox.RemoteDirEntry, err error) {
	call, rel, local, err := w.route(ctx, sid, dir)
	if err != nil {
		return nil, err
	}
	if !local {
		if err := w.requireRunning(call); err != nil {
			if errors.Is(err, sandbox.ErrNoLiveSessionSandbox) {
				return nil, nil
			}
			return nil, err
		}
		return w.SessionFileStore.ListSessionFiles(call, sid, dir)
	}
	items, err := w.ws.ListFiles(call, w.ws.scope, path.Join(projectRoot, rel))
	if err != nil {
		return nil, err
	}
	for _, v := range items {
		name := path.Base(v.Path)
		out = append(out, sandbox.RemoteDirEntry{Name: name, Path: path.Join(dir, name), Type: v.Type, Size: v.Size, ModTime: v.ModTime})
	}
	return out, nil
}

func (w *webWorkspaceTools) ListWorkspaceVersions(ctx context.Context, sid, file string, limit int) ([]sandbox.IMWorkspaceVersion, error) {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil || !local || limit <= 0 {
		return nil, ErrWorkspaceUnavailable
	}
	history, incomplete, err := w.ws.listVersionHistory(call, w.ws.scope, rel, 0)
	if err != nil {
		return nil, err
	}
	var out []sandbox.IMWorkspaceVersion
	for i := len(history) - 1; i >= 0 && len(out) < min(10, limit); i-- {
		v := history[i]
		entry := sandbox.IMWorkspaceVersion{HistoryIncomplete: incomplete, RevisionID: v.RevisionID, Sequence: v.Sequence, Size: v.Size, SHA256: v.SHA256}
		if !incomplete {
			entry.FileVersion = i + 1
			entry.TotalVersions = len(history)
		}
		out = append(out, entry)
	}
	return out, nil
}

func (w *webWorkspaceTools) StatSessionFileWithDigest(ctx context.Context, sid, file string) (stat *sandbox.RemoteStatEntry, digest string, inline []byte, err error) {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return nil, "", nil, err
	}
	if !local {
		if err := w.requireRunning(call); err != nil {
			return nil, "", nil, err
		}
		stat, err = w.SessionFileStore.StatSessionFile(call, sid, file)
		return stat, "", nil, err
	}
	if rev, ok := ctx.Value(webRevisionKey{}).(string); ok {
		v, err := w.ws.read(call, w.ws.scope, rel, rev, 8<<20)
		if err != nil {
			return nil, "", nil, err
		}
		return &sandbox.RemoteStatEntry{Path: file, Type: sandbox.RemoteEntryFile, Size: v.Size}, v.SHA256, v.Data, nil
	}
	stat, digest, _, err = w.ws.StatFile(call, w.ws.scope, rel)
	if stat != nil {
		stat.Path = file
	}
	return stat, digest, nil, err
}

func (w *webWorkspaceTools) StatSessionFile(ctx context.Context, sid, file string) (*sandbox.RemoteStatEntry, error) {
	stat, _, _, err := w.StatSessionFileWithDigest(ctx, sid, file)
	return stat, err
}

func (w *webWorkspaceTools) ReadSessionFile(ctx context.Context, sid, file string) (data []byte, err error) {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return nil, err
	}
	if !local {
		if err := w.requireRunning(call); err != nil {
			return nil, err
		}
		return w.SessionFileStore.ReadSessionFile(call, sid, file)
	}
	rev, _ := ctx.Value(webRevisionKey{}).(string)
	v, err := w.ws.read(call, w.ws.scope, rel, rev, 8<<20)
	return v.Data, err
}

var _ sandbox.WorkingProjectFiles = (*webWorkspaceTools)(nil)

// The legacy project alias and the canonical path share the same manifest
// and digest precondition. Temporary paths cannot enter this adapter.
func (w *webWorkspaceTools) ReadWorkingProjectFile(ctx context.Context, sid, file string, limit int64) ([]byte, error) {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return nil, err
	}
	if !local || limit <= 0 || rel == "" {
		return nil, ErrWorkspaceManifest
	}
	_, maxFile := effectiveIMProjectLimits(ctx)
	v, err := w.ws.read(call, w.ws.scope, rel, "", min(limit, maxFile))
	return v.Data, err
}

func (w *webWorkspaceTools) WriteWorkingProjectFile(ctx context.Context, sid, file string, data []byte, expected string) error {
	_, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return err
	}
	if !local || rel == "" {
		return ErrWorkspaceManifest
	}
	return w.WriteSessionWorkspaceFileIfMatch(ctx, sid, file, data, expected)
}

func (w *webWorkspaceTools) WriteSessionWorkspaceFile(ctx context.Context, sid, file string, data []byte) error {
	return w.WriteSessionWorkspaceFileIfMatch(ctx, sid, file, data, "")
}

func (w *webWorkspaceTools) WriteSessionWorkspaceFileIfMatch(ctx context.Context, sid, file string, data []byte, expected string) error {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return err
	}
	if !local {
		return w.remote(call, func(call context.Context, _ string) (bool, error) {
			if writer, ok := w.SessionFileStore.(sandbox.AtomicSessionFileWriter); ok {
				return false, writer.WriteSessionWorkspaceFileIfMatch(call, sid, file, data, expected)
			}
			if expected != "" {
				return false, sandbox.ErrSandboxCASUnsupported
			}
			return false, w.SessionFileStore.WriteSessionWorkspaceFile(call, sid, file, data)
		})
	}
	_, err = w.ws.WriteFile(call, w.ws.scope, SessionWorkspaceWriteRequest{RelPath: rel, Data: data, ExpectedSHA256: expected})
	return err
}

// The session lock protects admission, the hydrated generation and publication.
// Never hold it across a user command or the lifetime of a terminal.
type webLiveSession struct {
	sync.Mutex
	users         int // protected by webSessions
	active        int
	aborted       bool
	tainted       bool
	staleAliases  map[string]string
	syncRefs      int
	syncLease     *terminalPresence
	terminals     map[*terminalPresence]struct{}
	scope         WorkspaceScope
	base          *WorkspaceManifest
	lookup        map[string]string
	unresolved    map[string]string
	recoveryID    string
	recoveryLease *terminalPresence
	recoveryTools *webWorkspaceTools
	unsaved       bool
	retry         bool
	reclaimDelay  time.Duration
	owned         bool
	binding       string

	// Post-provision lookup can fail after the provider has created a tree.
	pendingProvision *terminalProvision
	// Exclusive sync lease held only while recovery registration is failing.
	recoveryFallback *terminalPresence
}

var webSessions = struct {
	sync.Mutex
	byID map[string]*webLiveSession
}{byID: make(map[string]*webLiveSession)}

func lockWebSession(sid string) *webLiveSession {
	webSessions.Lock()
	l := webSessions.byID[sid]
	if l == nil {
		l = &webLiveSession{}
		webSessions.byID[sid] = l
	}
	l.users++
	webSessions.Unlock()
	l.Lock()
	return l
}

func (l *webLiveSession) release(sid string) {
	webSessions.Lock()
	l.users--
	l.pruneLocked(sid)
	webSessions.Unlock()
	l.Unlock()
}

// Caller holds both the live session and webSessions locks.
func (l *webLiveSession) pruneLocked(sid string) {
	if webSessions.byID[sid] == l && l.users == 0 && l.active == 0 && !l.retry && !l.unsaved {
		if l.pendingProvision == nil && !l.owned && !l.tainted && len(l.staleAliases) == 0 {
			delete(webSessions.byID, sid)
		} else {
			l.base, l.lookup, l.unresolved = nil, nil, nil
		}
	}
}

func (w *webWorkspaceTools) join(ctx context.Context, l *webLiveSession, hydrate bool) error {
	return w.joinWithTerminalBase(ctx, l, hydrate, "", true)
}

func (w *webWorkspaceTools) joinWithTerminalBase(ctx context.Context, l *webLiveSession, hydrate bool, peerTitle string, stable bool) error {
	if l.tainted && !w.clearLostUnsaved(ctx, l) {
		return ErrWorkspaceConflict
	}
	if w.ws == nil {
		return ErrWorkspaceUnavailable
	}
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	if err != nil {
		return err
	}
	peerShell := hydrate && peerTitle != ""
	if peerShell && l.active == 0 {
		// The other replica's PTY already initialized this exact tree.
		// Never prepare or relabel it, even if its baseline is empty.
		if l.unsaved || w.requireRunning(ctx) != nil {
			return ErrWorkspaceConflict
		}
		l.scope, l.lookup, l.base = w.ws.scope, nil, nil
	}
	if l.active > 0 || l.unsaved || peerShell {
		if l.scope != w.ws.scope {
			return ErrWorkspaceConflict
		}
		if l.unsaved && l.active == 0 && !hydrate {
			if err := w.verifyRecoveryScope(ctx, l); err != nil {
				return err
			}
			if err := w.reconcileRecovery(ctx, l, head); err != nil {
				return err
			}
			l.base = head
		} else if err := w.verifyScope(ctx); err != nil {
			return err
		}
		if peerTitle != "" && !l.unsaved {
			if err := w.loadTerminalBase(ctx, l, peerTitle); err != nil {
				return err
			}
		}
		if hydrate && head != nil && (l.base == nil || l.base.RevisionID != head.RevisionID || l.lookup != nil) {
			if err := w.hydrate(ctx, head, l); err != nil {
				return err
			}
			l.base = head
			// A direct Web edit may have advanced the baseline even if the
			// command about to run produces no further changes.
			if err := w.refreshTerminalBases(ctx, l); err != nil {
				return err
			}
		}
	} else {
		if err := w.prepareScope(ctx, l, hydrate); err != nil {
			return err
		}
		l.lookup = nil
		if hydrate && head != nil {
			if err := w.hydrate(ctx, head, nil); err != nil {
				return err
			}
		}
		if !hydrate && peerTitle != "" {
			if err := w.loadTerminalBase(ctx, l, peerTitle); err != nil {
				return err
			}
			head = l.base
		} else if !hydrate {
			lookup, clean, err := w.compareTree(ctx, l, head)
			if err != nil {
				return err
			}
			// Only an exact snapshot taken outside a live shell can be
			// advertised as the authoritative baseline to other replicas.
			if !stable || !clean {
				l.lookup = lookup
			}
		}
		l.base = head
		l.scope = w.ws.scope
	}
	l.active++
	return nil
}

// compareTree includes paths missing from either side. Legacy project
// aliases are physical copies, not proof of a clean canonical tree.
func (w *webWorkspaceTools) compareTree(ctx context.Context, l *webLiveSession, head *WorkspaceManifest) (map[string]string, bool, error) {
	lookup, aliases := make(map[string]string), make(map[string]string)
	err := w.scan(ctx, l, head, aliases, func(rel string, data []byte) error {
		lookup[rel] = workspaceDigest(data)
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	var files []WorkspaceFile
	if head != nil {
		files = head.Files
	}
	if len(aliases) != 0 || len(lookup) != len(files) {
		return lookup, false, nil
	}
	for _, f := range files {
		if lookup[f.Path] != f.SHA256 {
			return lookup, false, nil
		}
	}
	return lookup, true, nil
}

// Keep the bytes the PTY actually saw separate from the new manifest
// baseline. Untouched stale copies can be skipped, but cannot seed new edits.
func (w *webWorkspaceTools) reconcileRecovery(ctx context.Context, l *webLiveSession, head *WorkspaceManifest) error {
	if head == nil {
		return nil
	}
	if l.lookup == nil {
		l.lookup = make(map[string]string)
		if l.base != nil {
			for _, f := range l.base.Files {
				l.lookup[f.Path] = f.SHA256
			}
		}
	}
	for _, f := range head.Files {
		base, _ := projectFile(l.base, f.Path)
		initial := l.lookup[f.Path]
		if base.SHA256 == f.SHA256 && initial == f.SHA256 {
			continue
		}
		current, _, err := w.liveDigest(ctx, w.layout.Root+"/"+f.Path)
		if errors.Is(err, sandbox.ErrIMProjectCapacity) {
			// Let the user repair this file through the PTY. This sentinel
			// cannot match a SHA-256. The close scan still enforces the cap.
			current = "oversize"
		} else if err != nil {
			return err
		}
		switch {
		case current == "" || current == f.SHA256:
			delete(l.unresolved, f.Path)
			l.lookup[f.Path] = current
		case current == initial || (current == base.SHA256 && initial == ""):
			l.lookup[f.Path] = current
		default:
			// Both copies changed. Closing unchanged must keep failing, while
			// an explicit merge can target the newly observed head.
			if l.unresolved == nil {
				l.unresolved = make(map[string]string)
			}
			l.unresolved[f.Path] = current
			l.lookup[f.Path] = f.SHA256
		}
	}
	return nil
}

func (w *webWorkspaceTools) isTrustedForkMarker(ctx context.Context, raw string) bool {
	if !strings.HasPrefix(raw, "fork:") || !workspaceHash.MatchString(strings.TrimPrefix(raw, "fork:")) {
		return false
	}
	var session types.Session
	if err := w.ws.store.db.WithContext(ctx).Select("parent_session_id", "fork_bootstrap").
		Where("id=? AND tenant_id=? AND user_id=?", w.sid, w.ws.scope.TenantID, w.ws.scope.Subject).Take(&session).Error; err != nil {
		return false
	}
	fork := session.ForkBootstrap
	if session.ParentSessionID == "" || fork == nil || fork.SourceAgentID == "" || fork.SourceAgentID != w.ws.scope.AgentID {
		return false
	}
	return (fork.ScopeMarker != "" && raw == fork.ScopeMarker) ||
		(fork.SnapshotID != "" && fork.CommitSHA != "" && raw == forkScopeMarkerForAgent(w.sid, fork.SnapshotID, fork.CommitSHA, fork.SourceAgentID))
}

// scopeMarker returns the original bytes for a conditional adoption. A
// malformed or untrusted marker is never grounds to destroy the tree.
func (w *webWorkspaceTools) scopeMarker(ctx context.Context) (string, error) {
	reader, ok := w.SessionFileStore.(boundedWebReader)
	if !ok {
		return "", ErrWorkspaceUnavailable
	}
	raw, err := reader.ReadSessionFileBounded(ctx, w.sid, w.layout.Root+"/"+webScopeFile, 64+int64(len("fork:")))
	if err != nil || (!workspaceHash.Match(raw) && !w.isTrustedForkMarker(ctx, string(raw))) {
		return "", errors.Join(ErrWorkspaceConflict, err)
	}
	return string(raw), nil
}

// Both pre-lease probes recognize the child's own bootstrap. Only
// prepareScope may replace its marker, and only by matching its digest.
func (w *webWorkspaceTools) readScope(ctx context.Context) (string, error) {
	marker, err := w.scopeMarker(ctx)
	if err == nil && strings.HasPrefix(marker, "fork:") {
		return workspaceScopeDigest(w.ws.scope), nil
	}
	return marker, err
}

func (w *webWorkspaceTools) verifyScope(ctx context.Context) error {
	digest, err := w.scopeMarker(ctx)
	if err != nil {
		return err
	}
	if digest != workspaceScopeDigest(w.ws.scope) {
		return ErrWorkspaceConflict
	}
	return nil
}

// Only an authenticated recovery of the very same container can repair
// malformed marker bytes. A valid foreign digest is never repairable.
func (w *webWorkspaceTools) verifyRecoveryScope(ctx context.Context, l *webLiveSession) error {
	if l.scope != w.ws.scope || !l.unsaved {
		return ErrWorkspaceConflict
	}
	if err := w.verifyScope(ctx); err == nil {
		return nil
	}
	if l.binding == "" || w.requireRunning(ctx) != nil {
		return ErrWorkspaceConflict
	}
	file := w.layout.Root + "/" + webScopeFile
	expected := sandbox.AtomicCreateOnly
	stat, err := w.SessionFileStore.StatSessionFile(ctx, w.sid, file)
	switch {
	case sandbox.IsRemoteNotFound(err), errors.Is(err, os.ErrNotExist):
	case err != nil:
		return errors.Join(ErrWorkspaceConflict, err)
	case stat != nil:
		reader, ok := w.SessionFileStore.(boundedWebReader)
		if !ok || stat.Type != sandbox.RemoteEntryFile || stat.Size < 0 || stat.Size > 8<<20 {
			return ErrWorkspaceConflict
		}
		raw, readErr := reader.ReadSessionFileBounded(ctx, w.sid, file, max(1, stat.Size))
		if readErr != nil || int64(len(raw)) != stat.Size || workspaceHash.Match(raw) || bytes.HasPrefix(raw, []byte("fork:")) {
			return errors.Join(ErrWorkspaceConflict, readErr)
		}
		expected = workspaceDigest(raw)
	}
	id, found, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
	if err != nil || !found || id != l.binding {
		return errors.Join(ErrWorkspaceConflict, err)
	}
	if err := w.markScope(ctx, expected, l.binding); err != nil {
		return errors.Join(ErrWorkspaceConflict, err)
	}
	id, found, err = boundSandboxIDChecked(ctx, w.mgr, w.sid)
	if err != nil || !found || id != l.binding {
		return errors.Join(ErrWorkspaceConflict, err)
	}
	return w.verifyScope(ctx)
}

func (w *webWorkspaceTools) markScope(ctx context.Context, expected, binding string) error {
	digest := workspaceScopeDigest(w.ws.scope)
	if shell, ok := w.shell.(sandbox.SessionInstallShellExecutor); ok && binding != "" {
		// The normal file writer can provision on a lost binding. Pin the
		// recovery CAS itself so it cannot stamp a replacement in that race.
		name := base64.StdEncoding.EncodeToString([]byte(webScopeFile))
		token := webRestorePrefix + uuid.NewString() + "-"
		cmd := fmt.Sprintf(`for p in /usr/local/bin/python3 /usr/bin/python3; do
 [ -x "$p" ] && exec "$p" -I -B -S -c '%s' %s %s 0 %s %s %s
done
exit 127`, webRestoreProgram, name, token, workspaceDigest([]byte(digest)), expected, digest)
		result, err := shell.ExecShellCommandWithOptions(ctx, w.sid, cmd, sandbox.ShellExecOptions{
			ExpectedSandboxID: binding, WorkDir: w.layout.Root, Timeout: time.Minute, SkipWorkspacePrep: true,
		})
		if err != nil {
			return err
		}
		if result == nil || result.ExitCode != 0 || result.Killed || result.Error != "" {
			return ErrWorkspaceConflict
		}
		return nil
	}
	writer, ok := w.SessionFileStore.(sandbox.AtomicSessionFileWriter)
	if !ok {
		return sandbox.ErrSandboxCASUnsupported
	}
	return writer.WriteSessionWorkspaceFileIfMatch(ctx, w.sid, w.layout.Root+"/"+webScopeFile, []byte(digest), expected)
}

// Skip only exact runtime directory names. Case variants must reach
// manifest validation, and legacy project files must still be discovered.
func (w *webWorkspaceTools) listWorkspaceFiles(ctx context.Context) ([]sandbox.RemoteDirEntry, error) {
	root := w.layout.Root
	if store, ok := w.SessionFileStore.(interface {
		ListSessionFilesPruned(context.Context, string, string, func(string) bool) ([]sandbox.RemoteDirEntry, error)
	}); ok {
		return store.ListSessionFilesPruned(ctx, w.sid, root, func(dir string) bool {
			return dir == root+"/input" || dir == root+"/output" || dir == root+"/.skills" || dir == root+"/tmp" ||
				dir == w.layout.OutputDir || path.Base(dir) == ".git"
		})
	}
	return w.SessionFileStore.ListSessionFiles(ctx, w.sid, root)
}

// An untagged tree is safe to initialize only when it has no persistent
// files. Listing is lookup-only, including when no machine exists yet.
func (w *webWorkspaceTools) inspectScopeTree(ctx context.Context, l *webLiveSession) (bool, error) {
	files, err := w.listWorkspaceFiles(ctx)
	if err != nil {
		return false, err
	}
	var tagged, populated bool
	for _, f := range files {
		rel, inside := strings.CutPrefix(f.Path, w.layout.Root+"/")
		if !inside {
			continue
		}
		if rel == webScopeFile {
			tagged = true
		}
		if w.isLegacyPopulated(rel) {
			populated = true
		}
	}
	if !tagged || l.scope != w.ws.scope {
		l.staleAliases = nil
	}
	if !tagged && populated {
		// A provider can resume an existing tree during provisioning. Do
		// not let terminal open failure cleanup claim or destroy it.
		l.owned = false
		return false, ErrWorkspaceConflict
	}
	return tagged, nil
}

func (w *webWorkspaceTools) prepareScope(ctx context.Context, l *webLiveSession, hydrate bool) error {
	tagged, err := w.inspectScopeTree(ctx, l)
	if err != nil {
		return err
	}
	if !hydrate {
		if !tagged {
			return ErrWorkspaceConflict
		}
		return w.verifyScope(ctx)
	}
	var marker string
	if tagged {
		marker, err = w.scopeMarker(ctx)
		if err != nil {
			return err
		}
	}
	digest := workspaceScopeDigest(w.ws.scope)
	if tagged && marker == digest {
		return nil
	}
	expected := sandbox.AtomicCreateOnly
	adopting := strings.HasPrefix(marker, "fork:")
	if adopting {
		expected = workspaceDigest([]byte(marker))
	}
	foreign := tagged && !adopting
	if foreign {
		if err := w.destroyIdle(ctx, "", marker); err != nil {
			return errors.Join(ErrWorkspaceConflict, err)
		}
		// A provider that left an old tree behind cannot be re-labelled.
		// Even runtime files must be absent after destruction.
		remaining, err := w.SessionFileStore.ListSessionFiles(ctx, w.sid, w.layout.Root)
		if err != nil || len(remaining) > 0 {
			return ErrWorkspaceConflict
		}
	}
	if err := w.markScope(ctx, expected, ""); err != nil {
		return err
	}
	if foreign && l.owned {
		if m, ok := w.mgr.(webBinding); ok {
			l.binding, _ = m.BoundSandboxID(ctx, w.sid)
		}
	}
	return w.verifyScope(ctx)
}

func (w *webWorkspaceTools) liveDigest(ctx context.Context, file string) (string, int64, error) {
	stat, err := w.SessionFileStore.StatSessionFile(ctx, w.sid, file)
	if sandbox.IsRemoteNotFound(err) || errors.Is(err, os.ErrNotExist) || err == nil && stat == nil {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	if stat.Type != sandbox.RemoteEntryFile || stat.Size < 0 {
		return "", 0, sandbox.ErrSandboxFileConflict
	}
	_, maxFile := effectiveIMProjectLimits(ctx)
	if stat.Size > maxFile {
		return "", stat.Size, sandbox.ErrIMProjectCapacity
	}
	reader, ok := w.SessionFileStore.(boundedWebReader)
	if !ok {
		return "", 0, ErrWorkspaceUnavailable
	}
	data, err := reader.ReadSessionFileBounded(ctx, w.sid, file, max(1, stat.Size))
	if err != nil {
		return "", 0, err
	}
	if int64(len(data)) != stat.Size {
		return "", 0, sandbox.ErrSandboxFileConflict
	}
	return workspaceDigest(data), stat.Size, nil
}

// A previous process may have committed an alias but crashed before
// unlinking it. Never start a command with that copy poised to supersede
// the canonical path. Only remove bytes known to this workspace's history.
func (w *webWorkspaceTools) hydrate(ctx context.Context, head *WorkspaceManifest, l *webLiveSession) error {
	if err := w.alignCanonical(ctx, head, l); err != nil {
		return err
	}
	entries, err := w.listWorkspaceFiles(ctx)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		rel, alias := strings.CutPrefix(entry.Path, w.layout.Root+"/project/")
		if !alias || entry.Type != sandbox.RemoteEntryFile {
			continue
		}
		file, ok := projectFile(head, rel)
		if !ok {
			continue
		}
		digest, _, err := w.liveDigest(ctx, entry.Path)
		if err != nil {
			return errors.Join(ErrWorkspaceConflict, err)
		}
		if digest == "" {
			continue
		}
		if digest != file.SHA256 {
			// An active terminal can have a real edit at this path. Do
			// not discard it just because it matches an older revision.
			if l != nil && l.active > 0 {
				return errors.Join(ErrWorkspaceConflict, sandbox.ErrSandboxFileConflict)
			}
			versions, err := w.ws.ListVersions(ctx, w.ws.scope, rel)
			if err != nil || !slices.ContainsFunc(versions, func(v SessionWorkspaceWriteResult) bool { return v.SHA256 == digest }) {
				return errors.Join(ErrWorkspaceConflict, err)
			}
		}
		if err := w.retireAlias(ctx, l, rel, digest); err != nil {
			return err
		}
	}
	return nil
}

// Preflight all changed paths before touching a live PTY's tree. Existing
// members also carry their observed digest into the atomic writer.
func (w *webWorkspaceTools) alignCanonical(ctx context.Context, head *WorkspaceManifest, l *webLiveSession) error {
	if err := validateProjectCapacity(head.Files); err != nil {
		return err
	}
	writer, ok := w.SessionFileStore.(sandbox.AtomicSessionFileWriter)
	if !ok {
		return sandbox.ErrSandboxCASUnsupported
	}
	type change struct {
		expected string
		oldSize  int64
	}
	changes := make(map[string]change)
	for _, f := range head.Files {
		file := w.layout.Root + "/" + f.Path
		if rel, local, err := w.webPath(file); err != nil || !local || rel != f.Path || w.excluded(f.Path) {
			return ErrWorkspaceManifest
		}
		var base WorkspaceFile
		if l != nil {
			base, _ = projectFile(l.base, f.Path)
			if base.SHA256 == f.SHA256 && (l.lookup == nil || l.lookup[f.Path] == f.SHA256) {
				continue
			}
		}
		expected, oldSize, err := w.liveDigest(ctx, file)
		if err != nil {
			return err
		}
		if expected == f.SHA256 {
			continue
		}
		if l != nil && expected != base.SHA256 && (l.lookup == nil || expected != l.lookup[f.Path]) {
			return sandbox.ErrSandboxFileConflict
		}
		if expected == "" {
			expected = sandbox.AtomicCreateOnly
		}
		changes[f.Path] = change{expected, oldSize}
	}
	for _, f := range head.Files {
		edit, changed := changes[f.Path]
		if !changed {
			continue
		}
		v, err := w.ws.ReadVersion(ctx, w.ws.scope, f.Path, head.RevisionID)
		if err != nil {
			return err
		}
		if v.SHA256 != f.SHA256 {
			return ErrWorkspaceConflict
		}
		if err := w.restoreFile(ctx, writer, w.layout.Root+"/"+f.Path, v, edit.expected, edit.oldSize); err != nil {
			return err
		}
	}
	// Recheck after the last remote write, before handing over the shell.
	live, err := w.ws.manifest(ctx, w.ws.scope, "")
	if err != nil {
		return err
	}
	if live == nil || live.RevisionID != head.RevisionID {
		return ErrWorkspaceConflict
	}
	if l != nil && l.lookup != nil {
		for _, f := range head.Files {
			l.lookup[f.Path] = f.SHA256
		}
	}
	return w.verifyScope(ctx)
}

// The backend atomic writer accepts at most 8 MiB. Larger objects use
// private random parts and a single digest-verified rename. The helper never
// interpolates filenames into code and opens each component relative to a
// directory descriptor. A failed or interrupted transfer cannot publish parts.
const (
	webRestorePrefix  = ".octo-restore-"
	webRestoreProgram = `import base64,fcntl,hashlib,os,stat,sys
name,token,count,digest=sys.argv[1:5]
expected=sys.argv[5] if len(sys.argv)>5 else "-"
if not 0<=int(count)<=4: raise ValueError()
parts=base64.b64decode(name).decode().split("/")
if any(p in ("",".","..") for p in parts): raise ValueError()
flags=os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW
root=os.open("/workspace",flags)
parent=root
tmp=token+"final"
chunks=[token+str(i) for i in range(int(count))]
try:
 for part in parts[:-1]:
  try: os.mkdir(part,0o700,dir_fd=parent)
  except FileExistsError: pass
  parent=os.open(part,flags,dir_fd=parent)
 fcntl.flock(parent,fcntl.LOCK_EX)
 try:
  old=os.stat(parts[-1],dir_fd=parent,follow_symlinks=False)
  if expected=="absent": sys.exit(6)
  if not stat.S_ISREG(old.st_mode) or old.st_nlink!=1: raise ValueError()
  mode=stat.S_IMODE(old.st_mode)
 except FileNotFoundError:
  if expected not in ("-","absent"): sys.exit(6)
  mode=0o600
 h=hashlib.sha256()
 fd=os.open(tmp,os.O_WRONLY|os.O_NOFOLLOW|os.O_CREAT|os.O_EXCL,0o600,dir_fd=root)
 with os.fdopen(fd,"wb") as out:
  if len(sys.argv)==7:
   if chunks or parts!=[".octo-workspace-scope"]: raise ValueError()
   marker=sys.argv[6].encode("ascii")
   h.update(marker)
   out.write(marker)
  for chunk in chunks:
   src=os.open(chunk,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=root)
   with os.fdopen(src,"rb") as inp:
    if not stat.S_ISREG(os.fstat(src).st_mode): raise ValueError()
    data=inp.read((8<<20)+1)
    if len(data)>8<<20: raise ValueError()
    h.update(data)
    out.write(data)
  out.flush()
  os.fchmod(fd,mode)
 if h.hexdigest()!=digest: raise ValueError()
 if expected=="absent":
  try: os.link(tmp,parts[-1],src_dir_fd=root,dst_dir_fd=parent,follow_symlinks=False)
  except FileExistsError: sys.exit(6)
 else:
  if expected!="-":
   try:
    with os.fdopen(os.open(parts[-1],os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=parent),"rb") as current:
     if not stat.S_ISREG(os.fstat(current.fileno()).st_mode) or hashlib.sha256(current.read((32<<20)+1)).hexdigest()!=expected: sys.exit(6)
    latest=os.stat(parts[-1],dir_fd=parent,follow_symlinks=False)
   except OSError: sys.exit(6)
   if (latest.st_dev,latest.st_ino,latest.st_ctime_ns,latest.st_nlink)!=(old.st_dev,old.st_ino,old.st_ctime_ns,1): sys.exit(6)
  os.replace(tmp,parts[-1],src_dir_fd=root,dst_dir_fd=parent)
finally:
 for item in chunks+[tmp]:
  try: os.unlink(item,dir_fd=root)
  except FileNotFoundError: pass`
)

// The merge helper normally removes its own parts. It may never start
// after a partial upload or a cancelled exec. Only use server-generated names.
const webRestoreCleanupProgram = `import os,sys
token,count=sys.argv[1],int(sys.argv[2])
if not token.startswith(".octo-restore-") or "/" in token or not 1<=count<=4: sys.exit(1)
root=os.open("/workspace",os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW)
for item in [token+str(i) for i in range(count)]+[token+"final"]:
 try: os.unlink(item,dir_fd=root)
 except FileNotFoundError: pass`

func (w *webWorkspaceTools) cleanupRestore(ctx context.Context, token string, count int) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	cmd := fmt.Sprintf(`for p in /usr/local/bin/python3 /usr/bin/python3; do
 [ -x "$p" ] && exec "$p" -I -B -S -c '%s' %s %d
done
exit 127`, webRestoreCleanupProgram, token, count)
	result, err := w.shell.ExecShellCommand(cleanup, w.sid, cmd, sandbox.SessionWorkspaceRoot, 5*time.Second, nil)
	if err != nil || result == nil || result.ExitCode != 0 || result.Killed || result.Error != "" {
		logger.Warnf(cleanup, "[workspace] failed to clean up restore chunks")
	}
}

func (w *webWorkspaceTools) restoreFile(ctx context.Context, writer sandbox.AtomicSessionFileWriter, file string, v SessionWorkspaceReadResult, expected string, oldSize int64) (restoreErr error) {
	const chunk = 8 << 20
	if len(v.Data) <= chunk && oldSize <= chunk {
		return writer.WriteSessionWorkspaceFileIfMatch(ctx, w.sid, file, v.Data, expected)
	}
	_, maxFile := effectiveIMProjectLimits(ctx)
	if oldSize < 0 || oldSize > maxFile || int64(len(v.Data)) > maxFile || w.shell == nil {
		return ErrWorkspaceUnavailable
	}
	token := webRestorePrefix + uuid.NewString() + "-"
	count := 0
	defer func() {
		if restoreErr != nil && count > 0 {
			w.cleanupRestore(ctx, token, count)
		}
	}()
	for start := 0; start < len(v.Data); start += chunk {
		part := fmt.Sprintf("%s/%s%d", sandbox.SessionWorkspaceRoot, token, count)
		// A failed RPC may have written this chunk before the reply was lost.
		count++
		if err := writer.WriteSessionWorkspaceFileIfMatch(ctx, w.sid, part, v.Data[start:min(start+chunk, len(v.Data))], ""); err != nil {
			return err
		}
	}
	name := base64.StdEncoding.EncodeToString([]byte(strings.TrimPrefix(file, sandbox.SessionWorkspaceRoot+"/")))
	if expected == "" {
		expected = "-"
	}
	cmd := fmt.Sprintf(`for p in /usr/local/bin/python3 /usr/bin/python3; do
 [ -x "$p" ] && exec "$p" -I -B -S -c '%s' %s %s %d %s %s
done
exit 127`, webRestoreProgram, name, token, count, v.SHA256, expected)
	res, err := w.shell.ExecShellCommand(ctx, w.sid, cmd, sandbox.SessionWorkspaceRoot, time.Minute, nil)
	if err != nil {
		return err
	}
	if res != nil && res.ExitCode == 6 {
		return sandbox.ErrSandboxFileConflict
	}
	if res == nil || res.ExitCode != 0 || res.Killed || res.Error != "" {
		return ErrWorkspaceUnavailable
	}
	return nil
}

type boundedWebReader interface {
	ReadSessionFileBounded(context.Context, string, string, int64) ([]byte, error)
}

func (w *webWorkspaceTools) scan(ctx context.Context, l *webLiveSession, base *WorkspaceManifest, aliases map[string]string, visit func(string, []byte) error) error {
	entries, err := w.listWorkspaceFiles(ctx)
	if err != nil {
		return err
	}
	reader, ok := w.SessionFileStore.(boundedWebReader)
	if !ok {
		return ErrWorkspaceUnavailable
	}
	maxProj, maxFile := effectiveIMProjectLimits(ctx)
	var total int64
	count := 0
	seen := make(map[string]string)
	for _, entry := range entries {
		rel, under := strings.CutPrefix(entry.Path, sandbox.SessionWorkspaceRoot+"/")
		if entry.Type != sandbox.RemoteEntryFile || !under || !w.isLegacyPopulated(rel) {
			continue
		}
		rel, err = workspace.IMWorkspaceRelative(entry.Path)
		if err != nil || w.excluded(rel) || !restorableProjectPath(rel) {
			return ErrWorkspaceManifest
		}
		if entry.Size < 0 || entry.Size > maxFile || entry.Size > maxProj-total {
			return sandbox.ErrIMProjectCapacity
		}
		count++
		if count > sandbox.IMMaxProjectFiles {
			return sandbox.ErrIMProjectCapacity
		}
		total += entry.Size
		data, err := reader.ReadSessionFileBounded(ctx, w.sid, entry.Path, max(1, entry.Size))
		if err != nil {
			return err
		}
		if int64(len(data)) != entry.Size {
			return ErrWorkspaceConflict
		}
		digest := workspaceDigest(data)
		if entry.Path == sandbox.SessionWorkspaceRoot+"/project/"+rel {
			aliases[rel] = digest
			// A leftover physical copy is not a new edit, even after the
			// canonical file has advanced beyond the old baseline.
			if l.staleAliases[rel] == digest {
				continue
			}
			delete(l.staleAliases, rel)
		}
		if prior, ok := seen[rel]; ok {
			original, _ := projectFile(base, rel)
			if prior == digest || digest == original.SHA256 {
				continue
			}
			if prior != original.SHA256 {
				return sandbox.ErrSandboxFileConflict
			}
			// The first visit was the unchanged baseline. Replace its lookup
			// digest or stage the changed copy, independent of listing order.
		}
		seen[rel] = digest
		if err := visit(rel, data); err != nil {
			return err
		}
	}
	for rel := range l.staleAliases {
		if _, present := aliases[rel]; !present {
			delete(l.staleAliases, rel)
		}
	}
	return nil
}

func stageWebFile(candidate *WorkspaceManifest, file WorkspaceFile) error {
	if err := validateProjectEntry(candidate.Files, file.Path, file.Size); err != nil {
		return err
	}
	for i, f := range candidate.Files {
		if f.Path == file.Path {
			candidate.Files[i] = file
			return nil
		}
	}
	candidate.Files = append(candidate.Files, file)
	return nil
}

// Omitted files stay in the manifest. Never infer a deletion from an incomplete
// provider listing. Compare against the hydrated revision, not a newer head.
func (w *webWorkspaceTools) syncBack(ctx context.Context, l *webLiveSession, lease *terminalPresence) error {
	lost := func() bool { return lease != nil && lease.lost.Load() || l.syncLease != nil && l.syncLease.lost.Load() }
	if lost() {
		return ErrWorkspaceConflict
	}
	ctx, stop := lease.guard(ctx)
	defer stop()
	ctx, stopSync := l.syncLease.guard(ctx)
	defer stopSync()
	if err := w.verifyScope(ctx); err != nil {
		return err
	}
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	if err != nil {
		return err
	}
	var deps *types.WorkspaceSourceDeps
	var sources []types.KnowledgeOriginalRef
	var refs []types.WorkspaceSourceRef
	if l.base != nil {
		for _, f := range l.base.Files {
			deps = mergeWorkspaceDeps(deps, f.SourceDeps)
			sources = append(sources, f.Sources...)
			refs = append(refs, f.SourceRefs...)
		}
	}
	var edits []WorkspaceDeltaWithDeps
	used := map[string]bool{}
	candidate := &WorkspaceManifest{}
	if head != nil {
		candidate.Files = append(candidate.Files, head.Files...)
	}
	aliases := make(map[string]string)
	err = w.scan(ctx, l, l.base, aliases, func(rel string, data []byte) error {
		size := int64(len(data))
		digest := workspaceDigest(data)
		base, _ := projectFile(l.base, rel)
		if digest == l.unresolved[rel] && digest != base.SHA256 {
			return sandbox.ErrSandboxFileConflict
		}
		old, _ := projectFile(head, rel)
		if digest == old.SHA256 {
			return nil
		}
		if l.syncLease != nil && l.syncRefs == 0 && old.SHA256 != base.SHA256 {
			// The peer advanced this path while we held the PTY. Even a
			// return to the original bytes can be a late user edit.
			return errors.Join(ErrWorkspaceConflict, sandbox.ErrSandboxFileConflict)
		}
		if digest == base.SHA256 || digest == l.lookup[rel] {
			return nil
		}
		if l.lookup != nil {
			initial, observed := l.lookup[rel]
			if (observed || base.SHA256 != "") && initial != base.SHA256 {
				return sandbox.ErrSandboxFileConflict
			}
		}
		if old.SHA256 != base.SHA256 {
			return sandbox.ErrSandboxFileConflict
		}
		if old.FileID == "" {
			old = WorkspaceFile{FileID: allocateProjectFileID(w.ws.scope, head, used, rel), Path: rel, Kind: "file"}
		}
		old.Size = size
		if err := stageWebFile(candidate, old); err != nil {
			return err
		}
		edits = append(edits, WorkspaceDeltaWithDeps{SourceDeps: deps, WorkspaceDelta: WorkspaceDelta{
			FileID: old.FileID, Kind: old.Kind, Path: rel, Size: size, SHA256: digest, Sources: sources, SourceRefs: refs,
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		}})
		return nil
	})
	if err != nil {
		return err
	}
	// A growth can be offset by a shrink later in the provider listing.
	if err := validateProjectCapacity(candidate.Files); err != nil {
		return err
	}
	// A plain copy creates no delta. Retire its alias now, before a
	// subsequent direct edit advances the baseline past these bytes.
	for rel, digest := range aliases {
		if base, _ := projectFile(l.base, rel); digest == base.SHA256 || digest == l.staleAliases[rel] {
			if err := w.retireAlias(ctx, l, rel, digest); err != nil {
				return err
			}
			delete(aliases, rel)
		}
	}
	// A sibling direct edit could otherwise become a false new baseline for
	// bytes still visible in a second PTY. Never advance across that revision.
	if len(edits) == 0 {
		return nil
	}
	if (head == nil) != (l.base == nil) || head != nil && head.RevisionID != l.base.RevisionID {
		return ErrWorkspaceConflict
	}
	req := WorkspaceTurnRequest{OperationID: uuid.NewString(), TurnID: uuid.NewString(), LeaseID: uuid.NewString(), ReserveActualBytes: true, ExpiresAt: time.Now().UTC().Add(5 * time.Minute)}
	if head != nil {
		req.BaseRevision = head.RevisionID
		req.ExpectedRevision = head.RevisionID
		req.Runtime = head.Runtime
	}
	if err := w.verifyScope(ctx); err != nil {
		return err
	}
	fence := func(call context.Context) error {
		if lost() {
			return ErrWorkspaceConflict
		}
		return w.ws.fence(call)
	}
	turn, err := w.ws.store.BeginTurn(ctx, w.ws.scope, req, fence, w.ws.runtime)
	if err != nil {
		return err
	}
	saved, err := turn.SaveWithSourceDeps(ctx, edits)
	if err == nil {
		// A PTY (including a recovery reconnect) can see the tree before
		// the next hydration. Align canonical bytes before retiring aliases.
		if len(aliases) > 0 {
			if err := w.alignCanonical(ctx, saved, l); err != nil {
				return err
			}
		}
		l.base = saved
		if err := w.refreshTerminalBases(ctx, l); err != nil {
			return err
		}
		for _, edit := range edits {
			if alias, ok := aliases[edit.Path]; ok && alias == edit.SHA256 {
				if err := w.retireAlias(ctx, l, edit.Path, alias); err != nil {
					return err
				}
			}
			if l.lookup != nil {
				l.lookup[edit.Path] = edit.SHA256
			}
		}
	}
	return err
}

// Only remove the exact legacy copy just committed. A PTY may have edited
// or replaced the file or any parent directory during publication.
const webUnlinkAliasProgram = `import base64,fcntl,hashlib,os,stat,sys
parts=base64.b64decode(sys.argv[1]).decode().split("/")
if any(p in ("",".","..") for p in parts): sys.exit(1)
flags=os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW
parent=os.open("/workspace",flags)
for part in ["project"]+parts[:-1]:
 parent=os.open(part,flags,dir_fd=parent)
fcntl.flock(parent,fcntl.LOCK_EX|fcntl.LOCK_NB)
name=parts[-1]
fd=os.open(name,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=parent)
before=os.fstat(fd)
if not stat.S_ISREG(before.st_mode) or before.st_size>32<<20: sys.exit(1)
with os.fdopen(fd,"rb") as src:
 if hashlib.sha256(src.read((32<<20)+1)).hexdigest()!=sys.argv[2]: sys.exit(1)
 current=os.stat(name,dir_fd=parent,follow_symlinks=False)
 if os.path.samestat(before,current) and before.st_ctime_ns==current.st_ctime_ns:
  os.unlink(name,dir_fd=parent)
  print("removed")`

func (w *webWorkspaceTools) retireAlias(ctx context.Context, l *webLiveSession, rel, digest string) error {
	if err := w.removeCommittedAlias(ctx, rel, digest); err != nil {
		// A local retry may recognize these exact bytes, but only a
		// confirmed unlink permits a successful close on any replica.
		if l != nil {
			if l.staleAliases == nil {
				l.staleAliases = make(map[string]string)
			}
			l.staleAliases[rel] = digest
		}
		return errors.Join(ErrWorkspaceConflict, err)
	}
	if l != nil {
		delete(l.staleAliases, rel)
	}
	return nil
}

func (w *webWorkspaceTools) removeCommittedAlias(ctx context.Context, rel, digest string) error {
	if w.shell == nil {
		return ErrWorkspaceUnavailable
	}
	name := base64.StdEncoding.EncodeToString([]byte(rel))
	cmd := fmt.Sprintf(`for p in /usr/local/bin/python3 /usr/bin/python3; do
 [ -x "$p" ] && exec "$p" -I -B -S -c '%s' %s %s
done
exit 127`, webUnlinkAliasProgram, name, digest)
	result, err := w.shell.ExecShellCommand(ctx, w.sid, cmd, sandbox.SessionWorkspaceRoot, 5*time.Second, nil)
	if err != nil {
		return fmt.Errorf("remove committed workspace alias: %w", err)
	}
	if result == nil || result.Killed || result.Error != "" || result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != "removed" {
		return errors.New("workspace alias removal unconfirmed")
	}
	return nil
}

func (w *webWorkspaceTools) requireRunning(ctx context.Context) error {
	if check, ok := w.mgr.(interface {
		RequireRunningSessionSandbox(context.Context, string) error
	}); ok {
		err := check.RequireRunningSessionSandbox(ctx, w.sid)
		if errors.Is(err, sandbox.ErrSandboxStopped) {
			return errors.Join(sandbox.ErrSandboxPaused, err)
		}
		return err
	}
	return nil
}

func (l *webLiveSession) releaseRecoveryFallback(ctx context.Context) error {
	p := l.recoveryFallback
	l.recoveryFallback = nil
	return p.release(ctx)
}

// Release our own fallback, but never delete a shared recovery marker
// that another replica may still own.
func (l *webLiveSession) forgetRecovery(ctx context.Context) {
	if err := l.releaseRecoveryFallback(ctx); err != nil {
		logger.Warnf(ctx, "[workspace] releasing recovery fallback: %v", err)
	}
	if p := l.recoveryLease; p != nil {
		p.stopRenewal()
	}
	l.recoveryID, l.recoveryLease, l.recoveryTools = "", nil, nil
	l.unsaved, l.tainted = false, false
	l.base, l.lookup, l.unresolved, l.staleAliases = nil, nil, nil, nil
}

// Caller holds l. A failed renewal alone does not prove the peer saved.
func (l *webLiveSession) reconcileRemoteRecovery(ctx context.Context, activity interfaces.ActivityRegistry, ref interfaces.SessionRef) error {
	if l.active != 0 || (!l.unsaved && !l.tainted) || l.recoveryID == "" || activity == nil {
		return nil
	}
	items, err := activity.List(ctx, ref)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.ID == l.recoveryID {
			return nil
		}
	}
	// Registry expiry is indistinguishable from a peer's successful save.
	// Verify against the original scope, even when the next caller switched agents.
	w := l.recoveryTools
	if w == nil || w.sessionRef() != ref {
		return ErrWorkspaceConflict
	}
	if w.clearLostUnsaved(ctx, l) || (!l.tainted && w.unchangedAgainstHead(ctx, l)) {
		l.forgetRecovery(ctx)
		if l.owned && l.active == 0 && !l.unsaved {
			w.retryReclaim(ctx, l)
		}
		return nil
	}
	return w.protectRecovery(ctx, l)
}

func (w *webWorkspaceTools) unchangedAgainstHead(ctx context.Context, l *webLiveSession) bool {
	if _, ok := w.mgr.(interface {
		RequireRunningSessionSandbox(context.Context, string) error
	}); !ok {
		return false
	}
	if w.requireRunning(ctx) != nil || w.verifyScope(ctx) != nil {
		return false
	}
	if l.binding != "" {
		id, found, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
		if err != nil || !found || id != l.binding {
			return false
		}
	}
	ctx = WithSessionWorkspaceShares(types.WithSessionID(webOwnerContext(ctx), w.sid), w.shares)
	turn := w.turn
	if turn.AgentID == "" {
		pin, err := NewSessionSandboxPinner(w.ws.store.db).Read(ctx, w.sid)
		if err != nil || pin.IsZero() {
			return false
		}
		pin.TenantID = pin.TenantOr(w.ws.scope.TenantID)
		turn = webTurnIdentity{SessionID: w.sid, AgentID: w.ws.scope.AgentID, Pin: pin}
	}
	ctx = withWebWorkspaceTurn(ctx, turn)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	if err != nil {
		return false
	}
	_, clean, err := w.compareTree(ctx, l, head)
	return err == nil && clean
}

func recoveryScopeTitle(scope WorkspaceScope) string {
	return "scope:" + workspaceScopeDigest(scope)
}

func (w *webWorkspaceTools) adoptRecovery(l *webLiveSession, item interfaces.BackgroundActivity) error {
	binding, ok := strings.CutPrefix(item.ID, "unsaved_")
	if item.Kind != interfaces.ActivityKindSandboxTerminalRecovery || item.Title != recoveryScopeTitle(w.ws.scope) || !ok || binding == "" {
		return ErrWorkspaceConflict
	}
	l.recoveryID = item.ID
	l.recoveryTools = w
	l.unsaved = true
	l.scope = w.ws.scope
	l.base = nil
	l.lookup = nil
	l.binding = ""
	if item.ID != "unsaved_web" {
		l.binding = binding
	}
	return nil
}

func (w *webWorkspaceTools) clearRecovery(ctx context.Context, l *webLiveSession) error {
	if l.recoveryID == "" && l.recoveryLease == nil && l.recoveryFallback == nil {
		return nil
	}
	return l.clearRecovery(ctx, w.activity, w.sessionRef())
}

// The lease may have been registered by a different tool on this replica,
// or adopted by ID after reconnecting to a different replica.
func (l *webLiveSession) clearRecovery(ctx context.Context, registry interfaces.ActivityRegistry, ref interfaces.SessionRef) error {
	if p := l.recoveryLease; p != nil {
		l.recoveryLease = nil
		if err := p.release(ctx); err != nil {
			return err
		}
	} else if l.recoveryID != "" && registry != nil {
		if err := registry.Remove(ctx, ref, l.recoveryID); err != nil {
			return err
		}
	}
	l.recoveryID = ""
	l.recoveryTools = nil
	return l.releaseRecoveryFallback(ctx)
}

// Transfer the still-renewing shell/job or last-PTY lease to recovery.
// Only release it once the shared recovery entry exists or the tree is gone.
func (w *webWorkspaceTools) retainSyncForRecovery(ctx context.Context, l *webLiveSession, p *terminalPresence) {
	l.recoveryFallback = p
	p.retained.Store(true)
	go func() {
		interval := 2 * time.Second
		if w.recoveryRenewEvery > 0 {
			interval = min(interval, w.recoveryRenewEvery)
		}
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-tick.C:
			}
			l.Lock()
			if l.recoveryFallback != p {
				l.Unlock()
				return
			}
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if w.clearLostUnsaved(call, l) {
				webSessions.Lock()
				l.pruneLocked(w.sid)
				webSessions.Unlock()
			} else if err := w.protectRecovery(call, l); err != nil {
				logger.Warnf(call, "[workspace] retry recovery handoff: %v", err)
			}
			cancel()
			l.Unlock()
		}
	}()
}

func (w *webWorkspaceTools) protectRecovery(ctx context.Context, l *webLiveSession) error {
	if w.activity == nil {
		return nil
	}
	id := l.recoveryID
	if id == "" {
		// Only advertise the binding verified at join, never one first
		// discovered after a failed save.
		id = "unsaved_web"
		if l.binding != "" {
			id = "unsaved_" + l.binding
		}
	}
	p, err := w.addPresence(ctx, interfaces.ActivityKindSandboxTerminalRecovery, id, recoveryScopeTitle(w.ws.scope), recoveryLeaseTTL, 0)
	if err != nil {
		return err
	}
	// Add refreshes the deterministic ID. Retire only the previous local
	// timer, without removing the new registration during a repeated conflict.
	if old := l.recoveryLease; old != nil {
		old.stopRenewal()
	}
	l.recoveryID, l.recoveryLease, l.recoveryTools = id, p, w
	p.renewEvery = w.recoveryRenewEvery
	p.checkRecovery = func(call context.Context) {
		// Never wait behind a long hydration or sync while holding a lease.
		if !l.TryLock() {
			return
		}
		defer l.Unlock()
		if l.recoveryLease == p && w.clearLostUnsaved(call, l) {
			webSessions.Lock()
			l.pruneLocked(w.sid)
			webSessions.Unlock()
		}
	}
	go func() {
		defer p.cancelLoss()
		p.maintain(context.WithoutCancel(ctx), func() {
			l.Lock()
			defer l.Unlock()
			if l.recoveryLease != p || l.recoveryID != p.id {
				return
			}
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if err := l.reconcileRemoteRecovery(call, p.registry, p.ref); err != nil {
				logger.Warnf(call, "[workspace] cannot confirm recovery resolution: %v", err)
				return
			}
			webSessions.Lock()
			l.pruneLocked(w.sid)
			webSessions.Unlock()
		})
	}()
	return l.releaseRecoveryFallback(ctx)
}

// A paused machine still owns its edits. Never infer loss from a transient
// provider error or treat a replacement as the old recovery tree.
func (w *webWorkspaceTools) clearLostUnsaved(ctx context.Context, l *webLiveSession) bool {
	if (!l.unsaved && !l.tainted) || l.active != 0 {
		return false
	}
	running := w.requireRunning(ctx)
	if running != nil && !errors.Is(running, sandbox.ErrNoLiveSessionSandbox) {
		return false
	}
	lost := errors.Is(running, sandbox.ErrNoLiveSessionSandbox)
	id, found, err := boundSandboxIDChecked(ctx, w.mgr, w.sid)
	if err != nil {
		return false
	}
	// Legacy managers cannot distinguish a lookup failure from absence.
	lost = lost || (l.binding != "" && found && id != "" && id != l.binding)
	if !lost {
		return false
	}
	if err := w.clearRecovery(ctx, l); err != nil {
		logger.Warnf(ctx, "[workspace] cannot clear recovery activity: %v", err)
		return false
	}
	if l.unsaved {
		logger.Warnf(ctx, "[workspace] provider reclaimed retained sandbox; unsaved changes cannot be recovered")
	}
	l.unsaved, l.owned, l.binding = false, false, ""
	l.reclaimDelay = 0
	l.tainted, l.staleAliases = false, nil
	l.base, l.lookup, l.unresolved = nil, nil, nil
	return true
}

// A foreign binding can only be recycled before adding our own activity:
// the provider's exclusive lock rejects every live lease, including ours.
// prepareScope still verifies the tree after registration.
func (w *webWorkspaceTools) recycleBeforeLease(ctx context.Context, l *webLiveSession) (bool, error) {
	if l.tainted && !w.clearLostUnsaved(ctx, l) {
		return false, ErrWorkspaceConflict
	}
	if l.active != 0 || l.unsaved {
		return false, nil
	}
	if err := w.requireRunning(ctx); err != nil {
		if errors.Is(err, sandbox.ErrNoLiveSessionSandbox) || errors.Is(err, sandbox.ErrSandboxPaused) {
			return false, nil
		}
		return false, err
	}
	stat, err := w.SessionFileStore.StatSessionFile(ctx, w.sid, w.layout.Root+"/"+webScopeFile)
	if sandbox.IsRemoteNotFound(err) || errors.Is(err, os.ErrNotExist) || err == nil && stat == nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	marker, err := w.readScope(ctx)
	if err != nil || marker == workspaceScopeDigest(w.ws.scope) {
		return false, err
	}
	if _, err := w.ws.manifest(ctx, w.ws.scope, ""); err != nil {
		return false, err
	}
	destroy := func() error { return w.destroyIdle(ctx, l.binding, marker) }
	err = destroy()
	if errors.Is(err, sandbox.ErrSessionTurnActive) {
		if holder := ownWebTurn(ctx, w.sid); holder != nil {
			err = holder.pauseDuring(ctx, destroy)
		}
	}
	if err != nil {
		return false, errors.Join(ErrWorkspaceConflict, err)
	}
	l.binding = ""
	l.staleAliases = nil
	return true, nil
}

// Stage on the same tree that the first shell will use. Do not hydrate
// persistent files here or infer a new scope from a populated legacy tree.
func (w *webWorkspaceTools) ensureCleanScopeBeforeStage(ctx context.Context) error {
	if w.ws == nil {
		return ErrWorkspaceUnavailable
	}
	call, err := w.caller(ctx, w.sid)
	if err != nil {
		return err
	}
	l := lockWebSession(w.sid)
	defer l.release(w.sid)
	if err := l.reconcileRemoteRecovery(call, w.activity, w.sessionRef()); err != nil {
		return err
	}
	if l.unsaved || l.tainted {
		return ErrWorkspaceConflict
	}
	if l.active != 0 {
		// An existing holder already prepared the tree. Never recycle it.
		if l.scope != w.ws.scope {
			return ErrWorkspaceConflict
		}
		return w.verifyScope(call)
	}
	if w.activity != nil {
		items, err := w.activity.List(call, w.sessionRef())
		if err != nil {
			return err
		}
		if len(items) > 0 {
			// A live peer already owns the tree. Only reuse its input
			// directory when the container is running in this exact scope.
			for _, item := range items {
				switch item.Kind {
				case interfaces.ActivityKindSandboxTerminalRecovery, interfaces.ActivityKindSandboxWorkspaceSync:
					return ErrWorkspaceConflict
				}
			}
			if err := w.requireRunning(call); err != nil {
				return errors.Join(ErrWorkspaceConflict, err)
			}
			return w.verifyScope(call)
		}
	}
	if err := w.resolveBeforeLease(call); err != nil {
		return err
	}
	recycled, err := w.recycleBeforeLease(call, l)
	if err != nil || recycled {
		return err
	}
	_, err = w.inspectScopeTree(call, l)
	return err
}

func (w *webWorkspaceTools) resolveBeforeLease(ctx context.Context) error {
	if _, err := w.ws.manifest(ctx, w.ws.scope, ""); err != nil {
		return err
	}
	if w.shell == nil {
		return nil
	}
	result, err := w.shell.ExecShellCommand(ctx, w.sid, "true", w.layout.Root, time.Minute, nil)
	if err != nil {
		return err
	}
	if result == nil || result.ExitCode != 0 || result.Killed || result.Error != "" {
		return ErrWorkspaceUnavailable
	}
	return nil
}

func (w *webWorkspaceTools) begin(ctx context.Context) error {
	_, err := w.beginBound(ctx)
	return err
}

func (w *webWorkspaceTools) beginBound(ctx context.Context) (string, error) {
	l := lockWebSession(w.sid)
	defer l.release(w.sid)
	if err := w.beginLocked(ctx, l); err != nil {
		return "", err
	}
	return l.binding, nil
}

// A remote shell may join only PTYs that agree on one server-published
// baseline. Check again after acquiring the sole publication lease.
func (w *webWorkspaceTools) shellPeerTitle(ctx context.Context, l *webLiveSession, ownID string) (string, error) {
	items, err := w.activity.List(ctx, w.sessionRef())
	if err != nil {
		return "", err
	}
	var title string
	held := ownID == ""
	for _, item := range items {
		switch item.Kind {
		case interfaces.ActivityKindSandboxWorkspaceSync:
			if ownID == "" || item.ID != ownID {
				return "", ErrWorkspaceConflict
			}
			held = true
		case interfaces.ActivityKindSandboxTerminal:
			if _, ok := parseTerminalBaseTitle(item.Title); !ok || (title != "" && title != item.Title) {
				return "", ErrWorkspaceConflict
			}
			title = item.Title
		case interfaces.ActivityKindSandboxTerminalRecovery:
			// Only discard an obsolete recovery before acquiring the lease.
			remote := &webLiveSession{}
			if ownID != "" || l.unsaved || w.adoptRecovery(remote, item) != nil || !w.clearLostUnsaved(ctx, remote) {
				return "", ErrWorkspaceConflict
			}
		default:
			return "", ErrWorkspaceConflict
		}
	}
	if !held {
		return "", ErrWorkspaceConflict
	}
	return title, nil
}

func (w *webWorkspaceTools) beginLocked(ctx context.Context, l *webLiveSession) error {
	if w.ws == nil {
		return ErrWorkspaceUnavailable
	}
	if err := l.reconcileRemoteRecovery(ctx, w.activity, w.sessionRef()); err != nil {
		return err
	}
	if err := w.resolvePendingProvision(ctx, l); err != nil {
		return err
	}
	// Match the shared lease limit even with a process-local registry.
	if l.syncRefs > 0 || l.aborted || (l.tainted && !w.clearLostUnsaved(ctx, l)) {
		return ErrWorkspaceConflict
	}
	if l.active == 0 && l.unsaved {
		if !w.clearLostUnsaved(ctx, l) {
			if err := w.requireRunning(ctx); err != nil {
				return err
			}
		}
	}
	var peerTitle string
	if l.active == 0 && w.activity != nil {
		title, err := w.shellPeerTitle(ctx, l, "")
		if err != nil {
			return err
		}
		peerTitle = title
	}
	if peerTitle != "" {
		if w.requireRunning(ctx) != nil || w.verifyScope(ctx) != nil {
			return ErrWorkspaceConflict
		}
	} else {
		// Resolve before inspecting an idle tree. The provider may recover
		// an orphan or spend the turn's one stale-image rebuild.
		if l.active == 0 && !l.unsaved && w.shell != nil {
			if err := w.resolveBeforeLease(ctx); err != nil {
				return err
			}
		}
		if _, err := w.recycleBeforeLease(ctx, l); err != nil {
			return err
		}
	}
	var lease *terminalPresence
	var err error
	if w.activity != nil {
		lease, err = w.registerPresence(ctx, interfaces.ActivityKindSandboxWorkspaceSync, "sync_", 1)
		if errors.Is(err, interfaces.ErrActivityLimit) {
			return ErrWorkspaceConflict
		}
		if err != nil {
			return err
		}
		if l.active == 0 {
			var current string
			current, err = w.shellPeerTitle(ctx, l, lease.id)
			if err == nil && current != peerTitle {
				err = ErrWorkspaceConflict
			}
		}
	}
	if err == nil {
		if lease != nil {
			lease.renewEvery = w.recoveryRenewEvery
			go lease.maintain(context.WithoutCancel(ctx), nil)
		}
		call, stop := lease.guard(ctx)
		// A peer shell may have published a newer baseline since our
		// local terminal opened. Use it for local commands as well.
		if lease != nil && l.active > 0 {
			for p := range l.terminals {
				err = w.reloadTerminalBase(call, l, p)
				if err != nil {
					break
				}
			}
		}
		if err == nil {
			err = w.joinWithTerminalBase(call, l, true, peerTitle, true)
		}
		if err == nil {
			id, found, lookupErr := boundSandboxIDChecked(call, w.mgr, w.sid)
			_, checked := w.mgr.(checkedBoundSandbox)
			_, legacy := w.mgr.(webBinding)
			switch {
			case lookupErr != nil:
				err = lookupErr
			case (checked || legacy) && (!found || id == ""):
				err = sandbox.ErrBoundSandboxChanged
			case found:
				// Recheck the marker after selecting the handle. The actual
				// command must use this binding without resolving a successor.
				if err = w.verifyScope(call); err == nil {
					l.binding = id
				}
			}
			if err == nil {
				err = w.pruneDeferredInputs(call)
			}
			if err != nil {
				l.active--
			}
		}
		stop()
	}
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return errors.Join(err, lease.release(cleanup))
	}
	if lease != nil {
		l.syncLease = lease
	}
	l.syncRefs++
	return nil
}

func (w *webWorkspaceTools) finish(ctx context.Context, err error) error {
	l := lockWebSession(w.sid)
	defer l.release(w.sid)
	return w.finishSyncLocked(ctx, l, err)
}

func (w *webWorkspaceTools) finishSyncLocked(ctx context.Context, l *webLiveSession, err error) error {
	l.syncRefs--
	lease := l.syncLease
	l.syncLease = nil
	return w.finishHolderLocked(ctx, l, err, lease)
}

func (w *webWorkspaceTools) finishTerminal(ctx context.Context, denied error, lease *terminalPresence) error {
	l := lockWebSession(w.sid)
	defer l.release(w.sid)
	return w.finishLocked(ctx, l, denied, lease)
}

func (w *webWorkspaceTools) finishLocked(ctx context.Context, l *webLiveSession, denied error, lease *terminalPresence) error {
	delete(l.terminals, lease)
	if lease == nil && l.active > 1 && l.syncRefs == 0 && denied == nil && !l.aborted && !l.tainted {
		// No shared registry: the remaining local PTY owns the final scan.
		l.active--
		return ErrTerminalSaveDeferred
	}
	if l.syncRefs == 0 && lease != nil && w.activity != nil && denied == nil && !l.aborted {
		peer, err := w.claimTerminalSync(ctx, l, lease)
		if peer {
			l.active--
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if l.active == 0 && l.owned && !l.unsaved {
				w.retryReclaim(ctx, l)
			}
			if err := errors.Join(err, l.releaseTerminalSync(cleanup), lease.release(cleanup)); err != nil {
				return err
			}
			return ErrTerminalSaveDeferred
		}
		if err != nil {
			denied = errors.Join(ErrWorkspaceConflict, err)
		}
	}
	return w.finishHolderLocked(ctx, l, denied, lease)
}

// Serialize the handoff: only the exclusive sync holder can remove its PTY
// and decide whether another PTY remains. Two closers cannot defer to each other.
func (w *webWorkspaceTools) claimTerminalSync(ctx context.Context, l *webLiveSession, pty *terminalPresence) (peer bool, err error) {
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		items, err := w.activity.List(wait, w.sessionRef())
		if err != nil {
			return false, err
		}
		if err := wait.Err(); err != nil {
			return false, err
		}
		for _, item := range items {
			if item.Kind == interfaces.ActivityKindSandboxTerminalRecovery && item.ID != l.recoveryID {
				return true, ErrWorkspaceConflict
			}
		}
		if l.syncLease != nil {
			for _, item := range items {
				if item.Kind == interfaces.ActivityKindSandboxTerminal {
					return true, nil
				}
			}
			return false, nil
		}
		syncLease, err := w.registerPresence(wait, interfaces.ActivityKindSandboxWorkspaceSync, "close_", 1)
		if err == nil {
			l.syncLease = syncLease
			syncLease.renewEvery = w.recoveryRenewEvery
			go syncLease.maintain(context.WithoutCancel(ctx), nil)
			// A peer may have updated our baseline while we waited. Read
			// our own lease under the exclusive lock before removing it.
			if err := w.reloadTerminalBase(wait, l, pty); err != nil {
				return false, err
			}
			if err := pty.release(wait); err != nil {
				return false, err
			}
			continue // List again under the sync lease, after removing our PTY.
		}
		if !errors.Is(err, interfaces.ErrActivityLimit) {
			return false, err
		}
		select {
		case <-wait.Done():
			return false, wait.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

// A terminal's additional sync lease spans the scan and recovery handoff,
// but must be gone before checking whether the container can be reclaimed.
func (l *webLiveSession) releaseTerminalSync(ctx context.Context) error {
	lease := l.syncLease
	l.syncLease = nil
	return lease.release(ctx)
}

// Provider interruptions may be carried entirely in ExecuteResult. Preserve
// that API while treating incomplete output as unsafe to publish.
var (
	errProviderInterrupted   = errors.New("workspace: shell interrupted")
	errBackgroundInterrupted = errors.New("workspace: interrupted background job")
)

// A cancelled job with a verified, unchanged tree has nothing to recover.
// Never publish its output or unblock another writer on an uncertain read.
func (w *webWorkspaceTools) unchangedAfterJob(ctx context.Context, l *webLiveSession) bool {
	if w.requireRunning(ctx) != nil || w.verifyScope(ctx) != nil {
		return false
	}
	remaining := 0
	if l.base != nil {
		remaining = len(l.base.Files)
	}
	err := w.scan(ctx, l, l.base, make(map[string]string), func(rel string, data []byte) error {
		base, ok := projectFile(l.base, rel)
		if !ok || workspaceDigest(data) != base.SHA256 {
			return ErrWorkspaceConflict
		}
		remaining--
		return nil
	})
	return err == nil && remaining == 0
}

func (w *webWorkspaceTools) finishHolderLocked(ctx context.Context, l *webLiveSession, denied error, lease *terminalPresence) error {
	l.active--
	reported := denied
	if denied == errProviderInterrupted {
		reported = nil
	}
	if (lease != nil && lease.lost.Load() || l.syncLease != nil && l.syncLease.lost.Load()) && !errors.Is(denied, ErrTerminalAuthDenied) {
		denied = ErrWorkspaceConflict
		reported = errors.Join(reported, ErrWorkspaceConflict)
	}
	// Any remaining holder, including a PTY, can still see partial output.
	// Require an explicit recovery after the last holder disconnects.
	if errors.Is(denied, ErrTerminalAuthDenied) {
		// Revocation invalidates the entire tree, including a sandbox
		// originally provisioned by chat. No peer may publish its bytes.
		l.owned, l.tainted = true, true
		l.staleAliases = nil
	}
	if l.active > 0 && denied != nil {
		l.aborted = true
	}
	if (l.aborted || l.tainted) && denied == nil {
		denied, reported = ErrWorkspaceConflict, ErrWorkspaceConflict
	}
	if l.syncRefs > 0 {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := errors.Join(reported, lease.release(cleanup)); err != nil {
			return err
		}
		return ErrTerminalSaveDeferred
	}
	var syncErr error
	if denied == nil {
		syncErr = w.syncBack(ctx, l, lease)
		if lease != nil && lease.lost.Load() || l.syncLease != nil && l.syncLease.lost.Load() {
			syncErr = ErrWorkspaceConflict
		}
		if syncErr != nil {
			logger.Warnf(ctx, "[workspace] changes not saved; retaining sandbox for recovery: %v", syncErr)
		}
	}
	// Verify interrupted commands even after their request has been cancelled.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	interrupted := denied == errBackgroundInterrupted || denied == errProviderInterrupted ||
		errors.Is(denied, context.Canceled) || errors.Is(denied, context.DeadlineExceeded)
	cleanJob := interrupted && TerminalCloseError(ctx) == nil && !errors.Is(denied, ErrWorkspaceConflict) && l.active == 0 && !l.unsaved && !l.aborted && !l.tainted && w.unchangedAfterJob(cleanup, l)
	l.unsaved = !l.tainted && !cleanJob && (syncErr != nil || denied != nil)
	if l.active == 0 {
		defer func() { l.aborted = false }()
	}
	// Hand off the lease without a gap. Registry cleanup must outlive
	// cancellation of a tool or the closing request.
	var recoveryErr error
	if l.unsaved {
		recoveryErr = w.protectRecovery(cleanup, l)
		if recoveryErr != nil && l.recoveryFallback == nil {
			// A closing terminal has already released its PTY under
			// l.syncLease. A shell passes the sync lease directly.
			if l.syncLease != nil {
				w.retainSyncForRecovery(cleanup, l, l.syncLease)
				l.syncLease = nil
			} else if lease != nil {
				w.retainSyncForRecovery(cleanup, l, lease)
				lease = nil
			}
		}
	} else {
		l.unresolved = nil
		recoveryErr = w.clearRecovery(cleanup, l)
	}
	err := errors.Join(reported, syncErr, recoveryErr, l.releaseTerminalSync(cleanup), lease.release(cleanup))
	if l.active == 0 && l.owned && !l.unsaved {
		reclaimErr := w.reclaim(cleanup, l)
		if err == nil && reclaimErr != nil {
			return &TerminalReclaimError{Err: reclaimErr}
		}
		return errors.Join(err, reclaimErr)
	}
	return err
}

func (w *webWorkspaceTools) remote(ctx context.Context, run func(context.Context, string) (interrupted bool, execErr error)) (err error) {
	expectedID, err := w.beginBound(ctx)
	if err != nil {
		return err
	}
	interrupted := true
	defer func() {
		denied := ctx.Err()
		if denied == nil && interrupted {
			denied = errProviderInterrupted
		}
		if finishErr := w.finish(ctx, denied); finishErr != nil {
			err = errors.Join(err, finishErr)
		}
	}()
	l := lockWebSession(w.sid)
	runCtx, cancelRun := l.syncLease.guard(ctx)
	l.release(w.sid)
	defer cancelRun()
	if err := runCtx.Err(); err != nil {
		return err
	}
	interrupted, err = run(runCtx, expectedID)
	return err
}

func (w *webWorkspaceTools) ExecShellCommand(ctx context.Context, sid, cmd, dir string, timeout time.Duration, env map[string]string) (*sandbox.ExecuteResult, error) {
	res, _, err := w.ExecShellCommandWithOutputSnapshot(ctx, sid, cmd, sandbox.ShellExecOptions{WorkDir: dir, Timeout: timeout, Env: env}, "")
	return res, err
}

func (w *webWorkspaceTools) ExecShellCommandWithOutputSnapshot(ctx context.Context, sid, cmd string, opts sandbox.ShellExecOptions, dir string) (result *sandbox.ExecuteResult, snapshot *sandbox.ShellOutputSnapshot, err error) {
	call, err := w.caller(ctx, sid)
	if err != nil {
		return nil, nil, err
	}
	err = w.remote(call, func(call context.Context, expectedID string) (bool, error) {
		if expectedID != "" {
			if opts.ExpectedSandboxID != "" && opts.ExpectedSandboxID != expectedID {
				return true, sandbox.ErrBoundSandboxChanged
			}
			opts.ExpectedSandboxID = expectedID
		}
		var e error
		executor, options := w.shell.(sandbox.SessionInstallShellExecutor)
		combined, snapshots := w.shell.(interface {
			ExecShellCommandWithOutputSnapshot(context.Context, string, string, sandbox.ShellExecOptions, string) (*sandbox.ExecuteResult, *sandbox.ShellOutputSnapshot, error)
		})
		switch {
		case options && (dir == "" || !snapshots):
			result, e = executor.ExecShellCommandWithOptions(call, sid, cmd, opts)
		case snapshots:
			result, snapshot, e = combined.ExecShellCommandWithOutputSnapshot(call, sid, cmd, opts, dir)
		default:
			result, e = w.shell.ExecShellCommand(call, sid, cmd, opts.WorkDir, opts.Timeout, opts.Env)
		}
		return e != nil || result == nil || result.Killed || strings.TrimSpace(result.Error) != "", e
	})
	return result, snapshot, err
}

type webShellJobs interface {
	tools.ShellJobSubmitter
	Status(context.Context, interfaces.SessionRef, []string, interfaces.StatusOptions) ([]interfaces.WorkResult, error)
	EndShellJobRun(interfaces.SessionRef, string)
	HoldSkillEnvCapture(context.Context, interfaces.SessionRef, string, func(context.Context))
}
type webJobSubmitter struct {
	webShellJobs
	web *webWorkspaceTools
}

func (s webJobSubmitter) SubmitShellJob(ctx context.Context, ref interfaces.SessionRef, req tools.ShellJobSubmitRequest) (tools.ShellJobSubmission, error) {
	call, err := s.web.caller(ctx, ref.SessionID)
	if err != nil {
		return tools.ShellJobSubmission{}, err
	}
	expectedID, err := s.web.beginBound(call)
	if err != nil {
		return tools.ShellJobSubmission{}, err
	}
	// The tool's lookup-only probe cannot inspect a stopped container.
	// Retry after resume, before the job can create any new output.
	if !req.OutputSeen && strings.TrimSpace(req.OutputDir) != "" {
		entries, listErr := s.web.SessionFileStore.ListSessionFiles(call, ref.SessionID, req.OutputDir)
		switch {
		case listErr == nil:
			req.OutputBefore, req.OutputSeen = sandbox.StampsFromEntries(entries)
		case sandbox.IsRemoteNotFound(listErr):
			req.OutputBefore, req.OutputSeen = nil, true
		}
	}
	holder, hooked := s.webShellJobs.(interface {
		HoldWorkspaceSync(context.Context, interfaces.SessionRef, string, func(context.Context, string) error)
	})
	var once sync.Once
	var syncErr error
	settle := func(_ context.Context, state string) error {
		once.Do(func() {
			syncCtx, cancel := context.WithTimeout(context.WithoutCancel(call), time.Minute)
			defer cancel()
			var interrupted error
			if state != interfaces.WorkStateSucceeded && state != interfaces.WorkStateFailed {
				interrupted = errBackgroundInterrupted
			}
			syncErr = s.web.finish(syncCtx, interrupted)
		})
		return syncErr
	}
	submitCtx := call
	if expectedID != "" {
		submitCtx = context.WithValue(submitCtx, workspaceExpectedSandboxKey{}, expectedID)
	}
	if hooked {
		submitCtx = context.WithValue(submitCtx, workspaceSyncKey{}, settle)
	}
	sub, err := s.webShellJobs.SubmitShellJob(submitCtx, ref, req)
	if err != nil {
		state := interfaces.WorkStateFailed
		if call.Err() != nil || expectedID != "" {
			state = interfaces.WorkStateLost
		}
		return sub, errors.Join(err, settle(call, state))
	}
	if !sub.Background {
		if jobs, ok := s.webShellJobs.(*ShellJobService); ok {
			jobs.applyWorkspaceSync(call, ref, sub.Result.ID, &sub.Result)
		}
		return sub, settle(call, sub.Result.State)
	}
	// Background job logs outlive workspace publication. Leave this
	// binding to normal idle management, unless revocation quarantined it.
	l := lockWebSession(s.web.sid)
	if !l.tainted && (expectedID == "" || l.binding == expectedID) {
		l.owned = false
	}
	l.release(s.web.sid)
	if hooked {
		holder.HoldWorkspaceSync(call, ref, sub.Result.ID, settle)
		if sub.Result.Terminal {
			if jobs, ok := s.webShellJobs.(*ShellJobService); ok {
				jobs.applyWorkspaceSync(call, ref, sub.Result.ID, &sub.Result)
			}
		}
		return sub, nil
	}
	go s.wait(context.WithoutCancel(call), ref, sub.Result.ID)
	return sub, nil
}

func (s webJobSubmitter) wait(ctx context.Context, ref interfaces.SessionRef, id string) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	failures := 0
	for range tick.C {
		poll, cancel := context.WithTimeout(ctx, 10*time.Second)
		status, err := s.Status(poll, ref, []string{id}, interfaces.StatusOptions{Detailed: true})
		cancel()
		if errors.Is(err, interfaces.ErrWorkNotFound) {
			err = nil
		} else if err != nil || len(status) != 1 || (!status[0].Terminal && status[0].State == interfaces.WorkStateUnknown) {
			failures++
			if failures <= 5 {
				continue
			}
			if err == nil {
				err = errors.New("workspace: background status unavailable")
			}
		} else {
			failures = 0
			if !status[0].Terminal {
				continue
			}
		}
		done, cancel := context.WithTimeout(ctx, time.Minute)
		if err := s.web.finish(done, err); err != nil {
			logger.Warnf(ctx, "[workspace] background sync failed: %v", err)
		}
		cancel()
		return
	}
}
