package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// IMProjectTurnStart contains server-owned turn identity. TurnID is the
// persisted assistant message ID and OperationID is derived from it so a lost
// commit reply can be reconciled without creating a second revision.
type IMProjectTurnStart struct {
	TurnID  string
	LeaseID string
	// ReservationTTL is only the cleanup lease for an abandoned in-progress
	// reservation. The active turn renews it continuously; it never limits
	// how long the main task may run.
	ReservationTTL time.Duration
	Fence          func(context.Context) error
}

// IMProjectTurnSession is the narrow production contract consumed by the IM
// main-turn orchestrator.
type IMProjectTurnSession interface {
	Apply(context.Context) context.Context
	Finish(context.Context) (*WorkspaceManifest, bool, error)
	Abort(context.Context) error
	// AlreadyExecuted reports that the server-owned turn identity already
	// committed a revision. A re-entering caller must stop before running the
	// model or attempting another project commit.
	AlreadyExecuted() bool
}

// IMProjectTurnRuntime starts a server-bound project reservation for one
// persisted assistant turn.
type IMProjectTurnRuntime interface {
	Begin(context.Context, IMProjectTurnStart) (IMProjectTurnSession, error)
}

// IMProjectTurnManager opens the project already bound to an admitted native
// IM mapping, restores its prior revision into the controlled project area,
// and commits only a sealed, validated final snapshot.
type IMProjectTurnManager struct {
	db              *gorm.DB
	files           interfaces.FileService
	storageResolver interfaces.StorageBackendResolver
	pinner          *SessionSandboxPinner
	resolver        sandbox.TenantSandboxResolver
	fallback        sandbox.Manager
	policy          WorkspaceSandboxPolicy
	skills          *TenantSkillService
}

// NewIMProjectTurnManager wires the production project turn runtime to the
// existing pin, guarded Docker sandbox, workspace storage and Skill services.
func NewIMProjectTurnManager(
	db *gorm.DB,
	files interfaces.FileService,
	storageResolver interfaces.StorageBackendResolver,
	pinner *SessionSandboxPinner,
	resolver sandbox.TenantSandboxResolver,
	fallback sandbox.Manager,
	policy WorkspaceSandboxPolicy,
	skills *TenantSkillService,
) *IMProjectTurnManager {
	return &IMProjectTurnManager{
		db: db, files: files, storageResolver: storageResolver, pinner: pinner,
		resolver: resolver, fallback: fallback, policy: policy, skills: skills,
	}
}

// IMProjectTurn is one active server reservation. It never exposes a host
// path or accepts a client supplied project ID.
type IMProjectTurn struct {
	manager         *IMProjectTurnManager
	store           *WorkspaceManifestStore
	scope           WorkspaceScope
	base            *WorkspaceManifest
	turn            *WorkspaceTurn
	guard           *imGuardedSandbox
	grant           types.IMSandboxGrant
	source          func(context.Context) error
	replayed        *WorkspaceManifest
	reservationTTL  time.Duration
	renewCtx        context.Context
	renewParentDone <-chan struct{}
	renewStop       chan struct{}
	renewOnce       sync.Once
	finishMu        sync.Mutex
	// committed is the durable receipt returned by turn.Save. Once set, a
	// retry may only retry stopping the container and must never run the
	// commit callback or abort the saved revision.
	committed *WorkspaceManifest
}

type imWorkspaceFreeBytes interface {
	WorkspaceFreeBytes(context.Context) (int64, error)
}

func (m *IMProjectTurnManager) resolveFiles(ctx context.Context, tenant uint64) (interfaces.FileService, error) {
	if m == nil {
		return nil, ErrWorkspaceUnavailable
	}
	if m.storageResolver != nil {
		files, _, err := m.storageResolver.ResolveFileService(ctx, &types.Tenant{ID: tenant}, "", "", "")
		if err != nil || files == nil {
			return nil, ErrWorkspaceUnavailable
		}
		return files, nil
	}
	if m.files == nil {
		return nil, ErrWorkspaceUnavailable
	}
	return m.files, nil
}

func (m *IMProjectTurnManager) storageRemaining(ctx context.Context, files interfaces.FileService) (int64, error) {
	if reporter, ok := files.(imWorkspaceFreeBytes); ok {
		free, err := reporter.WorkspaceFreeBytes(ctx)
		if err != nil || free < 0 {
			return 0, ErrWorkspaceUnavailable
		}
		return free, nil
	}
	return 0, ErrWorkspaceUnavailable
}

// guard resolves the same guarded Docker backend used by ordinary IM tools.
// The method does not create or start a container until a project operation
// actually enters the turn barrier.
func (m *IMProjectTurnManager) guard(ctx context.Context) (*imGuardedSandbox, types.IMSandboxGrant, SandboxPin, error) {
	if m == nil || m.pinner == nil || m.resolver == nil {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject || grant.SessionID == "" || grant.TenantID == 0 || grant.ConfigID == "" {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	manager, pin, err := resolveIMSandboxForExecution(
		ctx, m.resolver, m.fallback, m.pinner,
		grant.TenantID, grant.SessionID, grant.ConfigID, m.policy,
	)
	if err != nil {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	guard, ok := manager.(*imGuardedSandbox)
	if !ok || guard.backend == nil || guard.GetType() != sandbox.SandboxTypeDocker {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	return guard, grant, pin, nil
}

func (m *IMProjectTurnManager) admission(
	files interfaces.FileService,
	pin SandboxPin,
) WorkspaceAdmission {
	return func(ctx context.Context, _ *gorm.DB, scope WorkspaceScope, _ string, _ *WorkspaceManifest) (WorkspacePolicyInput, error) {
		if ctx == nil || ctx.Err() != nil {
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		}
		grant, ok := types.IMSandboxGrantFromContext(ctx)
		identity, identityOK := types.IMWorkspaceIdentityFromContext(ctx)
		if !ok || !identityOK || !grant.AllowProject || !identity.Project ||
			grant.SessionID != scope.SessionID || grant.TenantID != scope.TenantID ||
			identity.SessionID != scope.SessionID || identity.TenantID != scope.TenantID ||
			identity.AgentID != scope.AgentID || grant.Revalidate(ctx) != nil {
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		}
		remaining, err := m.storageRemaining(ctx, files)
		if err != nil {
			return WorkspacePolicyInput{}, err
		}
		return WorkspacePolicyInput{
			Pin: pin, Supported: true, Isolated: true, Authorized: true, Writable: true,
			FileDelivery: identity.Delivery, Project: identity.Project,
			StorageRemaining: remaining,
		}, nil
	}
}

func imProjectOperationID(scope WorkspaceScope, turnID string) string {
	return "op_" + workspaceDigest([]byte(fmt.Sprintf("im-project-turn:%d:%s:%s", scope.TenantID, scope.ProjectID, turnID)))
}

func imProjectNewFileID(scope WorkspaceScope, relative string) string {
	return "pf_" + workspaceDigest([]byte(fmt.Sprintf("im-project-file:%d:%s:%s", scope.TenantID, scope.ProjectID, relative)))
}

func imProjectStageError(stage string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("IM project turn %s: %w", stage, err)
}

// Begin opens the bound project, reserves the turn, restores every existing
// project file through the fixed project helper, and returns the source/lease
// verifier that must travel with the main turn context.
func (m *IMProjectTurnManager) Begin(ctx context.Context, start IMProjectTurnStart) (IMProjectTurnSession, error) {
	if m == nil || m.db == nil || ctx == nil || ctx.Err() != nil || !workspaceID(start.TurnID) || start.Fence == nil {
		return nil, ErrWorkspaceUnavailable
	}
	if _, err := ResolveIMWorkspaceProject(ctx, m.db); err != nil {
		return nil, imProjectStageError("binding", err)
	}
	guard, grant, pin, err := m.guard(ctx)
	if err != nil {
		return nil, imProjectStageError("sandbox", err)
	}
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	if tenant == 0 || tenant != grant.TenantID {
		return nil, imProjectStageError("tenant", ErrWorkspaceUnavailable)
	}
	files, err := m.resolveFiles(ctx, tenant)
	if err != nil {
		return nil, imProjectStageError("files", err)
	}
	admit := m.admission(files, pin)
	store, scope, err := OpenIMWorkspaceProject(ctx, m.db, files, nil, admit)
	if err != nil {
		return nil, imProjectStageError("open", err)
	}
	operationID := imProjectOperationID(scope, start.TurnID)
	if receipt, executed, err := store.CommittedTurn(ctx, scope, operationID, start.TurnID); err != nil {
		return nil, imProjectStageError("receipt", err)
	} else if executed {
		if err := start.Fence(ctx); err != nil {
			return nil, imProjectStageError("lease", err)
		}
		return &IMProjectTurn{manager: m, store: store, scope: scope, replayed: receipt}, nil
	}
	head, err := store.Head(ctx, scope)
	if err != nil {
		return nil, imProjectStageError("head", err)
	}
	load := make([]string, 0)
	var restoreBytes int64
	if head != nil {
		if head.Runtime != nil {
			if m.skills == nil {
				return nil, imProjectStageError("runtime", ErrWorkspaceUnavailable)
			}
			compat, err := store.AssessRuntime(ctx, scope, head.RevisionID, m.skills)
			if err != nil || !compat.Editable {
				return nil, imProjectStageError("runtime", ErrWorkspaceUnavailable)
			}
		}
		if len(head.Files) > sandbox.IMMaxProjectFiles {
			return nil, imProjectStageError("head_limit", ErrWorkspaceUnavailable)
		}
		for _, file := range head.Files {
			if file.Size < 0 || file.Size > sandbox.IMMaxProjectFileBytes ||
				file.Size > sandbox.IMMaxProjectBytes-restoreBytes {
				return nil, imProjectStageError("head_limit", ErrWorkspaceUnavailable)
			}
			restoreBytes += file.Size
			load = append(load, file.FileID)
		}
	}
	leaseID := start.LeaseID
	if leaseID == "" {
		leaseID = uuid.NewString()
	}
	baseRevision, expectedRevision := "", ""
	if head != nil {
		baseRevision, expectedRevision = head.RevisionID, head.RevisionID
	}
	reservationTTL := start.ReservationTTL
	if reservationTTL <= 0 {
		reservationTTL = 5 * time.Minute
	}
	req := WorkspaceTurnRequest{
		OperationID: operationID, TurnID: start.TurnID, LeaseID: leaseID,
		BaseRevision: baseRevision, ExpectedRevision: expectedRevision,
		ReservedBytes: 0, ScratchBytes: restoreBytes, LoadIDs: load,
		ReserveActualBytes: true,
		// This is an internal abandoned-reservation cleanup lease, not a
		// task deadline. The active turn renews it from its live lease.
		ExpiresAt: time.Now().UTC().Add(reservationTTL),
	}
	if head != nil {
		req.Runtime = head.Runtime
	}
	if err = grant.TurnBarrier.BindLeaseCheck(start.Fence); err != nil {
		return nil, imProjectStageError("lease", err)
	}
	var runtimeGuard WorkspaceTurnRuntime
	if req.Runtime != nil {
		runtimeGuard = m.skills.GuardWorkspaceRuntime
	}
	turn, err := store.BeginTurn(ctx, scope, req, start.Fence, runtimeGuard)
	if err != nil {
		return nil, imProjectStageError("reserve", err)
	}
	handle := &IMProjectTurn{
		manager: m, store: store, scope: scope, base: head, turn: turn,
		guard: guard, grant: grant,
		reservationTTL: reservationTTL, renewCtx: context.WithoutCancel(ctx),
		renewParentDone: ctx.Done(), renewStop: make(chan struct{}),
	}
	if turn.receipt != nil {
		handle.replayed = turn.receipt
		return handle, nil
	}
	handle.source = func(checkCtx context.Context) error {
		_, err := store.permit(checkCtx, store.db.WithContext(checkCtx), scope, "read", head)
		return err
	}
	handle.startRenew()
	restoreCtx := WithIMProjectSourceCheck(ctx, handle.source)
	if err = turn.Restore(restoreCtx, func(file WorkspaceFile) (io.WriteCloser, error) {
		reader, writer := io.Pipe()
		done := make(chan error, 1)
		go func() {
			restoreErr := guard.RestoreIMProjectFile(
				restoreCtx, grant.SessionID, file.Path, file.SHA256, file.Size, reader,
			)
			_ = reader.Close()
			done <- restoreErr
		}()
		return &imProjectRestoreSink{PipeWriter: writer, done: done}, nil
	}); err != nil {
		handle.stopRenew()
		return nil, imProjectStageError("restore", err)
	}
	return handle, nil
}

type imProjectRestoreSink struct {
	*io.PipeWriter
	done chan error
}

func (s *imProjectRestoreSink) Close() error {
	closeErr := s.PipeWriter.Close()
	restoreErr := <-s.done
	if restoreErr != nil {
		return restoreErr
	}
	return closeErr
}

// AlreadyExecuted reports a server-verified committed receipt without an
// active reservation or working copy.
func (t *IMProjectTurn) AlreadyExecuted() bool {
	return t != nil && t.replayed != nil
}

// Apply installs the periodic source checks on the main execution context.
func (t *IMProjectTurn) Apply(ctx context.Context) context.Context {
	if t == nil || ctx == nil {
		return ctx
	}
	return WithIMProjectSourceCheck(ctx, t.source)
}

func (t *IMProjectTurn) startRenew() {
	if t == nil || t.turn == nil || t.reservationTTL <= 0 || t.renewCtx == nil || t.renewStop == nil {
		return
	}
	interval := t.reservationTTL / 3
	if interval < time.Second {
		interval = time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-t.renewStop:
				return
			case <-t.renewParentDone:
				return
			case <-ticker.C:
				if t.source != nil {
					// Renewal is also the long-turn source check. A revoked
					// source therefore stops extending the abandoned
					// reservation and every guarded operation rechecks it
					// directly before doing work. Do not renew inside each
					// revalidate callback: that would race every restore
					// read transaction with a cleanup-lease write.
					if err := t.source(t.renewCtx); err != nil {
						continue
					}
				}
				_ = t.turn.Renew(t.renewCtx, t.reservationTTL)
			}
		}
	}()
}

func (t *IMProjectTurn) stopRenew() {
	if t == nil || t.renewStop == nil {
		return
	}
	t.renewOnce.Do(func() { close(t.renewStop) })
}

// Finish seals project writes, verifies the frozen container and lease, reads
// and validates the final snapshot, and commits only when content digests
// changed. Missing restored base files are rejected instead of implicitly
// deleting them. The barrier stops the container last, including when commit
// validation fails.
func (t *IMProjectTurn) Finish(ctx context.Context) (*WorkspaceManifest, bool, error) {
	if t == nil || t.turn == nil || t.store == nil || t.grant.TurnBarrier == nil {
		return nil, false, ErrWorkspaceUnavailable
	}
	t.finishMu.Lock()
	defer t.finishMu.Unlock()
	defer t.stopRenew()
	abort := func() {
		base := context.Background()
		if ctx != nil {
			base = context.WithoutCancel(ctx)
		}
		cleanup, cancel := context.WithTimeout(base, 5*time.Second)
		defer cancel()
		_ = t.turn.Abort(cleanup)
	}
	if receipt := t.replayed; receipt != nil {
		stopCtx := ctx
		if stopCtx == nil {
			stopCtx = context.Background()
		}
		return receipt, true, t.grant.TurnBarrier.SealAndStop(stopCtx)
	}
	if t.committed != nil {
		stopCtx := ctx
		if stopCtx == nil {
			stopCtx = context.Background()
		}
		return t.committed, true, t.grant.TurnBarrier.SealAndStop(stopCtx)
	}
	if ctx == nil || ctx.Err() != nil {
		abort()
		if ctx == nil {
			return nil, false, ErrWorkspaceUnavailable
		}
		return nil, false, ctx.Err()
	}
	if _, bound := t.grant.TurnBarrier.ProjectSandboxID(); !bound {
		if t.base != nil && len(t.base.Files) > 0 {
			abort()
			return nil, false, errors.New("IM project working copy is not bound")
		}
		// The model performed no container operation and the project had no
		// prior files. There is no new revision and nothing to stop.
		abort()
		return nil, false, nil
	}
	var (
		result  *WorkspaceManifest
		changed bool
	)
	err := t.grant.TurnBarrier.SealProject(ctx, func(commitCtx context.Context) error {
		snapshot, err := t.guard.InspectIMProject(commitCtx, t.scope.SessionID)
		if err != nil {
			return err
		}
		changes, err := t.deltas(commitCtx, snapshot)
		if err != nil {
			return err
		}
		if len(changes) == 0 {
			return nil
		}
		result, err = t.turn.Save(commitCtx, changes)
		if err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		if changed && result != nil {
			// The project revision committed; only container stop/cleanup
			// failed. Keep the receipt and let the durable turn lock quarantine
			// and reconcile the stop. Never abort a committed revision.
			t.committed = result
			return result, true, err
		}
		abort()
		return nil, false, err
	}
	if !changed {
		abort()
		return nil, false, nil
	}
	t.committed = result
	return result, true, nil
}

func (t *IMProjectTurn) deltas(
	ctx context.Context, snapshot sandbox.IMProjectSnapshot,
) ([]WorkspaceDelta, error) {
	baseByPath := map[string]WorkspaceFile{}
	if t.base != nil {
		for _, file := range t.base.Files {
			baseByPath[file.Path] = file
		}
	}
	if !snapshot.Present && len(baseByPath) > 0 {
		return nil, errors.New("IM project working copy disappeared")
	}
	if !snapshot.Present && len(snapshot.Files) != 0 {
		return nil, ErrWorkspaceManifest
	}
	if len(snapshot.Files) > sandbox.IMMaxProjectFiles || snapshot.TotalBytes < 0 ||
		snapshot.TotalBytes > sandbox.IMMaxProjectBytes {
		return nil, ErrWorkspaceManifest
	}
	seen := make(map[string]bool, len(snapshot.Files))
	var changes []WorkspaceDelta
	var total int64
	for _, current := range snapshot.Files {
		if seen[current.Path] || !safeWorkspacePath(current.Path) ||
			current.Size < 0 || current.Size > sandbox.IMMaxProjectFileBytes ||
			current.Size > sandbox.IMMaxProjectBytes-total ||
			strings.Count(current.Path, "/") > sandbox.IMMaxProjectDepth {
			return nil, ErrWorkspaceManifest
		}
		seen[current.Path] = true
		total += current.Size
		old, existed := baseByPath[current.Path]
		if existed && old.Size == current.Size && old.SHA256 == current.SHA256 {
			continue
		}
		maxBytes := current.Size
		if maxBytes <= 0 {
			maxBytes = 1
		}
		data, err := t.guard.ReadIMProjectFile(
			ctx, t.scope.SessionID, current.Path, current.SHA256, current.Size, maxBytes,
		)
		if err != nil || int64(len(data)) != current.Size ||
			workspaceDigest(data) != current.SHA256 {
			return nil, ErrWorkspaceUnavailable
		}
		fileID := imProjectNewFileID(t.scope, current.Path)
		kind := "file"
		if existed {
			fileID, kind = old.FileID, old.Kind
		}
		body := append([]byte(nil), data...)
		changes = append(changes, WorkspaceDelta{
			FileID: fileID, Path: current.Path, Kind: kind,
			Size: current.Size, SHA256: current.SHA256,
			Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(string(body))), nil },
		})
	}
	for relative := range baseByPath {
		if !seen[relative] {
			return nil, fmt.Errorf("IM project deletion is not supported: %s", path.Base(relative))
		}
	}
	if total != snapshot.TotalBytes {
		return nil, ErrWorkspaceManifest
	}
	return changes, nil
}

// Abort is idempotent and preserves the last committed revision.
func (t *IMProjectTurn) Abort(ctx context.Context) error {
	if t == nil || t.turn == nil {
		return nil
	}
	t.finishMu.Lock()
	committed := t.committed != nil || t.replayed != nil
	t.finishMu.Unlock()
	if committed {
		return nil
	}
	t.stopRenew()
	if ctx == nil {
		ctx = context.Background()
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return t.turn.Abort(cleanup)
}
