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
			f := OpenFile{KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, Revision: types.KnowledgeFingerprint(&k), Name: k.FileName}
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
			// Manual entries and legacy paths without a verifiable binding are text only.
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
	if err != nil || stream == nil {
		return "", ctx.Err()
	}
	h := sha256.New()
	size, readErr := io.Copy(h, io.LimitReader(stream, res.Size+1))
	closeErr := stream.Close()
	if readErr != nil || closeErr != nil || size != res.Size {
		return "", ctx.Err()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// OpenScope is a runtime projection, never accepted from a client.
type OpenScope struct {
	Channel      OpenChannel
	Revision     string
	KnowledgeIDs []string
	Files        []OpenFile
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
		anchor, err := openAnchor(db, conn.TenantID, ch)
		if err != nil || anchor != state.Anchors[channelID] {
			return nil, ErrInvalid
		}
		var a types.CustomAgent
		if err := db.Select("config").Where("tenant_id = ? AND id = ?", conn.TenantID, agentID).Take(&a).Error; err != nil {
			return nil, err
		}
		out := &OpenScope{Channel: ch, Revision: state.Config.Revision}
		for _, kb := range state.Config.KnowledgeBaseIDs {
			if a.Config.KBSelectionMode == "all" || (a.Config.KBSelectionMode == "selected" && slices.Contains(a.Config.KnowledgeBases, kb)) {
				out.KnowledgeIDs = append(out.KnowledgeIDs, kb)
			}
		}
		var prior []OpenFile
		for _, f := range state.Files {
			if slices.Contains(out.KnowledgeIDs, f.KnowledgeBaseID) {
				prior = append(prior, f)
			}
		}
		current, err := openFiles(db, conn.TenantID, out.KnowledgeIDs, nil, prior)
		if err != nil || !slices.Equal(current, prior) || len(out.KnowledgeIDs) == 0 {
			return nil, ErrInvalid
		}
		out.Files = current
		return out, nil
	}
	return nil, nil
}
