package octointegration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/png"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type originalTestFiles map[string][]byte

func (fs originalTestFiles) GetKnowledgeFile(_ context.Context, id string) (io.ReadCloser, string, error) {
	data, ok := fs[id]
	if !ok {
		return nil, "", ErrInvalid
	}
	return io.NopCloser(bytes.NewReader(data)), id, nil
}

func makeMediaDeck(t *testing.T) ([]byte, []byte) {
	t.Helper()
	var img, deck bytes.Buffer
	require.NoError(t, png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 3, 4))))
	z := zip.NewWriter(&deck)
	for _, name := range []string{"docProps/thumbnail.png", "ppt/media/image1.png"} {
		w, err := z.Create(name)
		require.NoError(t, err)
		_, err = w.Write(img.Bytes())
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	return deck.Bytes(), img.Bytes()
}

func TestKnowledgeOriginalPublicationAndRead(t *testing.T) {
	s, in := openFixture(t)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1))
	deck, img := makeMediaDeck(t)
	fs := originalTestFiles{"file": deck, "legacy": []byte("prior"), "manual": []byte("# approved")}
	require.NoError(t, s.db.Exec("UPDATE resources SET size = ? WHERE id='src'", len(deck)).Error)
	require.NoError(t, s.db.Exec("UPDATE knowledges SET file_path='local://1/legacy/old.pdf',parse_status='pending' WHERE id='legacy'").Error)
	require.NoError(t, s.db.Exec(`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,type,enable_status,title,metadata,updated_at)
 VALUES ('manual',1,'kb-a','manual','enabled','note','{"status":"publish","content":"# approved","version":1}',CURRENT_TIMESTAMP),
 ('web',1,'kb-a','url','enabled','web',NULL,CURRENT_TIMESTAMP)`).Error)
	preview, err := s.OpenConfiguration(ctx, 1, &in, false, fs)
	require.NoError(t, err)
	in.PreviewToken = preview.PreviewToken
	released, err := s.OpenConfiguration(ctx, 1, &in, true, fs)
	require.NoError(t, err)
	ctx = types.WithIMOriginals(types.WithIMKnowledgeScope(ctx, []string{"kb-a"}), released.Revision)
	ctx = types.WithIMOriginalCheck(ctx, func(ctx context.Context, kb, doc, res string) (string, error) {
		return s.CheckOpenOriginal(ctx, 1, released.Revision, kb, doc, res)
	})
	var out bytes.Buffer
	read := func(id string, index int) (types.KnowledgeOriginalRef, error) {
		out.Reset()
		var doc types.Knowledge
		require.NoError(t, s.db.Where("id = ?", id).Take(&doc).Error)
		return s.ReadOriginal(ctx, fs, &doc, index, &out)
	}
	for _, tc := range []struct {
		id, kind string
		index    int
		data     []byte
	}{
		{"file", "original", 0, deck},
		{"file", "source_image", 1, img},
		{"legacy", "original", 0, fs["legacy"]},
		{"manual", "markdown_export", 0, fs["manual"]},
	} {
		ref, e := read(tc.id, tc.index)
		require.NoError(t, e)
		require.Equal(t, tc.kind, ref.Kind)
		require.Equal(t, tc.data, out.Bytes())
		require.Len(t, ref.SHA256, 64)
		if tc.index != 0 {
			require.NotEqual(t, ref.SourceSHA256, ref.SHA256)
		}
		if tc.id == "manual" {
			require.True(t, strings.HasSuffix(ref.Name, ".md"))
		}
	}
	_, err = read("web", 0)
	require.Error(t, err)
	_, err = read("file", 2)
	require.Error(t, err, "a thumbnail is not a source image")
	fs["file"] = []byte("replacement")
	_, err = read("file", 0)
	require.Error(t, err, "must discard mismatched staged data")
	delete(fs, "legacy")
	_, err = read("legacy", 0)
	require.Error(t, err, "missing originals cannot resolve to an export")
	require.NoError(t, s.db.Exec("UPDATE knowledges SET octo_content_revision=3 WHERE id='manual'").Error)
	_, err = read("manual", 0)
	require.Error(t, err)
}

func TestKnowledgeOriginalRejectsUnownedLegacyPath(t *testing.T) {
	for _, p := range []string{"local://2/doc/file", "local://1/other/file", "local://1/doc/../file", "https://example.org/1/doc/f", "storage://x/storage://y/local://1/doc/f"} {
		require.False(t, trustedLegacySource(&types.Knowledge{TenantID: 1, ID: "doc", FileName: "f", FilePath: p}), p)
	}
}

func TestKnowledgeOriginalProviderLayouts(t *testing.T) {
	for _, tc := range []struct {
		path    string
		allowed bool
	}{
		{"local://7/doc/x.pdf", true},
		{"storage://backend/local://7/doc/x.pdf", true},
		{"s3://bucket/prefix/7/doc/x", true},
		{"cos://bucket/region/prefix/7/doc/x", true},
		{"minio://bucket/7/doc/x", true},
		{"local://7/exports/7/doc/x", false},
		{"local://7/other/7/doc/x", false},
		{"local://7/other/x", false},
		{"minio://bucket/prefix/7/doc/x", false},
		{"s3://bucket/7/other/7/doc/x", false},
		{"s3://bucket/exports/7/doc/x", false},
		{"cos://bucket/7/doc/x", false},
		{"storage://backend/local://7/other/7/doc/x", false},
		{"storage://../local://7/doc/x", false},
		{"storage://backend/storage://other/local://7/doc/x", false},
		{"storage://backend/local://8/doc/x", false},
	} {
		require.Equal(t, tc.allowed, trustedLegacySource(&types.Knowledge{TenantID: 7, ID: "doc", FileName: "x", FilePath: tc.path}), tc.path)
	}
}

type countingOpenFileSource struct {
	files map[string][]byte
	calls atomic.Int32
}

func (c *countingOpenFileSource) GetKnowledgeFile(_ context.Context, id string) (io.ReadCloser, string, error) {
	c.calls.Add(1)
	data, ok := c.files[id]
	if !ok {
		return nil, "", ErrInvalid
	}
	return io.NopCloser(bytes.NewReader(data)), id, nil
}

func TestSourceFileContentHashSelfHealAndBackfill(t *testing.T) {
	payload := []byte("real production pdf payload bytes")
	md5Sum := md5.Sum(payload)
	md5Hex := hex.EncodeToString(md5Sum[:])
	shaSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(shaSum[:])

	t.Run("tenant_public live mode heals empty content_hash with MD5 file_hash and backfills without mutating updated_at", func(t *testing.T) {
		s, _ := openFixture(t)
		require.NoError(t, s.db.Exec("UPDATE knowledges SET file_hash = ? WHERE id = 'file'", md5Hex).Error)
		fixedUpdated := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
		require.NoError(t, s.db.Exec("UPDATE resources SET content_hash = '', size = ?, updated_at = ? WHERE id = 'src'", len(payload), fixedUpdated).Error)

		src := &countingOpenFileSource{files: map[string][]byte{"file": payload}}
		store := s.WithOpenFileSource(src)
		ctx := types.WithIMOriginals(types.WithIMKnowledgeScope(t.Context(), []string{"kb-a"}), types.IMOriginalsLiveMode)

		// First lookup computes 64-hex SHA-256 via openFileSource and atomically backfills DB.
		live, err := store.LiveOriginal(ctx, 1, "kb-a", "file")
		require.NoError(t, err)
		require.Equal(t, wantSHA, live.SHA256)
		require.Equal(t, int32(1), src.calls.Load())

		var res types.StoredResource
		require.NoError(t, s.db.Where("id = ?", "src").Take(&res).Error)
		require.Equal(t, wantSHA, res.ContentHash)
		require.Equal(t, fixedUpdated.UTC().UnixMicro(), res.UpdatedAt.UTC().UnixMicro(), "backfill must not mutate updated_at")

		// Subsequent CheckOpenOriginal and CheckOriginalBatch hit DB with 0 extra file reads.
		got, err := store.CheckOpenOriginal(ctx, 1, types.IMOriginalsLiveMode, "kb-a", "file", "src")
		require.NoError(t, err)
		require.Equal(t, wantSHA, got)
		err = store.CheckOriginalBatch(ctx, 1, types.IMOriginalsLiveMode, "kb-a", []types.OriginalBatchEntry{{
			Ref: types.KnowledgeOriginalRef{
				TenantID: 1, PolicyRevision: types.IMOriginalsLiveMode,
				KnowledgeBaseID: "kb-a", KnowledgeID: "file",
				Kind: "original", Name: live.DistributionName(),
				ResourceID: live.ResourceID, SourceRevision: live.Revision,
				SourceSHA256: wantSHA, SHA256: wantSHA,
			},
		}})
		require.NoError(t, err)
		require.Equal(t, int32(1), src.calls.Load(), "backfilled content_hash must avoid re-reading storage")
	})

	t.Run("restricted published policy heals empty and non-64-hex content_hash", func(t *testing.T) {
		s, in := openFixture(t)
		require.NoError(t, s.db.Exec("UPDATE knowledges SET file_hash = ? WHERE id = 'file'", md5Hex).Error)
		require.NoError(t, s.db.Exec("UPDATE resources SET content_hash = '', size = ? WHERE id = 'src'", len(payload)).Error)

		src := &countingOpenFileSource{files: map[string][]byte{"file": payload}}
		store := s.WithOpenFileSource(src)
		ctx := types.WithIMKnowledgeScope(t.Context(), []string{"kb-a"})

		preview, err := store.OpenConfiguration(ctx, 1, &in, false, src)
		require.NoError(t, err)
		in.PreviewToken = preview.PreviewToken
		released, err := store.OpenConfiguration(ctx, 1, &in, true, src)
		require.NoError(t, err)

		var res types.StoredResource
		require.NoError(t, s.db.Where("id = ?", "src").Take(&res).Error)
		require.Equal(t, wantSHA, res.ContentHash)

		// Also verify non-64-hex (32-char MD5) in resources.content_hash is healed on restricted VerifyOpenOriginalDigest
		// (uncached path recomputes from openFileSource and atomically backfills DB) and on CheckOpenOriginal
		// (fast-heals from pinned approval without re-reading storage).
		require.NoError(t, s.db.Exec("UPDATE resources SET content_hash = ? WHERE id = 'src'", md5Hex).Error)
		before := src.calls.Load()
		require.NoError(t, store.VerifyOpenOriginalDigest(ctx, 1, released.Revision, "kb-a", "file", "resource://AbCdEfGhIjKlMnOpQrStUv", wantSHA))
		require.Greater(t, src.calls.Load(), before, "VerifyOpenOriginalDigest must compute SHA-256 via openFileSource when content_hash is non-64-hex")

		require.NoError(t, s.db.Where("id = ?", "src").Take(&res).Error)
		require.Equal(t, wantSHA, res.ContentHash)

		// CheckOpenOriginal heals non-64-hex content_hash back to wantSHA using the pinned approval fast path (0 extra storage reads).
		require.NoError(t, s.db.Exec("UPDATE resources SET content_hash = ? WHERE id = 'src'", md5Hex).Error)
		beforeCheck := src.calls.Load()
		got, err := store.CheckOpenOriginal(ctx, 1, released.Revision, "kb-a", "file", "src")
		require.NoError(t, err)
		require.Equal(t, wantSHA, got)
		require.Equal(t, beforeCheck, src.calls.Load(), "CheckOpenOriginal fast path should reuse pinned digest without extra storage read")
		require.NoError(t, s.db.Where("id = ?", "src").Take(&res).Error)
		require.Equal(t, wantSHA, res.ContentHash)

		// Batch check now succeeds directly from DB without extra file reads.
		afterHeal := src.calls.Load()
		var published OpenFile
		for _, f := range released.Files {
			if f.KnowledgeID == "file" {
				published = f
				break
			}
		}
		require.Equal(t, wantSHA, published.SHA256)
		err = store.CheckOriginalBatch(ctx, 1, released.Revision, "kb-a", []types.OriginalBatchEntry{{
			Ref: types.KnowledgeOriginalRef{
				TenantID: 1, PolicyRevision: released.Revision,
				KnowledgeBaseID: "kb-a", KnowledgeID: "file",
				Kind: "original", Name: published.DistributionName(),
				ResourceID: published.ResourceID, SourceRevision: published.Revision,
				SourceSHA256: wantSHA, SHA256: wantSHA,
			},
		}})
		require.NoError(t, err)
		require.Equal(t, afterHeal, src.calls.Load())
	})
}
