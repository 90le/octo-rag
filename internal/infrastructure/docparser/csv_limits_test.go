package docparser

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCSVMarkdownExactBudget(t *testing.T) {
	for _, data := range []string{
		"name,qty,note\npen,2\nink,1,blue\n",
		"name,qty\npen,2,spare\n",
		"expr,note\na\\|b,literal\n",
		"name,address\nAnn,\"line1\r\nline2\"\n",
		"\xef\xbb\xbfname,value\n中文,\"a|b\\c\rd\"\n",
	} {
		t.Run(data, func(t *testing.T) {
			want, err := csvToMarkdown([]byte(data))
			require.NoError(t, err)
			got, err := csvToMarkdownBudget(context.Background(), []byte(data), len(want))
			require.NoError(t, err)
			require.Equal(t, want, got)
			got, err = csvToMarkdownBudget(context.Background(), []byte(data), len(want)-1)
			require.ErrorIs(t, err, ErrCSVMarkdownTooLarge)
			require.Empty(t, got, "never return a partial table")
		})
	}
}

func TestCSVRejectsPaddingAmplification(t *testing.T) {
	wide := strings.Repeat(",", 9999) + "x\n"
	narrow := strings.Repeat("x\n", 10000)
	for _, data := range []string{wide + narrow, narrow + wide} {
		// About 30 KB would previously generate 300 MB of Markdown.
		require.Less(t, len(data), 31000)
		result, err := (&SimpleFormatReader{}).Read(context.Background(), &types.ReadRequest{
			FileType: "csv", FileContent: []byte(data),
		})
		require.ErrorIs(t, err, ErrCSVMarkdownTooLarge)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "reduce the number of rows or columns")
	}
}

func TestCSVEscapedContentExceedsBudget(t *testing.T) {
	got, err := csvToMarkdownBudget(context.Background(), []byte(strings.Repeat("|", 20)+"\n"), 16)
	require.ErrorIs(t, err, ErrCSVMarkdownTooLarge)
	require.Contains(t, err.Error(), "16 bytes")
	require.Empty(t, got)
}

func TestCSVSizeBudgetCannotOverflow(t *testing.T) {
	for _, dimensions := range [][3]int{
		{math.MaxInt, 1, 0}, {1, math.MaxInt, 0}, {1, 1, math.MaxInt},
	} {
		_, err := csvMarkdownSize(dimensions[0], dimensions[1], dimensions[2], maxCSVMarkdownBytes)
		require.ErrorIs(t, err, ErrCSVMarkdownTooLarge)
	}
}

func TestCSVConversionCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := (&SimpleFormatReader{}).Read(ctx, &types.ReadRequest{
		FileType: "csv", FileContent: []byte("a,b\n1,2\n"),
	})
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, errors.Is(err, ErrCSVMarkdownTooLarge))
	require.Nil(t, result)
}

func TestCSVEmptyInputAndZeroBudget(t *testing.T) {
	got, err := csvToMarkdownBudget(context.Background(), []byte("\xef\xbb\xbf\n"), 0)
	require.NoError(t, err)
	require.Empty(t, got)
	got, err = csvToMarkdownBudget(context.Background(), []byte("a,b\n1,2\n"), 0)
	require.ErrorIs(t, err, ErrCSVMarkdownTooLarge)
	require.Empty(t, got)
}

func TestCSVReaderPreservesLegacyEncoding(t *testing.T) {
	for name, data := range map[string][]byte{
		"GBK":      []byte("name\n\xd6\xd0\xce\xc4\n"),
		"UTF-16LE": []byte("\xff\xfen\x00a\x00m\x00e\x00\n\x00\x2d\x4e\x87\x65\n\x00"),
	} {
		t.Run(name, func(t *testing.T) {
			result, err := (&SimpleFormatReader{}).Read(t.Context(), &types.ReadRequest{
				FileName: "table.csv", FileContent: data,
			})
			require.NoError(t, err)
			require.Equal(t, "| name |\n| --- |\n| 中文 |\n", result.MarkdownContent)
		})
	}
}

func TestCSVPadsAcrossBatchesAndCancelsBeforeRendering(t *testing.T) {
	const emptyColumns = 2*csvColumnBatch + 3
	data := []byte(strings.Repeat(",", emptyColumns) + "last\nx\n")
	layout, err := measureCSV(t.Context(), data, maxCSVMarkdownBytes)
	require.NoError(t, err)
	require.Equal(t, emptyColumns+1, layout.width)
	got, err := renderCSV(t.Context(), data, layout)
	require.NoError(t, err)
	require.Len(t, got, layout.size)
	require.True(t, strings.HasSuffix(got, "| x"+strings.Repeat(" | ", emptyColumns)+" |\n"))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err = renderCSV(ctx, data, layout)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, got)
}

func TestCSVCellKeepsCRLFTogetherAtBlockBoundary(t *testing.T) {
	cell := strings.Repeat("x", 4095) + "\r\nline two|c"
	want := csvCellReplacer.Replace(cell)
	var out strings.Builder
	n, err := writeCSVCell(t.Context(), &out, cell, len(want))
	require.NoError(t, err)
	require.Equal(t, len(want), n)
	require.Equal(t, want, out.String())
	require.Equal(t, 1, strings.Count(out.String(), "<br />"))
}

type cancelCSVWriter struct {
	cancel  context.CancelFunc
	written int
}

func (w *cancelCSVWriter) Write(p []byte) (int, error) {
	w.written += len(p)
	w.cancel()
	return len(p), nil
}

func TestCSVCellStopsDuringLongField(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dst := &cancelCSVWriter{cancel: cancel}
	cell := strings.Repeat("x", 100_000)
	_, err := writeCSVCell(ctx, dst, cell, len(cell))
	require.ErrorIs(t, err, context.Canceled)
	require.Positive(t, dst.written)
	require.Less(t, dst.written, len(cell))
}
