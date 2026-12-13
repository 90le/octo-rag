"""Small, offline DocReader contract samples for knowledge quality (T0513)."""
import io
import json
import unittest
from concurrent.futures import ThreadPoolExecutor
from unittest.mock import patch

import grpc
from docx import Document
from openpyxl import Workbook
from PIL import Image
from pptx import Presentation

from docreader.main import DocReaderServicer
from docreader.parser.web_parser import StdWebParser, _ScrapeResult
from docreader.proto import docreader_pb2 as pb, docreader_pb2_grpc as rpc
from docreader.tests.test_source_locator_pdf import pdf_fixture


def saved(document, *args):
    output = io.BytesIO()
    document.save(output, *args)
    return output.getvalue()


class KnowledgeQualityTest(unittest.TestCase):
    def setUp(self):
        pool = ThreadPoolExecutor(max_workers=1)
        self.addCleanup(pool.shutdown)
        service = DocReaderServicer()
        self.addCleanup(service.close)
        server = grpc.server(pool)
        rpc.add_DocReaderServicer_to_server(service, server)
        port = server.add_insecure_port("127.0.0.1:0")
        server.start()
        self.addCleanup(lambda: server.stop(0).wait())
        channel = grpc.insecure_channel(f"127.0.0.1:{port}", options=[("grpc.enable_http_proxy", 0)])
        self.addCleanup(channel.close)
        self.stub = rpc.DocReaderStub(channel)

    def recover(self, extension, bad, good):
        """The client retries with corrected bytes under the original name."""
        request = pb.ReadRequest(file_name="product." + extension, file_content=bad)
        request.config.parser_engine = "builtin"
        request.config.parser_engine_overrides["pdf_force_scanned"] = "false"
        failed = self.stub.Read(request, timeout=15)
        self.assertTrue(failed.error)
        self.assertFalse(failed.markdown_content or failed.source_blocks or failed.image_refs)
        broken = list(self.stub.ReadStream(request, timeout=15))
        self.assertEqual(len(broken), 1)
        self.assertTrue(broken[0].meta.error)
        self.assertFalse(broken[0].meta.markdown_content or broken[0].meta.source_blocks)
        request.file_content = good
        result = self.stub.Read(request, timeout=15)
        frames = list(self.stub.ReadStream(request, timeout=15))
        self.assertFalse(result.error, result.error)
        self.assertTrue(result.markdown_content)
        head = frames[0].meta
        self.assertFalse(head.error, head.error)
        self.assertEqual(head.markdown_content, result.markdown_content)
        self.assertEqual(head.source_blocks, result.source_blocks)
        self.assertEqual(list(result.image_refs), [part.image for part in frames[1:]])
        return result

    def locator(self, result, key):
        at = result.markdown_content.index(key)
        hits = [b for b in result.source_blocks if b.start <= at < b.end]
        self.assertEqual(len(hits), 1)
        block = hits[0]
        self.assertIn(key, result.markdown_content[block.start:block.end])
        return json.loads(block.locator_json)

    def test_pdf_second_page_evidence(self):
        pdf = pdf_fixture([
            {"lines": [("Archived support guide, last year.", 60, 700)]},
            {"lines": [("New product guide for the current year.", 60, 700),
                       ("The revised quota is 72 units per day.", 60, 420)]},
        ])
        with patch("docreader.parser.pdf_parser.SOURCE_BOXES", True):
            result = self.recover("pdf", b"%PDF-1.4\ntruncated", pdf)
        loc = self.locator(result, "72 units")
        self.assertEqual(loc["page"], 2)
        self.assertEqual(loc["mapping"], "exact")
        self.assertGreater(loc["bbox"][1], 0.4)

    def test_word_table_between_paragraphs(self):
        word = Document()
        word.add_paragraph("资料生效")
        cells = word.add_table(rows=2, cols=2)
        for row, pair in zip(cells.rows, (("编号", "产品"), ("0012", "产品甲"))):
            for cell, text in zip(row.cells, pair):
                cell.text = text
        word.add_paragraph("负责人确认")
        data = saved(word)
        text = self.recover("docx", data[:40], data).markdown_content
        self.assertLess(text.index("资料生效"), text.index("0012"))
        self.assertLess(text.index("产品甲"), text.index("负责人确认"))
        self.assertIn("| 0012 | 产品甲 |", text)

    def test_sheet_row_and_literal(self):
        sheet = Workbook()
        sheet.active.title = "产品表"
        sheet.active.append(["编号", "产品"])
        sheet.active.append(["0012", "产品甲"])
        data = saved(sheet)
        loc = self.locator(self.recover("xlsx", data[:40], data), "0012")
        self.assertEqual((loc["sheet"], loc["row_start"], loc["row_end"]), ("产品表", 2, 2))

    def test_slides_are_ordered(self):
        slides = Presentation()
        for title in ("产品甲", "产品乙"):
            slides.slides.add_slide(slides.slide_layouts[0]).shapes.title.text = title
        data = saved(slides)
        text = self.recover("pptx", data[:40], data).markdown_content
        self.assertLess(text.index("产品甲"), text.index("产品乙"))

    def test_image_bytes_match_markdown_reference(self):
        data = saved(Image.new("RGB", (4, 4), "green"), "PNG")
        result = self.recover("png", b"", data)
        self.assertEqual(len(result.image_refs), 1)
        image = result.image_refs[0]
        self.assertEqual(image.image_data, data)
        self.assertEqual(image.mime_type, "image/png")
        self.assertIn(f"]({image.original_ref})", result.markdown_content)

    def test_html_table_and_link(self):
        data = ("<html><body><article><h1>产品说明</h1>"
                "<table><tr><th>产品</th><th>说明</th></tr>"
                '<tr><td>产品甲</td><td><a href="https://example.org/guide">手册</a></td></tr>'
                "</table></article></body></html>").encode()
        text = self.recover("html", b"", data).markdown_content
        self.assertIn("产品说明", text)
        self.assertIn("| 产品甲 | [手册](https://example.org/guide) |", text)

    def test_transient_web_error_then_same_url(self):
        article = "Confirmed revision: product manuals are updated weekly. " * 5
        responses = [
            _ScrapeResult("", "Do not index this error", "", http_status=503),
            _ScrapeResult(f"<article><p>{article}</p></article>", article, "Portal"),
        ]
        request = pb.ReadRequest(url="https://example.org/guide", title="Portal")
        with patch.object(StdWebParser, "scrape", side_effect=responses) as scrape:
            failed = self.stub.Read(request, timeout=15)
            self.assertIn("503", failed.error)
            self.assertFalse(failed.markdown_content or failed.image_refs or failed.source_blocks)
            retry = self.stub.Read(request, timeout=15)
            self.assertFalse(retry.error, retry.error)
            self.assertIn("Confirmed revision", retry.markdown_content)
            self.assertNotIn("Do not index", retry.markdown_content)
            self.assertEqual(scrape.await_count, 2)
