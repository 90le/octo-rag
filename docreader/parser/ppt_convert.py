"""LibreOffice helpers for legacy binary PowerPoint (.ppt) uploads."""

from __future__ import annotations

import logging
import os
import tempfile
import time
from pathlib import Path

from docreader.parser.excel_convert import find_soffice
from docreader.parser.office_format import is_ole_compound, is_zip_openxml
from docreader.parser.office_process import SandboxExecutor

logger = logging.getLogger(__name__)


def needs_ppt_to_pptx_conversion(content: bytes, file_type: str | None) -> bool:
    """True when content is legacy .ppt / Kingsoft .dps (OLE), not modern .pptx (ZIP)."""
    return is_ole_compound(content)


def convert_ppt_to_pptx_bytes(content: bytes, suffix: str = ".ppt") -> bytes | None:
    """Convert legacy PowerPoint bytes to PPTX using LibreOffice, if available."""
    if suffix not in (".ppt", ".dps") or not is_ole_compound(content):
        return None
    soffice = find_soffice()
    if not soffice:
        return None

    max_attempts = 3
    for attempt in range(1, max_attempts + 1):
        with tempfile.TemporaryDirectory() as temp_dir, tempfile.TemporaryDirectory() as profile_dir:
            src = os.path.join(temp_dir, f"input{suffix}")
            with open(src, "wb") as handle:
                handle.write(content)

            user_installation = Path(profile_dir).as_uri()
            cmd = [
                soffice,
                "--headless",
                f"-env:UserInstallation={user_installation}",
                "--convert-to",
                "pptx",
                "--outdir",
                temp_dir,
                src,
            ]
            try:
                _, stderr, returncode = SandboxExecutor(default_timeout=120).execute_in_sandbox(cmd)
            except (OSError, RuntimeError) as exc:
                logger.warning("LibreOffice PPT convert failed to start: %s", exc)
                return None

            if returncode != 0:
                stderr = stderr.decode("utf-8", errors="ignore")
                logger.warning(
                    "LibreOffice PPT convert failed (attempt %s/%s): %s",
                    attempt,
                    max_attempts,
                    stderr,
                )
                if attempt < max_attempts:
                    time.sleep(0.5 * attempt)
                    continue
                return None

            for name in os.listdir(temp_dir):
                if name.endswith(".pptx"):
                    from docreader.parser.archive_limits import read_converted

                    with open(os.path.join(temp_dir, name), "rb") as handle:
                        converted = read_converted(handle, required_entry="ppt/presentation.xml")
                    logger.info(
                        "Converted presentation via LibreOffice (%s -> pptx, %d bytes)",
                        suffix,
                        len(converted),
                    )
                    return converted

            if attempt < max_attempts:
                time.sleep(0.5 * attempt)
    return None


def normalize_ppt_bytes(content: bytes, file_type: str | None) -> tuple[bytes, str]:
    """Return (bytes, extension) suitable for MarkItDown (pptx when converted)."""
    ext = (file_type or "").lstrip(".").lower()

    if is_zip_openxml(content):
        return content, ".pptx"

    if not needs_ppt_to_pptx_conversion(content, ext):
        if ext in ("ppt", "dps"):
            raise ValueError(f"Unrecognized .{ext} presentation: expected OLE or OOXML")
        dotted = f".{ext}" if ext else ".pptx"
        return content, dotted

    # Conversion is only reached for legacy OLE content.
    # A mislabeled .pptx input must not share the converter's output filename.
    legacy_suffix = ".dps" if ext == "dps" else ".ppt"
    converted = convert_ppt_to_pptx_bytes(content, suffix=legacy_suffix)
    if converted:
        return converted, ".pptx"

    raise ValueError(
        "Legacy PowerPoint (.ppt/.dps) is not supported by MarkItDown directly; "
        "LibreOffice is required to convert it to .pptx. Install LibreOffice "
        "(soffice) in the docreader environment or upload .pptx instead."
    )
