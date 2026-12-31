package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestEffectiveMaxGeneratedFileBytes(t *testing.T) {
	require.Equal(t, int64(maxGeneratedFileBytes), effectiveMaxGeneratedFileBytes(context.Background()))

	ctx50 := types.WithIMAttachmentLimit(context.Background(), 50<<20)
	require.Equal(t, int64(50)<<20, effectiveMaxGeneratedFileBytes(ctx50))

	ctx5 := types.WithIMAttachmentLimit(context.Background(), 5<<20)
	require.Equal(t, int64(5)<<20, effectiveMaxGeneratedFileBytes(ctx5))
}

func TestZipGeneratedFileWithLimit(t *testing.T) {
	data := []byte("hello octo configurable attachment limit")
	name, zipped, err := zipGeneratedFileWithLimit("report.txt", data, 1<<20)
	require.NoError(t, err)
	require.Equal(t, "report.txt.zip", name)
	require.NotEmpty(t, zipped)

	// Tight limit smaller than the ZIP output is rejected.
	_, _, err = zipGeneratedFileWithLimit("report.txt", data, 10)
	require.Error(t, err)
}

func TestOriginalStage_RespectsDynamicLimit(t *testing.T) {
	// Zero-value defaults to 20 MiB.
	var def originalStage
	_, err := def.Write(make([]byte, maxGeneratedFileBytes))
	require.NoError(t, err)
	_, err = def.Write([]byte{1})
	require.ErrorIs(t, err, io.ErrShortBuffer)

	// Tighter limit (< 20 MiB): 10 MiB rejects 11 MiB.
	tight := originalStage{limit: 10 << 20}
	_, err = tight.Write(make([]byte, 10<<20))
	require.NoError(t, err)
	_, err = tight.Write([]byte{1})
	require.ErrorIs(t, err, io.ErrShortBuffer)

	// Higher limit (> 20 MiB): 30 MiB accepts 25 MiB.
	wide := originalStage{limit: 30 << 20}
	_, err = wide.Write(make([]byte, 25<<20))
	require.NoError(t, err)
	require.Equal(t, 25<<20, wide.Len())
}

type staticOriginalReader struct {
	ref  types.KnowledgeOriginalRef
	body []byte
}

func (*staticOriginalReader) CanShowCandidates() bool          { return true }
func (*staticOriginalReader) Revalidate(context.Context) error { return nil }
func (r *staticOriginalReader) Read(_ context.Context, _ *types.Knowledge, _ int, w io.Writer) (types.KnowledgeOriginalRef, error) {
	if _, err := w.Write(r.body); err != nil {
		return types.KnowledgeOriginalRef{}, err
	}
	return r.ref, nil
}

func TestBatchTransferArchive_RespectsDynamicAttachmentLimit(t *testing.T) {
	makeTransfer := func(size int) (context.Context, *batchTransfer, []batchEntry) {
		body := make([]byte, size)
		sum := sha256.Sum256(body)
		digest := hex.EncodeToString(sum[:])
		ref := types.KnowledgeOriginalRef{
			TenantID:        1,
			KnowledgeBaseID: "kb-1",
			KnowledgeID:     "k-1",
			Name:            "doc.bin",
			Kind:            "original",
			Size:            int64(size),
			SHA256:          digest,
		}
		reader := &staticOriginalReader{ref: ref, body: body}
		ctx := types.WithKnowledgeOriginals(types.WithIMOriginalScope(context.Background(), "rev-1", []string{"kb-1"}), reader)
		doc := &types.Knowledge{TenantID: 1, KnowledgeBaseID: "kb-1", ID: "k-1"}
		handle, gotRef, err := types.OriginalCatalog(ctx).Select(ctx, 0, func(context.Context) (*types.Knowledge, error) {
			return doc, nil
		})
		require.NoError(t, err)
		entry := batchEntry{KnowledgeID: "k-1", Path: "doc.bin", Name: "doc.bin", Size: int64(size), SHA256: digest}
		b := &batchTransfer{
			row:     batchRow{Manifest: `{"items":[]}`},
			sources: map[string]types.OriginalBatchEntry{"k-1": {Handle: handle, Ref: gotRef}},
		}
		return ctx, b, []batchEntry{entry}
	}

	// < 20 MiB limit (1 MiB): rejects 2 MiB archive.
	ctx, b, objs := makeTransfer(2 << 20)
	_, err := b.archive(types.WithIMAttachmentLimit(ctx, 1<<20), objs)
	require.ErrorIs(t, err, io.ErrShortBuffer)

	// 3 MiB limit: accepts 2 MiB archive.
	zipped, err := b.archive(types.WithIMAttachmentLimit(ctx, 3<<20), objs)
	require.NoError(t, err)
	require.Greater(t, len(zipped), 2<<20)

	// > 20 MiB limit (30 MiB): accepts 22 MiB archive; default 20 MiB rejects it.
	bigCtx, bigB, bigObjs := makeTransfer(22 << 20)
	_, err = bigB.archive(bigCtx, bigObjs)
	require.ErrorIs(t, err, io.ErrShortBuffer)

	bigZip, err := bigB.archive(types.WithIMAttachmentLimit(bigCtx, 30<<20), bigObjs)
	require.NoError(t, err)
	require.Greater(t, len(bigZip), 22<<20)
}
