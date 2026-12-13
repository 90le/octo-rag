package docparser

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Tencent/WeKnora/internal/utils/textencoding"
)

// Match the maximum size of a single Markdown entry extracted from a parser
// result package. The upload cap alone cannot bound padding of ragged CSV rows.
const maxCSVMarkdownBytes = maxZipEntryBytes

// ErrCSVMarkdownTooLarge marks deterministic CSV expansion failures.
// Callers should report the failure without retrying the same document.
var ErrCSVMarkdownTooLarge = errors.New("csv table is too large to render")

// csvCellReplacer escapes what would end a GFM table cell or row: a pipe, and
// the line breaks of a quoted multi-line field. They become <br />, as the
// html-to-markdown table plugin writes them.
// Escape existing backslashes too, so a literal backslash before a pipe does
// not consume the pipe's escape and turn it back into a column separator.
var csvCellReplacer = strings.NewReplacer(`\`, `\\`, "|", `\|`, "\r\n", "<br />", "\n", "<br />", "\r", "<br />")

func csvToMarkdown(data []byte) (string, error) {
	return csvToMarkdownContext(context.Background(), data)
}

func csvToMarkdownContext(ctx context.Context, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Decode only once. Both passes must see the same UTF-8 input, including
	// when the shared upload policy converts a legacy encoding or UTF-16.
	return csvToMarkdownBudget(ctx, textencoding.Decode(data), maxCSVMarkdownBytes)
}

const csvColumnBatch = 1024

func csvToMarkdownBudget(ctx context.Context, data []byte, limit int) (string, error) {
	// Excel's "CSV UTF-8" export starts with a byte order mark.
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	layout, err := measureCSV(ctx, data, limit)
	if err != nil || layout.rows == 0 {
		return "", err
	}
	return renderCSV(ctx, data, layout)
}

func renderCSV(ctx context.Context, data []byte, layout csvLayout) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	// Re-read the input instead of retaining every row. Only allocate the
	// table after the exact cost, including every padded cell, is known.
	var out strings.Builder
	out.Grow(layout.size)
	reader := newCSVReader(ctx, data)
	const emptyCell = " | "
	padding := strings.Repeat(emptyCell, min(layout.width, csvColumnBatch))
	for row := 0; row < layout.rows; row++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		record, err := reader.Read()
		if err != nil {
			return "", err
		}
		out.WriteString("| ")
		for col, cell := range record {
			if col%csvColumnBatch == 0 {
				if err := ctx.Err(); err != nil {
					return "", err
				}
			}
			if col > 0 {
				out.WriteString(" | ")
			}
			if _, err := writeCSVCell(ctx, &out, cell, layout.size-out.Len()); err != nil {
				return "", err
			}
		}
		// Emit runs of empty cells in bounded blocks. A single wide row can
		// otherwise cause millions of individual writes for the shorter rows.
		for missing := layout.width - len(record); missing > 0; missing -= csvColumnBatch {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			out.WriteString(padding[:min(missing, csvColumnBatch)*len(emptyCell)])
		}
		out.WriteString(" |\n")
		if row == 0 {
			out.WriteByte('|')
			for col := 0; col < layout.width; col++ {
				if col%csvColumnBatch == 0 {
					if err := ctx.Err(); err != nil {
						return "", err
					}
				}
				out.WriteString(" --- |")
			}
			out.WriteByte('\n')
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return out.String(), nil
}

type csvLayout struct {
	rows, width, size int
}

func measureCSV(ctx context.Context, data []byte, limit int) (csvLayout, error) {
	reader := newCSVReader(ctx, data)
	var layout csvLayout
	contentBytes := 0
	for {
		if err := ctx.Err(); err != nil {
			return csvLayout{}, err
		}
		record, err := reader.Read()
		if err == io.EOF {
			return layout, nil
		}
		if err != nil {
			return csvLayout{}, err
		}
		layout.rows++
		layout.width = max(layout.width, len(record))
		// A wider row increases the framing cost of all earlier rows. Reject
		// before processing more cells as soon as the table cannot fit.
		layout.size, err = csvMarkdownSize(layout.rows, layout.width, contentBytes, limit)
		if err != nil {
			return csvLayout{}, err
		}
		for col, cell := range record {
			if col%csvColumnBatch == 0 {
				if err := ctx.Err(); err != nil {
					return csvLayout{}, err
				}
			}
			n, err := writeCSVCell(ctx, io.Discard, cell, limit-layout.size)
			if err != nil {
				if errors.Is(err, ErrCSVMarkdownTooLarge) {
					return csvLayout{}, csvSizeError(limit)
				}
				return csvLayout{}, err
			}
			contentBytes += n
			layout.size += n
		}
	}
}

// Both passes use the same escape rules. Limit work between cancellation
// checks even for a single long field, without splitting a CRLF replacement.
func writeCSVCell(ctx context.Context, dst io.Writer, cell string, remaining int) (int, error) {
	if len(cell) > remaining {
		return 0, ErrCSVMarkdownTooLarge
	}
	written := 0
	for len(cell) > 0 {
		const block = 4096
		end := min(len(cell), block)
		if end < len(cell) && cell[end-1] == '\r' && cell[end] == '\n' {
			end++
		}
		n, err := csvCellReplacer.WriteString(dst, cell[:end])
		if err != nil {
			return 0, err
		}
		if n > remaining-written {
			return 0, ErrCSVMarkdownTooLarge
		}
		written += n
		cell = cell[end:]
		if len(cell) > 0 {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
	}
	return written, nil
}

func csvSizeError(limit int) error {
	return fmt.Errorf("%w: table would render beyond the limit (%d bytes); reduce the number of rows or columns",
		ErrCSVMarkdownTooLarge, limit)
}

// A row needs 3*width+2 framing bytes; the separator needs 6*width+2.
// Divide before multiplying so even extreme row/column counts cannot overflow.
func csvMarkdownSize(rows, width, contentBytes, limit int) (int, error) {
	if limit < 2 || width > (limit-2)/6 {
		return 0, csvSizeError(limit)
	}
	size := 6*width + 2
	if contentBytes > limit-size {
		return 0, csvSizeError(limit)
	}
	size += contentBytes
	rowBytes := 3*width + 2
	if rows > (limit-size)/rowBytes {
		return 0, csvSizeError(limit)
	}
	return size + rows*rowBytes, nil
}

func newCSVReader(ctx context.Context, data []byte) *csv.Reader {
	reader := csv.NewReader(csvContextReader{ctx: ctx, reader: bytes.NewReader(data)})
	reader.LazyQuotes = true
	reader.TrimLeadingSpace = true
	reader.FieldsPerRecord = -1
	reader.ReuseRecord = true
	return reader
}

type csvContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r csvContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
