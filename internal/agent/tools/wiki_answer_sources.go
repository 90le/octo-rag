package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Validate whole pages before rendering any title, snippet, link summary or
// resource. A synthesis has no reliable mapping of paragraphs to sources.
// Never cache these decisions on a tool: later turns may see a revoked source.
func currentWikiPages(ctx context.Context, kbID string, knowledge interfaces.KnowledgeService, pages []*types.WikiPage) (map[*types.WikiPage]bool, error) {
	current := make(map[*types.WikiPage]bool, len(pages))
	ids := make(map[uint64][]string)
	for _, page := range pages {
		if page == nil || (page.KnowledgeBaseID != "" && page.KnowledgeBaseID != kbID) ||
			(page.Status != "" && page.Status != types.WikiPageStatusPublished) {
			continue
		}
		if len(page.SourceRefs) == 0 {
			current[page] = true
			continue
		}
		if page.TenantID == 0 || knowledge == nil || page.KnowledgeBaseID != kbID {
			continue
		}
		sources := page.SourceKnowledgeIDs()
		if len(sources) == len(page.SourceRefs) {
			ids[page.TenantID] = append(ids[page.TenantID], sources...)
		}
	}
	for tenant, raw := range ids {
		docs := make(map[string]*types.Knowledge)
		for remaining := dedupNonEmptyStrings(raw); len(remaining) > 0; {
			size := min(len(remaining), 128)
			rows, err := knowledge.GetKnowledgeBatch(ctx, tenant, remaining[:size])
			if err != nil {
				return nil, errors.New("cannot verify Wiki sources")
			}
			remaining = remaining[size:]
			for _, doc := range rows {
				if doc != nil && doc.TenantID == tenant && doc.KnowledgeBaseID == kbID && types.IsCurrentReferenceDocument(doc) {
					docs[doc.ID] = doc
				}
			}
		}
		for _, page := range pages {
			if page == nil || page.TenantID != tenant || page.KnowledgeBaseID != kbID ||
				len(page.SourceRefs) == 0 || (page.Status != "" && page.Status != types.WikiPageStatusPublished) {
				continue
			}
			ok := true
			for _, ref := range page.SourceRefs {
				doc := docs[types.WikiSourceKnowledgeID(ref)]
				var review types.KnowledgeLifecycle
				if doc == nil || (doc.OctoLifecycle != nil && (json.Unmarshal([]byte(*doc.OctoLifecycle), &review) != nil ||
					page.UpdatedAt.Before(doc.UpdatedAt) || page.UpdatedAt.Before(review.ReviewedAt))) {
					ok = false
					break
				}
			}
			current[page] = ok
		}
	}
	return current, nil
}

// WikiAnswerIndex filters lightweight entries for agent and MCP reads only.
// The management API must retain its complete view, including pages awaiting rebuild.
func WikiAnswerIndex(ctx context.Context, kbID string, knowledge interfaces.KnowledgeService, view *types.WikiIndexResponse) (*types.WikiIndexResponse, error) {
	if view == nil {
		return nil, errors.New("missing Wiki index")
	}
	pages := []*types.WikiPage{view.IntroSource}
	for _, group := range view.Groups {
		for _, entry := range group.Items {
			pages = append(pages, &types.WikiPage{
				TenantID: entry.TenantID, KnowledgeBaseID: kbID,
				Status: entry.Status, SourceRefs: entry.SourceRefs, UpdatedAt: entry.UpdatedAt,
			})
		}
	}
	visible, err := currentWikiPages(ctx, kbID, knowledge, pages)
	if err != nil {
		return nil, err
	}
	result := &types.WikiIndexResponse{Version: view.Version, Groups: make([]types.WikiIndexGroup, 0, len(view.Groups))}
	if view.IntroSource == nil || visible[view.IntroSource] {
		// Old introductions sometimes contain a stale copy of the whole directory.
		result.Intro, _, _ = strings.Cut(view.Intro, "\n## ")
	}
	offset := 1
	for _, group := range view.Groups {
		items := make([]types.WikiIndexEntry, 0, len(group.Items))
		for _, item := range group.Items {
			if visible[pages[offset]] {
				items = append(items, item)
			}
			offset++
		}
		group.Total -= int64(len(group.Items) - len(items))
		group.Items = items
		result.Groups = append(result.Groups, group)
	}
	return result, nil
}
