package tools

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestKnowledgeOriginalBatchIsBoundToWholeAuthorizedFolder(t *testing.T) {
	reader := &originalReaderStub{group: true}
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "r1"), reader)
	tool := newListDocumentsFixture().ForOriginals(ctx)
	svc := tool.knowledgeService.(*readDocKnowledgeService)
	k := &types.Knowledge{TenantID: 7, KnowledgeBaseID: "kb-1", ID: "secret", Title: "private", FileName: "secret.md", FolderPath: "auto/one", EnableStatus: "enabled", ParseStatus: "completed", OctoContentRevision: 1}
	svc.docs = map[string]*types.Knowledge{k.ID: k}
	svc.pages["kb-1"] = &types.PageResult{Total: 1, Data: []*types.Knowledge{k}}
	lookup := func(filter OriginalFilter) originalMatch {
		args, err := json.Marshal(ListDocumentsInput{KnowledgeBaseID: "kb-1", Original: &filter})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		require.NotContains(t, result.Output, "secret")
		var m originalMatch
		require.NoError(t, json.Unmarshal([]byte(result.Output), &m))
		return m
	}
	f := OriginalFilter{Batch: true, Folder: "auto"}
	m := lookup(f)
	require.NotEmpty(t, m.Handle)
	batch, ok := types.SelectedBatch(ctx, m.Handle)
	require.True(t, ok)
	require.Len(t, batch.Entries, 1)
	_, ok = types.SelectedBatch(types.WithKnowledgeOriginals(ctx, reader), m.Handle)
	require.False(t, ok)
	require.Empty(t, lookup(OriginalFilter{Batch: true, Folder: "auto", Document: "secret"}).Handle)
	require.Empty(t, lookup(OriginalFilter{Batch: true, Folder: "auto/../other"}).Handle)
	k.FolderPath = "auto-backup"
	require.Empty(t, lookup(f).Handle)
	reader.revoked = true
	_, ok = types.SelectedBatch(ctx, m.Handle)
	require.False(t, ok)
}

type batchReadFault struct {
	*originalReaderStub
	failure error
}

func (r *batchReadFault) Read(ctx context.Context, k *types.Knowledge, index int, w io.Writer) (types.KnowledgeOriginalRef, error) {
	if k.ID == "B" && r.failure != nil {
		return types.KnowledgeOriginalRef{}, r.failure
	}
	return r.originalReaderStub.Read(ctx, k, index, w)
}

func TestKnowledgeOriginalBatchTransientReadIsNotPermanentGap(t *testing.T) {
	reader := &batchReadFault{originalReaderStub: &originalReaderStub{group: true}, failure: io.ErrUnexpectedEOF}
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "r1"), reader)
	tool := newListDocumentsFixture().ForOriginals(ctx)
	svc := tool.knowledgeService.(*readDocKnowledgeService)
	svc.docs = map[string]*types.Knowledge{}
	var docs []*types.Knowledge
	for _, id := range []string{"A", "B"} {
		k := &types.Knowledge{TenantID: 7, KnowledgeBaseID: "kb-1", ID: id, Title: "private", FileName: "secret-" + id + ".md", FolderPath: "auto/one", EnableStatus: "enabled", ParseStatus: "completed", OctoContentRevision: 1}
		svc.docs[id] = k
		docs = append(docs, k)
	}
	svc.pages["kb-1"] = &types.PageResult{Data: docs, Total: 2}
	lookup := func() originalMatch {
		result, err := tool.Execute(ctx, json.RawMessage(`{"knowledge_base_id":"kb-1","original":{"folder":"auto","batch":true}}`))
		require.NoError(t, err)
		require.NotContains(t, result.Output, "secret")
		var m originalMatch
		require.NoError(t, json.Unmarshal([]byte(result.Output), &m))
		return m
	}
	first := lookup()
	require.Empty(t, first.Handle)
	require.Equal(t, "batch_verification_incomplete", first.Status)
	reader.failure = nil
	retried, ok := types.SelectedBatch(ctx, lookup().Handle)
	require.True(t, ok)
	require.Len(t, retried.Entries, 2)
	require.Empty(t, retried.Omitted)
	reader.failure = types.ErrOriginalNotReleased
	partial, ok := types.SelectedBatch(ctx, lookup().Handle)
	require.True(t, ok)
	require.Len(t, partial.Entries, 1)
	require.Equal(t, []string{"B"}, partial.Omitted)
}
