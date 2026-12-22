package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type workspaceHead struct {
	ScopeKey                string
	TenantID                uint64
	IdentityJSON, CurrentID string
	SequenceNo              int64
}

func (workspaceHead) TableName() string { return "octo_workspace_heads" }

type workspaceRevision struct {
	ID, ScopeKey                           string
	SequenceNo                             int64
	OperationID, PayloadHash, ManifestJSON string
	CreatedAt                              time.Time
	RetiredAt                              *time.Time
}

func (workspaceRevision) TableName() string { return "octo_workspace_revisions" }

type workspaceClaim struct {
	ScopeKey, RevisionID, FileID, VersionID, ResourceID string
	ByteSize                                            int64
}

func (workspaceClaim) TableName() string { return "octo_workspace_claims" }

// WorkspaceManifestStore operates on pre-staged persistent catalog objects.
// It never opens a sandbox, reads a user path or writes a delivery receipt.
type WorkspaceManifestStore struct {
	db        *gorm.DB
	files     interfaces.FileService
	authorize WorkspaceAuthorizer
}

// NewWorkspaceManifestStore requires the storage backend router for this scope
// and a current-turn authorization callback. Neither may be omitted.
func NewWorkspaceManifestStore(db *gorm.DB, files interfaces.FileService, authorize WorkspaceAuthorizer) *WorkspaceManifestStore {
	return &WorkspaceManifestStore{db: db, files: files, authorize: authorize}
}

func (s *WorkspaceManifestStore) permit(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, action string, m *WorkspaceManifest) (WorkspaceDecision, error) {
	d, err := s.authorize(ctx, tx, scope, action, m)
	if err != nil || d.OwnerTenant != scope.TenantID || !d.CanRead || ((action == "commit" || action == "bind") && !d.CanWrite) ||
		(action == "retire" && !d.CanCleanup) || (action == "restore" && !d.CanRestoreHistory) {
		return WorkspaceDecision{}, ErrWorkspaceUnavailable
	}
	return d, nil
}

// All mutations serialize on the scope row. SQLite starts a write transaction
// with a no-op update before reading the head, PostgreSQL uses FOR UPDATE.
func (s *WorkspaceManifestStore) within(ctx context.Context, scope WorkspaceScope, action string, fn func(*gorm.DB, workspaceHead) error) error {
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	session, _ := types.SessionIDFromContext(ctx)
	if s == nil || s.db == nil || s.files == nil || s.authorize == nil || tenant != scope.TenantID || session != scope.SessionID || !scope.valid() {
		return ErrWorkspaceUnavailable
	}
	identity, _ := json.Marshal(scope)
	key := workspaceDigest(identity)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := s.permit(ctx, tx, scope, action, nil); err != nil {
			return err
		}
		if action == "commit" {
			h := workspaceHead{ScopeKey: key, TenantID: tenant, IdentityJSON: string(identity)}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&h).Error; err != nil {
				return err
			}
		}
		lookup := tx.Where("scope_key = ? AND tenant_id = ?", key, tenant)
		if action != "read" {
			if tx.Dialector.Name() == "sqlite" {
				if err := tx.Model(&workspaceHead{}).Where("scope_key = ?", key).UpdateColumn("sequence_no", gorm.Expr("sequence_no")).Error; err != nil {
					return err
				}
			}
			lookup = lookup.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var h workspaceHead
		if err := lookup.Take(&h).Error; err != nil || h.IdentityJSON != string(identity) {
			return ErrWorkspaceUnavailable
		}
		return fn(tx, h)
	})
}

// verifyObjects reads through the configured provider router, using only
// tenant-scoped physical paths resolved from the trusted registry. Lock order
// is independent of document order to avoid multi-project writer deadlocks.
func (s *WorkspaceManifestStore) verifyObjects(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, m *WorkspaceManifest, write bool) (map[string]string, error) {
	byRef := make(map[string]WorkspaceFile)
	for _, f := range m.Files {
		if old, ok := byRef[f.Resource]; ok && (old.Size != f.Size || old.SHA256 != f.SHA256) {
			return nil, ErrWorkspaceManifest
		}
		byRef[f.Resource] = f
	}
	refs := make([]string, 0, len(byRef))
	for ref := range byRef {
		refs = append(refs, ref)
	}
	slices.Sort(refs)
	ids := make(map[string]string, len(refs))
	for _, ref := range refs {
		f := byRef[ref]
		handle, _ := types.ParseResourcePath(ref)
		var obj types.StoredResource
		q := tx.Where("tenant_id = ? AND handle = ? AND state = ?", scope.TenantID, handle, types.ResourceStateActive)
		if write {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := q.Take(&obj).Error; err != nil || obj.Lifecycle != types.ResourceLifecyclePersistent || obj.ExpiresAt != nil ||
			obj.Size != f.Size || obj.ContentHash != f.SHA256 || obj.PhysicalPath == "" {
			return nil, ErrWorkspaceUnavailable
		}
		if _, nested := types.ParseResourcePath(obj.PhysicalPath); nested {
			return nil, ErrWorkspaceUnavailable
		}
		if !write {
			var n int64
			if err := tx.Model(&types.ResourceBinding{}).Where("resource_id = ? AND tenant_id = ? AND owner_type = ? AND owner_id = ?", obj.ID, scope.TenantID, types.ResourceOwnerWorkspaceRevision, m.RevisionID).Count(&n).Error; err != nil || n != 1 {
				return nil, ErrWorkspaceUnavailable
			}
		}
		reader, err := s.files.GetFile(ctx, obj.PhysicalPath)
		if err != nil || reader == nil {
			return nil, ErrWorkspaceUnavailable
		}
		h := sha256.New()
		n, readErr := io.Copy(h, io.LimitReader(reader, obj.Size+1))
		closeErr := reader.Close()
		if readErr != nil || closeErr != nil || n != obj.Size || hex.EncodeToString(h.Sum(nil)) != obj.ContentHash {
			return nil, ErrWorkspaceUnavailable
		}
		ids[ref] = obj.ID
	}
	return ids, nil
}

func (s *WorkspaceManifestStore) load(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, h workspaceHead, id, action string) (*WorkspaceManifest, error) {
	var row workspaceRevision
	if id == "" || tx.Where("scope_key = ? AND id = ? AND retired_at IS NULL", h.ScopeKey, id).Take(&row).Error != nil {
		return nil, ErrWorkspaceUnavailable
	}
	var m WorkspaceManifest
	if workspaceDigest([]byte(row.ManifestJSON)) != row.PayloadHash || json.Unmarshal([]byte(row.ManifestJSON), &m.WorkspaceCommit) != nil ||
		row.OperationID != m.OperationID || validateWorkspaceCommit(scope, m.WorkspaceCommit) != nil {
		return nil, ErrWorkspaceUnavailable
	}
	m.RevisionID, m.Sequence, m.CreatedAt = id, row.SequenceNo, row.CreatedAt
	if _, err := s.permit(ctx, tx, scope, action, &m); err != nil {
		return nil, err
	}
	ids, err := s.verifyObjects(ctx, tx, scope, &m, false)
	if err != nil {
		return nil, err
	}
	var claims []workspaceClaim
	if err = tx.Where("scope_key = ? AND revision_id = ?", h.ScopeKey, id).Find(&claims).Error; err != nil || len(claims) != len(m.Files) {
		return nil, ErrWorkspaceUnavailable
	}
	byFile := map[string]workspaceClaim{}
	for _, c := range claims {
		byFile[c.FileID] = c
	}
	for _, f := range m.Files {
		c := byFile[f.FileID]
		if c.VersionID != f.VersionID || c.ResourceID != ids[f.Resource] || c.ByteSize != f.Size {
			return nil, ErrWorkspaceUnavailable
		}
	}
	if _, err = s.permit(ctx, tx, scope, action, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// Read validates both the durable manifest and its object inventory. A blank
// revision selects the current head. It never falls back from a missing version.
func (s *WorkspaceManifestStore) Read(ctx context.Context, scope WorkspaceScope, id string) (*WorkspaceManifest, error) {
	var result *WorkspaceManifest
	err := s.within(ctx, scope, "read", func(tx *gorm.DB, h workspaceHead) error {
		if id == "" {
			id = h.CurrentID
		}
		var err error
		result, err = s.load(ctx, tx, scope, h, id, "read")
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Commit publishes all files and claims in one transaction. Retrying an
// acknowledged or interrupted write uses the original operation ID and payload.
func (s *WorkspaceManifestStore) Commit(ctx context.Context, scope WorkspaceScope, c WorkspaceCommit) (*WorkspaceManifest, error) {
	if err := validateWorkspaceCommit(scope, c); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(c)
	if err != nil || len(payload) > 8<<20 {
		return nil, ErrWorkspaceManifest
	}
	digest := workspaceDigest(payload)
	var result *WorkspaceManifest
	err = s.within(ctx, scope, "commit", func(tx *gorm.DB, h workspaceHead) error {
		var prior workspaceRevision
		lookup := tx.Where("scope_key = ? AND operation_id = ?", h.ScopeKey, c.OperationID).Take(&prior).Error
		if lookup == nil {
			if prior.PayloadHash != digest {
				return ErrWorkspaceConflict
			}
			existing, err := s.load(ctx, tx, scope, h, prior.ID, "read")
			result = existing
			return err
		}
		if !errors.Is(lookup, gorm.ErrRecordNotFound) {
			return lookup
		}
		if h.CurrentID != c.ExpectedRevision {
			return ErrWorkspaceConflict
		}
		if c.BaseRevision != "" {
			action := "read"
			if c.BaseRevision != h.CurrentID {
				action = "restore"
			}
			if _, err := s.load(ctx, tx, scope, h, c.BaseRevision, action); err != nil {
				return err
			}
		}
		m := &WorkspaceManifest{WorkspaceCommit: c, RevisionID: uuid.NewString(), Sequence: h.SequenceNo + 1, CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
		decision, err := s.permit(ctx, tx, scope, "commit", m)
		if err != nil {
			return err
		}
		var extra int64
		for _, f := range m.Files {
			if f.Size > decision.Limits["file_bytes"] {
				return ErrWorkspaceUnavailable
			}
			var n int64
			if err = tx.Model(&workspaceClaim{}).Where("scope_key = ? AND file_id = ? AND version_id = ?", h.ScopeKey, f.FileID, f.VersionID).Limit(1).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				extra += f.Size
			}
		}
		if extra > decision.Remaining {
			return ErrWorkspaceUnavailable
		}
		ids, err := s.verifyObjects(ctx, tx, scope, m, true)
		if err != nil {
			return err
		}
		row := workspaceRevision{ID: m.RevisionID, ScopeKey: h.ScopeKey, SequenceNo: m.Sequence, OperationID: c.OperationID, PayloadHash: digest, ManifestJSON: string(payload), CreatedAt: m.CreatedAt}
		if err = tx.Create(&row).Error; err != nil {
			return err
		}
		claims := make([]workspaceClaim, 0, len(c.Files))
		for _, f := range m.Files {
			claims = append(claims, workspaceClaim{ScopeKey: h.ScopeKey, RevisionID: m.RevisionID, FileID: f.FileID, VersionID: f.VersionID, ResourceID: ids[f.Resource], ByteSize: f.Size})
		}
		if err = tx.CreateInBatches(claims, 100).Error; err != nil {
			return err
		}
		repo := repository.NewResourceRepository(tx)
		for _, resourceID := range ids {
			if err = repo.CreateBinding(ctx, &types.ResourceBinding{TenantID: scope.TenantID, ResourceID: resourceID, OwnerType: types.ResourceOwnerWorkspaceRevision, OwnerID: m.RevisionID, Relation: types.ResourceRelationSourceFile}); err != nil {
				return err
			}
		}
		if latest, err := s.permit(ctx, tx, scope, "commit", m); err != nil || latest.OwnerRevision != decision.OwnerRevision || latest.ProviderRevision != decision.ProviderRevision || latest.Remaining < extra {
			return ErrWorkspaceUnavailable
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		write := tx.Model(&workspaceHead{}).Where("scope_key = ? AND current_id = ? AND sequence_no = ?", h.ScopeKey, h.CurrentID, h.SequenceNo).Updates(map[string]any{"current_id": m.RevisionID, "sequence_no": m.Sequence})
		if write.Error != nil {
			return write.Error
		}
		if write.RowsAffected != 1 {
			return ErrWorkspaceConflict
		}
		result = m
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
