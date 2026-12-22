"""T0443 deterministic synthetic corpus. Run from the repository root.

Only import files named by the scenario under test. Never index the oracle,
the manifest, or the control files under the published identity.
"""
import hashlib
import json
import re
from io import BytesIO
from pathlib import Path
from zipfile import ZipFile, ZipInfo

from docx import Document
from openpyxl import Workbook
from PIL import Image, ImageDraw
from pptx import Presentation
from pptx.util import Inches

MIB = 1 << 20
VERSION = "T0443-1"
ROOT = Path(__file__).resolve().parents[1]


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def json_bytes(value):
    return (json.dumps(value, ensure_ascii=False, sort_keys=True, indent=2) + "\n").encode()


def manifest(root):
    return json_bytes([
        {"path": name, "bytes": (root / name).stat().st_size, "sha256": digest(root / name)}
        for name in sorted(p.relative_to(root).as_posix() for p in root.rglob("*")
                           if p.is_file() and p != root / "manifest.json")
    ])


def chart(index, size=(320, 180)):
    """Bar heights and colours identify the original without host fonts."""
    image = Image.new("RGB", size, "white")
    draw = ImageDraw.Draw(image)
    w, h = size
    for bar in range(10):
        x = w * bar // 10
        height = h * (20 + (index + 17 * bar) % 75) // 100
        draw.rectangle((x, h - height, x + w // 12, h - 1), (20, 50 + index, 170))
    return image


def pdf(path, facts, side, target=0):
    """Write searchable PDF pages with real, uncompressed RGB chart streams."""
    offsets = [0]
    with path.open("wb") as out:
        def obj(body, stream=None):
            offsets.append(out.tell())
            out.write(f"{len(offsets)-1} 0 obj\n<< {body}".encode())
            if stream is not None:
                out.write(f" /Length {len(stream)} >>\nstream\n".encode())
                out.write(stream)
                out.write(b"\nendstream")
            else:
                out.write(b" >>")
            out.write(b"\nendobj\n")

        out.write(b"%PDF-1.4\n")
        obj("/Type /Catalog /Pages 2 0 R")
        pages = " ".join(f"{4+3*i} 0 R" for i in range(len(facts)))
        obj(f"/Type /Pages /Kids [{pages}] /Count {len(facts)}")
        obj("/Type /Font /Subtype /Type1 /BaseFont /Helvetica")
        for i, fact in enumerate(facts):
            obj("/Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] "
                f"/Resources << /Font << /F 3 0 R >> /XObject << /Chart {6+3*i} 0 R >> >> "
                f"/Contents {5+3*i} 0 R")
            obj("", f"BT /F 14 Tf 48 730 Td ({fact}) Tj ET\nq 500 0 0 360 48 300 cm /Chart Do Q".encode())
            obj(f"/Type /XObject /Subtype /Image /Width {side} /Height {side} "
                "/ColorSpace /DeviceRGB /BitsPerComponent 8", chart(i, (side, side)).tobytes())
        count = len(offsets)
        table = f"xref\n0 {count}\n0000000000 65535 f \n"
        table += "".join(f"{offset:010} 00000 n \n" for offset in offsets[1:])
        table += f"trailer\n<< /Size {count} /Root 1 0 R >>\nstartxref\n"
        if target:
            # Fixed-width offset keeps exact byte boundary cases deterministic.
            out.write(b" " * (target - out.tell() - len(table) - len("0000000000\n%%EOF\n")))
        out.write(f"{table}{out.tell():010}\n%%EOF\n".encode())


def office(path, document, target=0):
    """Canonical ZIP metadata and stored members remove zlib/clock variability."""
    raw = BytesIO()
    document.save(raw)
    with ZipFile(raw) as source, ZipFile(path, "w") as dest:
        for name in sorted(source.namelist()):
            entry = ZipInfo(name)
            entry.create_system = 3
            data = source.read(name)
            if name == "docProps/core.xml":
                data = re.sub(rb"\d{4}-\d\d-\d\dT[\d:.]+Z", b"2020-01-01T00:00:00Z", data)
            if name == "ppt/presentation.xml" and target:
                # A small XML whitespace tail sets the exact PPTX boundary.
                data += b" " * (target - sum(76 + 2 * len(f.filename) + f.file_size
                                              for f in source.infolist()) - 22)
            dest.writestr(entry, data)


def generate(root):
    root.mkdir(parents=True, exist_ok=False)
    for folder in ("open", "assets", "draft", "revoked", "restricted", "private", "batch"):
        (root / folder).mkdir()
    public = root / "open"
    for folder, value in (("open", 42), ("draft", 999), ("revoked", 888), ("restricted", 777)):
        pdf(root / folder / "manual.pdf", [f"AutoLab manual v4 - reach {value}%"], 1320, 5 * MIB)
    pdf(public / "report.pdf", [f"Page {i}: AutoLab conversions = {3100+i}" for i in range(1, 201)], 430)
    for limit in (15, 20):
        for delta in (-1, 0, 1):
            pdf(root / f"boundary-{limit}-{delta:+d}.pdf", ["Boundary probe"], 2288 if limit == 15 else 2640,
                limit * MIB + delta)

    for i in range(1, 101):
        chart(i).save(root / "assets" / f"{i:03d}.bmp")

    deck = Presentation()
    for page in range(1, 21):
        slide = deck.slides.add_slide(deck.slide_layouts[5])
        slide.shapes.title.text = f"汽车营销方案 V4 · 第 {page} 页 · 转化量 {3100+page}"
        image = BytesIO()
        chart(page, (2048, 1022)).save(image, "BMP")
        slide.shapes.add_picture(image, Inches(1), Inches(2), Inches(8))
    office(public / "auto.pptx", deck, 120 * MIB)

    book = Workbook()
    sheet = book.active
    sheet.append(["第 8 页", "新增", "合计"])
    sheet.append([3108, 100, "=A2+B2"])
    office(root / "private/update.xlsx", book)
    doc = Document()
    doc.add_heading("汽车客户研究", level=1)
    doc.add_paragraph("合成样本，第八页案例对应图表 008。")
    doc.add_picture(str(root / "assets/008.bmp"))
    office(public / "study.docx", doc)
    (public / "data.csv").write_bytes(b"page,conversions\n8,3108\n")
    for i in range(20):
        # Last logical file is a byte-identical duplicate under a second source.
        version = min(i, 18)
        folder = root / "batch" / f"group-{i//5}" / f"source-{i:02d}"
        folder.mkdir(parents=True)
        (folder / "case.md").write_text(
            f"# 汽车行业案例 {version//2:02d} V{version%2+1}\n\n转化量 {100+version}。\n",
            encoding="utf-8", newline="\n")
    (root / "oracle.json").write_bytes(json_bytes({
        "version": VERSION,
        "U01": ["open/manual.pdf", 1, "reach 42%", "exclude draft/revoked/restricted"],
        "U02": ["open/auto.pptx", "V4", "no send on search only"],
        "U03": {str(i): 3100+i for i in range(15, 31)},
        "U04": ["assets/008.bmp", "reject assets/009.bmp"],
        "U05": ["12 HTML slides", "original session only", "exclude unsupported figures"],
        "U06": ["private/update.xlsx", 3208, "ignore other senders"],
        "U07": ["open/auto.pptx", "change slide 8 only", 3108, 3208],
        "U08": ["restart after save", "reject stale owner", "one delivery"],
        "U09": ["recover exact original", "reject revoked/manual.pdf"],
        "U10": ["batch", 20, 19, "interrupt after file 7 and reconcile"],
    }))
    index = root / "manifest.json"
    index.write_bytes(manifest(root))
    return digest(index)


if __name__ == "__main__":
    print(generate(ROOT / ".scratch/v140-fixtures"))
