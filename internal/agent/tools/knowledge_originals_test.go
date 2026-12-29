package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type originalReaderStub struct {
	revoked bool
	group   bool
}

func (s *originalReaderStub) CanShowCandidates() bool { return !s.group }
func (s *originalReaderStub) Revalidate(context.Context) error {
	if s.revoked {
		return errors.New("revoked")
	}
	return nil
}

func (s *originalReaderStub) Read(ctx context.Context, k *types.Knowledge, index int, stage io.Writer) (types.KnowledgeOriginalRef, error) {
	data := []byte(k.ID)
	n, err := stage.Write(data)
	hash := sha256.Sum256(data)
	rev, _ := types.IMOriginalsFromContext(ctx)
	return types.KnowledgeOriginalRef{TenantID: k.TenantID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, Name: k.FileName, Kind: "original", SHA256: hex.EncodeToString(hash[:]), Size: int64(n), ImageIndex: index, PolicyRevision: rev}, err
}

func TestKnowledgeOriginalSelectionAndRevalidation(t *testing.T) {
	t0 := time.Now().UTC()
	reader := &originalReaderStub{}
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "r1"), reader)
	tool := newListDocumentsFixture().ForOriginals(ctx)
	require.Contains(t, string(tool.Parameters()), "image_index")
	require.NotContains(t, string(newListDocumentsFixture().Parameters()), "image_index")
	svc := tool.knowledgeService.(*readDocKnowledgeService)
	svc.docs = map[string]*types.Knowledge{}
	var rows []*types.Knowledge
	for i := 1; i <= 25; i++ {
		k := &types.Knowledge{TenantID: 7, KnowledgeBaseID: "kb-1", ID: fmt.Sprintf("doc-%02d", i), Title: "Deck", FileName: "deck.pptx", Channel: "web", EnableStatus: "enabled", FolderPath: "auto", ParseStatus: "pending", OctoContentRevision: 1}
		life := types.KnowledgeLifecycle{Product: "auto", SourceRef: "catalog", Version: fmt.Sprintf("v%d", i), State: "approved", Revision: 1, Fingerprint: types.KnowledgeFingerprint(k), Owner: "dept", SubmittedBy: "a", ReviewedBy: "b", ValidFrom: t0.Add(-time.Hour), ValidUntil: t0.Add(time.Hour), ReviewedAt: t0}
		b, err := json.Marshal(life)
		require.NoError(t, err)
		raw := string(b)
		k.OctoLifecycle = &raw
		rows = append(rows, k)
		svc.docs[k.ID] = k
	}
	svc.pages["kb-1"] = &types.PageResult{Data: append(rows, rows[0])}
	lookup := func(filter OriginalFilter, page int) originalMatch {
		args, err := json.Marshal(ListDocumentsInput{KnowledgeBaseID: "kb-1", Keyword: "Deck", Page: page, PageSize: 20, Original: &filter})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		var m originalMatch
		require.NoError(t, json.Unmarshal([]byte(result.Output), &m))
		return m
	}
	reader.group = true
	ordinary, err := tool.Execute(ctx, json.RawMessage(`{"knowledge_base_id":"kb-1","keyword":"Deck"}`))
	require.NoError(t, err)
	require.Contains(t, ordinary.Output, "continue_in_verified_dm")
	require.NotContains(t, ordinary.Output, "Deck")
	require.NotContains(t, ordinary.Output, "doc-01")
	require.NotContains(t, ordinary.Output, "auto")
	group := lookup(OriginalFilter{}, 1)
	require.Equal(t, "continue_in_verified_dm", group.Status)
	require.Empty(t, group.Candidates)
	require.Zero(t, group.Total)
	found := lookup(OriginalFilter{Version: "v2"}, 1)
	require.NotEmpty(t, found.Handle)
	require.Empty(t, found.Candidates)
	require.Empty(t, found.Name)
	require.Zero(t, found.Size)
	reader.group = false
	unsafe, err := tool.Execute(ctx, json.RawMessage(`{"knowledge_base_id":"kb-1","original":{"file_path":"local://untrusted"}}`))
	require.NoError(t, err)
	require.Contains(t, unsafe.Output, "invalid_selection")
	first := lookup(OriginalFilter{}, 1)
	require.Equal(t, "ambiguous", first.Status)
	require.Empty(t, first.Handle)
	require.Equal(t, 25, first.Total)
	require.Len(t, first.Candidates, 20)
	require.Len(t, lookup(OriginalFilter{}, 2).Candidates, 5)
	require.Empty(t, lookup(OriginalFilter{Version: "v77"}, 1).Handle)
	require.Empty(t, lookup(OriginalFilter{Version: "v5", Folder: "other"}, 1).Handle)
	latest := lookup(OriginalFilter{Version: "latest", Folder: "auto", Source: "catalog"}, 1)
	require.NotEmpty(t, latest.Handle)
	require.Equal(t, "doc-25", latest.Candidates[0].DocID)
	require.Empty(t, lookup(OriginalFilter{Version: "latest", Document: "doc-01"}, 1).Handle)
	old := lookup(OriginalFilter{Version: "v5"}, 1)
	var out bytes.Buffer
	ref, err := types.ResolveKnowledgeOriginal(ctx, old.Handle, &out)
	require.NoError(t, err)
	require.Equal(t, "doc-05", ref.KnowledgeID)
	require.Equal(t, "doc-05", out.String())
	// A query grant survives loss of the original grant. Neither lookup nor
	// a handle minted while the KB was selected may reveal the original.
	for _, ids := range [][]string{nil, {"other"}} {
		queryOnly := types.WithIMOriginalScope(ctx, "r1", ids)
		require.True(t, types.IMKnowledgeScopeAllows(queryOnly, "kb-1"))
		result, err := tool.Execute(queryOnly, json.RawMessage(`{"knowledge_base_id":"kb-1","keyword":"Deck","original":{}}`))
		require.NoError(t, err)
		var match originalMatch
		require.NoError(t, json.Unmarshal([]byte(result.Output), &match))
		require.Equal(t, "unavailable", match.Status)
		require.Empty(t, match.Candidates)
		require.Empty(t, match.Handle)
		_, err = types.SelectedOriginal(queryOnly, old.Handle)
		require.Error(t, err)
		_, err = types.ResolveKnowledgeOriginal(queryOnly, old.Handle, io.Discard)
		require.Error(t, err)
	}
	for _, foreign := range []context.Context{types.WithIMOriginals(ctx, ""), types.WithKnowledgeOriginals(ctx, reader)} {
		_, err = types.ResolveKnowledgeOriginal(foreign, old.Handle, io.Discard)
		require.Error(t, err)
	}
	approved := svc.docs["doc-05"].OctoLifecycle
	var changed types.KnowledgeLifecycle
	require.NoError(t, json.Unmarshal([]byte(*approved), &changed))
	changed.SourceRef = "different"
	changed.Version = "v6"
	changed.Revision++
	raw, err := json.Marshal(changed)
	require.NoError(t, err)
	swapped := string(raw)
	svc.docs["doc-05"].OctoLifecycle = &swapped
	_, err = types.ResolveKnowledgeOriginal(ctx, old.Handle, io.Discard)
	require.Error(t, err, "approval-only change must invalidate a previously selected source")
	svc.docs["doc-05"].OctoLifecycle = approved
	svc.docs["doc-05"].EnableStatus = "disabled"
	_, err = types.ResolveKnowledgeOriginal(ctx, old.Handle, io.Discard)
	require.Error(t, err)
	reader.revoked = true
	_, err = types.ResolveKnowledgeOriginal(ctx, latest.Handle, io.Discard)
	require.Error(t, err)
	require.Empty(t, lookup(OriginalFilter{Version: "latest"}, 1).Candidates)
}

func TestKnowledgeOriginalLatestNeedsVersionRelationship(t *testing.T) {
	rows := []originalCandidate{{DocID: "a", series: "x", Version: "2"}, {DocID: "b", series: "y", Version: "11"}}
	require.Len(t, latestOriginal(rows), 2)
	rows[1].series = "x"
	require.Equal(t, "b", latestOriginal(rows)[0].DocID)
	rows[1].Version = "current"
	require.Len(t, latestOriginal(rows), 2)
	rows[1].Version = "2"
	require.Len(t, latestOriginal(rows), 2)
}

func TestKnowledgeOriginalTruncatedMixedScopeNeverSelects(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "r1"), &originalReaderStub{})
	tool := newListDocumentsFixture().ForOriginals(ctx)
	svc := tool.knowledgeService.(*readDocKnowledgeService)
	svc.docs = map[string]*types.Knowledge{}
	svc.tags = map[string][]*types.KnowledgeTag{}
	var rows []*types.Knowledge
	for i := 0; i <= listDocumentsScopeCap; i++ {
		k := &types.Knowledge{ID: fmt.Sprintf("doc-%d", i), Title: "Deck", TenantID: 7, KnowledgeBaseID: "kb-1", EnableStatus: "enabled", FolderPath: "other"}
		if i == 0 || i == listDocumentsScopeCap {
			k.FolderPath = "auto"
		}
		svc.docs[k.ID] = k
		svc.tags[k.ID] = []*types.KnowledgeTag{testKnowledgeTag("tag")}
		rows = append(rows, k)
	}
	svc.pages["kb-1"] = &types.PageResult{Data: rows}
	tool.searchTargets = types.SearchTargets{
		{Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb-1", TenantID: 7, KnowledgeIDs: []string{"doc-0"}},
		{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb-1", TenantID: 7, TagIDs: []string{"tag"}},
	}
	for _, version := range []string{"", "latest"} {
		args, err := json.Marshal(ListDocumentsInput{KnowledgeBaseID: "kb-1", Original: &OriginalFilter{Folder: "auto", Version: version}})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		require.Contains(t, result.Output, "narrow_query")
		require.NotContains(t, result.Output, "original://")
	}
}

func TestKnowledgeOriginalUnversionedNotLatest(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "r1"), &originalReaderStub{})
	tool := newListDocumentsFixture().ForOriginals(ctx)
	svc := tool.knowledgeService.(*readDocKnowledgeService)
	k := svc.docs["doc-a"]
	k.TenantID, k.EnableStatus = 7, "enabled"
	result, err := tool.Execute(ctx, json.RawMessage(`{"knowledge_base_id":"kb-1","keyword":"Guide","original":{"version":"latest"}}`))
	require.NoError(t, err)
	require.Contains(t, result.Output, "unavailable")
	require.NotContains(t, result.Output, "original://")
}

func TestKnowledgeOriginalSingletonNeedsReviewedVersionForLatest(t *testing.T) {
	for _, tc := range []struct {
		version  string
		manual   bool
		canOrder bool
	}{
		{"内部试行", false, false}, {"current", false, false}, {"3", true, false}, {"v3.2.1", false, true},
	} {
		t.Run(tc.version, func(t *testing.T) {
			ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
			ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "r1"), &originalReaderStub{})
			tool := newListDocumentsFixture().ForOriginals(ctx)
			svc := tool.knowledgeService.(*readDocKnowledgeService)
			k := svc.docs["doc-a"]
			k.TenantID, k.EnableStatus = 7, "enabled"
			if tc.manual {
				k.Type = types.KnowledgeTypeManual
				k.Metadata = types.JSON(`{"status":"publish","version":3,"content":"text"}`)
			} else {
				now := time.Now().UTC()
				life := types.KnowledgeLifecycle{Product: "auto", SourceRef: "catalog", Version: tc.version, State: "approved", Revision: 1, Fingerprint: types.KnowledgeFingerprint(k), Owner: "dept", SubmittedBy: "a", ReviewedBy: "b", ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour), ReviewedAt: now}
				b, err := json.Marshal(life)
				require.NoError(t, err)
				raw := string(b)
				k.OctoLifecycle = &raw
			}
			selectBy := func(f OriginalFilter) string {
				args, err := json.Marshal(ListDocumentsInput{KnowledgeBaseID: "kb-1", Keyword: "Guide", Original: &f})
				require.NoError(t, err)
				result, err := tool.Execute(ctx, args)
				require.NoError(t, err)
				var m originalMatch
				require.NoError(t, json.Unmarshal([]byte(result.Output), &m))
				return m.Handle
			}
			require.NotEmpty(t, selectBy(OriginalFilter{Version: tc.version}))
			require.NotEmpty(t, selectBy(OriginalFilter{Document: k.ID}))
			require.Equal(t, tc.canOrder, selectBy(OriginalFilter{Version: "latest"}) != "")
		})
	}
}
