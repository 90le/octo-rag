package types

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"
)

// WikiSourceDocsCurrent mirrors currentWikiPages for a persisted Wiki citation:
// a published page is unusable once one of its current source documents is
// removed, disabled, or reviewed against a newer version. Older pages with no
// recorded source_refs retain their legacy behavior here; project source
// checks require an explicit non-empty list before calling this helper.
func WikiSourceDocsCurrent(ctx context.Context, db *gorm.DB, tenant uint64, page *WikiPage) bool {
	if db == nil || page == nil || page.TenantID != tenant {
		return false
	}
	if len(page.SourceRefs) == 0 {
		return true
	}
	ids := page.SourceKnowledgeIDs()
	if len(ids) == 0 || len(ids) != len(page.SourceRefs) {
		return false
	}
	byID := make(map[string]*Knowledge, len(ids))
	for start := 0; start < len(ids); start += 128 {
		end := min(start+128, len(ids))
		var docs []Knowledge
		if err := db.WithContext(ctx).
			Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", tenant, page.KnowledgeBaseID, ids[start:end]).
			Find(&docs).Error; err != nil {
			return false
		}
		for i := range docs {
			byID[docs[i].ID] = &docs[i]
		}
	}
	for _, id := range ids {
		doc := byID[id]
		if doc == nil || !IsCurrentReferenceDocument(doc) {
			return false
		}
		if !page.UpdatedAt.IsZero() && !doc.UpdatedAt.IsZero() && page.UpdatedAt.Before(doc.UpdatedAt) {
			return false
		}
		if doc.OctoLifecycle != nil {
			var review KnowledgeLifecycle
			if json.Unmarshal([]byte(*doc.OctoLifecycle), &review) != nil ||
				(!page.UpdatedAt.IsZero() && !review.ReviewedAt.IsZero() && page.UpdatedAt.Before(review.ReviewedAt)) {
				return false
			}
		}
	}
	return true
}
