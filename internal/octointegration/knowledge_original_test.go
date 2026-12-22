package octointegration

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"strings"
	"testing"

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
