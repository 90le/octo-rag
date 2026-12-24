package octointegration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"slices"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type openFileSource interface {
	GetKnowledgeFile(context.Context, string) (io.ReadCloser, string, error)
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

// Restrict each batch to authorized knowledge IDs and source bindings.
// Never re-hash the entire corpus while admitting an IM message.
func openFiles(db *gorm.DB, tenant uint64, ids []string, source openFileSource, prior []OpenFile) ([]OpenFile, error) {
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
	if source == nil && len(prior) > 0 {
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
		var rows []boundOpenResource
		err := db.Table("resources r").Select("r.*, b.owner_id").
			Joins("JOIN resource_bindings b ON b.resource_id = r.id AND b.tenant_id = r.tenant_id").
			Where("r.tenant_id = ? AND r.state = ? AND r.deleted_at IS NULL AND r.expires_at IS NULL AND r.lifecycle = ?", tenant, types.ResourceStateActive, types.ResourceLifecyclePersistent).
			Where("b.owner_type = ? AND b.relation = ? AND b.owner_id IN ?", types.ResourceOwnerKnowledge, types.ResourceRelationSourceFile, keys).
			Scan(&rows).Error
		if err != nil {
			return err
		}
		resources := map[[2]string]types.StoredResource{}
		for _, r := range rows {
			resources[[2]string{r.OwnerID, r.Handle}] = r.StoredResource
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
	if res.ContentHash != "" {
		hash, err := hex.DecodeString(res.ContentHash)
		if err != nil || len(hash) != sha256.Size {
			return "", nil
		}
		return res.ContentHash, nil
	}
	if old.ResourceID == res.ID && old.Revision == f.Revision {
		return old.SHA256, nil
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

// CheckOpenOriginal resolves one pinned object after the caller has verified
// the live channel, employee, selected KB and document scope.
func (s *Store) CheckOpenOriginal(ctx context.Context, tenant uint64, revision, kbID, docID, resourceID string) (string, error) {
	if tenant == 0 || revision == "" || kbID == "" || docID == "" || resourceID == "" {
		return "", ErrInvalid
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
	files, err := openFiles(db, tenant, []string{kbID}, nil, []OpenFile{approved})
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
			Take(&resource).Error; err != nil || resource.Size <= 0 || resource.ContentHash == "" ||
			resource.ContentHash != wantDigest {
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
type OpenScope struct {
	Channel      OpenChannel
	Revision     string
	KnowledgeIDs []string
}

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
