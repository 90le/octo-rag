package tools

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

func (t *ListDocumentsTool) locateBatch(ctx context.Context, kbID, folder string) (*types.ToolResult, error) {
	unavailable := func() (*types.ToolResult, error) { return t.originalResult(originalMatch{Status: "unavailable"}) }
	whole := slices.ContainsFunc(t.searchTargets, func(x *types.SearchTarget) bool {
		return x != nil && x.KnowledgeBaseID == kbID && searchTargetIsWholeKB(x)
	})
	if !whole || folder == "" || types.NormalizeKnowledgeFolderPath(folder) != folder || cleanOriginalLabel(folder) != folder {
		return unavailable()
	}
	filter := types.KnowledgeListFilter{FolderScope: types.FolderScopeSubtree, FolderPath: folder}
	result, err := t.knowledgeService.ListPagedKnowledgeByKnowledgeBaseID(ctx, kbID, &types.Pagination{Page: 1, PageSize: listDocumentsScopeCap}, filter)
	if err != nil || result == nil {
		return unavailable()
	}
	docs, ok := result.Data.([]*types.Knowledge)
	if !ok || int64(len(docs)) != result.Total || len(docs) > listDocumentsScopeCap {
		return t.originalResult(originalMatch{Status: "narrow_query"})
	}
	b := types.OriginalBatch{KnowledgeBaseID: kbID, Folder: folder}
	seen := map[string]bool{}
	for _, k := range docs {
		if k == nil || seen[k.ID] || k.KnowledgeBaseID != kbID || (k.FolderPath != folder && !strings.HasPrefix(k.FolderPath, folder+"/")) {
			return unavailable()
		}
		seen[k.ID] = true
		if !currentIMDocument(ctx, k) {
			continue
		}
		if types.NormalizeKnowledgeFolderPath(k.FolderPath) != k.FolderPath || cleanOriginalLabel(k.FolderPath) != k.FolderPath {
			return unavailable()
		}
		id, dir, fp := k.ID, k.FolderPath, types.KnowledgeDistributionFingerprint(k)
		h, ref, err := t.catalog.Select(ctx, 0, func(call context.Context) (*types.Knowledge, error) {
			cur, err := t.knowledgeService.GetKnowledgeByIDOnly(call, id)
			if err != nil || !currentIMDocument(call, cur) || cur.KnowledgeBaseID != kbID || cur.ID != id || cur.FolderPath != dir || types.KnowledgeDistributionFingerprint(cur) != fp {
				return nil, types.ErrIncompleteRetrieval
			}
			return authorizeLoadedKnowledge(call, t.searchTargets, cur, t.knowledgeService)
		})
		if errors.Is(err, types.ErrOriginalNotReleased) || (err == nil && ref.Kind == "markdown_export") {
			b.Omitted = append(b.Omitted, id)
			continue
		}
		if err != nil || ref.Kind != "original" || ref.Size <= 0 {
			// An incomplete read cannot establish a permanent omission, even
			// when the user authorized a partial delivery.
			return t.originalResult(originalMatch{Status: "batch_verification_incomplete"})
		}
		b.Entries = append(b.Entries, types.OriginalBatchEntry{Folder: dir, Handle: h, Ref: ref})
	}
	h, err := t.catalog.SelectBatch(ctx, b)
	if err != nil {
		return unavailable()
	}
	return t.originalResult(originalMatch{
		Status: "batch_located", Total: len(b.Entries), Kind: "batch", Handle: h,
		outcomeIDs: []string{originalBatchOutcomeID(b)},
	})
}

// Canonicalize copies only. The live catalog retains the selected order.
func originalBatchOutcomeID(b types.OriginalBatch) string {
	entries := slices.Clone(b.Entries)
	slices.SortFunc(entries, func(a, other types.OriginalBatchEntry) int {
		return cmp.Or(cmp.Compare(a.Folder, other.Folder), cmp.Compare(a.Ref.Kind, other.Ref.Kind),
			cmp.Compare(a.Ref.SHA256, other.Ref.SHA256), cmp.Compare(a.Ref.Size, other.Ref.Size))
	})
	fields := []string{b.Folder, strconv.Itoa(len(entries))}
	for _, entry := range entries {
		fields = append(fields, entry.Folder, entry.Ref.Kind, entry.Ref.SHA256, strconv.FormatInt(entry.Ref.Size, 10))
	}
	omitted := slices.Clone(b.Omitted)
	slices.Sort(omitted)
	fields = append(fields, omitted...)
	return originalOutcomeID(b.KnowledgeBaseID, "batch", fields...)
}
