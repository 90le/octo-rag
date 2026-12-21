import io
import os
import unittest
from unittest.mock import patch

from openpyxl import Workbook

from docreader.parser.excel_parser import ExcelParser
from docreader.parser.markitdown_parser import _prepare_xlsx


def workbook(*coordinates, merge=None):
    book = Workbook()
    for index, coordinate in enumerate(coordinates):
        sheet = book.create_sheet() if index else book.active
        sheet[coordinate] = "text"
        if merge:
            sheet.merge_cells(merge)
    data = io.BytesIO()
    book.save(data)
    return data.getvalue()


class ExcelLimitTests(unittest.TestCase):
    def test_limits_apply_before_merge_and_dataframe(self):
        for key, limit, data in [
            ("ROWS", 10, workbook("A11")),
            ("COLUMNS", 3, workbook("D1")),
            ("CELLS", 8, workbook("C3")),
            ("CELLS", 7, workbook("B2", "B2")),
            ("CELLS", 8, workbook("A1", merge="A1:C3")),
        ]:
            with (
                self.subTest(key=key, limit=limit),
                patch.dict(os.environ, {"DOCREADER_EXCEL_MAX_" + key: str(limit)}),
                patch("docreader.parser.excel_parser.fill_merged_cells_xlsx") as expand,
                patch("docreader.parser.excel_parser.pd.ExcelFile") as parse,
            ):
                with self.assertRaisesRegex(ValueError, "limit"):
                    ExcelParser().parse_into_text(data)
                with self.assertRaisesRegex(ValueError, "limit"):
                    _prepare_xlsx(data)
                expand.assert_not_called()
                parse.assert_not_called()

    def test_exact_rectangle_and_text_budget(self):
        data = workbook("B2", "B2")
        with patch.dict(os.environ, {"DOCREADER_EXCEL_MAX_CELLS": "8"}):
            self.assertEqual(ExcelParser().parse_into_text(data).content, "B: text\n" * 2)
        with patch.dict(os.environ, {"DOCREADER_EXCEL_MAX_CHARACTERS": "15"}):
            with self.assertRaisesRegex(ValueError, "character limit"):
                ExcelParser().parse_into_text(data)

    def test_merged_text_is_bounded_before_serialization(self):
        for limit, data in (
            (15, workbook("A1", merge="A1:B2")),
            (31, workbook("A1", "A1", merge="A1:B2")),
        ):
            with (
                self.subTest(limit=limit),
                patch.dict(os.environ, {"DOCREADER_EXCEL_MAX_CHARACTERS": str(limit)}),
                patch.object(Workbook, "save") as save,
                patch("docreader.parser.excel_parser.pd.ExcelFile") as parse,
                self.assertRaisesRegex(ValueError, "merged text exceeds character limit"),
            ):
                ExcelParser().parse_into_text(data)
            save.assert_not_called()
            parse.assert_not_called()
