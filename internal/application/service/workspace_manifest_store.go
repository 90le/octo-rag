package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	ScopeKey, RevisionID, FileID, VersionID, ResourceID, LocationHash string
	ByteSize                                                          int64
}

func (workspaceClaim) TableName() string { return "octo_workspace_claims" }

// WorkspaceManifestStore operates on pre-staged persistent catalog objects.
// It never opens a sandbox, reads a user path or writes a delivery receipt.
type WorkspaceManifestStore struct {
	db        *gorm.DB
	files     interfaces.FileService
	authorize workspaceAuthorizer
	audit     bool
	turn      *WorkspaceTurn
}

// newWorkspaceManifestStore requires the storage backend router for this scope
// and a current-turn authorization callback. Neither may be omitted.
func newWorkspaceManifestStore(db *gorm.DB, files interfaces.FileService, authorize workspaceAuthorizer) *WorkspaceManifestStore {
	return &WorkspaceManifestStore{db: db, files: files, authorize: authorize}
}

func (s *WorkspaceManifestStore) permit(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, action string, m *WorkspaceManifest) (WorkspaceDecision, error) {
	if action == "commit" && s.turn != nil && s.turn.scope == scope {
		ctx = withWorkspaceLanded(ctx, s.turn.landed)
	}
	d, err := s.authorize(ctx, tx, scope, action, m)
	if err != nil || ctx.Err() != nil || (action != "retire" && !liveWorkspaceDeps(ctx, tx, scope, m)) || d.OwnerTenant != scope.TenantID || !d.CanRead || ((action == "commit" || action == "bind") && !d.CanWrite) ||
		(action == "retire" && !d.CanCleanup) || (action == "restore" && !d.CanRestoreHistory) {
		return WorkspaceDecision{}, ErrWorkspaceUnavailable
	}
	return d, nil
}

// All mutations serialize on the scope row. SQLite starts a write transaction
// with a no-op update before reading the head, PostgreSQL uses FOR UPDATE.
func (s *WorkspaceManifestStore) within(ctx context.Context, scope WorkspaceScope, action string, fn func(*gorm.DB, workspaceHead) error) (result error) {
	if s == nil || s.db == nil {
		return ErrWorkspaceUnavailable
	}
	if s.audit {
		defer func() {
			if result != nil {
				s.recordAccess(ctx, scope, action, result)
			}
		}()
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return s.withinTx(ctx, tx, scope, action, fn)
	})
}

// withinTx shares the caller's transaction, including scope locks, live
// policy checks and the success audit. It never opens another connection.
func (s *WorkspaceManifestStore) withinTx(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, action string, fn func(*gorm.DB, workspaceHead) error) error {
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	session, _ := types.SessionIDFromContext(ctx)
	if s == nil || s.db == nil || s.files == nil || s.authorize == nil || tenant != scope.TenantID || session != scope.SessionID || !scope.valid() {
		return ErrWorkspaceUnavailable
	}
	identity, _ := json.Marshal(scope)
	key := workspaceDigest(identity)
	// Start SQLite writes before authorization reads so concurrent writers
	// wait instead of trying to upgrade an obsolete WAL snapshot. Audited
	// reads also insert an audit row, so they must begin as writers too.
	writesRow := (action != "read" && action != "prepare") || (s.audit && action != "prepare")
	if writesRow && tx.Name() == "sqlite" {
		if err := tx.Model(&workspaceHead{}).Where("scope_key = ?", key).UpdateColumn("sequence_no", gorm.Expr("sequence_no")).Error; err != nil {
			return err
		}
	}
	gate := action
	if action == "prepare" || action == "reserve" {
		gate = "read"
	}
	if _, err := s.permit(ctx, tx, scope, gate, nil); err != nil {
		return err
	}
	if action == "commit" || action == "reserve" {
		h := workspaceHead{ScopeKey: key, TenantID: tenant, IdentityJSON: string(identity)}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&h).Error; err != nil {
			return err
		}
	}
	lookup := tx.Where("scope_key = ? AND tenant_id = ?", key, tenant)
	if action != "read" && action != "prepare" {
		lookup = lookup.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var h workspaceHead
	lookupErr := lookup.Take(&h).Error
	if action == "prepare" && errors.Is(lookupErr, gorm.ErrRecordNotFound) {
		return fn(tx, workspaceHead{ScopeKey: key, TenantID: tenant, IdentityJSON: string(identity)})
	}
	if lookupErr != nil || h.IdentityJSON != string(identity) {
		return ErrWorkspaceUnavailable
	}
	if err := fn(tx, h); err != nil {
		return err
	}
	if s.audit && action != "prepare" {
		if err := workspaceAudit(tx, scope, action, types.AuditOutcomeSuccess); err != nil {
			return fmt.Errorf("%w: workspace audit: %w", ErrWorkspaceUnavailable, err)
		}
	}
	return nil
}

// verifyObjects checks catalog metadata only, never provider I/O. Lock order
// is independent of document order to avoid multi-project writer deadlocks.
func (s *WorkspaceManifestStore) verifyObjects(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, m *WorkspaceManifest, write bool) (map[string]workspaceObject, error) {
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
	ids := make(map[string]workspaceObject, len(refs))
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f := byRef[ref]
		handle, _ := types.ParseResourcePath(ref)
		var obj types.StoredResource
		q := tx.Where("tenant_id = ? AND handle = ? AND state = ?", scope.TenantID, handle, types.ResourceStateActive)
		if write {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := q.Take(&obj).Error; err != nil || !s.matchesWorkspaceObject(tx, scope, f, obj) {
			return nil, ErrWorkspaceUnavailable
		}
		if !write && m.RevisionID != "" {
			var n int64
			if err := tx.Model(&types.ResourceBinding{}).Where("resource_id = ? AND tenant_id = ? AND owner_type = ? AND owner_id = ?", obj.ID, scope.TenantID, types.ResourceOwnerWorkspaceRevision, m.RevisionID).Count(&n).Error; err != nil || n != 1 {
				return nil, ErrWorkspaceUnavailable
			}
		}
		ids[ref] = workspaceObject{obj.ID, obj.LocationHash, obj.PhysicalPath, obj.ContentHash, obj.Size}
	}
	return ids, nil
}

// Both full-tree reads and batched version listings use the same catalog
// and physical-location checks. The latter never opens sibling objects.
func (s *WorkspaceManifestStore) matchesWorkspaceObject(tx *gorm.DB, scope WorkspaceScope, f WorkspaceFile, obj types.StoredResource) bool {
	if obj.TenantID != scope.TenantID || obj.State != types.ResourceStateActive || obj.DeletedAt.Valid ||
		obj.Lifecycle != types.ResourceLifecyclePersistent || obj.ExpiresAt != nil || obj.Size != f.Size ||
		obj.ContentHash != f.SHA256 || obj.PhysicalPath == "" {
		return false
	}
	if drv, ok := s.files.(workspaceDriver); ok && drv.SupportsWorkspaceObjects() && obj.StorageBackendID != drv.WorkspaceBackendID() {
		return false
	}
	return workspaceObjectLocation(tx, obj)
}

func (row workspaceRevision) decode(scope WorkspaceScope) (WorkspaceManifest, error) {
	var m WorkspaceManifest
	if workspaceDigest([]byte(row.ManifestJSON)) != row.PayloadHash || json.Unmarshal([]byte(row.ManifestJSON), &m.WorkspaceCommit) != nil ||
		row.OperationID != m.OperationID || validateWorkspaceCommit(scope, m.WorkspaceCommit) != nil {
		return WorkspaceManifest{}, ErrWorkspaceUnavailable
	}
	m.RevisionID, m.Sequence, m.CreatedAt = row.ID, row.SequenceNo, row.CreatedAt
	return m, nil
}

func (s *WorkspaceManifestStore) load(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, h workspaceHead, id, action string, inventory ...map[string]workspaceObject) (*WorkspaceManifest, error) {
	return s.loadMember(ctx, tx, scope, h, id, action, "", inventory...)
}

// authorizedManifest validates revision metadata and all source permissions.
// Reading or binding bytes also requires the member checks in loadMember.
func (s *WorkspaceManifestStore) authorizedManifest(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, h workspaceHead, id, action string) (WorkspaceManifest, error) {
	var row workspaceRevision
	if id == "" || tx.Where("scope_key = ? AND id = ? AND retired_at IS NULL", h.ScopeKey, id).Take(&row).Error != nil {
		return WorkspaceManifest{}, ErrWorkspaceUnavailable
	}
	m, err := row.decode(scope)
	if err != nil {
		return WorkspaceManifest{}, err
	}
	if _, err := s.permit(ctx, tx, scope, action, &m); err != nil {
		return WorkspaceManifest{}, err
	}
	return m, nil
}

// An empty selection verifies the whole revision. Delivery links identify
// historical members by digest, while file tools address one path.
type workspaceReadSelection struct {
	path    string
	digests map[string]bool
}

// loadMember keeps policy and source checks on the entire decoded revision.
// Only the requested file needs a physical object, binding and claim lookup.
func (s *WorkspaceManifestStore) loadMember(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, h workspaceHead, id, action, member string, inventory ...map[string]workspaceObject) (*WorkspaceManifest, error) {
	return s.loadSelected(ctx, tx, scope, h, id, action, workspaceReadSelection{path: member}, inventory...)
}

func (s *WorkspaceManifestStore) loadSelected(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, h workspaceHead, id, action string, selection workspaceReadSelection, inventory ...map[string]workspaceObject) (*WorkspaceManifest, error) {
	m, err := s.authorizedManifest(ctx, tx, scope, h, id, action)
	if err != nil {
		return nil, err
	}
	checked := m
	claimsQuery := tx.Where("scope_key = ? AND revision_id = ?", h.ScopeKey, id)
	if selection.path != "" {
		f, ok := projectFile(&m, selection.path)
		if action != "read" || !ok {
			return nil, ErrWorkspaceUnavailable
		}
		checked.Files = []WorkspaceFile{f}
		claimsQuery = claimsQuery.Where("file_id = ?", f.FileID)
	} else if selection.digests != nil {
		if action != "read" || len(selection.digests) == 0 {
			return nil, ErrWorkspaceUnavailable
		}
		checked.Files = nil
		var ids []string
		matched := make(map[string]bool, len(selection.digests))
		for _, f := range m.Files {
			if selection.digests[f.SHA256] {
				matched[f.SHA256] = true
				checked.Files = append(checked.Files, f)
				ids = append(ids, f.FileID)
			}
		}
		if len(matched) != len(selection.digests) {
			return nil, ErrWorkspaceUnavailable
		}
		claimsQuery = claimsQuery.Where("file_id IN ?", ids)
	}
	ids, err := s.verifyObjects(ctx, tx, scope, &checked, false)
	if err != nil {
		return nil, err
	}
	var claims []workspaceClaim
	if err = claimsQuery.Find(&claims).Error; err != nil || len(claims) != len(checked.Files) {
		return nil, ErrWorkspaceUnavailable
	}
	byFile := map[string]workspaceClaim{}
	for _, c := range claims {
		byFile[c.FileID] = c
	}
	for _, f := range checked.Files {
		c := byFile[f.FileID]
		if c.VersionID != f.VersionID || c.ResourceID != ids[f.Resource].ID || c.LocationHash != ids[f.Resource].LocationHash || c.ByteSize != f.Size {
			return nil, ErrWorkspaceUnavailable
		}
	}
	if _, err = s.permit(ctx, tx, scope, action, &m); err != nil {
		return nil, err
	}
	if len(inventory) > 0 {
		maps.Copy(inventory[0], ids)
	}
	return &m, nil
}

// Read validates both the durable manifest and its object inventory. A blank
// revision selects the current head. It never falls back from a missing version.
func (s *WorkspaceManifestStore) Read(ctx context.Context, scope WorkspaceScope, id string) (*WorkspaceManifest, error) {
	return s.readVerified(ctx, scope, id, "")
}

func (s *WorkspaceManifestStore) readVerified(ctx context.Context, scope WorkspaceScope, id, member string) (*WorkspaceManifest, error) {
	return s.readSelected(ctx, scope, id, workspaceReadSelection{path: member})
}

func (s *WorkspaceManifestStore) readSelected(ctx context.Context, scope WorkspaceScope, id string, selection workspaceReadSelection) (*WorkspaceManifest, error) {
	var result *WorkspaceManifest
	load := func(objects map[string]workspaceObject) error {
		return s.within(ctx, scope, "read", func(tx *gorm.DB, h workspaceHead) error {
			if id == "" {
				id = h.CurrentID
			}
			var err error
			result, err = s.loadSelected(ctx, tx, scope, h, id, "read", selection, objects)
			return err
		})
	}
	first := map[string]workspaceObject{}
	if err := load(first); err != nil {
		return nil, err
	}
	if err := s.verifyBytes(ctx, first); err != nil {
		return nil, err
	}
	current := map[string]workspaceObject{}
	if err := load(current); err != nil {
		return nil, err
	}
	if !maps.Equal(first, current) {
		return nil, ErrWorkspaceUnavailable
	}
	return result, nil
}

// Head returns the current authorized revision, or nil when this project has
// never committed one. Unlike Read, an absent head is a normal empty project
// state for the first project turn. The follow-up Read binds object integrity
// and a second authorization check to the observed revision.
func (s *WorkspaceManifestStore) Head(ctx context.Context, scope WorkspaceScope) (*WorkspaceManifest, error) {
	var current string
	err := s.within(ctx, scope, "prepare", func(_ *gorm.DB, h workspaceHead) error {
		current = h.CurrentID
		return nil
	})
	if err != nil {
		return nil, err
	}
	if current == "" {
		return nil, nil
	}
	return s.Read(ctx, scope, current)
}

// VerifyRevision reauthorizes one live revision and all of its recorded
// original/document/chunk/Wiki sources without reserving a writer. Delivery
// boundaries use it before binding or externally disclosing project outputs.
func (s *WorkspaceManifestStore) VerifyRevision(ctx context.Context, scope WorkspaceScope, revisionID string) error {
	if s == nil || !workspaceID(revisionID) {
		return ErrWorkspaceUnavailable
	}
	_, err := s.Read(ctx, scope, revisionID)
	return err
}

// CommittedTurn returns the durable receipt for one server-owned operation
// and turn identity without reserving a writer or allowing different request
// parameters to reuse the same operation ID. The lookup is read-only and
// revalidates the manifest, its immutable objects and live read authority.
func (s *WorkspaceManifestStore) CommittedTurn(
	ctx context.Context, scope WorkspaceScope, operationID, turnID string,
) (*WorkspaceManifest, bool, error) {
	if s == nil || !workspaceID(operationID) || !workspaceID(turnID) {
		return nil, false, ErrWorkspaceUnavailable
	}
	var receipt *WorkspaceManifest
	executed := false
	err := s.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		if h.ScopeKey == "" {
			return nil
		}
		var write workspaceWrite
		err := tx.Where("tenant_id=? AND scope_key=? AND operation_id=?", scope.TenantID, h.ScopeKey, operationID).Take(&write).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if write.State != "committed" {
			return ErrWorkspaceConflict
		}
		var revision workspaceRevision
		if err := tx.Where("scope_key=? AND operation_id=? AND retired_at IS NULL", h.ScopeKey, operationID).Take(&revision).Error; err != nil {
			return ErrWorkspaceUnavailable
		}
		prior, err := s.load(ctx, tx, scope, h, revision.ID, "read")
		if err != nil {
			return err
		}
		if prior.OperationID != operationID || prior.TurnID != turnID {
			return ErrWorkspaceConflict
		}
		receipt, executed = prior, true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return receipt, executed, nil
}

// Commit publishes all files and claims in one transaction. Retrying an
// acknowledged or interrupted write uses the original operation ID and payload.
func (s *WorkspaceManifestStore) Commit(ctx context.Context, scope WorkspaceScope, c WorkspaceCommit) (*WorkspaceManifest, error) {
	return s.commit(ctx, scope, c, nil)
}

func (s *WorkspaceManifestStore) commit(ctx context.Context, scope WorkspaceScope, c WorkspaceCommit, priorRuntime *WorkspaceRuntime) (*WorkspaceManifest, error) {
	if err := validateWorkspaceCommit(scope, c); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(c)
	if err != nil || len(payload) > 8<<20 {
		return nil, ErrWorkspaceManifest
	}
	digest := workspaceDigest(payload)
	var result *WorkspaceManifest
	var planned map[string]workspaceObject
	reused := make(map[string]bool)
	delta := make(map[string]workspaceObject)
	err = s.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		prior, err := s.prior(ctx, tx, scope, h, c.OperationID, digest)
		if err != nil || prior != nil {
			result = prior
			return err
		}
		if h.CurrentID != c.ExpectedRevision {
			return ErrWorkspaceConflict
		}
		if c.EmptyReset {
			if _, err := s.load(ctx, tx, scope, h, h.CurrentID, "restore"); err != nil {
				return err
			}
		} else if s.audit && s.turn == nil && c.BaseRevision == "" {
			return ErrWorkspaceUnavailable
		}
		if s.audit && c.BaseRevision != "" {
			action := "read"
			if c.BaseRevision != h.CurrentID {
				action = "restore"
			}
			base, err := s.load(ctx, tx, scope, h, c.BaseRevision, action)
			if err != nil || !retainsWorkspaceDeps(base, c) || !retainsRuntimeOrigins(base, c, priorRuntime) || (s.turn == nil && !workspaceBaseObjects(base, c)) {
				return ErrWorkspaceUnavailable
			}
		}
		pending := &WorkspaceManifest{WorkspaceCommit: c}
		decision, err := s.permit(ctx, tx, scope, "commit", pending)
		if err != nil {
			return err
		}
		planned, err = s.verifyObjects(ctx, tx, scope, pending, false)
		if err != nil {
			return err
		}
		var extra int64
		for _, f := range c.Files {
			if f.Size > decision.Limits["file_bytes"] {
				return ErrWorkspaceUnavailable
			}
			protected, err := workspaceReusable(tx, h.ScopeKey, f, planned[f.Resource])
			if err != nil {
				return err
			}
			if protected {
				reused[f.FileID] = true
				continue
			}
			delta[f.Resource] = planned[f.Resource]
			extra += f.Size
		}
		if extra > decision.Remaining {
			return ErrWorkspaceUnavailable
		}
		return nil
	})
	if err != nil || result != nil {
		return result, err
	}
	if err = s.verifyBytes(ctx, delta); err != nil {
		return nil, err
	}
	err = s.within(ctx, scope, "commit", func(tx *gorm.DB, h workspaceHead) error {
		prior, err := s.prior(ctx, tx, scope, h, c.OperationID, digest)
		if err != nil || prior != nil {
			result = prior
			return err
		}
		if h.CurrentID != c.ExpectedRevision {
			return ErrWorkspaceConflict
		}
		if c.EmptyReset {
			if _, err := s.load(ctx, tx, scope, h, h.CurrentID, "restore"); err != nil {
				return err
			}
		}
		if c.BaseRevision != "" {
			action := "read"
			if c.BaseRevision != h.CurrentID {
				action = "restore"
			}
			base, err := s.load(ctx, tx, scope, h, c.BaseRevision, action)
			if err == nil && s.audit && (!retainsWorkspaceDeps(base, c) || !retainsRuntimeOrigins(base, c, priorRuntime) || (s.turn == nil && !workspaceBaseObjects(base, c))) {
				return ErrWorkspaceUnavailable
			}
			if err != nil {
				return err
			}
		}
		m := &WorkspaceManifest{WorkspaceCommit: c, RevisionID: uuid.NewString(), Sequence: h.SequenceNo + 1, CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
		decision, err := s.permit(ctx, tx, scope, "commit", m)
		if err != nil {
			return err
		}
		ids, err := s.verifyObjects(ctx, tx, scope, m, true)
		if err != nil {
			return err
		}
		if !maps.Equal(ids, planned) {
			return ErrWorkspaceUnavailable
		}
		var extra int64
		for _, f := range m.Files {
			if f.Size > decision.Limits["file_bytes"] {
				return ErrWorkspaceUnavailable
			}
			if reused[f.FileID] {
				ok, err := workspaceReusable(tx, h.ScopeKey, f, ids[f.Resource])
				if err != nil || !ok {
					return ErrWorkspaceUnavailable
				}
			} else {
				extra += f.Size
			}
		}
		if extra > decision.Remaining {
			return ErrWorkspaceUnavailable
		}
		if s.audit || s.turn != nil {
			if err = lockWorkspaceUsage(tx, scope.TenantID); err != nil {
				return err
			}
			var hold *workspaceWrite
			if s.turn != nil {
				hold = &s.turn.write
				if _, err := s.turn.current(ctx, tx, h); err != nil || extra > hold.ReservedBytes {
					return ErrWorkspaceConflict
				}
			} else {
				var count int64
				if err := tx.Model(&workspaceWrite{}).Where("scope_key=? AND operation_id=?", h.ScopeKey, c.OperationID).Count(&count).Error; err != nil || count != 0 {
					return ErrWorkspaceConflict
				}
			}
			if err = workspaceCapacity(tx, scope, decision, extra, hold); err != nil {
				return err
			}
			if err = adjustWorkspaceUsage(tx, scope, extra); err != nil {
				return err
			}
		}
		row := workspaceRevision{ID: m.RevisionID, ScopeKey: h.ScopeKey, SequenceNo: m.Sequence, OperationID: c.OperationID, PayloadHash: digest, ManifestJSON: string(payload), CreatedAt: m.CreatedAt}
		if err = tx.Create(&row).Error; err != nil {
			return err
		}
		claims := make([]workspaceClaim, 0, len(c.Files))
		for _, f := range m.Files {
			claims = append(claims, workspaceClaim{ScopeKey: h.ScopeKey, RevisionID: m.RevisionID, FileID: f.FileID, VersionID: f.VersionID, ResourceID: ids[f.Resource].ID, LocationHash: ids[f.Resource].LocationHash, ByteSize: f.Size})
		}
		if len(claims) > 0 {
			if err = tx.CreateInBatches(claims, 100).Error; err != nil {
				return err
			}
		}
		repo := repository.NewResourceRepository(tx)
		for _, resourceID := range ids {
			if err = repo.CreateBinding(ctx, &types.ResourceBinding{TenantID: scope.TenantID, ResourceID: resourceID.ID, OwnerType: types.ResourceOwnerWorkspaceRevision, OwnerID: m.RevisionID, Relation: types.ResourceRelationSourceFile}); err != nil {
				return err
			}
		}
		if latest, err := s.permit(ctx, tx, scope, "commit", m); err != nil || latest.OwnerRevision != decision.OwnerRevision || latest.ProviderRevision != decision.ProviderRevision || latest.Remaining < extra {
			return ErrWorkspaceUnavailable
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if s.turn != nil {
			j, err := s.turn.current(ctx, tx, h)
			if err != nil {
				return err
			}
			j.Objects = nil
			raw, _ := json.Marshal(j)
			change := s.turn.write.query(tx).Where("state='active' AND lease_id=? AND expires_at>?", s.turn.write.LeaseID, time.Now().UTC()).Updates(map[string]any{"state": "committed", "reserved_bytes": 0, "landed_bytes": 0, "staged_json": string(raw)})
			if change.Error != nil || change.RowsAffected != 1 {
				return ErrWorkspaceConflict
			}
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
