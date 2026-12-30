package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"path"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type workspaceDriver interface {
	SupportsWorkspaceObjects() bool
	WorkspaceStoreKey(bool) string
	WorkspaceBackendID() string
	WorkspaceObjectPath(uint64, string) string
	CreateWorkspaceObject(context.Context, uint64, string, string) (io.WriteCloser, error)
	RemoveWorkspaceObject(context.Context, uint64, string, string) error
}

// Bind cleanup to the exact allocating operation, not a path copied into
// a damaged journal from another active or previously retired project.
func workspaceAllocationKey(w workspaceWrite, index int) string {
	raw, _ := json.Marshal([]any{w.ScopeKey, w.OperationID, w.LeaseID, w.StoreKey, index})
	hash := sha256.Sum256(raw)
	return uuid.UUID(hash[:16]).String()
}

// Register the allocation and its recovery key before opening a physical
// object. The catalog and journal change together or neither becomes visible.
func (t *WorkspaceTurn) plan(ctx context.Context, c *WorkspaceCommit, changes []WorkspaceDelta, digest string) (map[string]workspaceStage, error) {
	return t.planWithDeps(ctx, c, changes, digest, nil)
}

// A removal is a manifest change only. It cannot replace an upload, add
// dependencies or remove a file whose Web source dependencies must survive.
func removeWorkspaceFile(base map[string]WorkspaceFile, item WorkspaceDelta) error {
	old, exists := base[item.FileID]
	if !workspaceID(item.FileID) || !exists || old.SourceDeps != nil || item.Open != nil ||
		item.Size != 0 || item.Path != "" || item.SHA256 != "" || item.Kind != "" ||
		len(item.DependsOn)+len(item.Sources)+len(item.SourceRefs) != 0 {
		return ErrWorkspaceManifest
	}
	delete(base, item.FileID)
	return nil
}

func (t *WorkspaceTurn) planWithDeps(ctx context.Context, c *WorkspaceCommit, changes []WorkspaceDelta, digest string, deps map[string]*types.WorkspaceSourceDeps) (map[string]workspaceStage, error) {
	drv, ok := t.store.files.(workspaceDriver)
	if !ok || !drv.SupportsWorkspaceObjects() {
		return nil, ErrWorkspaceUnavailable
	}
	staged := map[string]workspaceStage{}
	err := t.store.within(ctx, t.scope, "stage", func(tx *gorm.DB, h workspaceHead) error {
		j, err := t.current(ctx, tx, h)
		if err != nil || j.Digest != "" {
			return ErrWorkspaceConflict
		}
		j.Digest = digest
		d, err := t.store.permit(ctx, tx, t.scope, "commit", t.base)
		if err != nil {
			return err
		}
		base := map[string]WorkspaceFile{}
		if t.base != nil {
			for _, f := range t.base.Files {
				base[f.FileID] = f
			}
		}
		catalog := NewResourceCatalog(repository.NewResourceRepository(tx))
		budget := t.write.ReservedBytes
		changed := map[string]WorkspaceDelta{}
		for _, item := range changes {
			if _, ok := changed[item.FileID]; ok {
				return ErrWorkspaceManifest
			}
			if item.Delete {
				if deps[item.FileID] != nil || removeWorkspaceFile(base, item) != nil {
					return ErrWorkspaceManifest
				}
				changed[item.FileID] = item
				continue
			}
			if !workspaceID(item.FileID) || !workspaceID(item.Kind) || !safeWorkspacePath(item.Path) || !workspaceHash.MatchString(item.SHA256) || item.Size < 0 || item.Size > d.Limits["file_bytes"] || len(item.DependsOn) > 4096 {
				return ErrWorkspaceManifest
			}
			old := base[item.FileID]
			if item.DependsOn == nil {
				for id := range old.Dependencies {
					item.DependsOn = append(item.DependsOn, id)
				}
			}
			changed[item.FileID] = item
			f := WorkspaceFile{
				FileID: item.FileID, Path: item.Path, Kind: item.Kind, SHA256: item.SHA256, Size: item.Size,
				SourceDeps: mergeWorkspaceDeps(old.SourceDeps, deps[item.FileID]), Sources: slices.Clone(old.Sources), SourceRefs: slices.Clone(old.SourceRefs),
			}
			for _, src := range item.Sources {
				if !slices.Contains(f.Sources, src) {
					f.Sources = append(f.Sources, src)
				}
			}
			for _, src := range item.SourceRefs {
				if !slices.Contains(f.SourceRefs, src) {
					f.SourceRefs = append(f.SourceRefs, src)
				}
			}
			if old.SHA256 == f.SHA256 && old.Size == f.Size {
				f.Resource = old.Resource
			} else {
				if item.Open == nil || item.Size > budget {
					return ErrWorkspaceUnavailable
				}
				budget -= item.Size
				key := workspaceAllocationKey(t.write, len(j.Objects))
				stagePath := drv.WorkspaceObjectPath(t.scope.TenantID, key)
				if stagePath == "" {
					return ErrWorkspaceUnavailable
				}
				ref, err := catalog.Register(ctx, t.scope.TenantID, stagePath, interfaces.ResourceRegistration{
					OriginalName: path.Base(item.Path), Size: item.Size, ContentHash: item.SHA256, Kind: "file",
				})
				if err != nil {
					return err
				}
				f.Resource = ref
				stage := workspaceStage{Key: key, Ref: ref}
				staged[item.FileID] = stage
				j.Objects = append(j.Objects, stage)
			}
			base[item.FileID] = f
		}
		if len(base) > 4096 {
			return ErrWorkspaceManifest
		}
		resolving := map[string]bool{}
		var resolve func(string) error
		resolve = func(id string) error {
			f, ok := base[id]
			if !ok || resolving[id] {
				return ErrWorkspaceManifest
			}
			if f.VersionID != "" {
				return nil
			}
			resolving[id] = true
			for _, dep := range changed[id].DependsOn {
				if err := resolve(dep); err != nil {
					return err
				}
				if f.Dependencies == nil {
					f.Dependencies = map[string]string{}
				}
				f.Dependencies[dep] = base[dep].VersionID
			}
			f.VersionID = WorkspaceVersionID(f)
			base[id] = f
			delete(resolving, id)
			return nil
		}
		for id := range base {
			if err := resolve(id); err != nil {
				return err
			}
			c.Files = append(c.Files, base[id])
		}
		slices.SortFunc(c.Files, func(a, b WorkspaceFile) int {
			return cmp.Compare(a.FileID, b.FileID)
		})
		if err = validateWorkspaceCommit(t.scope, *c); err != nil {
			return err
		}
		if _, err = t.store.permit(ctx, tx, t.scope, "commit", &WorkspaceManifest{WorkspaceCommit: *c}); err != nil {
			return err
		}
		raw, _ := json.Marshal(j)
		return t.write.query(tx).UpdateColumn("staged_json", string(raw)).Error
	})
	return staged, err
}

func (t *WorkspaceTurn) upload(ctx context.Context, d WorkspaceDelta, stage workspaceStage) error {
	drv, ok := t.store.files.(workspaceDriver)
	if !ok {
		return ErrWorkspaceUnavailable
	}
	var dst io.WriteCloser
	err := t.store.within(ctx, t.scope, "stage", func(tx *gorm.DB, h workspaceHead) error {
		if _, err := t.current(ctx, tx, h); err != nil {
			return err
		}
		var err error
		dst, err = drv.CreateWorkspaceObject(ctx, t.scope.TenantID, t.write.StoreKey, stage.Key)
		return err
	})
	if err != nil || dst == nil {
		if dst != nil {
			_ = dst.Close()
		}
		return ErrWorkspaceUnavailable
	}
	src, err := d.Open()
	if err != nil || src == nil {
		_ = dst.Close()
		return ErrWorkspaceUnavailable
	}
	hash := sha256.New()
	n, writeErr := io.Copy(io.MultiWriter(workspaceSink{ctx, t, dst}, hash), io.LimitReader(src, d.Size+1))
	readErr := src.Close()
	syncer, ok := dst.(interface{ Sync() error })
	synced := ok && syncer.Sync() == nil
	closeErr := dst.Close()
	if n != d.Size || writeErr != nil || readErr != nil || !synced || closeErr != nil || hex.EncodeToString(hash.Sum(nil)) != d.SHA256 {
		return ErrWorkspaceUnavailable
	}
	// Convert the reservation to real disk usage only after validated sync.
	// While the object is in flight, keep its allocation conservative.
	err = t.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspaceStorage(tx); err != nil {
			return err
		}
		update := t.write.query(tx).Where("state='active' AND lease_id=? AND store_key=? AND expires_at>? AND landed_bytes=?", t.write.LeaseID, t.write.StoreKey, time.Now().UTC(), t.landed).UpdateColumn("landed_bytes", gorm.Expr("landed_bytes+?", d.Size))
		if update.Error != nil || update.RowsAffected != 1 {
			return ErrWorkspaceConflict
		}
		return nil
	})
	if err != nil {
		return err
	}
	t.landed += d.Size
	return nil
}

// growReservation converts the exact bytes the commit will allocate into a
// fenced reservation increase. Begins reserve zero for new bytes because
// restoring the base reads existing immutable objects; only actual changed
// files compete for remaining quota.
func (t *WorkspaceTurn) growReservation(ctx context.Context, changes []WorkspaceDelta) error {
	t.renewMu.Lock()
	defer t.renewMu.Unlock()
	base := map[string]WorkspaceFile{}
	if t.base != nil {
		for _, f := range t.base.Files {
			base[f.FileID] = f
		}
	}
	var extra int64
	for _, item := range changes {
		if item.Delete {
			if err := removeWorkspaceFile(base, item); err != nil {
				return err
			}
			continue
		}
		if item.Size < 0 {
			return ErrWorkspaceManifest
		}
		old := base[item.FileID]
		if old.SHA256 == item.SHA256 && old.Size == item.Size {
			continue
		}
		if item.Open == nil || item.Size > math.MaxInt64-extra {
			return ErrWorkspaceManifest
		}
		extra += item.Size
	}
	return t.reserveAdditional(ctx, extra)
}

func (t *WorkspaceTurn) reserveAdditional(ctx context.Context, extra int64) error {
	if extra == 0 {
		return nil
	}
	err := t.store.within(ctx, t.scope, "stage", func(tx *gorm.DB, h workspaceHead) error {
		if _, err := t.current(ctx, tx, h); err != nil {
			return err
		}
		decision, err := t.store.permit(ctx, tx, t.scope, "commit", t.base)
		if err != nil {
			return err
		}
		if err = lockWorkspaceStorage(tx); err != nil {
			return err
		}
		if err = lockWorkspaceUsage(tx, t.scope.TenantID); err != nil {
			return err
		}
		if err = workspaceCapacity(tx, t.scope, decision, extra, nil); err != nil {
			return err
		}
		update := t.write.query(tx).
			Where("state='active' AND lease_id=? AND store_key=? AND expires_at>? AND reserved_bytes=?",
				t.write.LeaseID, t.write.StoreKey, time.Now().UTC(), t.write.ReservedBytes).
			UpdateColumn("reserved_bytes", gorm.Expr("reserved_bytes+?", extra))
		if update.Error != nil || update.RowsAffected != 1 {
			return ErrWorkspaceConflict
		}
		t.write.ReservedBytes += extra
		t.request.ReservedBytes += extra
		return nil
	})
	return err
}

// WorkspaceDeltaWithDeps extends a sealed delta without changing the
// serialization or signatures of existing WorkspaceTurn callers.
type WorkspaceDeltaWithDeps struct {
	WorkspaceDelta
	SourceDeps *types.WorkspaceSourceDeps `json:"source_deps,omitempty"`
}

// SaveWithSourceDeps includes normalized, per-file dependencies in the
// immutable journal digest. The staging plan inherits prior dependencies.
func (t *WorkspaceTurn) SaveWithSourceDeps(ctx context.Context, edits []WorkspaceDeltaWithDeps) (*WorkspaceManifest, error) {
	return t.save(ctx, nil, edits)
}

// Save accepts only declared edits and keeps all omitted files. If the base
// contains a dependent pinned to a replaced version it must be updated too.
func (t *WorkspaceTurn) Save(ctx context.Context, changes []WorkspaceDelta) (result *WorkspaceManifest, err error) {
	return t.save(ctx, changes, nil)
}

// Keep legacy delta encodings byte-identical when no dependencies are supplied.
func (t *WorkspaceTurn) save(ctx context.Context, changes []WorkspaceDelta, edits []WorkspaceDeltaWithDeps) (result *WorkspaceManifest, err error) {
	if !t.busy.CompareAndSwap(false, true) {
		return nil, ErrWorkspaceConflict
	}
	defer t.busy.Store(false)
	defer func() {
		if err != nil {
			_ = t.Abort(ctx)
		}
	}()
	// Validate both entry points only after acquiring busy and installing
	// the abort handler. A rejected concurrent caller must not abort the owner.
	var deps map[string]*types.WorkspaceSourceDeps
	if edits != nil {
		if len(edits) > 4096 {
			return nil, ErrWorkspaceManifest
		}
		changes = make([]WorkspaceDelta, len(edits))
		deps = make(map[string]*types.WorkspaceSourceDeps)
		for i, edit := range edits {
			changes[i] = edit.WorkspaceDelta
			if edit.SourceDeps == nil {
				continue
			}
			if len(edit.SourceDeps.DocIDs)+len(edit.SourceDeps.KBIDs) > 4096 {
				return nil, ErrWorkspaceManifest
			}
			if d := mergeWorkspaceDeps(nil, edit.SourceDeps); d != nil {
				deps[edit.FileID] = d
			}
		}
	}
	if len(changes) == 0 || len(changes) > 4096 {
		return nil, ErrWorkspaceManifest
	}
	var payload any = changes
	if len(deps) > 0 {
		payload = []any{changes, deps}
	}
	raw, err := json.Marshal(payload)
	if err != nil || len(raw) > 8<<20 {
		return nil, ErrWorkspaceManifest
	}
	digest := workspaceDigest(raw)
	var row workspaceWrite
	if err = t.write.query(t.store.db.WithContext(ctx)).Take(&row).Error; err != nil {
		return nil, ErrWorkspaceUnavailable
	}
	if row.State == "committed" {
		var j workspaceJournal
		if json.Unmarshal([]byte(row.StagedJSON), &j) != nil || j.Digest != digest {
			return nil, ErrWorkspaceConflict
		}
		return t.Receipt(ctx)
	}
	if t.request.ReserveActualBytes && !t.uploadsReserved {
		if err = t.growReservation(ctx, changes); err != nil {
			return nil, err
		}
	}
	c := WorkspaceCommit{OperationID: t.request.OperationID, TurnID: t.request.TurnID, Creator: t.scope.Subject, Runtime: t.request.Runtime, BaseRevision: t.request.BaseRevision, ExpectedRevision: t.request.ExpectedRevision}
	staged, err := t.planWithDeps(ctx, &c, changes, digest, deps)
	if err != nil {
		return nil, err
	}
	// A change in provenance alone creates a billable logical version
	// even when the catalog object can be reused without another upload.
	if t.request.ReserveActualBytes && t.base != nil {
		var extra int64
		prior := make(map[string]WorkspaceFile, len(t.base.Files))
		for _, f := range t.base.Files {
			prior[f.FileID] = f
		}
		for _, f := range c.Files {
			old := prior[f.FileID]
			if f.Resource == old.Resource && f.VersionID != old.VersionID {
				extra += f.Size
			}
		}
		if extra != 0 {
			t.renewMu.Lock()
			err = t.reserveAdditional(ctx, extra)
			t.renewMu.Unlock()
			if err != nil {
				return nil, err
			}
		}
	}
	for _, item := range changes {
		if item.Delete {
			continue
		}
		if stage, ok := staged[item.FileID]; ok {
			if err = t.upload(ctx, item, stage); err != nil {
				return nil, err
			}
		}
	}
	if err = t.compatible(ctx, &WorkspaceManifest{WorkspaceCommit: c}); err != nil {
		return nil, err
	}
	store := *t.store
	store.turn = t
	return store.Commit(ctx, t.scope, c)
}

// Abort is idempotent. Only the original generation can stop an active
// reservation. Cleanup is independent of canceled transport and read rights.
func (t *WorkspaceTurn) Abort(ctx context.Context) error {
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return t.store.abortWrite(detached, workspaceWrite{ScopeKey: t.write.ScopeKey, TenantID: t.write.TenantID, OperationID: t.write.OperationID, StoreKey: t.write.StoreKey, LeaseID: t.write.LeaseID}, false)
}

func (s *WorkspaceManifestStore) abortWrite(ctx context.Context, w workspaceWrite, expired bool) error {
	driver, ok := s.files.(workspaceDriver)
	if !ok || driver.WorkspaceStoreKey(false) != w.StoreKey || !workspaceHash.MatchString(w.StoreKey) {
		return ErrWorkspaceUnavailable
	}
	db := s.db.WithContext(ctx)
	q := w.query(db).Where("lease_id=? AND store_key=? AND state='active'", w.LeaseID, w.StoreKey)
	if expired {
		q = q.Where("expires_at<=?", time.Now().UTC())
	}
	if err := q.Updates(map[string]any{"state": "aborted", "reserved_bytes": 0, "landed_bytes": 0, "expires_at": time.Now().UTC()}).Error; err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var row workspaceWrite
		r := w.query(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("state='aborted' AND lease_id=? AND store_key=?", w.LeaseID, w.StoreKey).Find(&row)
		if r.Error != nil || r.RowsAffected == 0 {
			return r.Error
		}
		var journal workspaceJournal
		if json.Unmarshal([]byte(row.StagedJSON), &journal) != nil {
			return ErrWorkspaceUnavailable
		}
		for index, stage := range journal.Objects {
			if stage.Key != workspaceAllocationKey(row, index) {
				return ErrWorkspaceUnavailable
			}
			if err := s.discard(ctx, tx, row, stage); err != nil {
				return err
			}
		}
		return w.query(tx).UpdateColumn("staged_json", "{}").Error
	})
}

func (s *WorkspaceManifestStore) discard(ctx context.Context, tx *gorm.DB, row workspaceWrite, stage workspaceStage) error {
	driver, ok := s.files.(workspaceDriver)
	handle, valid := types.ParseResourcePath(stage.Ref)
	if !ok || !valid {
		return ErrWorkspaceUnavailable
	}
	var resource types.StoredResource
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=? AND handle=?", row.TenantID, handle).Take(&resource).Error; err != nil {
		return err
	}
	expectedPath := driver.WorkspaceObjectPath(row.TenantID, stage.Key)
	if expectedPath == "" || !workspaceObjectLocation(tx, resource) ||
		resource.PhysicalPath != expectedPath || resource.StorageBackendID != driver.WorkspaceBackendID() {
		return ErrWorkspaceUnavailable
	}
	var count int64
	if tx.Model(&types.ResourceBinding{}).Where("resource_id=?", resource.ID).Count(&count).Error != nil || count != 0 {
		return ErrWorkspaceUnavailable
	}
	if tx.Model(&workspaceClaim{}).Where("resource_id=?", resource.ID).Count(&count).Error != nil || count != 0 {
		return ErrWorkspaceUnavailable
	}
	if err := driver.RemoveWorkspaceObject(ctx, row.TenantID, row.StoreKey, stage.Key); err != nil {
		return err
	}
	return tx.Model(&resource).Updates(map[string]any{"state": types.ResourceStateDeleted, "deleted_at": time.Now().UTC()}).Error
}

// ReconcileWrites only covers the authorized project requested by a channel.
func (s *WorkspaceManifestStore) ReconcileWrites(ctx context.Context, scope WorkspaceScope) error {
	var rows []workspaceWrite
	err := s.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		return pendingWorkspaceWrites(tx.Where("tenant_id=? AND scope_key=?", scope.TenantID, h.ScopeKey), &rows)
	})
	if err != nil {
		return err
	}
	return s.reconcile(ctx, rows)
}

// ReconcileWorkspaceWrites is the trusted maintenance entry. No session,
// user credentials or content access are required. Call once per configured
// root from a bounded maintenance job, never expose this as a channel tool.
func ReconcileWorkspaceWrites(ctx context.Context, db *gorm.DB, files interfaces.FileService) error {
	drv, ok := files.(workspaceDriver)
	if db == nil || !ok || !drv.SupportsWorkspaceObjects() {
		return ErrWorkspaceUnavailable
	}
	key := drv.WorkspaceStoreKey(false)
	if !workspaceHash.MatchString(key) {
		// No writer has provisioned this root yet, or an expected mount is gone.
		// Never initialize or infer deletion from an empty directory.
		var n int64
		if err := db.WithContext(ctx).Model(&workspaceWrite{}).Where("state='active' OR (state='aborted' AND staged_json<>'{}')").Limit(1).Select("1").Scan(&n).Error; err != nil || n > 0 {
			return ErrWorkspaceUnavailable
		}
		return nil
	}
	return reconcileWorkspaceStore(ctx, db, files, 0, key)
}

// A named root belongs to exactly one tenant. Only the process-wide root
// and the trusted direct entry point may scan all tenants for a store key.
func reconcileWorkspaceStore(ctx context.Context, db *gorm.DB, files interfaces.FileService, tenant uint64, key string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	query := db.WithContext(ctx).Where("store_key=?", key)
	if tenant != 0 {
		query = query.Where("tenant_id=?", tenant)
	}
	var rows []workspaceWrite
	if err := pendingWorkspaceWrites(query, &rows); err != nil {
		return err
	}
	s := &WorkspaceManifestStore{db: db, files: files}
	return s.reconcile(ctx, rows)
}

func pendingWorkspaceWrites(tx *gorm.DB, rows *[]workspaceWrite) error {
	return tx.Select("tenant_id,scope_key,operation_id,lease_id,store_key").Where("expires_at<=? AND (state='active' OR (state='aborted' AND staged_json<>'{}'))", time.Now().UTC()).Order("expires_at,scope_key,operation_id").Limit(16).Find(rows).Error
}

func (s *WorkspaceManifestStore) reconcile(ctx context.Context, rows []workspaceWrite) error {
	var result error
	for _, w := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if err := s.abortWrite(ctx, w, true); err != nil {
			// Postpone this tombstone so a damaged first batch cannot starve later writes.
			retry := w.query(s.db.WithContext(ctx)).Where("state='aborted' AND lease_id=? AND store_key=? AND staged_json<>'{}'", w.LeaseID, w.StoreKey).UpdateColumn("expires_at", time.Now().UTC().Add(time.Minute))
			result = errors.Join(result, err, retry.Error)
		}
	}
	return result
}
