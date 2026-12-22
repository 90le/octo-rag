"""Fixed synthetic tests for the isolated office image. No tenant inputs."""

import base64
import contextlib
import io
import json
import os
import platform
import re
import subprocess
import sys
import tempfile
from pathlib import Path

CJK = Path("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc")


def version(raw):
    value = "v" + raw.strip().removeprefix("v")
    if re.fullmatch(r"v[0-9]+\.[0-9]+", value):
        value += ".0"
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", value):
        raise ValueError("unknown_version")
    return value


def chart():
    from PIL import Image, ImageDraw

    image = Image.new("RGB", (112, 72), "white")
    draw = ImageDraw.Draw(image)
    for i, height in enumerate((12, 36, 54)):
        draw.rectangle((8 + i * 36, 68 - height, 31 + i * 36, 68), fill="#1464b4")
    data = io.BytesIO()
    image.save(data, format="PNG")
    return data.getvalue()


def office_check(png):
    from docx import Document
    from pptx import Presentation

    word = Document()
    word.add_paragraph("汽车方案")
    word.add_picture(io.BytesIO(png))
    output = io.BytesIO()
    word.save(output)
    saved = Document(io.BytesIO(output.getvalue()))
    if saved.paragraphs[0].text != "汽车方案" or len(saved.inline_shapes) != 1:
        raise ValueError("word_check")

    deck = Presentation()
    slide = deck.slides.add_slide(deck.slide_layouts[5])
    slide.shapes.title.text = "汽车数据"
    slide.shapes.add_picture(io.BytesIO(png), 0, 1200000)
    output = io.BytesIO()
    deck.save(output)
    saved_slide = Presentation(io.BytesIO(output.getvalue())).slides[0]
    if saved_slide.shapes.title.text != "汽车数据" or saved_slide.shapes[1].image.blob != png:
        raise ValueError("deck_check")


def spreadsheet_check():
    from openpyxl import Workbook, load_workbook

    book = Workbook()
    book.active.append(["转化量", 42, "=B1+1"])
    output = io.BytesIO()
    book.save(output)
    book.close()
    reopened = load_workbook(io.BytesIO(output.getvalue()), read_only=True)
    try:
        if next(reopened.active.values) != ("转化量", 42, "=B1+1"):
            raise ValueError("spreadsheet_check")
    finally:
        reopened.close()


def noto_cjk(name):
    # PDF subset names can use a six-letter subset tag and hyphenated family.
    family = re.sub(r"^[A-Z]{6}\+", "", name)
    return re.sub(r"[-_ ]", "", family).casefold().startswith("notosanscjk")


def render_check(png, result):
    import pymupdf
    from weasyprint import HTML

    # Entirely in memory. No request parameters, external URLs or document files.
    payload = base64.b64encode(png).decode("ascii")
    html = ('<style>@page {size:320px 240px;margin:12px} body {font-family:"Noto Sans CJK SC"}</style>'
            '<p>Page 1</p><p style="break-before:page">汽车方案</p>'
            f'<img src="data:image/png;base64,{payload}">')
    with pymupdf.open(stream=HTML(string=html).write_pdf(), filetype="pdf") as document:
        result["failure"] = "page_count"
        if document.page_count != 2:
            raise ValueError("page_count")
        page = document.load_page(1)
        result["failure"] = "font_check"
        fonts = [item[3] for item in page.get_fonts()]
        if "汽车方案" not in page.get_text() or not any(noto_cjk(name) for name in fonts):
            raise ValueError("font_check")
        result["failure"] = "chart_check"
        pixels = page.get_pixmap(colorspace=pymupdf.csRGB, alpha=False)
        if pixels.width != 240 or pixels.height != 180 or b"\x14\x64\xb4" not in pixels.samples:
            raise ValueError("chart_check")


def probe(result):
    from importlib.metadata import version as installed

    capabilities = result["capabilities"]
    checks = result["checks"]
    result["failure"] = "missing_node"
    node = subprocess.run(["/usr/local/bin/node", "--version"], check=True, timeout=5,
                          stdin=subprocess.DEVNULL, capture_output=True, text=True,
                          env={"PATH": "/usr/local/bin:/usr/bin:/bin"})
    capabilities["command/node"] = version(node.stdout)
    result["failure"] = "missing_module"
    for package in ("python-pptx", "python-docx", "openpyxl", "pillow", "pymupdf"):
        capabilities["library/" + package] = version(installed(package))
    capabilities["renderer/weasyprint"] = version(installed("weasyprint"))

    result["failure"] = "spreadsheet_failed"
    spreadsheet_check()
    checks["spreadsheet-v1"] = True
    result["failure"] = "office_failed"
    png = chart()
    office_check(png)
    checks["office-v1"] = True
    result["failure"] = "missing_font"
    if not CJK.is_file():
        return
    result["failure"] = "render_failed"
    render_check(png, result)
    capabilities["font/noto-cjk"] = ""
    checks["render-v1"] = True
    result["failure"] = ""


def main():
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine())
    result = {
        "platform": "linux-" + arch if arch and sys.platform == "linux" else "",
        "capabilities": {"command/python3": version(platform.python_version())},
        "checks": {"office-v1": False, "render-v1": False, "spreadsheet-v1": False},
        "failure": "unsupported_platform",
    }
    if result["platform"]:
        try:
            result["failure"] = "workspace_unavailable"
            with tempfile.TemporaryDirectory(dir="/workspace", prefix=".office-probe-") as work:
                os.chdir(work)
                tempfile.tempdir = work
                os.environ.update(HOME=work, TMPDIR=work, XDG_CACHE_HOME=work)
                try:
                    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                        probe(result)
                finally:
                    os.chdir("/workspace")
        except Exception:
            # No tracebacks, local paths or package error messages in the response.
            result["failure"] = result["failure"] or "cleanup_failed"
    print(json.dumps(result, separators=(",", ":")))


if __name__ == "__main__":
    main()
