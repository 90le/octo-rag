package octointegration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/octocontract"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// OpenFileSource reads tenant-scoped knowledge source files for SHA-256
// resolution and lazy content_hash backfill.
type OpenFileSource interface {
	GetKnowledgeFile(context.Context, string) (io.ReadCloser, string, error)
}

type openFileSource = OpenFileSource

type openFileSourceCtxKey struct{}

// WithOpenFileSourceContext attaches a knowledge file reader to ctx for
// downstream Store lookups that do not directly hold KnowledgeService.
func WithOpenFileSourceContext(ctx context.Context, source OpenFileSource) context.Context {
	if ctx == nil || source == nil {
		return ctx
	}
	return context.WithValue(ctx, openFileSourceCtxKey{}, source)
}

// OpenFileSourceFromContext returns the OpenFileSource attached to ctx, if any.
func OpenFileSourceFromContext(ctx context.Context) OpenFileSource {
	if ctx == nil {
		return nil
	}
	src, _ := ctx.Value(openFileSourceCtxKey{}).(OpenFileSource)
	return src
}

// WithOpenFileSource wires the tenant file reader for older source uploads.
func (h *Handler) WithOpenFileSource(source openFileSource) *Handler {
	h.openFiles = source
	return h
}

type boundOpenResource struct {
	types.StoredResource `gorm:"embedded"`
	OwnerID              string
}

func boundOriginalResources(db *gorm.DB, tenant uint64, keys []string) (map[[2]string]types.StoredResource, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var rows []boundOpenResource
	err := db.Table("resources r").Select("r.*, b.owner_id").
		Joins("JOIN resource_bindings b ON b.resource_id = r.id AND b.tenant_id = r.tenant_id").
		Where("r.tenant_id = ? AND r.state = ? AND r.deleted_at IS NULL AND r.expires_at IS NULL AND r.lifecycle = ?", tenant, types.ResourceStateActive, types.ResourceLifecyclePersistent).
		Where("b.owner_type = ? AND b.relation = ? AND b.owner_id IN ?", types.ResourceOwnerKnowledge, types.ResourceRelationSourceFile, keys).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	resources := map[[2]string]types.StoredResource{}
	for _, r := range rows {
		resources[[2]string{r.OwnerID, r.Handle}] = r.StoredResource
	}
	return resources, nil
}

// Restrict each batch to authorized knowledge IDs and source bindings.
// Never re-hash the entire corpus while admitting an IM message.
func openFiles(db *gorm.DB, tenant uint64, ids []string, source openFileSource, prior []OpenFile) ([]OpenFile, error) {
	return openFilesScoped(db, tenant, ids, source, prior, source == nil && len(prior) > 0)
}

func openFilesScoped(db *gorm.DB, tenant uint64, ids []string, source openFileSource, prior []OpenFile, priorOnly bool) ([]OpenFile, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var count int64
	if err := openLibraries(db, tenant).Where("id IN ?", ids).Count(&count).Error; err != nil {
		return nil, err
	}
	if count != int64(len(ids)) {
		return nil, ErrInvalid
	}
	pinned := make(map[string]OpenFile, len(prior))
	for _, old := range prior {
		pinned[old.KnowledgeID] = old
	}
	var files []OpenFile
	var docs []types.Knowledge
	q := db.Model(&types.Knowledge{}).Select("id,tenant_id,knowledge_base_id,title,type,channel,parse_status,enable_status,file_name,file_path,file_hash,metadata,updated_at,octo_lifecycle,octo_content_revision").
		Where("tenant_id = ? AND knowledge_base_id IN ? AND enable_status = ?", tenant, ids, "enabled")
	if priorOnly && len(prior) > 0 {
		keys := make([]string, 0, len(prior))
		for _, p := range prior {
			keys = append(keys, p.KnowledgeID)
		}
		q = q.Where("id IN ?", keys)
	}
	err := q.FindInBatches(&docs, 200, func(_ *gorm.DB, _ int) error {
		keys := make([]string, 0, len(docs))
		for _, k := range docs {
			if types.IsCurrentReferenceDocument(&k) {
				keys = append(keys, k.ID)
			}
		}
		resources, err := boundOriginalResources(db, tenant, keys)
		if err != nil {
			return err
		}
		for _, k := range docs {
			if !types.IsCurrentReferenceDocument(&k) {
				continue
			}
			f := OpenFile{KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, Revision: types.KnowledgeDistributionFingerprint(&k), Name: k.FileName}
			if f.Name == "" {
				f.Name = k.Title
			}
			if handle, ok := types.ParseResourcePath(k.FilePath); ok && !k.IsManual() {
				if res, bound := resources[[2]string{k.ID, handle}]; bound && res.Size > 0 {
					f.Revision = digestOpen([]any{f.Revision, res.ID, res.LocationHash, res.Size, res.UpdatedAt.UTC().UnixMicro()})
					hash, err := openResourceDigest(db.Statement.Context, tenant, f, res, source, pinned[k.ID])
					if err != nil {
						return err
					}
					if hash != "" {
						if !validOriginalDigest(res.ContentHash) {
							backfillResourceContentHash(db.Statement.Context, db, tenant, res, hash)
						}
						f.SHA256 = hash
						f.ResourceID = res.ID
					}
				}
			}
			if k.IsManual() {
				if meta, err := k.ManualMetadata(); err == nil && meta != nil {
					sum := sha256.Sum256([]byte(meta.Content))
					f.ResourceID = manualExport
					f.SHA256 = hex.EncodeToString(sum[:])
					f.Name = originalName(k.Title) + ".md"
					f.Revision = digestOpen([]any{f.Revision, meta.Version, f.SHA256})
				}
			} else if trustedLegacySource(&k) {
				f.Revision = digestOpen([]any{f.Revision, k.FilePath})
				old := pinned[k.ID]
				if old.Revision == f.Revision && old.ResourceID == legacySource {
					f.ResourceID, f.SHA256 = legacySource, old.SHA256
				} else if source != nil {
					sum, _, err := copyKnowledgeBytes(db.Statement.Context, source, &k, io.Discard)
					if err != nil {
						return err
					}
					f.ResourceID, f.SHA256 = legacySource, sum
				}
			}
			// Unknown paths, link-only entries and historical unbound objects carry no original.
			files = append(files, f)
		}
		return nil
	}).Error
	if err != nil {
		return nil, err
	}
	return files, nil
}

func openResourceDigest(ctx context.Context, tenant uint64, f OpenFile, res types.StoredResource, source openFileSource, old OpenFile) (string, error) {
	if validOriginalDigest(res.ContentHash) {
		return strings.ToLower(res.ContentHash), nil
	}
	if old.ResourceID == res.ID && old.Revision == f.Revision && validOriginalDigest(old.SHA256) {
		return strings.ToLower(old.SHA256), nil
	}
	if source == nil {
		return "", nil
	}
	stream, _, err := source.GetKnowledgeFile(context.WithValue(ctx, types.TenantIDContextKey, tenant), f.KnowledgeID)
	if err != nil {
		return "", err
	}
	if stream == nil {
		return "", io.ErrUnexpectedEOF
	}
	h := sha256.New()
	size, readErr := io.Copy(h, io.LimitReader(stream, res.Size+1))
	closeErr := stream.Close()
	if readErr != nil || closeErr != nil || size != res.Size {
		if readErr != nil {
			return "", readErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return "", io.ErrUnexpectedEOF
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// backfillResourceContentHash atomically persists a computed 64-hex SHA-256
// onto an active resource row without mutating updated_at (which participates
// in OpenFile.Revision). Best-effort: read-only or concurrent writes never
// fail the lookup.
func backfillResourceContentHash(ctx context.Context, db *gorm.DB, tenant uint64, res types.StoredResource, digest string) {
	if db == nil || tenant == 0 || res.ID == "" || res.Size <= 0 || !validOriginalDigest(digest) {
		return
	}
	if validOriginalDigest(res.ContentHash) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = db.WithContext(ctx).Exec(
		"UPDATE resources SET content_hash = ? WHERE tenant_id = ? AND id = ? AND state = ? AND deleted_at IS NULL AND content_hash = ? AND location_hash = ? AND size = ?",
		strings.ToLower(digest), tenant, res.ID, types.ResourceStateActive, res.ContentHash, res.LocationHash, res.Size,
	).Error
}

type openFileRow struct {
	TenantID       uint64
	PolicyRevision string
	OpenFile       `gorm:"embedded"`
}

func writeOpenFiles(tx *gorm.DB, tenant uint64, revision string, files []OpenFile) error {
	table := "octo_open_knowledge_files"
	if err := tx.Exec("DELETE FROM octo_open_knowledge_files WHERE tenant_id = ?", tenant).Error; err != nil {
		return err
	}
	rows := make([]openFileRow, 0, len(files))
	for _, file := range files {
		rows = append(rows, openFileRow{tenant, revision, file})
	}
	if len(rows) > 0 {
		return tx.Table(table).CreateInBatches(rows, 90).Error
	}
	return nil
}

type liveOriginal struct {
	OpenFile
	doc *types.Knowledge
}

// Only resolve the requested documents, including when rechecking a large batch.
// Never use a caller's prior digest as a substitute for a current source binding.
func liveOriginalFiles(ctx context.Context, db *gorm.DB, tenant uint64, kb string, ids []string, src openFileSource) ([]liveOriginal, error) {
	if tenant == 0 || kb == "" || len(ids) == 0 || !types.IMOriginalScopeAllows(ctx, kb) {
		return nil, types.ErrOriginalNotReleased
	}
	db = db.WithContext(ctx)
	var docs []types.Knowledge
	err := db.Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ? AND enable_status = ?", tenant, kb, ids, "enabled").
		Where("knowledge_base_id IN (?)", openLibraries(db, tenant).Select("id")).Find(&docs).Error
	if err != nil {
		return nil, err
	}
	if len(docs) != len(ids) {
		return nil, types.ErrOriginalNotReleased
	}
	var bound []string
	for i := range docs {
		k := &docs[i]
		if k.Type == "url" || !types.IsCurrentReferenceDocument(k) {
			return nil, types.ErrOriginalNotReleased
		}
		if _, ok := types.ParseResourcePath(k.FilePath); ok && !k.IsManual() {
			bound = append(bound, k.ID)
		}
	}
	resources, err := boundOriginalResources(db, tenant, bound)
	if err != nil {
		return nil, err
	}
	files := make([]liveOriginal, 0, len(docs))
	for i := range docs {
		k := &docs[i]
		handle, _ := types.ParseResourcePath(k.FilePath)
		f, err := liveSourceFile(ctx, db, k, resources[[2]string{k.ID, handle}], src)
		if err != nil {
			return nil, err
		}
		files = append(files, liveOriginal{f, k})
	}
	return files, nil
}

func validOriginalDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func liveSourceFile(ctx context.Context, db *gorm.DB, k *types.Knowledge, res types.StoredResource, src openFileSource) (OpenFile, error) {
	f := OpenFile{KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, Name: k.FileName, Revision: types.KnowledgeDistributionFingerprint(k)}
	if f.Name == "" {
		f.Name = k.Title
	}
	switch {
	case k.IsManual():
		meta, err := k.ManualMetadata()
		if err != nil || meta == nil || meta.Status != types.ManualKnowledgeStatusPublish {
			return OpenFile{}, types.ErrOriginalNotReleased
		}
		sum := sha256.Sum256([]byte(meta.Content))
		f.ResourceID, f.SHA256 = manualExport, hex.EncodeToString(sum[:])
		f.Name = originalName(k.Title) + ".md"
		f.Revision = digestOpen([]any{f.Revision, meta.Version, f.SHA256})
	case res.ID != "" && res.Size > 0:
		f.ResourceID = res.ID
		f.Revision = digestOpen([]any{f.Revision, res.ID, res.LocationHash, res.Size, res.UpdatedAt.UTC().UnixMicro()})
		f.SHA256 = res.ContentHash
		if !validOriginalDigest(f.SHA256) && src != nil {
			sum, err := openResourceDigest(ctx, k.TenantID, f, res, src, OpenFile{})
			if err != nil {
				return OpenFile{}, err
			}
			if validOriginalDigest(sum) {
				backfillResourceContentHash(ctx, db, k.TenantID, res, sum)
			}
			f.SHA256 = sum
		} else if !validOriginalDigest(f.SHA256) && validOriginalDigest(k.FileHash) {
			f.SHA256 = k.FileHash
		}
	case trustedLegacySource(k):
		f.ResourceID, f.SHA256 = legacySource, k.FileHash
		f.Revision = digestOpen([]any{f.Revision, k.FilePath})
		if !validOriginalDigest(f.SHA256) && src != nil {
			sum, _, err := copyKnowledgeBytes(ctx, src, k, io.Discard)
			if err != nil {
				return OpenFile{}, err
			}
			f.SHA256 = sum
		}
	default:
		return OpenFile{}, types.ErrOriginalNotReleased
	}
	if !validOriginalDigest(f.SHA256) {
		return OpenFile{}, types.ErrOriginalNotReleased
	}
	f.SHA256 = strings.ToLower(f.SHA256)
	return f, nil
}

// LiveOriginal returns current distribution metadata after native KB authorization.
func (s *Store) LiveOriginal(ctx context.Context, tenant uint64, kbID, docID string) (OpenFile, error) {
	if s == nil || s.db == nil {
		return OpenFile{}, ErrInvalid
	}
	files, err := liveOriginalFiles(ctx, s.db, tenant, kbID, []string{docID}, s.fileSource(ctx))
	if err != nil {
		return OpenFile{}, err
	}
	return files[0].OpenFile, nil
}

// CheckOpenOriginal rechecks the source after the caller has verified the native scope.
func (s *Store) CheckOpenOriginal(ctx context.Context, tenant uint64, revision, kbID, docID, resourceID string) (string, error) {
	if s == nil || s.db == nil || tenant == 0 || revision == "" || kbID == "" || docID == "" || resourceID == "" {
		return "", ErrInvalid
	}
	if types.IsIMOriginalsLiveMode(revision) {
		files, err := liveOriginalFiles(ctx, s.db, tenant, kbID, []string{docID}, s.fileSource(ctx))
		if err != nil {
			return "", err
		}
		f := files[0]
		// Document proofs can carry the current path instead of the storage ID.
		if resourceID != f.ResourceID && (f.doc.IsManual() || resourceID != f.doc.FilePath) {
			return "", ErrInvalid
		}
		return f.SHA256, nil
	}
	db := s.db.WithContext(ctx)
	var approved OpenFile
	if handle, parsed := types.ParseResourcePath(resourceID); parsed {
		var resource types.StoredResource
		if err := db.Select("id").Where("tenant_id = ? AND handle = ? AND state = ?", tenant, handle, types.ResourceStateActive).Take(&resource).Error; err != nil {
			return "", err
		}
		resourceID = resource.ID
	}
	if err := db.Table("octo_open_knowledge_files").Where("tenant_id = ? AND policy_revision = ? AND knowledge_base_id = ? AND knowledge_id = ? AND resource_id = ?", tenant, revision, kbID, docID, resourceID).Take(&approved).Error; err != nil {
		return "", err
	}
	if approved.SHA256 == "" {
		return "", ErrInvalid
	}
	files, err := openFilesScoped(db, tenant, []string{kbID}, s.fileSource(ctx), []OpenFile{approved}, true)
	if err != nil {
		return "", err
	}
	if len(files) != 1 || files[0] != approved {
		return "", ErrInvalid
	}
	return approved.SHA256, nil
}

// VerifyOpenOriginalDigest rechecks one pinned original approval without
// enumerating the catalog. It is used at deferred delivery/acknowledgement
// boundaries after the caller has already reauthorized the live scope.
func (s *Store) VerifyOpenOriginalDigest(
	ctx context.Context, tenant uint64, revision, kbID, docID, resourceID, wantDigest string,
) error {
	if s == nil || s.db == nil || tenant == 0 || revision == "" || kbID == "" || docID == "" ||
		resourceID == "" || len(wantDigest) != 64 {
		return ErrInvalid
	}
	if types.IsIMOriginalsLiveMode(revision) {
		got, err := s.CheckOpenOriginal(ctx, tenant, revision, kbID, docID, resourceID)
		if err != nil || got != wantDigest {
			return ErrInvalid
		}
		return nil
	}
	db := s.db.WithContext(ctx)
	handle, resourceBound := types.ParseResourcePath(resourceID)
	pinnedResourceID := resourceID
	if resourceBound {
		var resource types.StoredResource
		if err := db.Where("tenant_id = ? AND handle = ? AND state = ? AND lifecycle = ? AND deleted_at IS NULL AND expires_at IS NULL",
			tenant, handle, types.ResourceStateActive, types.ResourceLifecyclePersistent).
			Take(&resource).Error; err != nil {
			return ErrInvalid
		}
		pinnedResourceID = resource.ID
	}
	var approved OpenFile
	if err := db.Table("octo_open_knowledge_files").
		Where("tenant_id = ? AND policy_revision = ? AND knowledge_base_id = ? AND knowledge_id = ? AND resource_id = ?",
			tenant, revision, kbID, docID, pinnedResourceID).
		Take(&approved).Error; err != nil || approved.ResourceID != pinnedResourceID ||
		approved.KnowledgeBaseID != kbID || approved.KnowledgeID != docID || approved.SHA256 != wantDigest {
		return ErrInvalid
	}
	var k types.Knowledge
	if err := db.Where("id = ? AND tenant_id = ? AND knowledge_base_id = ?", docID, tenant, kbID).
		Take(&k).Error; err != nil || !types.IsCurrentReferenceDocument(&k) {
		return ErrInvalid
	}
	name := k.FileName
	if name == "" {
		name = k.Title
	}
	if approved.Name != name {
		return ErrInvalid
	}
	if resourceBound {
		var resource types.StoredResource
		if err := db.Where("id = ? AND tenant_id = ? AND handle = ? AND state = ? AND lifecycle = ? AND deleted_at IS NULL AND expires_at IS NULL",
			pinnedResourceID, tenant, handle, types.ResourceStateActive, types.ResourceLifecyclePersistent).
			Take(&resource).Error; err != nil || resource.Size <= 0 {
			return ErrInvalid
		}
		gotDigest := resource.ContentHash
		if !validOriginalDigest(gotDigest) {
			src := s.fileSource(ctx)
			if src == nil {
				return ErrInvalid
			}
			sum, err := openResourceDigest(ctx, tenant, approved, resource, src, OpenFile{})
			if err != nil || !validOriginalDigest(sum) {
				return ErrInvalid
			}
			backfillResourceContentHash(ctx, db, tenant, resource, sum)
			gotDigest = sum
		}
		if strings.ToLower(gotDigest) != strings.ToLower(wantDigest) {
			return ErrInvalid
		}
		docHandle, ok := types.ParseResourcePath(k.FilePath)
		if !ok || docHandle != handle {
			return ErrInvalid
		}
		var bindings int64
		if err := db.Model(&types.ResourceBinding{}).
			Where("tenant_id = ? AND resource_id = ? AND owner_type = ? AND owner_id = ? AND relation = ?",
				tenant, resource.ID, types.ResourceOwnerKnowledge, docID, types.ResourceRelationSourceFile).
			Count(&bindings).Error; err != nil || bindings == 0 {
			return ErrInvalid
		}
		expectedRevision := digestOpen([]any{
			types.KnowledgeDistributionFingerprint(&k), resource.ID, resource.LocationHash,
			resource.Size, resource.UpdatedAt.UTC().UnixMicro(),
		})
		if approved.Revision != expectedRevision {
			return ErrInvalid
		}
		return nil
	}
	if k.IsManual() {
		meta, err := k.ManualMetadata()
		if err != nil || meta == nil || meta.Status != types.ManualKnowledgeStatusPublish ||
			approved.ResourceID != manualExport {
			return ErrInvalid
		}
		sum := sha256.Sum256([]byte(meta.Content))
		if hex.EncodeToString(sum[:]) != wantDigest ||
			approved.Revision != digestOpen([]any{types.KnowledgeDistributionFingerprint(&k), meta.Version, wantDigest}) {
			return ErrInvalid
		}
		return nil
	}
	return ErrInvalid
}

// OpenScope is a runtime projection, never accepted from a client.
type OpenScope = octocontract.OctoOpenScope

// ResolveOpenScope returns nil for a legacy channel and fails closed for stale opt-ins.
func (s *Store) ResolveOpenScope(ctx context.Context, conn Connection, channelID, agentID, bot, scopeID string, private bool) (*OpenScope, error) {
	if conn.OpenKnowledgeRevision == "" {
		return nil, nil
	}
	db := s.db.WithContext(ctx)
	state, err := readOpenSnapshot(db, conn.TenantID)
	if err != nil {
		return nil, err
	}
	if state.Config.Revision != conn.OpenKnowledgeRevision {
		return nil, ErrInvalid
	}
	for _, ch := range state.Config.Channels {
		if ch.ChannelID != channelID || (private && !ch.Private) || (!private && !slices.Contains(ch.ScopeIDs, scopeID)) {
			continue
		}
		if ch.AgentID != agentID || ch.AccountID != conn.AccountID || ch.BotUID != bot || !state.Config.ConfirmFullFiles {
			return nil, ErrInvalid
		}
		var cfg types.CustomAgentConfig
		anchor, err := openAnchor(db, conn.TenantID, ch, &cfg)
		if err != nil || anchor != state.Anchors[channelID] {
			return nil, ErrInvalid
		}
		out := &OpenScope{Channel: ch, Revision: state.Config.Revision, KnowledgeIDs: openSelection(cfg, state.Config.KnowledgeBaseIDs)}
		if len(out.KnowledgeIDs) == 0 {
			return nil, ErrInvalid
		}
		var current []string
		if err := openLibraries(db, conn.TenantID).Where("id IN ?", out.KnowledgeIDs).Order("id").Pluck("id", &current).Error; err != nil {
			return nil, err
		}
		if len(current) == 0 {
			return nil, ErrInvalid
		}
		out.KnowledgeIDs = current
		return out, nil
	}
	return nil, nil
}
