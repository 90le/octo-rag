package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type (
	sessionWorkspaceKey    struct{}
	directPreflightKey     struct{}
	parentOriginalProofKey struct{}
	parentOriginalProof    func(context.Context) context.Context
)

// A proposal is private to a single invocation until all trailing checks
// pass. In particular, rejected overwrites cannot erase a prior mirror.
type directWorkspaceOp struct {
	decision WorkspaceDecision
	proposal *stagedDirectFile
}

type stagedDirectFile struct {
	sandbox.IMProjectFile
	Data     []byte
	Mirrored bool
}

// ErrIMWorkspaceHydrationFailed marks a non-revocation workspace container
// hydration failure (e.g. Docker transfer/storage I/O error). Container tools
// become unavailable for the remainder of the turn while allowing the model
// to return a plain-text answer if no workspace mutations or attachments exist.
var ErrIMWorkspaceHydrationFailed = errors.Join(errors.New("im workspace hydration failed"), ErrWorkspaceUnavailable)

func isIMWorkspaceRevocationError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrWorkspaceSourceProvenance) ||
		errors.Is(err, types.ErrIMSandboxDenied) ||
		errors.Is(err, types.ErrIMWorkspaceLeaseLost) ||
		errors.Is(err, context.Canceled)
}

// SessionWorkspaceFileStore serializes in-memory edits with first hydration.
// The durable base and the original reservation stay unchanged until Finish.
type SessionWorkspaceFileStore struct {
	mu                   sync.Mutex
	owner                *IMProjectTurn
	db                   *gorm.DB
	service              *SessionWorkspaceService
	staged               map[string]stagedDirectFile
	hydrated             bool
	legacy               bool
	failed               atomic.Bool
	containerUnavailable atomic.Bool
	cause                atomic.Pointer[error]
	closed               atomic.Bool
	// Admission and drain never wait on the tree lock or on backend I/O.
	stateMu  sync.Mutex
	inFlight int
	idle     chan struct{}
}

func sessionFiles(ctx context.Context) *SessionWorkspaceFileStore {
	d, _ := ctx.Value(sessionWorkspaceKey{}).(*SessionWorkspaceFileStore)
	return d
}

func hasLegacyReservedProjectPath(m *WorkspaceManifest) bool {
	return m != nil && slices.ContainsFunc(m.Files, func(f WorkspaceFile) bool { return workspace.LegacyProjectPrefix(f.Path) })
}

// Grandfather only actual base members. Never allow new reserved paths
// through the alias, even after the working copy has moved into Docker.
func (d *SessionWorkspaceFileStore) validMember(rel string) bool {
	if !restorableProjectPath(rel) {
		return false
	}
	if !workspace.LegacyProjectPrefix(rel) {
		return true
	}
	_, ok := projectFile(d.owner.base, rel)
	return d.legacy && ok
}

func (d *SessionWorkspaceFileStore) relative(file string) (string, error) {
	rel, err := workspace.IMWorkspaceRelativeIn(file, d.legacy)
	if err != nil || !d.validMember(rel) {
		return "", ErrWorkspaceManifest
	}
	return rel, nil
}

func newSessionWorkspaceFileStore(t *IMProjectTurn) *SessionWorkspaceFileStore {
	// Reuse SQL plans, never authorization results, across small file calls.
	db := t.store.db.Session(&gorm.Session{PrepareStmt: true})
	return &SessionWorkspaceFileStore{owner: t, legacy: hasLegacyReservedProjectPath(t.base), db: db, staged: make(map[string]stagedDirectFile), service: &SessionWorkspaceService{
		store: t.store, scope: t.scope, runtime: t.turn.runtime,
		fence: func(ctx context.Context) error {
			if types.CheckSharedSandboxCaller(ctx) != nil || t.grant.TurnBarrier.CheckLease(ctx) != nil {
				return ErrWorkspaceUnavailable
			}
			return nil
		},
	}}
}

func (d *SessionWorkspaceFileStore) closeWrites() { d.closed.Store(true) }

func (d *SessionWorkspaceFileStore) beginDirect() bool {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	if d.closed.Load() {
		return false
	}
	if d.inFlight == 0 {
		d.idle = make(chan struct{})
	}
	d.inFlight++
	return true
}

func (d *SessionWorkspaceFileStore) endDirect() {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	d.inFlight--
	if d.inFlight == 0 {
		close(d.idle)
	}
}

// After closeWrites no new operations can join the current generation.
func (d *SessionWorkspaceFileStore) waitDirect(ctx context.Context) error {
	d.stateMu.Lock()
	idle := d.idle
	d.stateMu.Unlock()
	if idle == nil {
		return ctx.Err()
	}
	select {
	case <-d.owner.abortCh:
		return ErrWorkspaceConflict
	case <-idle:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// tree is called with mu held or after the write seal. No staged bytes
// or catalog handles are exposed through the directory listing.
func (d *SessionWorkspaceFileStore) tree() *WorkspaceManifest {
	t := d.owner
	if len(d.staged) == 0 {
		return t.base
	}
	tree := &WorkspaceManifest{}
	if t.base != nil {
		for _, f := range t.base.Files {
			if _, replaced := d.staged[f.Path]; !replaced {
				tree.Files = append(tree.Files, f)
			}
		}
	}
	for _, f := range d.staged {
		tree.Files = append(tree.Files, WorkspaceFile{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
	}
	return tree
}

// Carry only a verifier for the original refs already in this base. The
// worker and its tools never inherit the parent catalog, reader or sender.
func (d *SessionWorkspaceFileStore) carryOriginalProof(dst, src context.Context) context.Context {
	if d.legacy {
		dst = sandbox.WithLegacyIMProject(dst, d.owner.grant.TurnBarrier)
	}
	if prior, ok := src.Value(parentOriginalProofKey{}).(parentOriginalProof); ok {
		return context.WithValue(dst, parentOriginalProofKey{}, prior)
	}
	revision, ok := types.IMOriginalsFromContext(src)
	if !ok || revision == "" || d.owner.base == nil || types.SharedSandboxSessionIDFromContext(src) != "" {
		return dst
	}
	proof := parentOriginalProof(func(caller context.Context) context.Context {
		return types.WithIMOriginalCheck(types.WithIMOriginals(caller, revision), func(call context.Context, kb, doc, resource string) (string, error) {
			if types.CheckSharedSandboxCaller(call) != nil || !types.IMKnowledgeScopeAllows(call, kb) || !types.IMKnowledgeScopeAllows(src, kb) {
				return "", ErrWorkspaceUnavailable
			}
			for _, f := range d.owner.base.Files {
				for _, ref := range f.Sources {
					if ref.KnowledgeBaseID == kb && ref.KnowledgeID == doc && ref.ResourceID == resource {
						verify, cancel := context.WithCancel(src)
						stop := context.AfterFunc(call, cancel)
						defer stop()
						defer cancel()
						return types.RecheckIMOriginal(verify, kb, doc, resource)
					}
				}
			}
			return "", ErrWorkspaceUnavailable
		})
	})
	return context.WithValue(dst, parentOriginalProofKey{}, proof)
}

// Only manifest authorization and StageFile need the parent proof. Retain
// the worker's session binding, narrower KB scope, grant and cancellation.
func (d *SessionWorkspaceFileStore) manifestContext(ctx context.Context) context.Context {
	if types.SharedSandboxSessionIDFromContext(ctx) == d.owner.scope.SessionID {
		if proof, ok := ctx.Value(parentOriginalProofKey{}).(parentOriginalProof); ok {
			return proof(ctx)
		}
	}
	return ctx
}

func (d *SessionWorkspaceFileStore) read(ctx context.Context, rel string, limit int64) (SessionWorkspaceReadResult, error) {
	if f, ok := d.staged[rel]; ok {
		if f.Size > limit {
			return SessionWorkspaceReadResult{}, ErrWorkspaceUnavailable
		}
		return SessionWorkspaceReadResult{Data: bytes.Clone(f.Data), Size: f.Size, SHA256: f.SHA256}, nil
	}
	if d.owner.base == nil || !workspaceID(d.owner.base.RevisionID) {
		return SessionWorkspaceReadResult{}, ErrWorkspaceUnavailable
	}
	return d.service.read(d.manifestContext(ctx), d.owner.scope, rel, d.owner.base.RevisionID, limit)
}

func (d *SessionWorkspaceFileStore) markFailed() { d.markFailedWith(nil) }

// Publish the first terminal cause before the failure flag. Never hold the
// tree lock here: hydration can be waiting on an authorization watcher.
func (d *SessionWorkspaceFileStore) markFailedWith(cause error) {
	if cause != nil {
		d.cause.CompareAndSwap(nil, &cause)
	}
	d.failed.Store(true)
}

func (d *SessionWorkspaceFileStore) failureCause() error {
	if cause := d.cause.Load(); cause != nil {
		return *cause
	}
	return nil
}

func (d *SessionWorkspaceFileStore) failure(err error) error {
	if cause := d.failureCause(); cause != nil && !errors.Is(err, cause) {
		return errors.Join(err, cause)
	}
	return err
}

// Renewal reads the immutable base, never the overlay. It must not wait
// for the hydration lock or a slow container transfer.
func (d *SessionWorkspaceFileStore) checkSources(ctx context.Context) error {
	// Direct preflight performs this check together with the lease and quota.
	if ctx.Value(directPreflightKey{}) == d {
		return nil
	}
	if err := d.authorize(ctx); err != nil {
		return errors.Join(types.ErrIMSandboxDenied, err)
	}
	return nil
}

func (d *SessionWorkspaceFileStore) authorize(ctx context.Context) error {
	t := d.owner
	if err := ctx.Err(); err != nil {
		return errors.Join(d.failure(ErrWorkspaceUnavailable), err)
	}
	if d.failed.Load() {
		return d.failure(ErrWorkspaceUnavailable)
	}
	_, err := t.store.permit(ctx, t.store.db.WithContext(ctx), t.scope, "read", t.base)
	return err
}

// Called by guardKind after startup while it owns the first-operation
// ticket. Do not recursively enter the barrier for the transfer.
func (d *SessionWorkspaceFileStore) beforeSandboxIO(ctx context.Context) (resultErr error) {
	t := d.owner
	id, started := t.grant.TurnBarrier.ProjectSandboxStarted()
	if !started {
		return types.ErrIMSandboxProjectBinding
	}
	defer func() {
		if resultErr != nil {
			if isIMWorkspaceRevocationError(resultErr) {
				d.markFailedWith(resultErr)
			} else {
				logger.Warnf(ctx, "[IMWorkspace] beforeSandboxIO failed sub_reason=workspace_hydration_failed: %v", resultErr)
				d.containerUnavailable.Store(true)
				d.markFailedWith(ErrIMWorkspaceHydrationFailed)
			}
		}
	}()

	// A binding blocks new direct edits. Wait for any writer already holding
	// mu, then keep only immutable byte slices for the duration of the upload.
	d.mu.Lock()
	if d.hydrated {
		d.mu.Unlock()
		return nil
	}
	staged := maps.Clone(d.staged)
	d.mu.Unlock()

	safe := sandbox.WithIMExpectedSandbox(sandbox.WithIMRequireRunning(ctx), t.scope.SessionID, id)
	err := t.guard.withAuthorizationWatch(safe, t.scope.SessionID, id, true, func(call context.Context) error {
		err := d.restoreFiles(call, id, staged)
		// The watch owns cancellation and revocation stops. An ordinary
		// transfer failure also invalidates this partially restored container.
		if err != nil && call.Err() == nil {
			return t.guard.stopAfterRevocation(safe, t.scope.SessionID, id, err)
		}
		return err
	})
	if err != nil {
		if !isIMWorkspaceRevocationError(err) {
			return errors.Join(ErrIMWorkspaceHydrationFailed, err)
		}
		return err
	}
	d.mu.Lock()
	for name, f := range d.staged {
		f.Data = nil
		d.staged[name] = f
	}
	d.hydrated = true
	d.mu.Unlock()
	return nil
}

func (d *SessionWorkspaceFileStore) restoreFiles(ctx context.Context, id string, staged map[string]stagedDirectFile) error {
	t := d.owner
	if err := d.authorize(ctx); err != nil {
		return errors.Join(types.ErrIMSandboxDenied, err)
	}
	backend, err := t.guard.projectStore()
	if err != nil {
		return err
	}
	if initializer, ok := backend.(interface {
		PrepareIMWorkspace(context.Context, string, string) error
	}); ok && !d.legacy {
		if err = initializer.PrepareIMWorkspace(ctx, t.scope.SessionID, id); err != nil {
			return err
		}
	}
	err = t.turn.Restore(ctx, func(f WorkspaceFile) (io.WriteCloser, error) {
		if _, replaced := staged[f.Path]; replaced {
			// Verify the old object, but restore only the replacement (create-only).
			return discardBase{}, nil
		}
		reader, writer := io.Pipe()
		done := make(chan error, 1)
		go func() {
			restoreErr := backend.RestoreIMProjectFile(ctx, t.scope.SessionID, id, f.Path, f.SHA256, f.Size, reader)
			_ = reader.Close()
			done <- restoreErr
		}()
		return &imProjectRestoreSink{PipeWriter: writer, done: done}, nil
	})
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(staged)) {
		f := staged[name]
		if err = t.turn.check(ctx); err == nil {
			err = backend.RestoreIMProjectFile(ctx, t.scope.SessionID, id, name, f.SHA256, f.Size, bytes.NewReader(f.Data))
		}
		if err != nil {
			return err
		}
	}
	if err := t.turn.check(ctx); err != nil {
		return err
	}
	if err := d.authorize(ctx); err != nil {
		return errors.Join(types.ErrIMSandboxDenied, err)
	}
	return nil
}

type discardBase struct{}

func (discardBase) Write(p []byte) (int, error) { return len(p), nil }
func (discardBase) Close() error                { return nil }

// Only a bound container is a reason to switch paths. Authorization,
// integrity or quota failures must never trigger container fallback.
func (d *SessionWorkspaceFileStore) withDirect(ctx context.Context, sid string, use func(context.Context, *directWorkspaceOp) error) (bool, error) {
	t := d.owner
	g, ok := types.IMSandboxGrantFromContext(ctx)
	shared := types.SharedSandboxSessionIDFromContext(ctx)
	if !ok || !g.AllowProject || g.SessionID != sid || sid != t.scope.SessionID || g.TenantID != t.scope.TenantID ||
		g.TurnBarrier != t.grant.TurnBarrier || ctx.Value(activeIMProjectKey{}) != g.TurnBarrier ||
		shared != "" && (shared != sid || g.AllowFileDelivery) || types.CheckSharedSandboxCaller(ctx) != nil {
		return true, types.ErrIMSandboxDenied
	}
	if d.closed.Load() || d.failed.Load() {
		return true, d.failure(types.ErrIMSandboxDenied)
	}
	if _, bound := g.TurnBarrier.ProjectSandboxID(); bound {
		return false, nil
	}
	if !d.beginDirect() {
		return true, types.ErrIMSandboxDenied
	}
	defer d.endDirect()
	if err := t.guard.revalidate(context.WithValue(ctx, directPreflightKey{}, d), sid); err != nil {
		return true, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed.Load() || d.failed.Load() || !g.TurnBarrier.ProjectWritesOpen() {
		return true, d.failure(types.ErrIMSandboxDenied)
	}
	if _, bound := g.TurnBarrier.ProjectSandboxID(); bound {
		return false, nil
	}
	// Only the overlay mutex serializes edits with first hydration. Never
	// increment barrier.active here: the first container must own startup.
	var op directWorkspaceOp
	err := d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The IM reservation is untouched before sealing. Check the exact
		// empty hold and its head together. permit also rechecks the live
		// mapping and pinned volume. Save still locks and verifies both rows.
		w := &t.turn.write
		var n int64
		if tx.Table("octo_workspace_writes AS w").
			Joins("JOIN octo_workspace_heads AS h ON h.scope_key=w.scope_key AND h.tenant_id=w.tenant_id").
			Where("w.scope_key=? AND w.tenant_id=? AND w.operation_id=? AND h.current_id=?", w.ScopeKey, w.TenantID, w.OperationID, t.turn.request.ExpectedRevision).
			Where("w.state='active' AND w.lease_id=? AND w.request_hash=? AND w.store_key=?", w.LeaseID, w.RequestHash, w.StoreKey).
			Where("w.reserved_bytes=0 AND w.landed_bytes=0 AND w.staged_json=? AND w.expires_at>?", "{}", time.Now().UTC()).
			Count(&n).Error != nil {
			return ErrWorkspaceConflict
		}
		if n != 1 {
			// A changed head alone is a conflict, not proof of lease loss.
			var active int64
			if w.query(tx).Where("state='active' AND lease_id=? AND expires_at>?", w.LeaseID, time.Now().UTC()).
				Count(&active).Error == nil && active == 0 && ctx.Err() == nil {
				d.markFailedWith(errIMLeaseLost)
				return d.failure(ErrWorkspaceConflict)
			}
			return ErrWorkspaceConflict
		}
		if fenceErr := t.turn.fence(ctx); fenceErr != nil {
			if errors.Is(fenceErr, ErrWorkspaceConflict) && ctx.Err() == nil && !t.aborted.Load() {
				d.markFailedWith(errIMLeaseLost)
				return d.failure(ErrWorkspaceConflict)
			}
			return ErrWorkspaceConflict
		}
		var err error
		op.decision, err = t.store.permit(d.manifestContext(ctx), tx, t.scope, "commit", t.base)
		return err
	})
	if err != nil {
		return true, err
	}
	if err := use(ctx, &op); err != nil {
		return true, err
	}
	if g.Revalidate(ctx) != nil || types.CheckSharedSandboxCaller(ctx) != nil || g.TurnBarrier.CheckLease(ctx) != nil || !g.TurnBarrier.ProjectWritesOpen() || d.closed.Load() || d.failed.Load() {
		return true, d.failure(ErrWorkspaceUnavailable)
	}
	if f := op.proposal; f != nil {
		d.staged[f.Path] = *f
		if f.Mirrored {
			if t.mirrored == nil {
				t.mirrored = map[string]sandbox.IMProjectFile{}
			}
			t.mirrored[f.Path] = f.IMProjectFile
		} else {
			delete(t.mirrored, f.Path)
		}
	}
	return true, nil
}

func (d *SessionWorkspaceFileStore) write(ctx context.Context, req SessionWorkspaceWriteRequest, mirror bool, op *directWorkspaceOp) error {
	if !d.validMember(req.RelPath) {
		return ErrWorkspaceManifest
	}
	decision := op.decision
	t := d.owner
	tree := d.tree()
	maxProj, maxFile := effectiveIMProjectLimits(ctx)
	treeMaxProj := maxProj
	if !mirror {
		// Working edits take priority over optional mirrored files at Finish;
		// policy session_bytes is enforced below excluding mirrored files,
		// while the combined live tree stays bounded by tmpfs headroom.
		if headroom := t.tmpfsHeadroomBytes(); headroom > treeMaxProj {
			treeMaxProj = headroom
		}
	}
	if _, err := validateProjectWriteWithLimits(tree, req, treeMaxProj, maxFile); err != nil {
		return err
	}
	name := req.RelPath
	candidate := sandbox.IMProjectFile{Path: name, Size: int64(len(req.Data)), SHA256: workspaceDigest(req.Data)}
	// This is a speculative preflight, not a reservation. The sealed batch
	// rechecks capacity under the storage and usage locks before allocation.
	base := map[string]WorkspaceFile{}
	if t.base != nil {
		for _, f := range t.base.Files {
			base[f.Path] = f
		}
	}
	count := len(base)
	extra := int64(0)
	add := func(f sandbox.IMProjectFile) bool {
		if f.Size > decision.Limits["file_bytes"] {
			return false
		}
		old, exists := base[f.Path]
		if !exists {
			count++
		}
		if old.SHA256 != f.SHA256 || old.Size != f.Size {
			extra += f.Size
		}
		return true
	}

	for key, f := range d.staged {
		if name != key && (mirror || !f.Mirrored) {
			if !add(f.IMProjectFile) {
				return ErrWorkspaceUnavailable
			}
		}
	}
	if !add(candidate) {
		return ErrWorkspaceUnavailable
	}

	if limit, ok := decision.Limits["max_files"]; ok && int64(count) > limit {
		return ErrWorkspaceUnavailable
	}
	if err := workspaceCapacity(d.db.WithContext(ctx), t.scope, decision, extra, nil); err != nil {
		return err
	}
	body := bytes.Clone(req.Data)
	g, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || g.Revalidate(ctx) != nil || types.CheckSharedSandboxCaller(ctx) != nil || t.turn.fence(ctx) != nil || !t.grant.TurnBarrier.ProjectWritesOpen() {
		return ErrWorkspaceUnavailable
	}
	op.proposal = &stagedDirectFile{IMProjectFile: candidate, Data: body, Mirrored: mirror}
	return nil
}

func (d *SessionWorkspaceFileStore) mirror(ctx context.Context, name string, data []byte) (bool, error) {
	t := d.owner
	digest := workspaceDigest(data)
	return d.withDirect(ctx, t.scope.SessionID, func(call context.Context, op *directWorkspaceOp) error {
		if existing, touched := d.staged[name]; touched {
			if existing.Size == int64(len(data)) && existing.SHA256 == digest {
				t.finishMu.Lock()
				if t.mirroredExisting == nil {
					t.mirroredExisting = make(map[string]sandbox.IMProjectFile)
				}
				t.mirroredExisting[name] = existing.IMProjectFile
				t.finishMu.Unlock()
				return nil
			}
			return ErrWorkspaceConflict
		}
		req := SessionWorkspaceWriteRequest{RelPath: name, Data: data, CreateOnly: true}
		if old, ok := projectFile(t.base, name); ok {
			_, maxFile := effectiveIMProjectLimits(call)
			if _, err := d.read(call, name, maxFile); err != nil {
				return err
			}
			req.CreateOnly = false
			req.ExpectedSHA256 = old.SHA256
		}
		return d.write(call, req, true, op)
	})
}

// ListWorkspaceVersions reads committed metadata only, even when a shell
// has already started. No container lookup or delivery grant is implied.
func (r imProjectToolReader) ListWorkspaceVersions(ctx context.Context, sid, file string, limit int) ([]sandbox.IMWorkspaceVersion, error) {
	d := sessionFiles(ctx)
	g, ok := types.IMSandboxGrantFromContext(ctx)
	if d == nil || !ok || !g.AllowProject || g.SessionID != sid || sid != d.owner.scope.SessionID ||
		g.TenantID != d.owner.scope.TenantID || g.TurnBarrier != d.owner.grant.TurnBarrier ||
		ctx.Value(activeIMProjectKey{}) != g.TurnBarrier || types.SharedSandboxSessionIDFromContext(ctx) != "" ||
		limit <= 0 || !d.beginDirect() {
		return nil, types.ErrIMSandboxDenied
	}
	defer d.endDirect()
	valid := func() bool {
		return !d.failed.Load() && !d.closed.Load() && g.TurnBarrier.ProjectWritesOpen() &&
			g.TurnBarrier.CheckLease(ctx) == nil && d.owner.guard.revalidate(ctx, sid) == nil
	}
	rel, err := d.relative(file)
	if err != nil || d.owner.base == nil || !valid() {
		return nil, d.failure(ErrWorkspaceUnavailable)
	}
	history, incomplete, err := d.service.listVersionHistory(ctx, d.owner.scope, rel, d.owner.base.Sequence)
	if err != nil || !valid() {
		return nil, d.failure(ErrWorkspaceUnavailable)
	}
	// ListVersions is chronological and omits sibling-only commits.
	// Number the visible history before taking the newest page.
	eligible := history[:0]
	for _, v := range history {
		if v.Sequence <= d.owner.base.Sequence {
			eligible = append(eligible, v)
		}
	}
	count := min(limit, 10, len(eligible))
	out := make([]sandbox.IMWorkspaceVersion, 0, count)
	for i := len(eligible) - 1; i >= len(eligible)-count; i-- {
		v := eligible[i]
		entry := sandbox.IMWorkspaceVersion{HistoryIncomplete: incomplete, RevisionID: v.RevisionID, Sequence: v.Sequence, Size: v.Size, SHA256: v.SHA256}
		if !incomplete {
			entry.FileVersion = i + 1
			entry.TotalVersions = len(eligible)
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r imProjectToolReader) ListSessionFiles(ctx context.Context, sid, dir string) ([]sandbox.RemoteDirEntry, error) {
	d := sessionFiles(ctx)
	dir = strings.TrimSuffix(dir, "/")
	if d == nil || !workspace.IsUnder(dir, workspace.Root) ||
		workspace.IsUnder(dir, workspace.InputDir) || workspace.IsUnder(dir, workspace.OutputDir) ||
		workspace.IsUnder(dir, workspace.Root+"/.skills") || workspace.IsUnder(dir, workspace.Root+"/tmp") {
		return r.imGuardedSandbox.ListSessionFiles(ctx, sid, dir)
	}
	if d.legacy && dir != workspace.Root && !workspace.IsUnder(dir, projectRoot) {
		return r.imGuardedSandbox.ListSessionFiles(ctx, sid, dir)
	}
	root := workspace.Root
	if d.legacy {
		root = projectRoot
	}
	canonical := root
	if dir == workspace.Root {
		canonical = workspace.Root
	}
	if dir != workspace.Root && dir != projectRoot {
		rel, err := workspace.IMWorkspaceRelativeIn(dir, d.legacy)
		if err != nil || !restorableProjectPath(rel) {
			return nil, ErrWorkspaceManifest
		}
		canonical += "/" + rel
	}
	var stats []sandbox.RemoteStatEntry
	handled, err := d.withDirect(ctx, sid, func(context.Context, *directWorkspaceOp) error {
		if tree := d.tree(); tree != nil {
			for _, f := range tree.Files {
				stats = append(stats, sandbox.RemoteStatEntry{Path: root + "/" + f.Path, Type: sandbox.RemoteEntryFile, Size: f.Size, ModTime: tree.CreatedAt})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !handled {
		// Only the unified project alias is a filtered view of the root.
		// Explicit input/output listings and nested names keep their own scope.
		live, err := r.listSessionFiles(ctx, sid, canonical, !d.legacy && dir == projectRoot)
		if err != nil {
			return nil, err
		}
		for _, f := range live {
			if f.Path == projectRoot || workspace.IsUnder(f.Path, workspace.Root+"/.skills") || workspace.IsUnder(f.Path, workspace.Root+"/.git") {
				continue
			}
			if workspace.IsUnder(dir, projectRoot) && (workspace.IsUnder(f.Path, workspace.InputDir) ||
				workspace.IsUnder(f.Path, workspace.OutputDir) || workspace.IsUnder(f.Path, workspace.Root+"/tmp")) {
				continue
			}
			p := f.Path
			if !d.legacy && strings.HasPrefix(p, projectRoot+"/") {
				p = workspace.Root + strings.TrimPrefix(p, projectRoot)
			}
			stats = append(stats, sandbox.RemoteStatEntry{Path: p, Type: f.Type, Size: f.Size, ModTime: f.ModTime})
		}
	}
	stats = immediateWorkspaceChildren(canonical, stats)
	for i := range stats {
		stats[i].Path = dir + "/" + path.Base(stats[i].Path)
	}
	var entries []sandbox.RemoteDirEntry
	for _, f := range stats {
		entries = append(entries, sandbox.RemoteDirEntry{Name: path.Base(f.Path), Path: f.Path, Type: f.Type, Size: f.Size, ModTime: f.ModTime})
	}
	return entries, nil
}

// finishDirect runs after both parent and worker admission have closed.
// Reuse the original turn operation, including its reservation and fence.
func (t *IMProjectTurn) finishDirect(ctx context.Context) (*WorkspaceManifest, bool, error) {
	if err := t.turn.check(ctx); err != nil {
		return nil, false, err
	}
	var changes []WorkspaceDelta
	used := make(map[string]bool)
	for _, name := range slices.Sorted(maps.Keys(t.direct.staged)) {
		f := t.direct.staged[name]
		old, ok := projectFile(t.base, name)
		if ok && old.SHA256 == f.SHA256 && old.Size == f.Size {
			continue
		}
		if !ok {
			old.FileID = allocateProjectFileID(t.scope, t.base, used, name)
			old.Kind = "file"
		}
		changes = append(changes, WorkspaceDelta{
			FileID: old.FileID, Kind: old.Kind, Path: name, Size: f.Size, SHA256: f.SHA256,
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(f.Data)), nil },
		})
	}
	if len(changes) == 0 {
		return nil, false, t.verifyUnchangedOutputs(ctx)
	}
	p, err := t.sealedProvenance(ctx)
	if err != nil {
		return nil, false, err
	}
	for i := range changes {
		changes[i].Sources = p.Sources
		changes[i].SourceRefs = p.SourceRefs
	}
	if len(t.mirrored) > 0 {
		changes = t.reserveMirroredChanges(ctx, changes)
	}
	if len(changes) == 0 {
		return nil, false, t.verifyUnchangedOutputs(ctx)
	}
	if t.aborted.Load() {
		return nil, false, ErrWorkspaceConflict
	}
	m, err := t.turn.Save(ctx, changes)
	if err != nil {
		return nil, false, err
	}
	t.committed = m
	return m, true, nil
}
