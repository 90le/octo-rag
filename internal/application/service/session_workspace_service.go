package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sandbox"
	sandboxworkspace "github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	persistent "github.com/Tencent/WeKnora/internal/workspace"
	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"gorm.io/gorm"
)

const projectRoot = "/workspace/project"

func validWorkspaceDeps(d *types.WorkspaceSourceDeps) bool {
	if d == nil {
		return true
	}
	if len(d.KBIDs)+len(d.DocIDs) > 4096 {
		return false
	}
	for _, ids := range [][]string{d.KBIDs, d.DocIDs} {
		for i, id := range ids {
			if !workspaceID(id) || i > 0 && id <= ids[i-1] {
				return false
			}
		}
	}
	return true
}

func mergeWorkspaceDeps(a, b *types.WorkspaceSourceDeps) *types.WorkspaceSourceDeps {
	var out types.WorkspaceSourceDeps
	for _, d := range []*types.WorkspaceSourceDeps{a, b} {
		if d != nil {
			out.KBIDs = append(out.KBIDs, d.KBIDs...)
			out.DocIDs = append(out.DocIDs, d.DocIDs...)
		}
	}
	if len(out.KBIDs)+len(out.DocIDs) == 0 {
		return nil
	}
	slices.Sort(out.KBIDs)
	slices.Sort(out.DocIDs)
	out.KBIDs = slices.Compact(out.KBIDs)
	out.DocIDs = slices.Compact(out.DocIDs)
	return &out
}

func retainsWorkspaceDeps(base *WorkspaceManifest, next WorkspaceCommit) bool {
	byID := make(map[string]*types.WorkspaceSourceDeps)
	for _, f := range next.Files {
		byID[f.FileID] = f.SourceDeps
	}
	for _, f := range base.Files {
		if d := f.SourceDeps; d != nil {
			n := byID[f.FileID]
			for _, id := range d.DocIDs {
				if n == nil || !slices.Contains(n.DocIDs, id) {
					return false
				}
			}
			for _, id := range d.KBIDs {
				if n == nil || !slices.Contains(n.KBIDs, id) {
					return false
				}
			}
		}
	}
	return true
}

// Check only server-recorded dependencies. Batch lookups on the current
// transaction so a commit never borrows an earlier read's authorization.
func liveWorkspaceDeps(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, m *WorkspaceManifest) bool {
	if m == nil {
		return true
	}
	var docs, kbs []string
	for _, f := range m.Files {
		if d := f.SourceDeps; d != nil {
			if !validWorkspaceDeps(d) {
				return false
			}
			docs = append(docs, d.DocIDs...)
			kbs = append(kbs, d.KBIDs...)
		}
	}
	if len(docs)+len(kbs) == 0 {
		return true
	}
	if scope.Channel == "im" && !types.HasIMKnowledgeScope(ctx) {
		return false
	}
	slices.Sort(docs)
	for batch := range slices.Chunk(slices.Compact(docs), 400) {
		var rows []types.Knowledge
		if tx.Select("id, tenant_id, knowledge_base_id, type, channel, enable_status, parse_status, file_hash, updated_at, metadata, octo_lifecycle, octo_content_revision").
			Where("tenant_id=? AND id IN ? AND deleted_at IS NULL", scope.TenantID, batch).Find(&rows).Error != nil || len(rows) != len(batch) {
			return false
		}
		for i := range rows {
			if !types.IsCurrentReferenceDocument(&rows[i]) {
				return false
			}
			kbs = append(kbs, rows[i].KnowledgeBaseID)
		}
	}
	actor := workspaceActor{scope: scope}
	if scope.Channel == "web" {
		var err error
		actor, err = sessionWorkspaceAccess(ctx).actor(ctx, tx, scope.ProjectID)
		if err != nil || actor.scope != scope {
			return false
		}
	}
	slices.Sort(kbs)
	for batch := range slices.Chunk(slices.Compact(kbs), 400) {
		for _, id := range batch {
			if !workspaceID(id) || !actor.allowsSourceKB(ctx, id) {
				return false
			}
		}
		var count int64
		if tx.Model(&types.KnowledgeBase{}).Where("tenant_id=? AND id IN ?", scope.TenantID, batch).Count(&count).Error != nil || count != int64(len(batch)) {
			return false
		}
	}
	return true
}

// SessionWorkspaceService is bound to one server-resolved actor and volume.
// The manifest store re-opens identity, policy, provenance and claims on use.
type SessionWorkspaceService struct {
	store   *WorkspaceManifestStore
	scope   WorkspaceScope
	fence   func(context.Context) error
	runtime WorkspaceTurnRuntime
	writes  sync.Mutex
}

// SessionWorkspaceWriteRequest describes a single project-relative mutation.
type SessionWorkspaceWriteRequest struct {
	RelPath        string
	Data           []byte
	ExpectedSHA256 string
	CreateOnly     bool
	SourceDeps     *types.WorkspaceSourceDeps
}

// SessionWorkspaceWriteResult identifies the revision and immutable member.
type SessionWorkspaceWriteResult struct {
	RevisionID, VersionID, SHA256 string
	Size, Sequence                int64
}

// SessionWorkspaceReadResult contains verified bytes and their exact revision.
type SessionWorkspaceReadResult struct {
	Data                  []byte
	SHA256                string
	Size                  int64
	RevisionID, VersionID string
}

type sessionWorkspaceSharesKey struct{}

// WithSessionWorkspaceShares supplies the live lookup, never a cached grant.
func WithSessionWorkspaceShares(ctx context.Context, shares access.SharedAgentFileLookup) context.Context {
	if shares == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionWorkspaceSharesKey{}, shares)
}

func sessionWorkspaceAccess(ctx context.Context) workspaceAccess {
	shares, _ := ctx.Value(sessionWorkspaceSharesKey{}).(access.SharedAgentFileLookup)
	return workspaceAccess{shares: shares}
}

type sessionWorkspaceSkillsKey struct{}

// WithSessionWorkspaceSkills shares the server's live runtime inventory and
// office probe receipts. These are instance-local and never come from a client.
func WithSessionWorkspaceSkills(ctx context.Context, skills *TenantSkillService) context.Context {
	return context.WithValue(ctx, sessionWorkspaceSkillsKey{}, skills)
}

// OpenSessionWorkspace never accepts a project ID. Native IM callers must
// carry both the admitted mapping and a live barrier. Web uses the session's
// current agent, membership generation and server pin.
func OpenSessionWorkspace(ctx context.Context, db *gorm.DB, files interfaces.FileService, resolver interfaces.StorageBackendResolver) (*SessionWorkspaceService, WorkspaceScope, error) {
	var none WorkspaceScope
	if ctx == nil || ctx.Err() != nil || db == nil {
		return nil, none, ErrWorkspaceUnavailable
	}
	ctx = webOwnerContext(ctx)
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	if tenant == 0 {
		return nil, none, ErrWorkspaceUnavailable
	}
	manager := &IMProjectTurnManager{db: db, files: files, storageResolver: resolver}
	fs, err := manager.resolveFiles(ctx, tenant)
	driver, ok := fs.(workspaceDriver)
	if err != nil || !ok || !driver.SupportsWorkspaceObjects() {
		return nil, none, ErrWorkspaceUnavailable
	}
	var store *WorkspaceManifestStore
	var scope WorkspaceScope
	fence := func(call context.Context) error { return types.CheckSharedSandboxCaller(call) }
	if types.IsIMSandboxTurn(ctx) {
		grant, ok := types.IMSandboxGrantFromContext(ctx)
		if !ok || !grant.AllowProject || grant.TurnBarrier == nil || !types.HasIMKnowledgeScope(ctx) || types.SharedSandboxSessionIDFromContext(ctx) != "" {
			return nil, none, ErrWorkspaceUnavailable
		}
		fence = func(call context.Context) error {
			live, ok := types.IMSandboxGrantFromContext(call)
			if !ok || live.TurnBarrier != grant.TurnBarrier || !live.TurnBarrier.ProjectWritesOpen() || !live.AllowProject || types.CheckSharedSandboxCaller(call) != nil || live.TurnBarrier.CheckLease(call) != nil || live.Revalidate(call) != nil {
				return ErrWorkspaceUnavailable
			}
			return nil
		}
		if fence(ctx) != nil {
			return nil, none, ErrWorkspaceUnavailable
		}
		pin, err := NewSessionSandboxPinner(db).Read(ctx, grant.SessionID)
		if err != nil || pin.ConfigID != grant.ConfigID || pin.TenantOr(tenant) != tenant {
			return nil, none, ErrWorkspaceUnavailable
		}
		pin.TenantID = tenant
		store, scope, err = EnsureIMWorkspaceProject(ctx, db, fs, nil, manager.admission(fs, pin))
		if err != nil {
			return nil, none, err
		}
	} else {
		web := sessionWorkspaceAccess(ctx)
		actor, err := web.actor(ctx, db.WithContext(ctx), "web")
		if err != nil || actor.scope.Channel != "web" {
			return nil, none, ErrWorkspaceUnavailable
		}
		identity, _ := json.Marshal([]any{tenant, actor.scope.Subject, actor.scope.SessionID, actor.scope.AgentID})
		actor.scope.ProjectID = "web_" + workspaceDigest(identity)
		web.admit = func(call context.Context, tx *gorm.DB, sc WorkspaceScope, _ string, _ *WorkspaceManifest) (WorkspacePolicyInput, error) {
			live, err := manager.resolveFiles(call, sc.TenantID)
			d, ok := live.(workspaceDriver)
			if err != nil || !ok || !d.SupportsWorkspaceObjects() || d.WorkspaceBackendID() != driver.WorkspaceBackendID() {
				return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
			}
			key := d.WorkspaceStoreKey(false)
			if key != driver.WorkspaceStoreKey(false) || !webWorkspaceVolumeMatches(tx, sc, key) {
				return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
			}
			free, err := manager.storageRemaining(call, fs)
			return WorkspacePolicyInput{Pin: actor.pin, Supported: true, Isolated: true, Authorized: true, Writable: true, StorageRemaining: free}, err
		}
		store, scope, err = web.openActor(ctx, db, fs, actor.scope.ProjectID, actor)
		if err != nil {
			return nil, none, err
		}
	}
	// Use the same guard for both BeginTurn and Save. The running service
	// owns the probe cache, so prefer it when supplied by the server. Without
	// a trusted observation the guard must reject a runtime-pinned edit.
	skills, _ := ctx.Value(sessionWorkspaceSkillsKey{}).(*TenantSkillService)
	if skills != nil {
		if repository.GormDB(skills.skills) != db || repository.GormDB(skills.configs) != db {
			return nil, none, ErrWorkspaceUnavailable
		}
	} else {
		configs := repository.NewTenantSandboxConfigRepository(db)
		skills = &TenantSkillService{
			skills: repository.NewTenantSkillRepository(db), configs: configs, resolver: resolver,
			sandboxPolicy: &TenantSandboxConfigService{repo: configs, now: time.Now},
		}
	}
	return &SessionWorkspaceService{store: store, scope: scope, fence: fence, runtime: skills.GuardWorkspaceRuntime}, scope, nil
}

// The first reservation initializes the volume. Both live drivers can see
// the same replacement marker, so anchor every later admission to the ledger.
func webWorkspaceVolumeMatches(tx *gorm.DB, scope WorkspaceScope, liveKey string) bool {
	key := workspaceScopeDigest(scope)
	var w workspaceWrite
	res := tx.Select("store_key").Where("tenant_id=? AND scope_key=?", scope.TenantID, key).Limit(1).Find(&w)
	if res.Error != nil {
		return false
	}
	if res.RowsAffected != 0 {
		return workspaceHash.MatchString(liveKey) && liveKey == w.StoreKey
	}
	// A new scope can have an empty head inside BeginTurn before its first
	// write is inserted. A published head with no volume binding is invalid.
	var head workspaceHead
	return tx.Select("current_id").Where("tenant_id=? AND scope_key=?", scope.TenantID, key).Limit(1).Find(&head).Error == nil && head.CurrentID == ""
}

func (s *SessionWorkspaceService) check(ctx context.Context, scope WorkspaceScope) error {
	if s == nil || ctx == nil || ctx.Err() != nil || s.store == nil || s.scope != scope || s.fence == nil || s.fence(ctx) != nil {
		return ErrWorkspaceUnavailable
	}
	return nil
}

func (s *SessionWorkspaceService) manifest(ctx context.Context, scope WorkspaceScope, id string) (*WorkspaceManifest, error) {
	if ctx != nil {
		ctx = webOwnerContext(ctx)
	}
	if err := s.check(ctx, scope); err != nil {
		return nil, err
	}
	var m *WorkspaceManifest
	err := s.store.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		if id == "" {
			id = h.CurrentID
		}
		if id == "" {
			return nil
		}
		var err error
		m, err = s.store.load(ctx, tx, scope, h, id, "read")
		return err
	})
	if err != nil {
		return nil, err
	}
	return m, s.check(ctx, scope)
}

// ListFiles lists immediate children, including synthetic directories.
func (s *SessionWorkspaceService) ListFiles(ctx context.Context, scope WorkspaceScope, dir string) ([]sandbox.RemoteStatEntry, error) {
	m, err := s.manifest(ctx, scope, "")
	if err != nil {
		return nil, err
	}
	return listProjectFiles(m, dir)
}

func projectListDir(dir string) bool {
	if dir == sandbox.SessionWorkspaceRoot || dir == projectRoot {
		return true
	}
	rel, ok := strings.CutPrefix(dir, projectRoot+"/")
	return ok && restorableProjectPath(rel)
}

func listProjectFiles(m *WorkspaceManifest, dir string) ([]sandbox.RemoteStatEntry, error) {
	dir = strings.TrimSuffix(dir, "/")
	if !projectListDir(dir) {
		return nil, ErrWorkspaceManifest
	}
	if m == nil {
		return nil, nil
	}
	var files []sandbox.RemoteStatEntry
	for _, f := range m.Files {
		files = append(files, sandbox.RemoteStatEntry{Path: projectRoot + "/" + f.Path, Type: sandbox.RemoteEntryFile, Size: f.Size, ModTime: m.CreatedAt})
	}
	return immediateWorkspaceChildren(dir, files), nil
}

// Both the manifest and the guarded container listing contain recursive
// paths. A directory appears once even when many files share its prefix.
func immediateWorkspaceChildren(dir string, files []sandbox.RemoteStatEntry) []sandbox.RemoteStatEntry {
	var out []sandbox.RemoteStatEntry
	seen := make(map[string]bool)
	for _, f := range files {
		tail, ok := strings.CutPrefix(f.Path, dir+"/")
		if !ok {
			continue
		}
		name, _, nested := strings.Cut(tail, "/")
		if name == "" || name == "." || name == ".." || seen[name] {
			continue
		}
		seen[name] = true
		if nested || f.Type == sandbox.RemoteEntryDir {
			f = sandbox.RemoteStatEntry{Path: dir + "/" + name, Type: sandbox.RemoteEntryDir}
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b sandbox.RemoteStatEntry) int { return cmp.Compare(a.Path, b.Path) })
	return out
}

func projectFile(m *WorkspaceManifest, rel string) (WorkspaceFile, bool) {
	if m != nil {
		for _, f := range m.Files {
			if f.Path == rel {
				return f, true
			}
		}
	}
	return WorkspaceFile{}, false
}

// StatFile returns metadata, digest and head revision for one member.
func (s *SessionWorkspaceService) StatFile(ctx context.Context, scope WorkspaceScope, rel string) (*sandbox.RemoteStatEntry, string, string, error) {
	if !restorableProjectPath(rel) {
		return nil, "", "", ErrWorkspaceManifest
	}
	m, err := s.manifest(ctx, scope, "")
	if err != nil {
		return nil, "", "", err
	}
	f, ok := projectFile(m, rel)
	if !ok {
		return nil, "", "", ErrWorkspaceUnavailable
	}
	return &sandbox.RemoteStatEntry{Path: projectRoot + "/" + rel, Type: sandbox.RemoteEntryFile, Size: f.Size, ModTime: m.CreatedAt}, f.SHA256, m.RevisionID, nil
}

// ReadFile verifies a current member before exposing its bounded contents.
func (s *SessionWorkspaceService) ReadFile(ctx context.Context, scope WorkspaceScope, rel string, maxBytes int64) (SessionWorkspaceReadResult, error) {
	return s.read(ctx, scope, rel, "", maxBytes)
}

// ReadVersion opens exactly one historical revision, with no fallback.
func (s *SessionWorkspaceService) ReadVersion(ctx context.Context, scope WorkspaceScope, rel, id string) (SessionWorkspaceReadResult, error) {
	if !workspaceID(id) {
		return SessionWorkspaceReadResult{}, ErrWorkspaceManifest
	}
	_, maxFile := effectiveIMProjectLimits(ctx)
	return s.read(ctx, scope, rel, id, maxFile)
}

func (s *SessionWorkspaceService) read(ctx context.Context, scope WorkspaceScope, rel, id string, maxBytes int64) (SessionWorkspaceReadResult, error) {
	if ctx != nil {
		ctx = webOwnerContext(ctx)
	}
	var zero SessionWorkspaceReadResult
	if !restorableProjectPath(rel) || maxBytes <= 0 {
		return zero, ErrWorkspaceManifest
	}
	// Pin the revision at the first lookup. Recheck membership, live sources
	// and the lease between chunks and after closing the private download.
	var f WorkspaceFile
	var obj workspaceObject
	load := func() error {
		if err := s.check(ctx, scope); err != nil {
			return err
		}
		return s.store.within(ctx, scope, "read", func(tx *gorm.DB, h workspaceHead) error {
			if id == "" {
				id = h.CurrentID
			}
			objects := map[string]workspaceObject{}
			m, err := s.store.loadMember(ctx, tx, scope, h, id, "read", rel, objects)
			if err != nil {
				return err
			}
			current, ok := projectFile(m, rel)
			_, maxFile := effectiveIMProjectLimits(ctx)
			if !ok || current.Size > maxBytes || current.Size > maxFile {
				return ErrWorkspaceUnavailable
			}
			next := objects[current.Resource]
			if f.FileID != "" && (current.FileID != f.FileID || current.VersionID != f.VersionID || next != obj) {
				return ErrWorkspaceUnavailable
			}
			f, obj = current, next
			return nil
		})
	}
	if err := load(); err != nil {
		return zero, err
	}
	source, err := s.store.files.GetFile(withWorkspaceObjectRead(ctx, obj.PhysicalPath), obj.PhysicalPath)
	if err != nil || source == nil {
		return zero, ErrWorkspaceUnavailable
	}
	var buf bytes.Buffer
	for remaining := f.Size; remaining > 0; {
		if remaining != f.Size {
			if err = load(); err != nil {
				break
			}
		}
		var n int64
		n, err = io.CopyN(&buf, source, min(remaining, 4<<20))
		if err != nil {
			break
		}
		remaining -= n
	}
	var extra int64
	if err == nil {
		extra, err = io.Copy(io.Discard, io.LimitReader(source, 1))
	}
	if source.Close() != nil || err != nil || extra != 0 || workspaceDigest(buf.Bytes()) != f.SHA256 || load() != nil || s.check(ctx, scope) != nil {
		return zero, ErrWorkspaceUnavailable
	}
	return SessionWorkspaceReadResult{Data: buf.Bytes(), Size: f.Size, SHA256: f.SHA256, RevisionID: id, VersionID: f.VersionID}, nil
}

func fileRevision(m *WorkspaceManifest, f WorkspaceFile) SessionWorkspaceWriteResult {
	return SessionWorkspaceWriteResult{RevisionID: m.RevisionID, VersionID: f.VersionID, SHA256: f.SHA256, Size: f.Size, Sequence: m.Sequence}
}

// ListVersions returns distinct successive file versions in commit order.
func (s *SessionWorkspaceService) ListVersions(ctx context.Context, scope WorkspaceScope, rel string) ([]SessionWorkspaceWriteResult, error) {
	versions, _, err := s.listVersionHistory(ctx, scope, rel, 0)
	return versions, err
}

// listVersionHistory also reports whether history through the caller's pinned
// revision is incomplete. Missing rows or invalid chains still fail closed.
func (s *SessionWorkspaceService) listVersionHistory(ctx context.Context, scope WorkspaceScope, rel string, through int64) ([]SessionWorkspaceWriteResult, bool, error) {
	if ctx != nil {
		ctx = webOwnerContext(ctx)
	}
	if !restorableProjectPath(rel) {
		return nil, false, ErrWorkspaceManifest
	}
	if err := s.check(ctx, scope); err != nil {
		return nil, false, err
	}
	var out []SessionWorkspaceWriteResult
	var incomplete bool
	err := s.store.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		// Include tombstones in the sequence walk: retirement removes the body,
		// but the next commit's ExpectedRevision still names that row.
		const pageSize = 32
		var previous string
		var seq int64
		for seq < h.SequenceNo {
			var page []workspaceRevision
			if err := tx.Where("scope_key=? AND sequence_no>? AND sequence_no<=?", h.ScopeKey, seq, h.SequenceNo).
				Order("sequence_no").Limit(pageSize).Find(&page).Error; err != nil || len(page) == 0 {
				return ErrWorkspaceUnavailable
			}
			candidates := make([]workspaceHistoryFile, 0, len(page))
			for _, row := range page {
				if ctx.Err() != nil || !workspaceID(row.ID) || row.SequenceNo != seq+1 {
					return ErrWorkspaceUnavailable
				}
				seq++
				prior := previous
				previous = row.ID
				if row.RetiredAt != nil {
					// A tombstone preserves chain integrity but cannot tell us
					// which file changed. Never infer ordinals across this gap.
					if through == 0 || seq <= through {
						incomplete = true
					}
					if row.ID == h.CurrentID {
						return ErrWorkspaceUnavailable
					}
					continue
				}
				m, err := row.decode(scope)
				if err != nil || m.ExpectedRevision != prior {
					return ErrWorkspaceUnavailable
				}
				file, ok := projectFile(&m, rel)
				if !ok || len(out) > 0 && out[len(out)-1].VersionID == file.VersionID {
					continue
				}
				// Authorize the exact version and all its pinned inputs. Unrelated
				// files do not participate in this metadata-only operation.
				m.Files = historySourceFiles(m.Files, file)
				if _, err = s.store.permit(ctx, tx, scope, "read", &m); err != nil {
					return err
				}
				candidates = append(candidates, workspaceHistoryFile{row.ID, file})
				out = append(out, fileRevision(&m, file))
			}
			if err := s.store.verifyHistoryFiles(tx, scope, h.ScopeKey, candidates); err != nil {
				return err
			}
		}
		if previous != h.CurrentID {
			return ErrWorkspaceUnavailable
		}
		return nil
	})
	if err != nil || s.check(ctx, scope) != nil {
		return nil, false, ErrWorkspaceUnavailable
	}
	return out, incomplete, nil
}

// validateWorkspaceCommit already checked each dependency's pinned version.
func historySourceFiles(files []WorkspaceFile, target WorkspaceFile) []WorkspaceFile {
	selected := []WorkspaceFile{target}
	if len(target.Dependencies) == 0 {
		return selected
	}
	byID := make(map[string]WorkspaceFile, len(files))
	for _, f := range files {
		byID[f.FileID] = f
	}
	seen := map[string]bool{target.FileID: true}
	for i := 0; i < len(selected); i++ {
		for id := range selected[i].Dependencies {
			if !seen[id] {
				seen[id] = true
				selected = append(selected, byID[id])
			}
		}
	}
	return selected
}

type workspaceHistoryFile struct {
	revision string
	file     WorkspaceFile
}

// A revision/file pair must own exactly one claim and binding for the
// handle in the verified manifest. A loose IN on handles alone could
// accidentally accept a sibling's binding or another revision's claim.
func (s *WorkspaceManifestStore) verifyHistoryFiles(tx *gorm.DB, scope WorkspaceScope, key string, items []workspaceHistoryFile) error {
	if len(items) == 0 {
		return nil
	}
	pairs := make([][]any, 0, len(items))
	pending := make(map[string]WorkspaceFile, len(items))
	for _, item := range items {
		pairs = append(pairs, []any{item.revision, item.file.FileID})
		pending[item.revision] = item.file
	}
	var rows []struct {
		types.StoredResource
		RevisionID, FileID, VersionID, ClaimLocation, Relation string
		ByteSize                                               int64
	}
	err := tx.Model(&types.StoredResource{}).
		Select("resources.*, c.revision_id, c.file_id, c.version_id, c.location_hash AS claim_location, c.byte_size, b.relation").
		Joins("JOIN octo_workspace_claims c ON c.resource_id=resources.id AND c.scope_key=?", key).
		Joins("JOIN resource_bindings b ON b.resource_id=resources.id AND b.tenant_id=resources.tenant_id AND b.owner_type=? AND b.owner_id=c.revision_id", types.ResourceOwnerWorkspaceRevision).
		Where("resources.tenant_id=? AND resources.state=? AND (c.revision_id,c.file_id) IN ?", scope.TenantID, types.ResourceStateActive, pairs).
		Find(&rows).Error
	if err != nil || len(rows) != len(items) {
		return ErrWorkspaceUnavailable
	}
	for _, row := range rows {
		f, ok := pending[row.RevisionID]
		handle, valid := types.ParseResourcePath(f.Resource)
		if !ok || !valid || handle != row.Handle || row.FileID != f.FileID || row.VersionID != f.VersionID ||
			row.ByteSize != f.Size || row.ClaimLocation != row.LocationHash || row.Relation != types.ResourceRelationSourceFile ||
			!s.matchesWorkspaceObject(tx, scope, f, row.StoredResource) {
			return ErrWorkspaceUnavailable
		}
		delete(pending, row.RevisionID)
	}
	return nil
}

// im_project.py uses compact JSON with ensure_ascii=True. Count the same
// escape widths (including surrogate pairs) without allocating a manifest.
func projectPathBytes(rel string) int {
	n := 0
	for _, r := range rel {
		switch {
		case r > 0xffff:
			n += 12
		case r >= 0x7f || r < 0x20:
			n += 6
		case r == '"' || r == '\\':
			n += 2
		default:
			n++
		}
	}
	return n
}

func validateProjectCapacity(files []WorkspaceFile) error {
	return validateProjectCapacityWithLimits(files, sandbox.IMMaxProjectBytes, sandbox.IMMaxProjectFileBytes)
}

func validateProjectCapacityWithLimits(files []WorkspaceFile, maxProjectBytes, maxFileBytes int64) error {
	if maxProjectBytes <= 0 {
		maxProjectBytes = sandbox.IMMaxProjectBytes
	}
	if maxFileBytes <= 0 {
		maxFileBytes = sandbox.IMMaxProjectFileBytes
	}
	dirs := map[string]bool{}
	var total int64
	// Fixed-size SHA-256 strings are always 64 ASCII bytes.
	encoded := len(`{"present":true,"digest":"","total_bytes":,"files":[]}`) + 64
	for i, f := range files {
		if f.Size < 0 || f.Size > maxFileBytes || len(f.Path) > sandbox.IMMaxProjectPathBytes || strings.Count(f.Path, "/") > sandbox.IMMaxProjectDepth {
			return sandbox.ErrIMProjectCapacity
		}
		total += f.Size
		for j := strings.LastIndexByte(f.Path, '/'); j >= 0; j = strings.LastIndexByte(f.Path[:j], '/') {
			dirs[f.Path[:j]] = true
		}
		if len(dirs)+len(files) > sandbox.IMMaxProjectFiles || total > maxProjectBytes {
			return sandbox.ErrIMProjectCapacity
		}
		if i != 0 {
			encoded++
		}
		encoded += len(`{"path":"","size":,"sha256":""}`) + 64 + projectPathBytes(f.Path) + len(strconv.FormatInt(f.Size, 10))
	}
	if encoded+len(strconv.FormatInt(total, 10)) > sandbox.IMMaxProjectManifestBytes {
		return sandbox.ErrIMProjectCapacity
	}
	return nil
}

// A stored name must round-trip through both the persistent store and
// the container transfer helper without cleaning or renaming.
func restorableProjectPath(rel string) bool {
	if !persistent.IsSafePersistentPath(rel) {
		return false
	}
	clean, err := sandboxworkspace.CleanProjectRelativePathIn(sandbox.RemoteWorkspaceLayout(), rel)
	return err == nil && clean == rel
}

func validateProjectEntry(files []WorkspaceFile, rel string, size int64) error {
	return validateProjectEntryWithLimit(files, rel, size, sandbox.IMMaxProjectFileBytes)
}

func validateProjectEntryWithLimit(files []WorkspaceFile, rel string, size, maxFileBytes int64) error {
	if maxFileBytes <= 0 {
		maxFileBytes = sandbox.IMMaxProjectFileBytes
	}
	if !restorableProjectPath(rel) || len(rel) > sandbox.IMMaxProjectPathBytes || strings.Count(rel, "/") > sandbox.IMMaxProjectDepth || size < 0 || size > maxFileBytes {
		return ErrWorkspaceManifest
	}
	parts := strings.Split(rel, "/")
	fold := cases.Fold()
	for _, f := range files {
		if f.Path == rel {
			continue
		}
		other := strings.Split(f.Path, "/")
		for i := 0; i < min(len(parts), len(other)); i++ {
			if fold.String(parts[i]) != fold.String(other[i]) {
				break
			}
			if parts[i] != other[i] || i == len(parts)-1 || i == len(other)-1 {
				return ErrWorkspaceConflict
			}
		}
	}
	return nil
}

func validateProjectWrite(head *WorkspaceManifest, req SessionWorkspaceWriteRequest) (WorkspaceFile, error) {
	return validateProjectWriteWithLimits(head, req, sandbox.IMMaxProjectBytes, sandbox.IMMaxProjectFileBytes)
}

func validateProjectWriteWithLimits(head *WorkspaceManifest, req SessionWorkspaceWriteRequest, maxProjectBytes, maxFileBytes int64) (WorkspaceFile, error) {
	rel := req.RelPath
	var files []WorkspaceFile
	if head != nil {
		files = head.Files
	}
	if err := validateProjectEntryWithLimit(files, rel, int64(len(req.Data)), maxFileBytes); err != nil {
		return WorkspaceFile{}, err
	}
	old, found := projectFile(head, rel)
	if (req.CreateOnly && found) || req.ExpectedSHA256 != "" && req.ExpectedSHA256 != old.SHA256 {
		return old, fmt.Errorf("%w: current SHA-256 %q", sandbox.ErrSandboxFileConflict, old.SHA256)
	}
	candidate := make([]WorkspaceFile, 0, len(files)+1)
	candidate = append(candidate, WorkspaceFile{Path: rel, Size: int64(len(req.Data))})
	for _, f := range files {
		if f.Path != rel {
			candidate = append(candidate, f)
		}
	}
	return old, validateProjectCapacityWithLimits(candidate, maxProjectBytes, maxFileBytes)
}

// WriteFile commits one CAS-checked edit and preserves sibling files.
func (s *SessionWorkspaceService) WriteFile(ctx context.Context, scope WorkspaceScope, req SessionWorkspaceWriteRequest) (SessionWorkspaceWriteResult, error) {
	if ctx != nil {
		ctx = webOwnerContext(ctx)
	}
	var zero SessionWorkspaceWriteResult
	if err := s.check(ctx, scope); err != nil {
		return zero, err
	}
	if scope.Channel == "im" {
		if _, err := sandboxworkspace.IMWorkspaceRelative(req.RelPath); err != nil {
			return zero, ErrWorkspaceManifest
		}
		// The outer turn alone may publish its staged tree and sealed sources.
		g, ok := types.IMSandboxGrantFromContext(ctx)
		if !ok || g.TurnBarrier == nil {
			return zero, ErrWorkspaceUnavailable
		}
		if sessionFiles(ctx) != nil || g.TurnBarrier.HasProjectTurn() {
			return zero, ErrWorkspaceConflict
		}
		_, done, err := g.TurnBarrier.BeginProjectWrite()
		if err != nil {
			return zero, ErrWorkspaceUnavailable
		}
		defer done()
		// ClaimProjectTurn rejects active tickets. Checking ownership while
		// holding this ticket also closes the check/acquire race with Begin.
		if g.TurnBarrier.HasProjectTurn() {
			return zero, ErrWorkspaceConflict
		}
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	head, err := s.manifest(ctx, scope, "")
	if err != nil {
		return zero, err
	}
	m, err := s.write(ctx, head, req)
	if err != nil {
		if errors.Is(err, ErrWorkspaceConflict) && (req.ExpectedSHA256 != "" || req.CreateOnly) {
			current, readErr := s.manifest(ctx, scope, "")
			if readErr != nil {
				return zero, readErr
			}
			maxProj, maxFile := effectiveIMProjectLimits(ctx)
			if _, conflict := validateProjectWriteWithLimits(current, req, maxProj, maxFile); conflict != nil {
				return zero, conflict
			}
		}
		return zero, err
	}
	f, _ := projectFile(m, req.RelPath)
	return fileRevision(m, f), nil
}

func (s *SessionWorkspaceService) write(ctx context.Context, head *WorkspaceManifest, req SessionWorkspaceWriteRequest) (*WorkspaceManifest, error) {
	if err := s.check(ctx, s.scope); err != nil {
		return nil, err
	}
	maxProj, maxFile := effectiveIMProjectLimits(ctx)
	old, err := validateProjectWriteWithLimits(head, req, maxProj, maxFile)
	if err != nil {
		return nil, err
	}
	if req.SourceDeps != nil && len(req.SourceDeps.KBIDs)+len(req.SourceDeps.DocIDs) > 4096 {
		return nil, ErrWorkspaceManifest
	}
	deps := mergeWorkspaceDeps(old.SourceDeps, req.SourceDeps)
	if !validWorkspaceDeps(deps) {
		return nil, ErrWorkspaceManifest
	}
	r := WorkspaceTurnRequest{OperationID: uuid.NewString(), TurnID: uuid.NewString(), LeaseID: uuid.NewString(), ReserveActualBytes: true, ExpiresAt: time.Now().UTC().Add(5 * time.Minute)}
	if head != nil {
		r.BaseRevision = head.RevisionID
		r.ExpectedRevision = head.RevisionID
		r.Runtime = head.Runtime
	}
	if old.FileID == "" {
		old.FileID = allocateProjectFileID(s.scope, head, nil, req.RelPath)
		old.Kind = "file"
	}
	delta := WorkspaceDelta{
		FileID: old.FileID, Kind: old.Kind, Path: req.RelPath, Size: int64(len(req.Data)), SHA256: workspaceDigest(req.Data),

		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(req.Data)), nil },
	}
	turn, err := s.store.BeginTurn(ctx, s.scope, r, s.fence, s.runtime)
	if err != nil {
		return nil, err
	}
	return turn.SaveWithSourceDeps(ctx, []WorkspaceDeltaWithDeps{{WorkspaceDelta: delta, SourceDeps: deps}})
}

// VerifyRestore validates a restore without changing the head. Rewind calls
// this before touching Git, then RestoreRevision rechecks live authority.
func (s *SessionWorkspaceService) VerifyRestore(ctx context.Context, scope WorkspaceScope, target string) error {
	_, _, err := s.prepareRestore(ctx, scope, target)
	return err
}

// The restore gate applies to the selected revision, or the current one
// when clearing a tree. Check the bytes before allowing a destructive reset.
func (s *SessionWorkspaceService) prepareRestore(ctx context.Context, scope WorkspaceScope, target string) (*WorkspaceManifest, *WorkspaceCommit, error) {
	if scope.Channel != "web" || s.check(ctx, scope) != nil {
		return nil, nil, ErrWorkspaceUnavailable
	}
	ctx = webOwnerContext(ctx)
	head, err := s.manifest(ctx, scope, "")
	if err != nil {
		return nil, nil, err
	}
	if target == "" && (head == nil || len(head.Files) == 0) {
		return head, nil, nil
	}
	if head == nil {
		return nil, nil, ErrWorkspaceUnavailable
	}
	selected := target
	if selected == "" {
		selected = head.RevisionID
	}
	if _, err := s.store.Read(ctx, scope, selected); err != nil {
		return nil, nil, err
	}
	commit := WorkspaceCommit{OperationID: uuid.NewString(), TurnID: uuid.NewString(), Creator: scope.Subject, ExpectedRevision: head.RevisionID}
	err = s.store.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		if h.CurrentID != head.RevisionID {
			return ErrWorkspaceConflict
		}
		snapshot, err := s.store.load(ctx, tx, scope, h, selected, "restore")
		if err != nil {
			return err
		}
		if target == "" || len(snapshot.Files) == 0 {
			commit.EmptyReset = true
		} else {
			commit.BaseRevision = target
			commit.Files = snapshot.Files
			commit.Runtime = snapshot.Runtime
		}
		decision, err := s.store.permit(ctx, tx, scope, "commit", &WorkspaceManifest{WorkspaceCommit: commit})
		if err != nil {
			return err
		}
		for _, file := range commit.Files {
			if file.Size > decision.Limits["file_bytes"] {
				return ErrWorkspaceUnavailable
			}
		}
		return workspaceCapacity(tx, scope, decision, 0, nil)
	})
	if err != nil {
		return nil, nil, err
	}
	if err = s.check(ctx, scope); err != nil {
		return nil, nil, err
	}
	if target == head.RevisionID {
		return head, nil, nil
	}
	return head, &commit, nil
}

// RestoreRevision appends a new immutable head using an authorized snapshot.
// An empty target denotes the state before the first persistent file.
func (s *SessionWorkspaceService) RestoreRevision(ctx context.Context, scope WorkspaceScope, target string) (*WorkspaceManifest, error) {
	if s == nil {
		return nil, ErrWorkspaceUnavailable
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	head, plan, err := s.prepareRestore(ctx, scope, target)
	if err != nil || plan == nil {
		return head, err
	}
	return s.store.Commit(webOwnerContext(ctx), scope, *plan)
}

// checkpointIdentity supplies a candidate for the live actor checks, never
// a grant. First-turn sessions may not have a saved agent or sandbox pin.
func (d *webWorkspaceDeps) checkpointIdentity(ctx context.Context, source *types.Session, cp *types.SandboxCheckpoint) (webTurnIdentity, error) {
	turn := webTurnIdentity{SessionID: source.ID, Pin: SandboxPin{ConfigID: source.SandboxConfigID, TenantID: source.SandboxConfigOwner()}}
	if cp != nil {
		turn.AgentID = cp.WorkspaceAgentID
		if cp.WorkspaceConfigID != "" {
			turn.Pin.ConfigID = cp.WorkspaceConfigID
		}
		if cp.WorkspaceConfigTenantID != 0 {
			turn.Pin.TenantID = cp.WorkspaceConfigTenantID
		}
	}
	if last := source.LastRequestState; turn.AgentID == "" && last != nil && last.AgentEnabled {
		turn.AgentID = last.AgentID
	}
	if turn.AgentID != "" && turn.Pin.IsZero() {
		var agent types.CustomAgent
		err := d.db.WithContext(ctx).Where("tenant_id=? AND id=?", source.TenantID, turn.AgentID).Take(&agent).Error
		if err == nil {
			turn.Pin = SandboxPin{TenantID: agent.TenantID, ConfigID: agent.Config.SandboxConfigID}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return turn, err
		}
	}
	return turn, nil
}

// forkWorkspaceTree holds only verified bytes from one immutable revision.
// Neither object locations nor parent resource bindings are reused on write.
type forkWorkspaceTree struct {
	source   *SessionWorkspaceService
	pin      SandboxPin
	snapshot *WorkspaceManifest
	bodies   map[string][]byte
}

func (d *webWorkspaceDeps) readForkTree(ctx context.Context, source *types.Session, cp *types.SandboxCheckpoint) (*forkWorkspaceTree, error) {
	if d == nil || d.db == nil || !types.HasDirectWebPrincipal(ctx) || types.IsIMSandboxTurn(ctx) || cp == nil || (cp.WorkspaceEmpty && cp.WorkspaceRevision != "") || (!cp.WorkspaceEmpty && !workspaceID(cp.WorkspaceRevision)) {
		return nil, ErrWorkspaceUnavailable
	}
	ctx = WithSessionWorkspaceShares(types.WithSessionID(ctx, source.ID), d.shares)
	turn, err := d.checkpointIdentity(ctx, source, cp)
	if err != nil || turn.AgentID == "" || turn.Pin.IsZero() {
		return nil, ErrWorkspaceUnavailable
	}
	ctx = withWebWorkspaceTurn(ctx, turn)
	ws, scope, err := OpenSessionWorkspace(ctx, d.db, d.files, d.resolver)
	if err != nil || scope.Channel != "web" || scope.TenantID != source.TenantID || scope.Subject != source.UserID ||
		(cp.WorkspaceScopeKey != "" && cp.WorkspaceScopeKey != workspaceScopeDigest(scope)) {
		return nil, ErrWorkspaceUnavailable
	}
	if cp.WorkspaceEmpty {
		// The checkpoint describes an empty tree even if the source has
		// acquired files since. Do not substitute its current head.
		return &forkWorkspaceTree{source: ws, pin: turn.Pin}, nil
	}
	snapshot, err := ws.manifest(ctx, scope, cp.WorkspaceRevision)
	if err != nil || snapshot == nil || len(snapshot.Files) == 0 || validateProjectCapacity(snapshot.Files) != nil {
		return nil, ErrWorkspaceUnavailable
	}
	tree := &forkWorkspaceTree{source: ws, pin: turn.Pin, snapshot: snapshot, bodies: make(map[string][]byte, len(snapshot.Files))}
	for _, file := range snapshot.Files {
		member, err := ws.ReadVersion(ctx, scope, file.Path, snapshot.RevisionID)
		if err != nil || member.VersionID != file.VersionID || member.SHA256 != file.SHA256 {
			return nil, ErrWorkspaceUnavailable
		}
		tree.bodies[file.FileID] = member.Data
	}
	return tree, nil
}

func (d *webWorkspaceDeps) commitForkTree(ctx context.Context, child *types.Session, tree *forkWorkspaceTree) (*WorkspaceManifest, WorkspaceScope, error) {
	ctx = WithSessionWorkspaceShares(ctx, d.shares)
	parent := tree.source.scope
	// Creation and snapshotting can outlive the original read authorization.
	src := withWebWorkspaceTurn(types.WithSessionID(ctx, parent.SessionID), webTurnIdentity{SessionID: parent.SessionID, AgentID: parent.AgentID, Pin: tree.pin})
	if tree.snapshot != nil {
		if _, err := tree.source.manifest(src, parent, tree.snapshot.RevisionID); err != nil {
			return nil, WorkspaceScope{}, err
		}
	} else if _, live, err := OpenSessionWorkspace(src, d.db, d.files, d.resolver); err != nil || live != parent {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	ctx = withWebWorkspaceTurn(types.WithSessionID(ctx, child.ID), webTurnIdentity{SessionID: child.ID, AgentID: parent.AgentID, Pin: tree.pin})
	ws, scope, err := OpenSessionWorkspace(ctx, d.db, d.files, d.resolver)
	if err != nil || scope.Channel != "web" || scope.TenantID != parent.TenantID || scope.Subject != parent.Subject || scope.AgentID != parent.AgentID || scope.SessionID == parent.SessionID {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	if tree.snapshot == nil {
		// An empty branch needs an identity but no artificial revision.
		return nil, scope, nil
	}
	files := tree.snapshot.Files
	ids := make(map[string]string, len(files))
	used := make(map[string]bool, len(files))
	for _, file := range files {
		ids[file.FileID] = allocateProjectFileID(scope, nil, used, file.Path)
	}
	edits := make([]WorkspaceDeltaWithDeps, 0, len(files))
	for _, file := range files {
		data := tree.bodies[file.FileID]
		delta := WorkspaceDelta{
			FileID: ids[file.FileID], Kind: file.Kind, Path: file.Path, Size: file.Size, SHA256: file.SHA256, Sources: file.Sources, SourceRefs: file.SourceRefs,
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		}
		for dep := range file.Dependencies {
			delta.DependsOn = append(delta.DependsOn, ids[dep])
		}
		slices.Sort(delta.DependsOn)
		edits = append(edits, WorkspaceDeltaWithDeps{WorkspaceDelta: delta, SourceDeps: file.SourceDeps})
	}
	req := WorkspaceTurnRequest{OperationID: uuid.NewString(), TurnID: uuid.NewString(), LeaseID: uuid.NewString(), ReserveActualBytes: true, ExpiresAt: time.Now().UTC().Add(5 * time.Minute), Runtime: tree.snapshot.Runtime}
	turn, err := ws.store.BeginTurn(ctx, scope, req, ws.fence, ws.runtime)
	if err != nil {
		return nil, WorkspaceScope{}, err
	}
	manifest, err := turn.SaveWithSourceDeps(ctx, edits)
	return manifest, scope, err
}
