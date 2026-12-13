package client

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/docreader/proto"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

// Exercise the real isolated converter in the parser image. The Python test
// environment by itself does not include LibreOffice or the seccomp launcher.
func TestLegacyExcelImageConversion(t *testing.T) {
	if os.Getenv("DOCREADER_TEST_OFFICE_IMAGE") != "true" {
		t.Skip("requires the DocReader image")
	}
	client := requireLiveDocReaderClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 125*time.Second)
	defer cancel()
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "agent", "tools", "testdata", "legacy.xls"))
	require.NoError(t, err)
	resp, err := proto.NewLegacyExcelClient(client.conn).Convert(ctx, &proto.LegacyXLS{Content: data})
	require.NoError(t, err)
	book, err := excelize.OpenReader(bytes.NewReader(resp.GetContent()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = book.Close() })
	// Compare stored values. LibreOffice can display the same 12.5 as 12.50.
	sales, err := book.GetRows("销售", excelize.Options{RawCellValue: true})
	require.NoError(t, err)
	require.Equal(t, [][]string{{"名称", "数量"}, {"苹果", "3"}, {"梨", "12.5"}}, sales)
	stock, err := book.GetRows("库存")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"sku"}, {"A-1"}}, stock)
}

// These are legacy OLE fixtures with Kingsoft extensions, not files produced
// by a specific WPS release. Exercise the same routing used by file uploads.
func TestKingsoftOLEImageRead(t *testing.T) {
	if os.Getenv("DOCREADER_TEST_OFFICE_IMAGE") != "true" {
		t.Skip("requires the DocReader image")
	}
	client := requireLiveDocReaderClient(t)
	internal := filepath.Join("..", "..", "internal")
	samples := filepath.Join(internal, "infrastructure", "docparser", "anydoc", "testdata", "upstream")
	for _, tc := range []struct {
		ext  string
		path string
	}{
		{"wps", filepath.Join(samples, "doc", "text.doc")},
		{"et", filepath.Join(internal, "agent", "tools", "testdata", "legacy.xls")},
		{"dps", filepath.Join(samples, "ppt", "pres.ppt")},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			data, err := os.ReadFile(tc.path)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
			defer cancel()
			resp, err := client.Read(ctx, &proto.ReadRequest{
				FileContent: data, FileName: "sample." + tc.ext, FileType: tc.ext,
			})
			require.NoError(t, err)
			require.Empty(t, resp.GetError())
			require.NotEmpty(t, bytes.TrimSpace([]byte(resp.GetMarkdownContent())))
			if tc.ext == "et" {
				require.Contains(t, resp.GetMarkdownContent(), "苹果")
				require.Contains(t, resp.GetMarkdownContent(), "A-1")
			}
		})
	}
}
