"""Bound the dense rectangle pandas and merged-cell expansion can allocate."""

import os
import zipfile
from io import BytesIO

from lxml import etree
from openpyxl.utils.cell import coordinate_to_tuple, range_boundaries


def _limit(name: str, default: int) -> int:
    value = int(os.getenv("DOCREADER_EXCEL_MAX_" + name, str(default)))
    if value < 1:
        raise ValueError("Excel limits must be positive")
    return value


class ExcelLimits:
    def __init__(self):
        self.rows = _limit("ROWS", 100_000)
        self.columns = _limit("COLUMNS", 2_048)
        self.cells = _limit("CELLS", 1_000_000)
        self.characters = _limit("CHARACTERS", 32 << 20)
        self.used = 0

    def check(self, rows, columns):
        if rows > self.rows or columns > self.columns or self.used + rows * columns > self.cells:
            raise ValueError("Excel worksheet exceeds row, column or cell limit")

    def check_xlsx(self, data: bytes):
        # The declared dimension may be missing or stale. Inspect actual cells
        # and merge extents before openpyxl materializes the entire workbook.
        with zipfile.ZipFile(BytesIO(data)) as archive:
            for part in archive.infolist():
                path = part.filename.replace("\\", "/").lower()
                if not path.startswith("xl/worksheets/") or not path.endswith(".xml"):
                    continue
                with archive.open(part) as stream:
                    self._check_sheet(stream)

    def _check_sheet(self, stream):
        rows = columns = last_row = last_col = merged = 0
        for _, elem in etree.iterparse(stream, resolve_entities=False, no_network=True):
            tag = etree.QName(elem).localname
            if tag == "c":
                ref = elem.get("r")
                if ref:
                    row, last_col = coordinate_to_tuple(ref)
                    rows = max(rows, row)
                else:
                    last_col += 1
                columns = max(columns, last_col)
            elif tag == "row":
                last_row = int(elem.get("r") or last_row + 1)
                rows = max(rows, last_row)
                columns = max(columns, last_col)
                last_col = 0
            elif tag == "mergeCell":
                left, top, right, bottom = range_boundaries(elem.get("ref"))
                rows = max(rows, bottom)
                columns = max(columns, right)
                merged += (right - left + 1) * (bottom - top + 1)
                if merged > self.cells:
                    raise ValueError("Excel merged cells exceed limit")
            self.check(rows, columns)
            elem.clear()
            parent = elem.getparent()
            while elem.getprevious() is not None:
                del parent[0]
        self.used += rows * columns

    def check_legacy_sheet(self, excel_file, name):
        if excel_file.engine == "xlrd":
            sheet = excel_file.book.sheet_by_name(name)
            self.check(sheet.nrows, sheet.ncols)
        elif excel_file.engine == "odf":
            # ODS may encode arbitrarily many repetitions in a single row.
            from odf.table import Table, TableCell, TableRow, CoveredTableCell

            table = next(t for t in excel_file.book.getElementsByType(Table)
                         if t.getAttribute("name") == name)
            rows = columns = 0
            cells = {TableCell().qname, CoveredTableCell().qname}
            for row in table.getElementsByType(TableRow):
                rows += max(1, int(row.getAttribute("numberrowsrepeated") or 1))
                columns = max(columns, sum(
                    max(1, int(c.getAttribute("numbercolumnsrepeated") or 1))
                    for c in row.childNodes if getattr(c, "qname", None) in cells
                ))
                self.check(rows, columns)
