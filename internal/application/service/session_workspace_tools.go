package service

import (
	"bytes"
	"context"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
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

// SessionWorkspaceFileStore serializes in-memory edits with first hydration.
// The durable base and the original reservation stay unchanged until Finish.
type SessionWorkspaceFileStore struct {
	mu       sync.Mutex
	owner    *IMProjectTurn
	db       *gorm.DB
	service  *SessionWorkspaceService
	staged   map[string]stagedDirectFile
	hydrated bool
	failed   atomic.Bool
	closed   atomic.Bool
	// Admission and drain never wait on the tree lock or on backend I/O.
	stateMu  sync.Mutex
	inFlight int
	idle     chan struct{}
}

func sessionFiles(ctx context.Context) *SessionWorkspaceFileStore {
	d, _ := ctx.Value(sessionWorkspaceKey{}).(*SessionWorkspaceFileStore)
	return d
}

func newSessionWorkspaceFileStore(t *IMProjectTurn) *SessionWorkspaceFileStore {
	// Reuse SQL plans, never authorization results, across small file calls.
	db := t.store.db.Session(&gorm.Session{PrepareStmt: true})
	return &SessionWorkspaceFileStore{owner: t, db: db, staged: make(map[string]stagedDirectFile), service: &SessionWorkspaceService{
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
	return d.service.ReadFile(d.manifestContext(ctx), d.owner.scope, rel, limit)
}

func (d *SessionWorkspaceFileStore) markFailed() { d.failed.Store(true) }

// Renewal reads the immutable base, never the overlay. It must not wait
// for the hydration lock or a slow container transfer.
func (d *SessionWorkspaceFileStore) checkSources(ctx context.Context) error {
	// Direct preflight performs this check together with the lease and quota.
	if ctx.Value(directPreflightKey{}) == d {
		return nil
	}
	return d.authorize(ctx)
}

func (d *SessionWorkspaceFileStore) authorize(ctx context.Context) error {
	t := d.owner
	if d.failed.Load() || ctx.Err() != nil {
		return ErrWorkspaceUnavailable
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
			d.markFailed()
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
		return err
	}
	backend, err := t.guard.projectStore()
	if err != nil {
		return err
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
	return d.authorize(ctx)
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
	if d.closed.Load() || d.failed.Load() || !ok || !g.AllowProject || g.SessionID != sid || sid != t.scope.SessionID || g.TenantID != t.scope.TenantID ||
		g.TurnBarrier != t.grant.TurnBarrier || ctx.Value(activeIMProjectKey{}) != g.TurnBarrier ||
		shared != "" && (shared != sid || g.AllowFileDelivery) || types.CheckSharedSandboxCaller(ctx) != nil {
		return true, types.ErrIMSandboxDenied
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
		return true, types.ErrIMSandboxDenied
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
		w := &t.turn.write // only immutable keys; renewal updates ExpiresAt
		var n int64
		if tx.Table("octo_workspace_writes AS w").
			Joins("JOIN octo_workspace_heads AS h ON h.scope_key=w.scope_key AND h.tenant_id=w.tenant_id").
			Where("w.scope_key=? AND w.tenant_id=? AND w.operation_id=? AND h.current_id=?", w.ScopeKey, w.TenantID, w.OperationID, t.turn.request.ExpectedRevision).
			Where("w.state='active' AND w.lease_id=? AND w.request_hash=? AND w.store_key=?", w.LeaseID, w.RequestHash, w.StoreKey).
			Where("w.reserved_bytes=0 AND w.landed_bytes=0 AND w.staged_json=? AND w.expires_at>?", "{}", time.Now().UTC()).
			Count(&n).Error != nil || n != 1 || t.turn.fence(ctx) != nil {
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
		return true, ErrWorkspaceUnavailable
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
	decision := op.decision
	t := d.owner
	tree := d.tree()
	if _, err := validateProjectWrite(tree, req); err != nil {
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
	return d.withDirect(ctx, t.scope.SessionID, func(call context.Context, op *directWorkspaceOp) error {
		if _, touched := d.staged[name]; touched {
			return ErrWorkspaceConflict
		}
		req := SessionWorkspaceWriteRequest{RelPath: name, Data: data, CreateOnly: true}
		if old, ok := projectFile(t.base, name); ok {
			if _, err := d.service.ReadFile(call, t.scope, name, sandbox.IMMaxProjectFileBytes); err != nil {
				return err
			}
			req.CreateOnly = false
			req.ExpectedSHA256 = old.SHA256
		}
		return d.write(call, req, true, op)
	})
}

func (r imProjectToolReader) ListSessionFiles(ctx context.Context, sid, dir string) ([]sandbox.RemoteDirEntry, error) {
	d := sessionFiles(ctx)
	dir = strings.TrimSuffix(dir, "/")
	if d == nil || (dir != sandbox.SessionWorkspaceRoot && dir != projectRoot && !strings.HasPrefix(dir, projectRoot+"/")) {
		return r.imGuardedSandbox.ListSessionFiles(ctx, sid, dir)
	}
	if !projectListDir(dir) {
		return nil, ErrWorkspaceManifest
	}
	var stats []sandbox.RemoteStatEntry
	handled, err := d.withDirect(ctx, sid, func(context.Context, *directWorkspaceOp) error {
		var err error
		stats, err = listProjectFiles(d.tree(), dir)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !handled {
		live, err := r.imGuardedSandbox.ListSessionFiles(ctx, sid, dir)
		if err != nil {
			return nil, err
		}
		for _, f := range live {
			stats = append(stats, sandbox.RemoteStatEntry{Path: f.Path, Type: f.Type, Size: f.Size, ModTime: f.ModTime})
		}
		stats = immediateWorkspaceChildren(dir, stats)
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
