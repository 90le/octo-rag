"""Offline U04 synthetic office fixture. No network or external HTML resources."""
import base64
import hashlib
from io import BytesIO
from pathlib import Path
import sys

from PIL import Image


FONT = Path("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc")


def presentation(raw, expected, font):
    if hashlib.sha256(raw).hexdigest() != expected:
        raise ValueError("wrong image")
    if not font.is_file():
        raise ValueError("missing font")
    chart = BytesIO()
    with Image.open(BytesIO(raw)) as image:
        if image.format != "BMP" or image.size != (320, 180):
            raise ValueError("wrong format")
        image.convert("RGB").save(chart, "PNG")
    return markup(base64.b64encode(chart.getvalue()).decode("ascii"), expected)


def markup(payload, expected):
    return (
        '<!doctype html><html lang="zh-CN"><meta charset="utf-8">'
        '<title>汽车方案</title><style>@page{size:960px 540px;margin:0}'
        '*{margin:0}body{width:960px;height:540px;background:#fff;font-family:"Noto Sans CJK SC"}'
        'h1{position:absolute;top:20px;left:160px;font-size:32px;color:#14213d}'
        'img{position:absolute;top:90px;left:160px;width:640px;height:360px}'
        'footer{position:absolute;left:160px;top:478px;font-size:14px;color:#334155}</style>'
        '<body><h1>汽车方案 · 渠道转化</h1>'
        f'<img alt="渠道转化图" src="data:image/png;base64,{payload}">'
        f'<footer>来源 008.bmp · SHA256 {expected}</footer></body></html>'
    )


def main():
    import pymupdf
    from weasyprint import HTML

    raw = Path(sys.argv[1]).read_bytes()
    digest = sys.argv[2]
    for expected, font, error in (
        ("0" * 64, FONT, "wrong image"),
        (digest, FONT.with_name("absent-u04.ttc"), "missing font"),
    ):
        try:
            presentation(raw, expected, font)
        except ValueError as exc:
            if str(exc) != error:
                raise
        else:
            raise RuntimeError("unexpected success")
    html = presentation(raw, digest, FONT)
    with pymupdf.open(stream=HTML(string=html).write_pdf(), filetype="pdf") as pdf:
        if len(pdf) != 1:
            raise ValueError("multiple pages")
        page = pdf[0]
        if "汽车方案" not in page.get_text() or "008.bmp" not in page.get_text():
            raise ValueError("missing text")
        if not any("noto" in f[3].lower() and "cjk" in f[3].lower() for f in page.get_fonts()):
            raise ValueError("font substitution")
        pixmap = page.get_pixmap(colorspace=pymupdf.csRGB, alpha=False)
        if bytes((20, 58, 170)) not in pixmap.samples:
            raise ValueError("missing bars")
    path = Path("/workspace/output/slide.html")
    path.parent.mkdir(exist_ok=True)
    path.write_bytes(html.encode())
    print("U04=" + base64.b64encode(path.read_bytes()).decode("ascii") + ";end")


if __name__ == "__main__":
    main()
