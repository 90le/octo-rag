package tools

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

type excelSheetCSV struct {
	sheetName string
	csvPath   string
}

type ooxmlRawCell struct {
	col       int
	sharedIdx int
	val       string
}

type ooxmlRawRow struct {
	rowNum int
	cells  []ooxmlRawCell
}

func isOOXMLExcelExt(filename string) bool {
	ext := filepath.Ext(filename)
	return strings.EqualFold(ext, ".xlsx") || strings.EqualFold(ext, ".xlsm")
}

func isExcelStylesError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, pattern := range []string{
		"styles.xml",
		"invalid xf entry",
		"invalid xf",
		"xml parse error",
		"unclosed token",
		"mismatched tag",
		"numfmt",
		"cellxf",
	} {
		if strings.Contains(msg, pattern) {
			return true
		}
	}
	return false
}

// sanitizeExcelStylesCopy builds a clean temporary .xlsx with valid styles.xml
// when DuckDB's read_xlsx rejects malformed OOXML style tables (e.g. WPS or
// third-party exports with invalid <xf> entries). Because LoadFromExcel reads
// with all_varchar=true, preserving cell values and sheet names is sufficient.
func sanitizeExcelStylesCopy(ctx context.Context, srcPath string, sheetNames []string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	book, openErr := openExcelizeStrippingStyles(srcPath)
	if openErr != nil {
		return "", openErr
	}
	defer func() { _ = book.Close() }()

	targetSheets := sheetNames
	if len(targetSheets) == 0 {
		targetSheets = book.GetSheetList()
	}
	if len(targetSheets) == 0 {
		return "", fmt.Errorf("excel workbook contains no worksheets")
	}

	clean := excelize.NewFile()
	defer func() { _ = clean.Close() }()

	defaultSheet := clean.GetSheetName(0)
	createdAny := false
	for _, sheet := range targetSheets {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		rows, err := readExcelizeSheetRows(book, sheet)
		if err != nil {
			return "", fmt.Errorf("read sheet %q: %w", sheet, err)
		}
		if !createdAny {
			if err := clean.SetSheetName(defaultSheet, sheet); err != nil {
				return "", fmt.Errorf("rename default sheet to %q: %w", sheet, err)
			}
			createdAny = true
		} else {
			if _, err := clean.NewSheet(sheet); err != nil {
				return "", fmt.Errorf("create sheet %q: %w", sheet, err)
			}
		}
		for rIdx, row := range rows {
			if rIdx%256 == 0 {
				if err := ctx.Err(); err != nil {
					return "", err
				}
			}
			if len(row) == 0 {
				continue
			}
			cell, err := excelize.CoordinatesToCellName(1, rIdx+1)
			if err != nil {
				return "", err
			}
			vals := make([]interface{}, len(row))
			for i, v := range row {
				vals[i] = v
			}
			if err := clean.SetSheetRow(sheet, cell, &vals); err != nil {
				return "", fmt.Errorf("write row %d of sheet %q: %w", rIdx+1, sheet, err)
			}
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(srcPath), "weknora-xlsx-clean-*.xlsx")
	if err != nil {
		tmp, err = os.CreateTemp("", "weknora-xlsx-clean-*.xlsx")
		if err != nil {
			return "", err
		}
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := clean.SaveAs(tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

// openExcelizeStrippingStyles unconditionally strips xl/styles.xml from the
// OOXML archive before opening with excelize so malformed <xf>/<numFmt> entries
// never trigger lazy crashes inside GetRows / Rows.
func openExcelizeStrippingStyles(srcPath string) (*excelize.File, error) {
	zr, err := zip.OpenReader(srcPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()

	tmp, err := os.CreateTemp("", "weknora-xlsx-nostyle-*.xlsx")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	zw := zip.NewWriter(tmp)
	for _, entry := range zr.File {
		if strings.EqualFold(entry.Name, "xl/styles.xml") {
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			_ = zw.Close()
			_ = tmp.Close()
			return nil, err
		}
		hdr := entry.FileHeader
		w, err := zw.CreateHeader(&hdr)
		if err != nil {
			_ = rc.Close()
			_ = zw.Close()
			_ = tmp.Close()
			return nil, err
		}
		if _, err := io.Copy(w, rc); err != nil {
			_ = rc.Close()
			_ = zw.Close()
			_ = tmp.Close()
			return nil, err
		}
		if err := rc.Close(); err != nil {
			_ = zw.Close()
			_ = tmp.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	return excelize.OpenFile(tmpPath)
}

func readExcelizeSheetRows(book *excelize.File, sheet string) ([][]string, error) {
	rows, err := book.Rows(sheet)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	results, cur, maxVal := make([][]string, 0, 64), 0, 0
	for rows.Next() {
		cur++
		row, colErr := rows.Columns()
		if colErr != nil {
			return nil, colErr
		}
		if len(row) > 0 {
			if emptyRows := cur - maxVal - 1; emptyRows > 0 {
				results = append(results, make([][]string, emptyRows)...)
			}
			results = append(results, row)
			maxVal = cur
		}
	}
	if err := rows.Error(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return results[:maxVal], nil
}

// sanitizeExcelToCSVs materializes each requested worksheet to a temporary UTF-8
// CSV file so DuckDB can load the workbook via read_csv_auto without invoking
// read_xlsx's styles.xml parser. It prefers openExcelizeStrippingStyles and
// falls back to a dedicated value-extracting OOXML streaming decoder when
// excelize cannot open or read a worksheet.
func sanitizeExcelToCSVs(
	ctx context.Context, srcPath string, sheetNames []string, sheetRanges map[string]string,
) ([]excelSheetCSV, func(), error) {
	noop := func() {}
	if err := ctx.Err(); err != nil {
		return nil, noop, err
	}

	targetSheets := sheetNames
	if len(targetSheets) == 0 {
		discovered, err := listExcelSheetsFromWorkbook(ctx, srcPath)
		if err != nil {
			return nil, noop, err
		}
		targetSheets = discovered
	}
	if len(targetSheets) == 0 {
		return nil, noop, fmt.Errorf("excel workbook contains no worksheets")
	}

	book, openErr := openExcelizeStrippingStyles(srcPath)
	if openErr == nil {
		defer func() { _ = book.Close() }()
	}

	rawSheets := make(map[string][][]string, len(targetSheets))
	var fallbackSheets []string
	for _, sheet := range targetSheets {
		if err := ctx.Err(); err != nil {
			return nil, noop, err
		}
		if book != nil {
			if rows, err := readExcelizeSheetRows(book, sheet); err == nil && len(rows) > 0 {
				rawSheets[sheet] = rows
				continue
			}
		}
		fallbackSheets = append(fallbackSheets, sheet)
	}

	if len(fallbackSheets) > 0 {
		decoded, err := readOOXMLWorkbookSheets(ctx, srcPath, fallbackSheets)
		if err != nil {
			return nil, noop, err
		}
		for _, sheet := range fallbackSheets {
			rawSheets[sheet] = decoded[sheet]
		}
	}

	out := make([]excelSheetCSV, 0, len(targetSheets))
	cleanup := func() {
		for _, item := range out {
			_ = os.Remove(item.csvPath)
		}
	}

	for _, sheet := range targetSheets {
		if err := ctx.Err(); err != nil {
			cleanup()
			return nil, noop, err
		}
		preparedRows, err := prepareSheetCSVRows(rawSheets[sheet], sheetRanges[sheet])
		if err != nil {
			cleanup()
			return nil, noop, fmt.Errorf("prepare CSV for sheet %q: %w", sheet, err)
		}
		csvPath, err := writeSheetCSVTempFile(srcPath, preparedRows)
		if err != nil {
			cleanup()
			return nil, noop, fmt.Errorf("write CSV for sheet %q: %w", sheet, err)
		}
		out = append(out, excelSheetCSV{sheetName: sheet, csvPath: csvPath})
	}
	return out, cleanup, nil
}

func readOOXMLWorkbookSheets(
	ctx context.Context, srcPath string, sheetNames []string,
) (map[string][][]string, error) {
	book, err := zip.OpenReader(srcPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = book.Close() }()

	sheetPaths, sharedStringsPath, err := resolveExcelWorkbookParts(book, sheetNames)
	if err != nil {
		return nil, err
	}

	rawBySheet := make(map[string][]ooxmlRawRow, len(sheetNames))
	neededShared := make(map[int]struct{})
	for _, sheet := range sheetNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		partPath := sheetPaths[sheet]
		if partPath == "" {
			return nil, fmt.Errorf("worksheet %q not found in workbook", sheet)
		}
		rows, err := readZipPart(book, partPath, func(r io.Reader) ([]ooxmlRawRow, error) {
			return scanOOXMLSheetRows(ctx, r, neededShared)
		})
		if err != nil {
			return nil, fmt.Errorf("decode worksheet %q: %w", sheet, err)
		}
		rawBySheet[sheet] = rows
	}

	var shared map[int]string
	if len(neededShared) > 0 {
		shared, err = loadNeededSharedStrings(ctx, book, sharedStringsPath, neededShared)
		if err != nil {
			return nil, fmt.Errorf("decode shared strings: %w", err)
		}
	}

	result := make(map[string][][]string, len(sheetNames))
	for _, sheet := range sheetNames {
		result[sheet] = materializeOOXMLRows(rawBySheet[sheet], shared)
	}
	return result, nil
}

func scanOOXMLSheetRows(
	ctx context.Context, r io.Reader, neededShared map[int]struct{},
) ([]ooxmlRawRow, error) {
	decoder := xml.NewDecoder(r)
	var rows []ooxmlRawRow
	inSheetData := false
	prevRow := 0

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		token, err := decoder.Token()
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		switch v := token.(type) {
		case xml.StartElement:
			switch v.Name.Local {
			case "sheetData":
				inSheetData = true
			case "row":
				if !inSheetData {
					continue
				}
				var raw xmlExcelRow
				if err := decoder.DecodeElement(&raw, &v); err != nil {
					return nil, err
				}
				row, nextPrev := decodeOOXMLValueRow(&raw, prevRow, neededShared)
				prevRow = nextPrev
				if len(row.cells) > 0 {
					rows = append(rows, row)
				}
			}
		case xml.EndElement:
			if v.Name.Local == "sheetData" && inSheetData {
				return rows, nil
			}
		}
	}
}

func decodeOOXMLValueRow(
	raw *xmlExcelRow, prevRow int, neededShared map[int]struct{},
) (ooxmlRawRow, int) {
	rowNum := raw.Num
	explicitRow := rowNum > 0
	if !explicitRow {
		rowNum = prevRow + 1
	}

	cells := make([]ooxmlRawCell, 0, len(raw.Cells))
	prevCol := 0
	for _, c := range raw.Cells {
		col := prevCol + 1
		if c.Ref != "" {
			if parsedCol, parsedRow, err := excelize.CellNameToCoordinates(c.Ref); err == nil {
				col = parsedCol
				if !explicitRow && parsedRow > 0 {
					rowNum = parsedRow
					explicitRow = true
				}
			}
		}
		prevCol = col
		if col <= 0 {
			continue
		}

		cell := ooxmlRawCell{col: col, sharedIdx: -1}
		switch c.Type {
		case "s":
			idx, err := strconv.Atoi(strings.TrimSpace(c.Value))
			if err != nil || idx < 0 {
				continue
			}
			cell.sharedIdx = idx
			neededShared[idx] = struct{}{}
			cells = append(cells, cell)
		case "inlineStr":
			if c.Inline != nil {
				cell.val = c.Inline.String()
			} else {
				cell.val = c.Value
			}
			if cell.val != "" {
				cells = append(cells, cell)
			}
		case "str":
			cell.val = c.Value
			if cell.val != "" {
				cells = append(cells, cell)
			}
		case "b":
			switch strings.ToLower(strings.TrimSpace(c.Value)) {
			case "1", "true":
				cell.val = "TRUE"
			case "0", "false":
				cell.val = "FALSE"
			default:
				cell.val = c.Value
			}
			if cell.val != "" {
				cells = append(cells, cell)
			}
		case "e":
			cell.val = c.Value
			if cell.val != "" {
				cells = append(cells, cell)
			}
		default:
			if c.Inline != nil {
				cell.val = c.Inline.String()
			} else {
				cell.val = strings.TrimSpace(c.Value)
			}
			if cell.val != "" {
				cells = append(cells, cell)
			}
		}
	}
	return ooxmlRawRow{rowNum: rowNum, cells: cells}, rowNum
}

func materializeOOXMLRows(rawRows []ooxmlRawRow, shared map[int]string) [][]string {
	if len(rawRows) == 0 {
		return nil
	}
	maxRow := 0
	for _, r := range rawRows {
		if r.rowNum > maxRow {
			maxRow = r.rowNum
		}
	}
	if maxRow <= 0 {
		return nil
	}

	grid := make([][]string, maxRow)
	maxNonEmptyRow := 0
	for _, r := range rawRows {
		if r.rowNum <= 0 {
			continue
		}
		lastCol := 0
		for _, cell := range r.cells {
			val := cell.val
			if cell.sharedIdx >= 0 {
				val = shared[cell.sharedIdx]
			}
			if val != "" && cell.col > lastCol {
				lastCol = cell.col
			}
		}
		if lastCol == 0 {
			continue
		}
		rowSlice := make([]string, lastCol)
		for _, cell := range r.cells {
			if cell.col <= 0 || cell.col > lastCol {
				continue
			}
			if cell.sharedIdx >= 0 {
				rowSlice[cell.col-1] = shared[cell.sharedIdx]
			} else {
				rowSlice[cell.col-1] = cell.val
			}
		}
		grid[r.rowNum-1] = rowSlice
		if r.rowNum > maxNonEmptyRow {
			maxNonEmptyRow = r.rowNum
		}
	}
	return grid[:maxNonEmptyRow]
}

func prepareSheetCSVRows(rows [][]string, cellRange string) ([][]string, error) {
	var selected [][]string
	if cellRange != "" {
		startCol, startRow, endCol, endRow, ok := parseExcelRangeBounds(cellRange)
		if !ok {
			return nil, fmt.Errorf("invalid range %q", cellRange)
		}
		if startRow-1 >= len(rows) {
			return nil, fmt.Errorf("no rows available at range %q", cellRange)
		}
		lastRow := len(rows) - 1
		if endRow > 0 && endRow-1 < lastRow {
			lastRow = endRow - 1
		}
		width := endCol - startCol + 1
		if width <= 0 {
			return nil, fmt.Errorf("invalid column span in range %q", cellRange)
		}
		for rIdx := startRow - 1; rIdx <= lastRow; rIdx++ {
			sliced := sliceExcelRowColumns(rows[rIdx], startCol, endCol)
			if rIdx > startRow-1 && !hasNonEmptyCSVCell(sliced) {
				// Mirror DuckDB read_xlsx(..., stop_at_empty=true) for explicit ranges.
				break
			}
			selected = append(selected, sliced)
		}
	} else {
		headerIdx := -1
		for i, row := range rows {
			if hasNonEmptyCSVCell(row) {
				headerIdx = i
				break
			}
		}
		if headerIdx < 0 {
			return nil, fmt.Errorf("worksheet contains no non-empty rows")
		}
		maxCols := len(rows[headerIdx])
		selected = append(selected, append([]string(nil), rows[headerIdx]...))
		for _, row := range rows[headerIdx+1:] {
			if !hasNonEmptyCSVCell(row) {
				continue
			}
			if len(row) > maxCols {
				maxCols = len(row)
			}
			selected = append(selected, append([]string(nil), row...))
		}
		if maxCols == 0 {
			maxCols = 1
		}
		for i := range selected {
			if len(selected[i]) < maxCols {
				padded := make([]string, maxCols)
				copy(padded, selected[i])
				selected[i] = padded
			}
		}
	}

	if len(selected) == 0 {
		return nil, fmt.Errorf("worksheet produced no rows")
	}
	selected[0] = normalizeCSVHeaders(selected[0])
	return selected, nil
}

func parseExcelRangeBounds(rng string) (startCol, startRow, endCol, endRow int, ok bool) {
	parts := strings.Split(strings.TrimSpace(rng), ":")
	if len(parts) != 2 {
		return 0, 0, 0, 0, false
	}
	c1, r1, err := excelize.CellNameToCoordinates(parts[0])
	if err != nil || c1 <= 0 || r1 <= 0 {
		return 0, 0, 0, 0, false
	}
	right := strings.TrimSpace(parts[1])
	if right == "" {
		return 0, 0, 0, 0, false
	}
	if c2, r2, err := excelize.CellNameToCoordinates(right); err == nil && c2 > 0 && r2 > 0 {
		return c1, r1, c2, r2, true
	}
	c2, err := excelize.ColumnNameToNumber(right)
	if err != nil || c2 <= 0 {
		return 0, 0, 0, 0, false
	}
	return c1, r1, c2, 0, true
}

func sliceExcelRowColumns(row []string, startCol, endCol int) []string {
	width := endCol - startCol + 1
	out := make([]string, width)
	for c := startCol; c <= endCol; c++ {
		if c-1 >= 0 && c-1 < len(row) {
			out[c-startCol] = row[c-1]
		}
	}
	return out
}

func hasNonEmptyCSVCell(row []string) bool {
	for _, cell := range row {
		if cell != "" {
			return true
		}
	}
	return false
}

func normalizeCSVHeaders(headers []string) []string {
	out := make([]string, len(headers))
	used := make(map[string]bool, len(headers)+1)
	used[strings.ToLower(excelSheetNameColumn)] = true

	for i, raw := range headers {
		base := strings.TrimSpace(raw)
		if base == "" {
			base = fmt.Sprintf("C%d", i)
		}
		candidate := base
		for suffix := 1; used[strings.ToLower(candidate)]; suffix++ {
			candidate = fmt.Sprintf("%s_%d", base, suffix)
		}
		used[strings.ToLower(candidate)] = true
		out[i] = candidate
	}
	return out
}

func writeSheetCSVTempFile(srcPath string, rows [][]string) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(srcPath), "weknora-xlsx-sheet-*.csv")
	if err != nil {
		tmp, err = os.CreateTemp("", "weknora-xlsx-sheet-*.csv")
		if err != nil {
			return "", err
		}
	}
	tmpPath := tmp.Name()

	w := csv.NewWriter(tmp)
	for _, row := range rows {
		if err := w.Write(row); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}
