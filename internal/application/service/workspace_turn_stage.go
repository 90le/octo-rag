package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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
	CreateWorkspaceObject(context.Context, uint64, string) (io.WriteCloser, error)
	RemoveWorkspaceObject(context.Context, uint64, string) error
}

func workspaceStagePath(tenant uint64, key string) string {
	return fmt.Sprintf("local://%d/%s/%s", tenant, WorkspaceObjectDirectory, key)
}

// Register the allocation and its recovery key before opening a physical
// object. The catalog and journal change together or neither becomes visible.
func (t *WorkspaceTurn) plan(ctx context.Context, c *WorkspaceCommit, changes []WorkspaceDelta, digest string) (map[string]workspaceStage, error) {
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
			if !workspaceID(item.FileID) || !workspaceID(item.Kind) || !safeWorkspacePath(item.Path) || !workspaceHash.MatchString(item.SHA256) || item.Size < 0 || item.Size > d.Limits["file_bytes"] || len(item.DependsOn) > 4096 {
				return ErrWorkspaceManifest
			}
			if _, ok := changed[item.FileID]; ok {
				return ErrWorkspaceManifest
			}
			old := base[item.FileID]
			if item.DependsOn == nil {
				for id := range old.Dependencies {
					item.DependsOn = append(item.DependsOn, id)
				}
			}
			changed[item.FileID] = item
			f := WorkspaceFile{FileID: item.FileID, Path: item.Path, Kind: item.Kind, SHA256: item.SHA256, Size: item.Size, Sources: slices.Clone(old.Sources)}
			for _, src := range item.Sources {
				if !slices.Contains(f.Sources, src) {
					f.Sources = append(f.Sources, src)
				}
			}
			if old.SHA256 == f.SHA256 && old.Size == f.Size {
				f.Resource = old.Resource
			} else {
				if item.Open == nil || item.Size > budget {
					return ErrWorkspaceUnavailable
				}
				budget -= item.Size
				key := uuid.NewString()
				ref, err := catalog.Register(ctx, t.scope.TenantID, workspaceStagePath(t.scope.TenantID, key), interfaces.ResourceRegistration{OriginalName: path.Base(item.Path), Size: item.Size, ContentHash: item.SHA256, Kind: "file"})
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
		dst, err = drv.CreateWorkspaceObject(ctx, t.scope.TenantID, stage.Key)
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
	return nil
}

// Save accepts only declared edits and keeps all omitted files. If the base
// contains a dependent pinned to a replaced version it must be updated too.
func (t *WorkspaceTurn) Save(ctx context.Context, changes []WorkspaceDelta) (result *WorkspaceManifest, err error) {
	if !t.busy.CompareAndSwap(false, true) {
		return nil, ErrWorkspaceConflict
	}
	defer t.busy.Store(false)
	defer func() {
		if err != nil {
			_ = t.Abort(ctx)
		}
	}()
	if len(changes) == 0 || len(changes) > 4096 {
		return nil, ErrWorkspaceManifest
	}
	raw, err := json.Marshal(changes)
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
	c := WorkspaceCommit{OperationID: t.request.OperationID, TurnID: t.request.TurnID, Creator: t.scope.Subject, Runtime: t.request.Runtime, BaseRevision: t.request.BaseRevision, ExpectedRevision: t.request.ExpectedRevision}
	staged, err := t.plan(ctx, &c, changes, digest)
	if err != nil {
		return nil, err
	}
	for _, item := range changes {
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
	return t.store.abortWrite(detached, t.write, false)
}

func (s *WorkspaceManifestStore) abortWrite(ctx context.Context, w workspaceWrite, expired bool) error {
	db := s.db.WithContext(ctx)
	q := w.query(db).Where("lease_id=? AND state='active'", w.LeaseID)
	if expired {
		q = q.Where("expires_at<=?", time.Now().UTC())
	}
	if err := q.Updates(map[string]any{"state": "aborted", "reserved_bytes": 0}).Error; err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var row workspaceWrite
		r := w.query(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("state='aborted' AND lease_id=?", w.LeaseID).Find(&row)
		if r.Error != nil || r.RowsAffected == 0 {
			return r.Error
		}
		var journal workspaceJournal
		if json.Unmarshal([]byte(row.StagedJSON), &journal) != nil {
			return ErrWorkspaceUnavailable
		}
		for _, stage := range journal.Objects {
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
	if !workspaceObjectLocation(tx, resource) || resource.PhysicalPath != workspaceStagePath(row.TenantID, stage.Key) {
		return ErrWorkspaceUnavailable
	}
	var count int64
	if tx.Model(&types.ResourceBinding{}).Where("resource_id=?", resource.ID).Count(&count).Error != nil || count != 0 {
		return ErrWorkspaceUnavailable
	}
	if tx.Model(&workspaceClaim{}).Where("resource_id=?", resource.ID).Count(&count).Error != nil || count != 0 {
		return ErrWorkspaceUnavailable
	}
	if err := driver.RemoveWorkspaceObject(ctx, row.TenantID, stage.Key); err != nil {
		return err
	}
	return tx.Model(&resource).Updates(map[string]any{"state": types.ResourceStateDeleted, "deleted_at": time.Now().UTC()}).Error
}

// ReconcileWrites is a bounded tenant-local maintenance pass. A committed
// receipt is immutable, even if the original writer lost its response.
func (s *WorkspaceManifestStore) ReconcileWrites(ctx context.Context, scope WorkspaceScope) error {
	var rows []workspaceWrite
	err := s.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		return tx.Where("tenant_id=? AND scope_key=?", scope.TenantID, h.ScopeKey).
			Where("(state='active' AND expires_at<=?) OR (state='aborted' AND staged_json<>'{}')", time.Now().UTC()).Order("expires_at").Limit(16).Find(&rows).Error
	})
	if err != nil {
		return err
	}
	for _, w := range rows {
		if err = s.abortWrite(ctx, w, true); err != nil {
			return err
		}
	}
	return nil
}
