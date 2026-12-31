package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// WorkspaceTurnRuntime rechecks a pinned execution environment outside DB
// transactions. Channel adapters must supply the trusted runtime guard.
type WorkspaceTurnRuntime func(context.Context, WorkspaceScope, *WorkspaceManifest) error

// WorkspaceTurnRequest is server-owned. LeaseID identifies one execution
// generation. ScratchBytes is free space after tool and input reservations.
type WorkspaceTurnRequest struct {
	OperationID, TurnID, LeaseID, BaseRevision, ExpectedRevision string
	ReservedBytes, ScratchBytes                                  int64
	// ReserveActualBytes defers the new-object reservation until Save has
	// calculated the exact changed-byte plan. It is server-owned and is used
	// by controlled project turns so restoring an existing revision does not
	// consume new-storage quota. Legacy callers keep their explicit
	// ReservedBytes reservation verbatim.
	ReserveActualBytes bool
	// ExpiresAt is the cleanup lease for an abandoned reservation. An active
	// turn renews it from its live lease; it is not a task deadline.
	ExpiresAt time.Time
	LoadIDs   []string
	Runtime   *WorkspaceRuntime
}

// WorkspaceTurn holds metadata only. No path in a retained sandbox is trusted
// between turns. Stopping a channel cancels ctx and calls Abort before release.
type WorkspaceTurn struct {
	busy            atomic.Bool
	renewMu         sync.Mutex
	expiresAt       atomic.Int64
	landed          int64
	uploadsReserved bool
	store           *WorkspaceManifestStore
	scope           WorkspaceScope
	request         WorkspaceTurnRequest
	write           workspaceWrite
	fence           func(context.Context) error
	runtime         WorkspaceTurnRuntime
	base            *WorkspaceManifest
	receipt         *WorkspaceManifest
}

type workspaceJournal struct {
	Digest  string
	Objects []workspaceStage
}
type workspaceStage struct{ Key, Ref string }

func (w workspaceWrite) query(db *gorm.DB) *gorm.DB {
	return db.Model(&workspaceWrite{}).Where("tenant_id=? AND scope_key=? AND operation_id=?", w.TenantID, w.ScopeKey, w.OperationID)
}

func (t *WorkspaceTurn) current(ctx context.Context, tx *gorm.DB, h workspaceHead) (workspaceJournal, error) {
	var w workspaceWrite
	var j workspaceJournal
	drv, ok := t.store.files.(workspaceDriver)
	if !ok || drv.WorkspaceStoreKey(false) != t.write.StoreKey {
		return j, ErrWorkspaceUnavailable
	}
	if h.CurrentID != t.request.ExpectedRevision || t.write.query(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&w).Error != nil ||
		w.StoreKey != t.write.StoreKey || w.LandedBytes != t.landed || w.State != "active" || w.LeaseID != t.write.LeaseID || w.RequestHash != t.write.RequestHash || w.ReservedBytes != t.request.ReservedBytes ||
		json.Unmarshal([]byte(w.StagedJSON), &j) != nil || t.fence(ctx) != nil || ctx.Err() != nil || !time.Now().Before(w.ExpiresAt) {
		return j, ErrWorkspaceConflict
	}
	return j, nil
}

func (t *WorkspaceTurn) compatible(ctx context.Context, m *WorkspaceManifest) error {
	if m != nil && m.Runtime != nil && (t.runtime == nil || t.runtime(ctx, t.scope, m) != nil) {
		return ErrWorkspaceUnavailable
	}
	return nil
}

// BeginTurn reserves the declared change before any bytes leave storage.
// The live fence must be independent of the database connection in use.
func (s *WorkspaceManifestStore) BeginTurn(ctx context.Context, scope WorkspaceScope, r WorkspaceTurnRequest, fence func(context.Context) error, guard WorkspaceTurnRuntime) (*WorkspaceTurn, error) {
	if !workspaceID(r.LeaseID) || !workspaceID(r.OperationID) || !workspaceID(r.TurnID) || r.ReservedBytes < 0 || r.ReserveActualBytes && r.ReservedBytes != 0 || r.ScratchBytes < 0 || len(r.LoadIDs) > 4096 ||
		(r.BaseRevision == "") != (r.ExpectedRevision == "") || r.BaseRevision == "" && len(r.LoadIDs) > 0 || fence == nil || fence(ctx) != nil || !r.ExpiresAt.After(time.Now()) {
		return nil, ErrWorkspaceUnavailable
	}
	for _, id := range r.LoadIDs {
		if !workspaceID(id) {
			return nil, ErrWorkspaceManifest
		}
	}
	r.LoadIDs = slices.Clone(r.LoadIDs)
	if r.Runtime != nil {
		snapshot := *r.Runtime
		r.Runtime = &snapshot
	}
	// A replay after restart may have a new deadline and holder. It may
	// inspect a committed result, never take over a still-active writer.
	payload, _ := json.Marshal([]any{r.TurnID, r.BaseRevision, r.ExpectedRevision, r.ReserveActualBytes, r.LoadIDs, r.Runtime})
	keys := workspaceBuckets(scope)
	w := workspaceWrite{
		TenantID: scope.TenantID, SessionKey: keys[2], SubjectKey: keys[1], LeaseID: workspaceDigest([]byte(r.LeaseID)), OperationID: r.OperationID,
		RequestHash: workspaceDigest(payload), State: "active", ReservedBytes: r.ReservedBytes, ExpiresAt: r.ExpiresAt.UTC(), StagedJSON: "{}",
	}
	t := &WorkspaceTurn{store: s, scope: scope, request: r, write: w, fence: fence, runtime: guard}
	t.expiresAt.Store(r.ExpiresAt.UTC().UnixNano())
	err := s.within(ctx, scope, "reserve", func(tx *gorm.DB, h workspaceHead) error {
		t.write.ScopeKey = h.ScopeKey
		var old workspaceWrite
		err := t.write.query(tx).Take(&old).Error
		if err == nil {
			if old.State != "committed" {
				return ErrWorkspaceConflict
			}
			if old.RequestHash != w.RequestHash {
				// Reusing one operation identity with different server-owned
				// request parameters is a conflict, even after the original
				// operation committed. Reconciliation after a lost reply uses
				// the explicit read-only committed-receipt lookup.
				return ErrWorkspaceConflict
			}
			t.write = old
			t.receipt, err = t.lookup(ctx, tx, h)
			return err
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		drv, ok := s.files.(workspaceDriver)
		if !ok || !drv.SupportsWorkspaceObjects() {
			return ErrWorkspaceUnavailable
		}
		if r.ExpectedRevision != h.CurrentID {
			return ErrWorkspaceConflict
		}
		if r.BaseRevision != "" {
			action := "read"
			if r.BaseRevision != h.CurrentID {
				action = "restore"
			}
			t.base, err = s.load(ctx, tx, scope, h, r.BaseRevision, action)
			if err != nil {
				return err
			}
			if t.base.Runtime != nil {
				if r.Runtime != nil && *r.Runtime != *t.base.Runtime {
					return ErrWorkspaceUnavailable
				}
				t.request.Runtime = t.base.Runtime
			}
		}
		if err = lockWorkspaceStorage(tx); err != nil {
			return err
		}
		if err = lockWorkspaceUsage(tx, scope.TenantID); err != nil {
			return err
		}
		d, err := s.permit(ctx, tx, scope, "commit", &WorkspaceManifest{WorkspaceCommit: WorkspaceCommit{Runtime: t.request.Runtime, OperationID: r.OperationID, TurnID: r.TurnID, Creator: scope.Subject}})
		if err != nil || fence(ctx) != nil || !time.Now().Before(r.ExpiresAt) {
			return ErrWorkspaceUnavailable
		}
		if err = workspaceCapacity(tx, scope, d, r.ReservedBytes, nil); err != nil {
			return err
		}
		var previous workspaceWrite
		seen := tx.Select("store_key").Where("scope_key=?", h.ScopeKey).Limit(1).Find(&previous)
		if seen.Error != nil {
			return seen.Error
		}
		t.write.StoreKey = drv.WorkspaceStoreKey(seen.RowsAffected == 0)
		if !workspaceHash.MatchString(t.write.StoreKey) || seen.RowsAffected != 0 && previous.StoreKey != t.write.StoreKey {
			return ErrWorkspaceUnavailable
		}
		return tx.Create(&t.write).Error
	})
	if err != nil {
		return nil, err
	}
	if t.receipt == nil {
		check := &WorkspaceManifest{WorkspaceCommit: WorkspaceCommit{Runtime: t.request.Runtime}}
		if t.base != nil && t.base.Runtime != nil {
			check = t.base
		}
		if err = t.compatible(ctx, check); err != nil {
			_ = t.Abort(ctx)
			return nil, err
		}
	}
	return t, nil
}

func (t *WorkspaceTurn) lookup(ctx context.Context, tx *gorm.DB, h workspaceHead) (*WorkspaceManifest, error) {
	var prior workspaceRevision
	if err := tx.Where("scope_key=? AND operation_id=?", h.ScopeKey, t.request.OperationID).Take(&prior).Error; err != nil {
		return nil, ErrWorkspaceUnavailable
	}
	return t.store.load(ctx, tx, t.scope, h, prior.ID, "read")
}

// ExpiresAt returns the latest committed expiry of the cleanup reservation.
func (t *WorkspaceTurn) ExpiresAt() time.Time {
	return time.Unix(0, t.expiresAt.Load()).UTC()
}

// Renew extends only the cleanup lease bound to the live fenced reservation.
// It is not a task deadline: an active turn renews this internal reservation
// while it progresses, and a lost lease or abandoned process lets the expired
// reservation be reclaimed by the existing write reconciler.
func (t *WorkspaceTurn) Renew(ctx context.Context, ttl time.Duration) error {
	if t == nil || t.store == nil || ttl <= 0 || ctx == nil || ctx.Err() != nil {
		return ErrWorkspaceUnavailable
	}
	t.renewMu.Lock()
	defer t.renewMu.Unlock()
	var next time.Time
	err := t.store.within(ctx, t.scope, "stage", func(tx *gorm.DB, _ workspaceHead) error {
		var current workspaceWrite
		if err := t.write.query(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkspaceConflict
			}
			return ErrWorkspaceUnavailable
		}
		if current.State == "committed" {
			return nil
		}
		now := time.Now().UTC()
		if current.State != "active" || current.LeaseID != t.write.LeaseID ||
			current.StoreKey != t.write.StoreKey || current.RequestHash != t.write.RequestHash ||
			current.ReservedBytes != t.write.ReservedBytes ||
			!now.Before(current.ExpiresAt) || t.fence(ctx) != nil || ctx.Err() != nil {
			return ErrWorkspaceConflict
		}
		next = now.Add(ttl)
		update := t.write.query(tx).
			Where("state='active' AND lease_id=? AND store_key=? AND expires_at>?", current.LeaseID, current.StoreKey, now).
			UpdateColumn("expires_at", next)
		if update.Error != nil {
			return ErrWorkspaceUnavailable
		}
		if update.RowsAffected != 1 {
			return ErrWorkspaceConflict
		}
		return nil
	})
	// Save copies write by value. Publish only the committed timestamp.
	if err == nil && !next.IsZero() {
		t.expiresAt.Store(next.UnixNano())
	}
	return err
}

// Receipt reconciles a lost reply under fresh read authorization. It never
// publishes an artifact or retries a channel delivery.
func (t *WorkspaceTurn) Receipt(ctx context.Context) (*WorkspaceManifest, error) {
	var result *WorkspaceManifest
	err := t.store.within(ctx, t.scope, "read", func(tx *gorm.DB, h workspaceHead) error {
		var err error
		result, err = t.lookup(ctx, tx, h)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (t *WorkspaceTurn) check(ctx context.Context) error {
	return t.store.within(ctx, t.scope, "stage", func(tx *gorm.DB, h workspaceHead) error {
		if _, err := t.current(ctx, tx, h); err != nil {
			return err
		}
		_, err := t.store.permit(ctx, tx, t.scope, "commit", t.base)
		return err
	})
}

// Restore streams only selected IDs and their pinned dependencies. The sink
// must be exclusive, private and disposable; publish it only on success.
func (t *WorkspaceTurn) Restore(ctx context.Context, open func(WorkspaceFile) (io.WriteCloser, error)) (restoreErr error) {
	if !t.busy.CompareAndSwap(false, true) {
		return ErrWorkspaceConflict
	}
	defer t.busy.Store(false)
	defer func() {
		if restoreErr != nil {
			_ = t.Abort(ctx)
		}
	}()
	if open == nil || t.receipt != nil {
		return fmt.Errorf("workspace restore preflight: %w", ErrWorkspaceUnavailable)
	}
	if err := t.check(ctx); err != nil {
		return fmt.Errorf("workspace restore check: %w", err)
	}
	if len(t.request.LoadIDs) == 0 {
		return nil
	}
	if err := t.compatible(ctx, t.base); err != nil {
		return fmt.Errorf("workspace restore runtime: %w", err)
	}
	byID := map[string]WorkspaceFile{}
	for _, f := range t.base.Files {
		byID[f.FileID] = f
	}
	selected := map[string]bool{}
	remaining := t.request.ScratchBytes
	queue := slices.Clone(t.request.LoadIDs)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if selected[id] {
			continue
		}
		f, ok := byID[id]
		if !ok || f.Size > remaining {
			return fmt.Errorf("workspace restore selection: %w", ErrWorkspaceUnavailable)
		}
		selected[id] = true
		remaining -= f.Size
		for dep := range f.Dependencies {
			queue = append(queue, dep)
		}
	}
	for _, f := range t.base.Files {
		if !selected[f.FileID] {
			continue
		}
		if err := t.check(ctx); err != nil {
			return fmt.Errorf("workspace restore check: %w", err)
		}
		// Do not hand the adapter catalog references or mutable source slices.
		out, err := open(WorkspaceFile{FileID: f.FileID, VersionID: f.VersionID, Path: f.Path, Kind: f.Kind, Size: f.Size, SHA256: f.SHA256})
		if err != nil || out == nil {
			return fmt.Errorf("workspace restore open: %w", ErrWorkspaceUnavailable)
		}
		stageErr := t.store.StageFile(ctx, t.scope, t.base.RevisionID, f.FileID, workspaceSink{ctx, t, out})
		closeErr := out.Close()
		if stageErr != nil || closeErr != nil {
			var failures []error
			if stageErr != nil {
				failures = append(failures, fmt.Errorf("workspace restore stage: %w", stageErr))
			}
			if closeErr != nil {
				failures = append(failures, fmt.Errorf("workspace restore sink: %w", closeErr))
			}
			return errors.Join(failures...)
		}
	}
	if err := t.check(ctx); err != nil {
		return fmt.Errorf("workspace restore check: %w", err)
	}
	return nil
}

type workspaceSink struct {
	ctx  context.Context
	turn *WorkspaceTurn
	out  io.Writer
}

func (s workspaceSink) Write(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, fmt.Errorf("%w: workspace stage context: %w", ErrWorkspaceUnavailable, err)
	}
	if err := s.turn.fence(s.ctx); err != nil {
		return 0, fmt.Errorf("%w: workspace stage fence: %w", ErrWorkspaceUnavailable, err)
	}
	if time.Now().UTC().UnixNano() >= s.turn.expiresAt.Load() {
		return 0, fmt.Errorf("%w: workspace stage lease expired", ErrWorkspaceUnavailable)
	}
	return s.out.Write(p)
}

// WorkspaceDelta describes a sealed server snapshot, never a host filename.
// Delete requires only a base FileID. For new bytes, Open must return a
// non-following reader of the declared regular file.
type WorkspaceDelta struct {
	Delete                     bool `json:"delete,omitempty"`
	FileID, Path, Kind, SHA256 string
	Size                       int64
	Open                       func() (io.ReadCloser, error) `json:"-"`
	DependsOn                  []string
	Sources                    []types.KnowledgeOriginalRef
	SourceRefs                 []types.WorkspaceSourceRef `json:"source_refs,omitempty"`
}
