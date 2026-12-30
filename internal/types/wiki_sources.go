package types

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"
)

// WikiSourceDocState is a per-batch snapshot. Its zero value denies access.
type WikiSourceDocState struct {
	eligible     bool
	hasFreshness bool
	freshSince   time.Time
}

// InspectWikiSourceDoc evaluates publication and content freshness once per source.
// Ordinary UpdatedAt and ProcessedAt may advance after Wiki publication during
// FinalizeSubtask. Only explicit content changes or lifecycle review set a minimum.
func InspectWikiSourceDoc(doc *Knowledge) WikiSourceDocState {
	if doc == nil || !IsCurrentReferenceDocument(doc) {
		return WikiSourceDocState{}
	}
	contentUpdatedAt, hasContentUpdate, err := doc.ContentUpdatedAt()
	if err != nil {
		return WikiSourceDocState{}
	}
	state := WikiSourceDocState{eligible: true, hasFreshness: hasContentUpdate, freshSince: contentUpdatedAt}
	if doc.OctoLifecycle != nil {
		var review KnowledgeLifecycle
		if json.Unmarshal([]byte(*doc.OctoLifecycle), &review) != nil {
			return WikiSourceDocState{}
		}
		for _, at := range []time.Time{doc.UpdatedAt, review.ReviewedAt} {
			if !at.IsZero() && (!state.hasFreshness || at.After(state.freshSince)) {
				state.hasFreshness = true
				state.freshSince = at
			}
		}
	}
	return state
}

// CurrentForPage compares a page with the latest required source timestamp.
func (s WikiSourceDocState) CurrentForPage(page *WikiPage) bool {
	if page == nil || !s.eligible {
		return false
	}
	return !s.hasFreshness || (!page.UpdatedAt.IsZero() && !page.UpdatedAt.Before(s.freshSince))
}

// WikiSourceDocCurrent reports whether a single source still backs page.
func WikiSourceDocCurrent(page *WikiPage, doc *Knowledge) bool {
	return InspectWikiSourceDoc(doc).CurrentForPage(page)
}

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
	states := make(map[string]WikiSourceDocState, len(ids))
	for start := 0; start < len(ids); start += 128 {
		end := min(start+128, len(ids))
		var docs []Knowledge
		if err := db.WithContext(ctx).
			Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", tenant, page.KnowledgeBaseID, ids[start:end]).
			Find(&docs).Error; err != nil {
			return false
		}
		for i := range docs {
			if _, seen := states[docs[i].ID]; !seen {
				states[docs[i].ID] = InspectWikiSourceDoc(&docs[i])
			}
		}
	}
	for _, id := range ids {
		if !states[id].CurrentForPage(page) {
			return false
		}
	}
	return true
}
