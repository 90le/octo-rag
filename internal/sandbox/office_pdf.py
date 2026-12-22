"""Offline, fixed read-only page operation. Inputs are never code or paths."""
import hashlib
import json
import math
import os
import resource
import sys
import tempfile

import pymupdf

pymupdf.TOOLS.mupdf_display_errors(False)
pymupdf.TOOLS.mupdf_display_warnings(False)


def page_result(document, number):
    if document.needs_pass or document.is_encrypted:
        return {"problem": "encrypted"}
    if number > len(document):
        return {"problem": "missing"}
    page = document[number - 1]
    area = page.rect
    if not all(math.isfinite(n) and 0 < n <= 14400 for n in (area.width, area.height)):
        return {"problem": "oversized"}
    scale = min(1, 1200 / max(area.width, area.height))
    pixels = page.get_pixmap(matrix=pymupdf.Matrix(scale, scale), colorspace=pymupdf.csRGB, alpha=False)
    digest = hashlib.sha256(pixels.samples_mv).hexdigest()
    text = page.get_text("text", sort=True).strip()
    if not text:
        return {"problem": "no_text", "rendered_sha256": digest}
    return {"method": "render", "rendered_sha256": digest,
            "text": text[:1000], "truncated": len(text) > 1000}


def render(fd, numbers):
    output = []
    try:
        doc = pymupdf.open(filename=f"/proc/self/fd/{fd}", filetype="pdf")
    except Exception:
        return [{"page": n, "problem": "damaged"} for n in numbers]
    with doc:
        for number in numbers:
            try:
                row = page_result(doc, number) if doc.is_pdf else {"problem": "damaged"}
            except Exception:
                row = {"problem": "damaged"}
            output.append({"page": number, **row})
    return output


length, expected, pages = int(sys.argv[1]), sys.argv[2], json.loads(sys.argv[3])
with tempfile.TemporaryFile(dir="/tmp") as f:
    checksum = hashlib.sha256()
    while length:
        block = sys.stdin.buffer.read(min(length, 256 * 1024))
        if not block:
            raise SystemExit(2)
        checksum.update(block)
        f.write(block)
        length -= len(block)
    if checksum.hexdigest() != expected:
        raise SystemExit(3)
    f.flush()
    disk_bytes = os.fstat(f.fileno()).st_blocks * 512
    result = render(f.fileno(), pages)
print(json.dumps({"pages": result, "input_disk_bytes": disk_bytes,
                  "peak_rss_kib": resource.getrusage(resource.RUSAGE_SELF).ru_maxrss},
                 ensure_ascii=False))
