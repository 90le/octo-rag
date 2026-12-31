package types

import (
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type turnOriginalReader struct {
	ref KnowledgeOriginalRef
	err error
}

func (*turnOriginalReader) CanShowCandidates() bool            { return true }
func (r *turnOriginalReader) Revalidate(context.Context) error { return r.err }
func (r *turnOriginalReader) Read(context.Context, *Knowledge, int, io.Writer) (KnowledgeOriginalRef, error) {
	return r.ref, nil
}

func TestOriginalHandleLivesOnlyInAuthorizedTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader := &turnOriginalReader{ref: KnowledgeOriginalRef{TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", Kind: "original", SHA256: "first"}}
		ctx := WithKnowledgeOriginals(WithIMOriginalScope(t.Context(), "live", []string{"kb"}), reader)
		doc := &Knowledge{TenantID: 1, KnowledgeBaseID: "kb", ID: "doc"}
		handle, ref, err := OriginalCatalog(ctx).Select(ctx, 0, func(context.Context) (*Knowledge, error) {
			return doc, nil
		})
		require.NoError(t, err)
		batch, err := OriginalCatalog(ctx).SelectBatch(ctx, OriginalBatch{
			KnowledgeBaseID: "kb", Folder: "folder",
			Entries: []OriginalBatchEntry{{Folder: "folder", Handle: handle, Ref: ref}},
		})
		require.NoError(t, err)
		time.Sleep(20 * time.Minute)
		list, ok := OriginalBatchForDelivery(ctx, batch)
		require.True(t, ok)
		require.Equal(t, ref, list.Entries[0].Ref)
		list.Entries[0].Handle = "replacement"
		list, ok = OriginalBatchForDelivery(ctx, batch)
		require.True(t, ok)
		require.Equal(t, handle, list.Entries[0].Handle)
		got, err := SelectedOriginal(ctx, handle)
		require.NoError(t, err)
		require.Equal(t, ref, got)
		got, err = ResolveKnowledgeOriginal(ctx, handle, io.Discard)
		require.NoError(t, err)
		require.Equal(t, ref, got)
		for _, denied := range []context.Context{WithKnowledgeOriginals(ctx, reader), WithIMOriginalScope(ctx, "live", nil)} {
			_, ok = OriginalBatchForDelivery(denied, batch)
			require.False(t, ok)
			_, err = SelectedOriginal(denied, handle)
			require.Error(t, err)
			_, err = ResolveKnowledgeOriginal(denied, handle, io.Discard)
			require.Error(t, err)
		}
		reader.ref.SHA256 = "second"
		_, err = ResolveKnowledgeOriginal(ctx, handle, io.Discard)
		require.ErrorIs(t, err, ErrOriginalVersionChanged)
		doc = nil
		_, err = ResolveKnowledgeOriginal(ctx, handle, io.Discard)
		require.ErrorIs(t, err, errOriginalUnavailable)
		reader.err = context.Canceled
		_, ok = OriginalBatchForDelivery(ctx, batch)
		require.False(t, ok)
		_, err = SelectedOriginal(ctx, handle)
		require.Error(t, err)
	})
}
