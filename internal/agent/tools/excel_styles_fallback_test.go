package tools

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

func TestIsExcelStylesError(t *testing.T) {
	require.True(t, isExcelStylesError(errors.New("Invalid Input Error: Invalid xf entry in styles.xml")))
	require.True(t, isExcelStylesError(errors.New("failed reading xl/styles.xml")))
	require.True(t, isExcelStylesError(errors.New("IO Error: XML parse error at line 1, column 97: unclosed token")))
	require.False(t, isExcelStylesError(errors.New("file not found")))
	require.False(t, isExcelStylesError(nil))
}

func TestSanitizeExcelStylesCopyHandlesCorruptStylesXML(t *testing.T) {
	dir := t.TempDir()
	origPath := filepath.Join(dir, "orig.xlsx")
	corruptPath := filepath.Join(dir, "corrupt.xlsx")

	f := excelize.NewFile()
	require.NoError(t, f.SetSheetName("Sheet1", "Quotes"))
	require.NoError(t, f.SetSheetRow("Quotes", "A1", &[]interface{}{"Product", "Price"}))
	require.NoError(t, f.SetSheetRow("Quotes", "A2", &[]interface{}{"Media Studio", "10000"}))
	_, err := f.NewSheet("Notes")
	require.NoError(t, err)
	require.NoError(t, f.SetSheetRow("Notes", "A1", &[]interface{}{"Item", "Detail"}))
	require.NoError(t, f.SetSheetRow("Notes", "A2", &[]interface{}{"Version", "20261201"}))
	require.NoError(t, f.SaveAs(origPath))
	require.NoError(t, f.Close())

	replaceZIPPart(t, origPath, corruptPath, "xl/styles.xml",
		[]byte(`<styleSheet><cellXfs><xf numFmtId="bad" broken=`))

	cleanPath, err := sanitizeExcelStylesCopy(context.Background(), corruptPath, []string{"Quotes", "Notes"})
	require.NoError(t, err)
	defer func() { _ = os.Remove(cleanPath) }()

	reopened, err := excelize.OpenFile(cleanPath)
	require.NoError(t, err)
	defer func() { _ = reopened.Close() }()

	require.Equal(t, []string{"Quotes", "Notes"}, reopened.GetSheetList())
	rows, err := reopened.GetRows("Quotes")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"Product", "Price"}, {"Media Studio", "10000"}}, rows)
	noteRows, err := reopened.GetRows("Notes")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"Item", "Detail"}, {"Version", "20261201"}}, noteRows)
}

func TestExcelStylesFallbackStripsBrokenStylesAndFallsBackToCSV(t *testing.T) {
	t.Run("ooxml decoder and csv materialization preserve all cell types and ranges", func(t *testing.T) {
		ctx := context.Background()
		for _, ext := range []string{".xlsx", ".xlsm"} {
			t.Run(ext, func(t *testing.T) {
				workbookPath := buildSyntheticBrokenStylesWorkbook(t, ext, true)

				// 1. openExcelizeStrippingStyles strips xl/styles.xml unconditionally.
				book, err := openExcelizeStrippingStyles(workbookPath)
				require.NoError(t, err)
				require.Equal(t, []string{"Sales", "HeadersOnly", "Typed"}, book.GetSheetList())
				require.NoError(t, book.Close())

				// 2. Dedicated OOXML value decoder decodes shared strings, inlineStr,
				// str, boolean, error, numeric, and cached formula values directly.
				decoded, err := readOOXMLWorkbookSheets(ctx, workbookPath, []string{"Sales", "HeadersOnly", "Typed"})
				require.NoError(t, err)
				require.Equal(t, [][]string{
					{"2026 Synthetic Revenue Report"},
					{"Region", "Units", "Total", "Region"},
					{"North", "10", "100", "N1"},
					{"South", "20"},
				}, decoded["Sales"])
				require.Equal(t, [][]string{{"Note", "Owner"}}, decoded["HeadersOnly"])
				require.Equal(t, [][]string{
					{"", "Flag", "Err", "Inline", "StrFormula"},
					{"1", "TRUE", "#N/A", "InlineVal", "AB"},
				}, decoded["Typed"])

				// 3. sanitizeExcelToCSVs honors sheetRanges, header-only sheet,
				// ragged rows, and duplicate/blank headers.
				ranges, err := detectExcelSheetRanges(ctx, workbookPath, []string{"Sales", "HeadersOnly", "Typed"})
				require.NoError(t, err)
				require.Equal(t, "A2:D", ranges["Sales"])

				sheetCSVs, cleanup, err := sanitizeExcelToCSVs(ctx, workbookPath, []string{"Sales", "HeadersOnly", "Typed"}, ranges)
				require.NoError(t, err)
				defer cleanup()
				require.Len(t, sheetCSVs, 3)

				salesRows := readCSVFileRows(t, sheetCSVs[0].csvPath)
				require.Equal(t, [][]string{
					{"Region", "Units", "Total", "Region_1"},
					{"North", "10", "100", "N1"},
					{"South", "20", "", ""},
				}, salesRows)

				headerOnlyRows := readCSVFileRows(t, sheetCSVs[1].csvPath)
				require.Equal(t, [][]string{{"Note", "Owner"}}, headerOnlyRows)

				typedRows := readCSVFileRows(t, sheetCSVs[2].csvPath)
				require.Equal(t, [][]string{
					{"C0", "Flag", "Err", "Inline", "StrFormula"},
					{"1", "TRUE", "#N/A", "InlineVal", "AB"},
				}, typedRows)

				// 4. SQL builder uses read_csv_auto(..., header=true, all_varchar=true)
				// with __sheet_name and UNION ALL BY NAME parity.
				csvSQL := buildExcelCSVCreateTableSQL("tbl_csv", sheetCSVs)
				require.Contains(t, csvSQL, "read_csv_auto('")
				require.Contains(t, csvSQL, "header=true, all_varchar=true")
				require.Contains(t, csvSQL, "'Sales' AS "+excelSheetNameColumn)
				require.Contains(t, csvSQL, "'HeadersOnly' AS "+excelSheetNameColumn)
				require.Contains(t, csvSQL, "'Typed' AS "+excelSheetNameColumn)
				require.Equal(t, 2, strings.Count(csvSQL, "UNION ALL BY NAME"))
			})
		}
	})

	t.Run("end to end LoadFromExcel with DuckDB on xlsx and xlsm", func(t *testing.T) {
		db := newTestDuckDB(t)
		ctx := context.Background()
		for _, ext := range []string{".xlsx", ".xlsm"} {
			for _, corruptStyles := range []bool{false, true} {
				name := ext
				if corruptStyles {
					name += "_malformed_xml"
				} else {
					name += "_invalid_xf"
				}
				t.Run(name, func(t *testing.T) {
					workbookPath := buildSyntheticBrokenStylesWorkbook(t, ext, corruptStyles)
					tool := &DataAnalysisTool{BaseTool: dataAnalysisTool, db: db, sessionID: "styles-fallback-" + name}
					t.Cleanup(func() { tool.Cleanup(ctx) })

					tableName := "t_styles_" + strings.ReplaceAll(strings.TrimPrefix(name, "."), "-", "_")
					schema, err := tool.LoadFromExcel(ctx, workbookPath, tableName)
					require.NoError(t, err)
					require.EqualValues(t, 3, schema.RowCount)

					colNames := schemaColumnNames(schema)
					for _, want := range []string{"Region", "Units", "Total", "Note", "Owner", "Flag", "Err", "Inline", "StrFormula", excelSheetNameColumn} {
						require.Contains(t, colNames, want)
					}

					rows, err := tool.executeSingleQuery(ctx,
						`SELECT "Region", "Units", "Total", "__sheet_name" FROM dataset WHERE "__sheet_name" = 'Sales' ORDER BY "Region"`,
						tableName)
					require.NoError(t, err)
					require.Equal(t, []map[string]string{
						{"Region": "North", "Units": "10", "Total": "100", "__sheet_name": "Sales"},
						{"Region": "South", "Units": "20", "Total": "<nil>", "__sheet_name": "Sales"},
					}, rows)

					csvTable := tableName + "_csv"
					tool.recordCreatedTable(csvTable)
					ranges, err := detectExcelSheetRanges(ctx, workbookPath, []string{"Sales", "HeadersOnly", "Typed"})
					require.NoError(t, err)
					require.NoError(t, tool.loadExcelViaCSVs(ctx, csvTable, workbookPath, []string{"Sales", "HeadersOnly", "Typed"}, ranges))
					csvSchema, err := tool.LoadFromTable(ctx, csvTable)
					require.NoError(t, err)
					require.EqualValues(t, 3, csvSchema.RowCount)
					csvColNames := schemaColumnNames(csvSchema)
					for _, want := range []string{"Region", "Region_1", "C0", "Note", "Owner", "Flag", "Err", "Inline", "StrFormula", excelSheetNameColumn} {
						require.Contains(t, csvColNames, want)
					}
					csvTypedRows, err := tool.executeSingleQuery(ctx,
						`SELECT "C0", "Flag", "Err", "Inline", "StrFormula" FROM dataset WHERE "__sheet_name" = 'Typed'`,
						csvTable)
					require.NoError(t, err)
					require.Equal(t, []map[string]string{
						{"C0": "1", "Flag": "TRUE", "Err": "#N/A", "Inline": "InlineVal", "StrFormula": "AB"},
					}, csvTypedRows)
				})
			}
		}
	})
}

func buildSyntheticBrokenStylesWorkbook(t *testing.T, ext string, corruptStyles bool) string {
	t.Helper()
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.xlsx")
	outPath := filepath.Join(dir, "synthetic_broken"+ext)

	f := excelize.NewFile()
	require.NoError(t, f.SetSheetName("Sheet1", "Sales"))
	require.NoError(t, f.SetCellValue("Sales", "A1", "2026 Synthetic Revenue Report"))
	require.NoError(t, f.MergeCell("Sales", "A1", "D1"))
	require.NoError(t, f.SetSheetRow("Sales", "A2", &[]interface{}{"Region", "Units", "Total", "Region"}))
	require.NoError(t, f.SetSheetRow("Sales", "A3", &[]interface{}{"North", 10, 100, "N1"}))
	require.NoError(t, f.SetSheetRow("Sales", "A4", &[]interface{}{"South", 20}))

	_, err := f.NewSheet("HeadersOnly")
	require.NoError(t, err)
	require.NoError(t, f.SetSheetRow("HeadersOnly", "A1", &[]interface{}{"Note", "Owner"}))

	_, err = f.NewSheet("Typed")
	require.NoError(t, err)
	require.NoError(t, f.SetSheetRow("Typed", "A1", &[]interface{}{"", "Flag", "Err", "Inline", "StrFormula"}))
	require.NoError(t, f.SetSheetRow("Typed", "A2", &[]interface{}{1, true, "#N/A", "InlineVal", "AB"}))

	require.NoError(t, f.SaveAs(basePath))
	require.NoError(t, f.Close())

	// Inject shared strings (t="s"), cached formula (<f>+<v>), boolean (t="b"),
	// error (t="e"), inlineStr, and string formula (t="str"), plus broken styles.xml.
	sharedXML := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="2" uniqueCount="2">` +
		`<si><t>North</t></si><si><t>South</t></si></sst>`
	salesXML := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<mergeCells count="1"><mergeCell ref="A1:D1"/></mergeCells>` +
		`<sheetData>` +
		`<row r="1"><c r="A1" t="inlineStr"><is><t>2026 Synthetic Revenue Report</t></is></c></row>` +
		`<row r="2"><c r="A2" t="inlineStr"><is><t>Region</t></is></c><c r="B2" t="inlineStr"><is><t>Units</t></is></c><c r="C2" t="inlineStr"><is><t>Total</t></is></c><c r="D2" t="inlineStr"><is><t>Region</t></is></c></row>` +
		`<row r="3"><c r="A3" t="s"><v>0</v></c><c r="B3"><v>10</v></c><c r="C3"><f>B3*10</f><v>100</v></c><c r="D3" t="inlineStr"><is><t>N1</t></is></c></row>` +
		`<row r="4"><c r="A4" t="s"><v>1</v></c><c r="B4"><v>20</v></c></row>` +
		`</sheetData></worksheet>`
	headersOnlyXML := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<sheetData>` +
		`<row r="1"><c r="A1" t="inlineStr"><is><t>Note</t></is></c><c r="B1" t="inlineStr"><is><t>Owner</t></is></c></row>` +
		`</sheetData></worksheet>`
	typedXML := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<sheetData>` +
		`<row r="1"><c r="B1" t="inlineStr"><is><t>Flag</t></is></c><c r="C1" t="inlineStr"><is><t>Err</t></is></c><c r="D1" t="inlineStr"><is><t>Inline</t></is></c><c r="E1" t="inlineStr"><is><t>StrFormula</t></is></c></row>` +
		`<row r="2"><c r="A2"><v>1</v></c><c r="B2" t="b"><v>1</v></c><c r="C2" t="e"><v>#N/A</v></c><c r="D2" t="inlineStr"><is><t>InlineVal</t></is></c><c r="E2" t="str"><f>"A"&amp;"B"</f><v>AB</v></c></row>` +
		`</sheetData></worksheet>`

	badStyles := []byte(`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><cellXfs count="1"><xf numFmtId="bad" broken=`)
	if !corruptStyles {
		// Well-formed XML with an invalid xf index that trips DuckDB's strict styles.xml parser.
		badStyles = []byte(`<?xml version="1.0" encoding="UTF-8"?><styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><cellXfs count="1"><xf numFmtId="999999" fontId="999"/></cellXfs></styleSheet>`)
	}

	zr, err := zip.OpenReader(basePath)
	require.NoError(t, err)
	out, err := os.Create(outPath)
	require.NoError(t, err)
	zw := zip.NewWriter(out)
	hasShared := false
	for _, entry := range zr.File {
		hdr := entry.FileHeader
		w, createErr := zw.CreateHeader(&hdr)
		require.NoError(t, createErr)
		switch strings.ToLower(entry.Name) {
		case "xl/styles.xml":
			_, writeErr := w.Write(badStyles)
			require.NoError(t, writeErr)
			continue
		case "xl/sharedstrings.xml":
			hasShared = true
			_, writeErr := w.Write([]byte(sharedXML))
			require.NoError(t, writeErr)
			continue
		case "xl/worksheets/sheet1.xml":
			_, writeErr := w.Write([]byte(salesXML))
			require.NoError(t, writeErr)
			continue
		case "xl/worksheets/sheet2.xml":
			_, writeErr := w.Write([]byte(headersOnlyXML))
			require.NoError(t, writeErr)
			continue
		case "xl/worksheets/sheet3.xml":
			_, writeErr := w.Write([]byte(typedXML))
			require.NoError(t, writeErr)
			continue
		}
		rc, openErr := entry.Open()
		require.NoError(t, openErr)
		_, copyErr := io.Copy(w, rc)
		require.NoError(t, copyErr)
		require.NoError(t, rc.Close())
	}
	if !hasShared {
		w, createErr := zw.Create("xl/sharedStrings.xml")
		require.NoError(t, createErr)
		_, writeErr := w.Write([]byte(sharedXML))
		require.NoError(t, writeErr)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, out.Close())
	require.NoError(t, zr.Close())
	return outPath
}

func replaceZIPPart(t *testing.T, srcPath, dstPath, partName string, content []byte) {
	t.Helper()
	zr, err := zip.OpenReader(srcPath)
	require.NoError(t, err)
	out, err := os.Create(dstPath)
	require.NoError(t, err)
	zw := zip.NewWriter(out)
	for _, entry := range zr.File {
		hdr := entry.FileHeader
		w, createErr := zw.CreateHeader(&hdr)
		require.NoError(t, createErr)
		if strings.EqualFold(entry.Name, partName) {
			_, writeErr := w.Write(content)
			require.NoError(t, writeErr)
			continue
		}
		rc, openErr := entry.Open()
		require.NoError(t, openErr)
		_, copyErr := io.Copy(w, rc)
		require.NoError(t, copyErr)
		require.NoError(t, rc.Close())
	}
	require.NoError(t, zw.Close())
	require.NoError(t, out.Close())
	require.NoError(t, zr.Close())
}

func readCSVFileRows(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	rows, err := csv.NewReader(f).ReadAll()
	require.NoError(t, err)
	return rows
}
