"""Verify the IM U04 output against approved fixture bytes and a browser screenshot."""
import base64
import hashlib
from io import BytesIO
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

from PIL import Image
from u04_office import markup, presentation


def digest(data):
    return hashlib.sha256(data).hexdigest()


def verify(html, original):
    match = re.search(r"data:image/png;base64,([a-zA-Z0-9+/=]+)", html)
    if match is None or html != markup(match[1], digest(original)):
        raise ValueError("unexpected page or provenance")
    png = base64.b64decode(match[1], validate=True)
    with Image.open(BytesIO(png)) as rendered, Image.open(BytesIO(original)) as raw:
        if (rendered.size != raw.size or raw.size != (320, 180)
                or rendered.convert("RGB").tobytes() != raw.convert("RGB").tobytes()):
            raise ValueError("wrong chart")


def main():
    out = Path(os.environ["OCTO_TEST_U04_OUTPUT"]).resolve()
    good = Path(os.environ["OCTO_TEST_IMAGE_INPUT"]).read_bytes()
    wrong = Path(os.environ["OCTO_TEST_WRONG_IMAGE_INPUT"]).read_bytes()
    slide = out / "slide.html"
    html = slide.read_bytes().decode()
    verify(html, good)
    if digest(wrong) == digest(good):
        raise ValueError("negative fixture is identical")
    # A forged source label must not conceal pixels from the wrong asset.
    try:
        verify(html.replace(digest(good), digest(wrong)), wrong)
    except ValueError as error:
        if str(error) != "wrong chart":
            raise
    else:
        raise ValueError("accepted wrong image")
    with tempfile.TemporaryDirectory() as tmp:
        try:
            presentation(good, digest(good), Path(tmp) / "missing.ttc")
        except ValueError as error:
            if str(error) != "missing font":
                raise
        else:
            raise ValueError("accepted missing font")
        browser = os.environ.get("BROWSERSKILL_TEST_CHROMIUM") or shutil.which("google-chrome") or shutil.which("chromium")
        if not browser:
            raise RuntimeError("Chromium required")
        shot = Path(tmp) / "slide.png"
        subprocess.run([browser, "--headless", "--disable-gpu", "--disable-sync",
                        "--disable-background-networking", "--disable-component-update",
                        "--host-resolver-rules=MAP * ~NOTFOUND", "--no-first-run",
                        "--user-data-dir=" + tmp, "--window-size=960,540", "--hide-scrollbars",
                        "--force-device-scale-factor=1", "--force-color-profile=srgb",
                        "--screenshot=" + str(shot), slide.as_uri()], timeout=60, check=True)
        with Image.open(shot) as captured:
            page = captured.convert("RGB")
            if page.size != (960, 540):
                raise ValueError("unexpected screenshot size")
            with Image.open(BytesIO(good)) as source:
                raw = source.convert("RGB")
                # Compare centre samples to avoid interpolation at the edges.
                for x in range(16, 320, 32):
                    for y in range(4, 176):
                        color = raw.getpixel((x, y))
                        if raw.getpixel((x, y - 1)) == raw.getpixel((x, y + 1)) == color:
                            if page.getpixel((160 + 2*x, 90 + 2*y)) != color:
                                raise ValueError("wrong bar height or colour")
            for top, bottom in ((10, 90), (465, 530)):
                if page.crop((160, top, 900, bottom)).convert("L").getextrema()[0] > 120:
                    raise ValueError("missing heading or source caption")
        screenshot = shot.read_bytes()
        (out / "slide.png").write_bytes(screenshot)
    evidence = {"input": "assets/008.bmp", "sha256": digest(good), "page_sha256": digest(html.encode()),
                "screenshot_sha256": digest(screenshot), "rejected": ["assets/009.bmp", "missing font"]}
    (out / "source.json").write_text(json.dumps(evidence, indent=2), encoding="utf-8")
    print(json.dumps(evidence))


if __name__ == "__main__":
    main()
