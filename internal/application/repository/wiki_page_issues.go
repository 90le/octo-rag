package repository

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// ListIssuesByIDs returns prompt fields for the selected issues of a single KB.
func (r *wikiPageRepository) ListIssuesByIDs(ctx context.Context, kbID string, ids []string) ([]*types.WikiPageIssue, error) {
	if kbID == "" || len(ids) == 0 {
		return nil, nil
	}
	var issues []*types.WikiPageIssue
	err := r.db.WithContext(ctx).Select("id", "knowledge_base_id", "slug", "issue_type", "status").
		Where("knowledge_base_id = ? AND id IN ?", kbID, ids).Find(&issues).Error
	return issues, err
}
