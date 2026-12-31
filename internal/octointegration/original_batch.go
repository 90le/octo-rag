package octointegration

import (
	"context"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// CheckOriginalBatch verifies every retained logical source in bounded queries.
// Identical hashes never transfer authorization between documents.
func (s *Store) CheckOriginalBatch(ctx context.Context, tenant uint64, rev, kb string, refs []types.OriginalBatchEntry) error {
	if s == nil || s.db == nil || len(refs) == 0 || tenant == 0 || rev == "" || kb == "" {
		return ErrInvalid
	}
	db := s.db.WithContext(ctx)
	keys := make([]string, 0, len(refs))
	expected := map[string]types.OriginalBatchEntry{}
	for _, entry := range refs {
		r := entry.Ref
		if r.TenantID != tenant || r.PolicyRevision != rev || r.KnowledgeBaseID != kb || r.Kind != "original" || r.KnowledgeID == "" || r.SourceSHA256 == "" || r.SourceSHA256 != r.SHA256 {
			return ErrInvalid
		}
		keys = append(keys, r.KnowledgeID)
		expected[r.KnowledgeID] = entry
	}
	if len(expected) != len(keys) {
		return ErrInvalid
	}
	for ids := range slices.Chunk(keys, 200) {
		if types.IsIMOriginalsLiveMode(rev) {
			files, err := liveOriginalFiles(ctx, db, tenant, kb, ids, s.fileSource(ctx))
			if err != nil || len(files) != len(ids) {
				return ErrInvalid
			}
			for _, f := range files {
				entry := expected[f.KnowledgeID]
				r := entry.Ref
				if f.doc == nil || f.doc.FolderPath != entry.Folder || f.Revision != r.SourceRevision || f.SHA256 != r.SHA256 ||
					f.ResourceID != r.ResourceID || f.DistributionName() != r.Name {
					return ErrInvalid
				}
			}
			continue
		}
		var prior []OpenFile
		if err := db.Table("octo_open_knowledge_files").Where("tenant_id=? AND policy_revision=? AND knowledge_base_id=? AND knowledge_id IN ?", tenant, rev, kb, ids).Find(&prior).Error; err != nil || len(prior) != len(ids) {
			return ErrInvalid
		}
		current, err := openFilesScoped(db, tenant, []string{kb}, s.fileSource(ctx), prior, true)
		if err != nil || len(current) != len(prior) {
			return ErrInvalid
		}
		byID := map[string]OpenFile{}
		for _, f := range current {
			byID[f.KnowledgeID] = f
		}
		for _, f := range prior {
			r := expected[f.KnowledgeID].Ref
			if byID[f.KnowledgeID] != f || f.Revision != r.SourceRevision || f.SHA256 != r.SHA256 || f.ResourceID != r.ResourceID || f.DistributionName() != r.Name {
				return ErrInvalid
			}
		}
		var docs []types.Knowledge
		if err := db.Select("id,folder_path").Where("tenant_id=? AND knowledge_base_id=? AND id IN ?", tenant, kb, ids).Find(&docs).Error; err != nil || len(docs) != len(ids) {
			return ErrInvalid
		}
		for _, doc := range docs {
			if doc.FolderPath != expected[doc.ID].Folder {
				return ErrInvalid
			}
		}
	}
	return nil
}

// UniqueBatchFolder rejects a bare directory label present under another
// authorized library, even if the model only searched one of the libraries.
func (s *Store) UniqueBatchFolder(ctx context.Context, tenant uint64, kbs []string, kb, folder string) bool {
	if !slices.Contains(kbs, kb) || folder == "" {
		return false
	}
	if len(kbs) == 1 {
		return true
	}
	prefix := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(folder)
	var n int64
	err := s.db.WithContext(ctx).Model(&types.Knowledge{}).Where("tenant_id=? AND knowledge_base_id IN ? AND knowledge_base_id<>? AND enable_status='enabled'", tenant, kbs, kb).
		Where("(folder_path=? OR folder_path LIKE ? ESCAPE '!')", folder, prefix+"/%").Limit(1).Count(&n).Error
	return err == nil && n == 0
}
