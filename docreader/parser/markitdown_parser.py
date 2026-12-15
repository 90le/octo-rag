import io
import logging
import time

from markitdown import MarkItDown

from docreader.config import CONFIG
from docreader.models.document import Document
from docreader.parser.base_parser import BaseParser
from docreader.parser.chain_parser import PipelineParser
from docreader.parser.concurrency import parser_worker_limit
from docreader.parser.csv_converter import EscapedCSVConverter
from docreader.parser.docx_merge import fill_vertical_merged_cells_docx
from docreader.parser.excel_convert import convert_legacy_et
from docreader.parser.markdown_parser import MarkdownParser
from docreader.parser.office_format import is_ole_compound, is_zip_openxml
from docreader.parser.ppt_convert import normalize_ppt_bytes
from docreader.parser.pptx_converter import EscapedPptxConverter
from docreader.parser.pptx_media import (
    attach_pptx_media_to_markdown,
    markdown_needs_pptx_media_attach,
)
from docreader.parser.pptx_text_shape_repair import repair_unrecognized_text_shapes
from docreader.parser.xlsx_repair import (
    sanitize_xlsx_styles,
    strip_unreadable_ranges_xlsx,
)

logger = logging.getLogger(__name__)


# Avoid building a single Markdown string with hundreds of inline images.
# Large decks use the existing slide/shape-aware media attachment path.
_PPTX_EXTERNAL_MEDIA_THRESHOLD = 32 << 20


def _prepare_xlsx(content: bytes) -> bytes:
    # MarkItDown reads spreadsheets through pandas/openpyxl, so the
    # ranges openpyxl cannot parse (#3599) and the non-conforming
    # styles.xml fills (#3637) that break the builtin ExcelParser break
    # this engine too. Strip the ranges first: the fill repair alone
    # would still leave the range TypeError. Both passes return None
    # for clean workbooks.
    readable = strip_unreadable_ranges_xlsx(content)
    if readable is not None:
        content = readable
    sanitized = sanitize_xlsx_styles(content)
    if sanitized is not None:
        content = sanitized
    return content


class StdMarkitdownParser(BaseParser):
    """
    Standard MarkItDown Parser Wrapper

    This parser uses the markitdown library to convert various document formats
    (docx, pptx, pdf, etc.) into text/markdown.
    """

    def __init__(self, *args, **kwargs):
        # 这里的 super() 会调用 BaseParser 的初始化，确保 self.file_type 被正确赋值
        super().__init__(*args, **kwargs)
        self.markitdown = MarkItDown()
        ft = self.file_type.lower().lstrip(".")
        if ft == "csv":
            self.markitdown.register_converter(EscapedCSVConverter())
        elif ft in ("ppt", "pptx", "dps"):
            self.markitdown.register_converter(EscapedPptxConverter())

    def parse_into_text(self, content: bytes) -> Document:
        """
        Parses content using MarkItDown.
        Uses self.file_type (inherited from BaseParser) to hint the stream format.
        """
        ext = self.file_type
        ft = (ext or "").lstrip(".").lower()
        pptx_bytes: bytes | None = None
        preprocess_started = time.monotonic()
        legacy_et = ft == "et" and is_ole_compound(content)
        if ft == "wps":
            if not is_zip_openxml(content):
                # Local import avoids the Docx2Parser -> MarkitdownParser cycle.
                from docreader.parser.doc_parser import DocParser

                converted = DocParser(
                    file_name=self.file_name, file_type="wps"
                ).convert_bytes_to_docx(content)
                if not converted:
                    raise ValueError(
                        "Unable to read .wps. Check isolated LibreOffice support "
                        "in docreader or export the document as .docx."
                    )
                content = converted
            ext = ft = "docx"
        elif ft == "et":
            if not (legacy_et or is_zip_openxml(content)):
                raise ValueError("Unrecognized .et spreadsheet: expected OLE or OOXML")
            ext = ft = "xls" if legacy_et else "xlsx"
        xlsx = ft in ("xlsx", "xlsm")
        if ft in ("ppt", "pptx", "dps"):
            content, ext = normalize_ppt_bytes(content, ft)
            pptx_bytes = content
            ft = "pptx"
        elif ft == "docx":
            content = fill_vertical_merged_cells_docx(content)
        elif xlsx:
            content = _prepare_xlsx(content)
        if xlsx:
            logger.info(
                "MarkItDown XLSX preprocessing completed in %.3fs (bytes=%d)",
                time.monotonic() - preprocess_started,
                len(content),
            )
        if ext and not ext.startswith("."):
            ext = "." + ext

        large_deck = pptx_bytes is not None and len(pptx_bytes) >= _PPTX_EXTERNAL_MEDIA_THRESHOLD
        first_keep_data_uris = not (xlsx or legacy_et)
        with parser_worker_limit("markitdown", CONFIG.markitdown_max_workers):
            result = None
            if not large_deck:
                started = time.monotonic()
                try:
                    result = self._convert_markitdown(
                        content, ext, keep_data_uris=first_keep_data_uris
                    )
                except MemoryError:
                    raise
                except Exception:
                    if not legacy_et:
                        raise
                    content = _prepare_xlsx(convert_legacy_et(content))
                    result = self._convert_markitdown(content, ".xlsx", keep_data_uris=False)
                logger.info(
                    "MarkItDown conversion completed in %.3fs (format=%s bytes=%d text=%d keep_data_uris=%s)",
                    time.monotonic() - started,
                    ft or ext,
                    len(content),
                    len(result.text_content) if result is not None else 0,
                    first_keep_data_uris,
                )
                if result is None and first_keep_data_uris:
                    logger.warning(
                        "MarkItDown failed with embedded images for %s; retrying without data URIs",
                        ft or ext,
                    )
            if result is None and first_keep_data_uris:
                try:
                    result = self._convert_markitdown(content, ext, keep_data_uris=False)
                except Exception as exc:
                    if (
                        pptx_bytes is None
                        or "Shape instance of unrecognized shape type" not in str(exc)
                    ):
                        raise
                    repaired = repair_unrecognized_text_shapes(pptx_bytes)
                    if repaired is None:
                        raise
                    logger.warning(
                        "Retrying PPTX with a repaired text-shape marker in a temporary copy"
                    )
                    result = self._convert_markitdown(repaired, ext, keep_data_uris=False)
                    pptx_bytes = repaired

        text = result.text_content
        images: dict[str, str] = {}
        if pptx_bytes is not None and markdown_needs_pptx_media_attach(text):
            text, images = attach_pptx_media_to_markdown(text, pptx_bytes)
        return Document(content=text, images=images)

    def _convert_markitdown(
        self, content: bytes, ext: str | None, *, keep_data_uris: bool
    ):
        try:
            return self.markitdown.convert(
                io.BytesIO(content),
                file_extension=ext,
                keep_data_uris=keep_data_uris,
            )
        except Exception:
            if keep_data_uris:
                return None
            raise


class MarkitdownParser(PipelineParser):
    _parser_cls = (StdMarkitdownParser, MarkdownParser)
