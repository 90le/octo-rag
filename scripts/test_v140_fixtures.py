"""Generate, reopen and verify the T0443 corpus without a live KB or IM."""
import hashlib
import json
import tempfile
import unittest
from pathlib import Path

import pymupdf
from docx import Document
from openpyxl import load_workbook
from PIL import Image
from pptx import Presentation

if __package__:
    from . import v140_fixtures as corpus
else:
    import v140_fixtures as corpus


class FixtureTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        scratch = corpus.ROOT / ".scratch"
        scratch.mkdir(exist_ok=True)
        temp = tempfile.TemporaryDirectory(dir=scratch)
        cls.addClassCleanup(temp.cleanup)
        cls.root = Path(temp.name) / "samples"
        cls.sha = corpus.generate(cls.root)
        cls.oracle = json.loads((cls.root / "oracle.json").read_bytes())
        cls.public = cls.root / "open"

    def test_frozen_manifest(self):
        raw = (self.root / "manifest.json").read_bytes()
        self.assertNotIn(b"\r", raw)
        self.assertTrue(raw.startswith(b"[\n"))
        self.assertEqual(hashlib.sha256(raw).hexdigest(), self.sha)
        self.assertEqual(self.sha, "4c7f754468cf77104850d1d410deca28eefb0dfd8fc9b0ea2daed577f0a4415d")
        ledger = corpus.ROOT / "docs/roadmap/octo-rag/progress.json"
        frozen = json.loads(ledger.read_bytes())["v140"]["sample_sha256"]
        if frozen is not None:
            self.assertEqual(self.sha, frozen)
        rows = json.loads(raw)
        paths = sorted(p.relative_to(self.root).as_posix() for p in self.root.rglob("*")
                       if p.is_file() and p.name != "manifest.json")
        self.assertEqual([row["path"] for row in rows], paths)
        for row in rows:
            path = self.root / row["path"]
            self.assertEqual(row["bytes"], path.stat().st_size)
            self.assertEqual(row["sha256"], corpus.digest(path))
        self.assertEqual(set(self.oracle), {"version"} | {f"U{i:02d}" for i in range(1, 11)})
        with self.assertRaises(FileExistsError):
            corpus.generate(self.root)
        with tempfile.TemporaryDirectory(dir=self.root.parent) as altered:
            item = Path(altered) / "one"
            item.write_bytes(b"first")
            before = corpus.manifest(item.parent)
            item.write_bytes(b"other")
            self.assertNotEqual(before, corpus.manifest(item.parent))

    def test_source_boundaries(self):
        for limit in (15, 20):
            for delta in (-1, 0, 1):
                file = self.root / f"boundary-{limit}-{delta:+d}.pdf"
                self.assertEqual(file.stat().st_size, limit * corpus.MIB + delta)
                with pymupdf.open(file) as doc:
                    self.assertIn("Boundary probe", doc[0].get_text())
                    self.assertFalse(doc.is_repaired)
        for directory, reach in (("open", 42), ("draft", 999), ("revoked", 888), ("restricted", 777)):
            file = self.root / directory / "manual.pdf"
            self.assertEqual(file.stat().st_size, 5 * corpus.MIB)
            with pymupdf.open(file) as doc:
                self.assertIn(f"reach {reach}%", doc[0].get_text())
                self.assertFalse(doc.is_repaired)

    def test_large_document(self):
        path = self.public / "report.pdf"
        self.assertGreater(path.stat().st_size, 100 * corpus.MIB)
        with pymupdf.open(path) as doc:
            self.assertFalse(doc.is_repaired)
            self.assertEqual(len(doc), 200)
            for n in range(15, 31):
                page = doc[n-1]
                value = self.oracle["U03"][str(n)]
                self.assertEqual(value, 3100 + n)
                self.assertIn(f"Page {n}: AutoLab conversions = {value}", page.get_text())
                self.assertTrue(page.get_images())
                self.assertEqual(page.get_pixmap().width, 612)

    def test_office(self):
        path = self.public / "auto.pptx"
        self.assertEqual(path.stat().st_size, 120 * corpus.MIB)
        deck = Presentation(path)
        self.assertEqual(len(deck.slides), 20)
        for i, slide in enumerate(deck.slides, 1):
            self.assertIn(f"第 {i} 页 · 转化量 {3100+i}", slide.shapes.title.text)
            self.assertEqual(slide.shapes[1].image.size, (2048, 1022))
        doc = Document(self.public / "study.docx")
        self.assertIn("汽车客户研究", doc.paragraphs[0].text)
        self.assertEqual(len(doc.inline_shapes), 1)
        book = load_workbook(self.root / "private/update.xlsx")
        self.assertEqual(list(book.active.values)[1], (3108, 100, "=A2+B2"))
        book.close()
        self.assertIn(b"8,3108", (self.public / "data.csv").read_bytes())

    def test_source_images_and_batch(self):
        hashes = set()
        for path in (self.root / "assets").glob("*.bmp"):
            with Image.open(path) as image:
                self.assertEqual(image.getpixel((0, 179)), (20, 50 + int(path.stem), 170))
                hashes.add(hashlib.sha256(image.tobytes()).digest())
        self.assertEqual(len(hashes), 100)
        batch = list((self.root / "batch").rglob("case.md"))
        self.assertEqual(len(batch), 20)
        self.assertEqual(len({corpus.digest(p) for p in batch}), 19)


if __name__ == "__main__":
    unittest.main()
