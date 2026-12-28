import io
import os
import unittest
from dataclasses import replace
from unittest.mock import patch

from PIL import Image

import docreader.parser.pdf_parser as pdf_parser
from docreader.main import DocReaderServicer
from docreader.proto.docreader_pb2 import ReadConfig, ReadRequest


def _scanned_pdf(page_count=2):
    buffer = io.BytesIO()
    pages = [Image.new("RGB", (64, 64), color) for color in ("white", "black")]
    sequence = (pages * ((page_count // len(pages)) + 1))[:page_count]
    sequence[0].save(
        buffer,
        format="PDF",
        save_all=True,
        append_images=sequence[1:],
    )
    return buffer.getvalue()


class ReadKingsoftTest(unittest.TestCase):
    def test_unary_and_streaming_office_exports_match_without_a_converter(self):
        from docx import Document
        from openpyxl import Workbook
        from pptx import Presentation

        word = Document()
        word.add_paragraph("WPS report")
        sheet = Workbook()
        sheet.active.append(["Item", "Count"])
        sheet.active.append(["Budget", 12])
        slides = Presentation()
        slides.slides.add_slide(slides.slide_layouts[0]).shapes.title.text = "Q1 plan"
        service = DocReaderServicer()
        self.addCleanup(service.close)
        for ext, source, expected in (
            ("WPS", word, "WPS report"),
            ("ET", sheet, "Item: Budget"),
            ("DPS", slides, "Q1 plan"),
        ):
            with self.subTest(extension=ext):
                data = io.BytesIO()
                source.save(data)
                request = ReadRequest(file_name="年度报告." + ext, file_content=data.getvalue())
                request.config.parser_engine_overrides["xlsx_first_row_as_header"] = "true"
                with patch("docreader.parser.office_process.SandboxExecutor.execute_in_sandbox") as converter:
                    result = service.Read(request, None)
                    parts = list(service.ReadStream(request, None))
                    converter.assert_not_called()
                self.assertFalse(result.error, result.error)
                self.assertIn(expected, result.markdown_content)
                self.assertFalse(parts[0].meta.error, parts[0].meta.error)
                self.assertEqual(parts[0].meta.markdown_content, result.markdown_content)
                self.assertEqual(parts[0].meta.source_blocks, result.source_blocks)
                if ext == "ET":
                    self.assertTrue(result.source_blocks)


class ReadStreamPDFTest(unittest.TestCase):
    def test_metadata_precedes_lazy_scanned_page_rendering(self):
        config = ReadConfig()
        config.parser_engine_overrides["pdf_force_scanned"] = "true"
        request = ReadRequest(
            file_content=_scanned_pdf(2),
            file_name="scan.pdf",
            file_type="pdf",
            config=config,
        )
        # Instrument the in-process renderer. Spawned children do not inherit mocks.
        with patch("docreader.main.CONFIG", replace(pdf_parser.CONFIG, pdf_process_workers=1)):
            service = DocReaderServicer()
        self.addCleanup(service.close)
        real_render = pdf_parser._render_page_to_jpeg
        stream = None

        try:
            with patch.object(
                pdf_parser,
                "CONFIG",
                replace(pdf_parser.CONFIG, pdf_render_parallelism=1),
            ):
                with patch.object(
                    pdf_parser,
                    "_render_page_to_jpeg",
                    wraps=real_render,
                ) as render:
                    stream = service.ReadStream(request, None)
                    meta = next(stream).meta
                    self.assertEqual(meta.image_count, 2)
                    self.assertEqual(render.call_count, 0)

                    first = next(stream).image
                    self.assertEqual(first.filename, "scan_page_1.jpg")
                    self.assertTrue(first.image_data.startswith(b"\xff\xd8"))
                    self.assertEqual(render.call_count, 1)

                    second = next(stream).image
                    self.assertEqual(second.filename, "scan_page_2.jpg")
                    self.assertTrue(second.image_data.startswith(b"\xff\xd8"))
                    self.assertEqual(render.call_count, 2)

                    with self.assertRaises(StopIteration):
                        next(stream)
        finally:
            if stream is not None:
                stream.close()

    def test_cancelling_after_metadata_removes_temporary_pdf(self):
        config = ReadConfig()
        config.parser_engine_overrides["pdf_force_scanned"] = "true"
        request = ReadRequest(
            file_content=_scanned_pdf(2),
            file_name="scan.pdf",
            file_type="pdf",
            config=config,
        )
        service = DocReaderServicer()
        self.addCleanup(service.close)
        real_write = pdf_parser._write_pdf_temp_file
        temp_paths = []
        stream = None

        def record_temp_path(content):
            path = real_write(content)
            temp_paths.append(path)
            return path

        try:
            with patch.object(
                pdf_parser,
                "CONFIG",
                replace(pdf_parser.CONFIG, pdf_render_parallelism=1),
            ):
                with patch.object(
                    pdf_parser,
                    "_write_pdf_temp_file",
                    side_effect=record_temp_path,
                ):
                    stream = service.ReadStream(request, None)
                    self.assertEqual(next(stream).meta.image_count, 2)
                    self.assertEqual(len(temp_paths), 1)
                    self.assertTrue(os.path.exists(temp_paths[0]))
                    stream.close()
                    self.assertFalse(os.path.exists(temp_paths[0]))
        finally:
            if stream is not None:
                stream.close()


if __name__ == "__main__":
    unittest.main()
