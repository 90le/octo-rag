import logging
from typing import Any, Optional

from docreader.models.document import Document
from docreader.parser.archive_limits import validate_archive
from docreader.parser.office_format import (
    KINGSOFT_OOXML_ENTRY,
    is_ole_compound,
    is_zip_openxml,
)
from docreader.parser.registry import registry
from docreader.parser.stream import ParsedDocumentStream
from docreader.parser.web_parser import WebParser

logger = logging.getLogger(__name__)


def _validated_input(file_type: str, content: bytes) -> tuple[str, bytes]:
    """Apply the same archive budgets to unary and streaming requests."""
    normalized = file_type.lower().lstrip(".")
    if normalized == "pptx" and is_zip_openxml(content):
        from docreader.parser.pptx_integrity import validated_pptx

        return normalized, validated_pptx(content)
    entry = KINGSOFT_OOXML_ENTRY.get(normalized)
    if entry and not (is_ole_compound(content) or is_zip_openxml(content)):
        raise ValueError(f"Unrecognized .{normalized} document: expected OLE or OOXML")
    validate_archive(content, required_entry=entry if is_zip_openxml(content) else None)
    return detect_effective_file_type(normalized, content), content


def detect_effective_file_type(file_type: str, content: bytes) -> str:
    """Return the parser file type after checking trustworthy file magic.

    OOXML ``.docx`` files are ZIP containers, while legacy ``.doc`` and
    Kingsoft ``.wps`` files typically use the OLE Compound File format. Word
    and WPS tolerate containers renamed across ``.docx`` / ``.doc`` / ``.wps``,
    so route well-known container mismatches to the matching parser.
    """
    normalized = file_type.lower().lstrip(".")
    if normalized == "docx" and is_ole_compound(content):
        logger.warning(
            "Detected legacy DOC content with a DOCX extension; using DOC parser"
        )
        return "doc"
    if normalized in ("doc", "wps") and is_zip_openxml(content):
        logger.warning(
            "Detected OOXML ZIP content with a %s extension; using DOCX parser",
            normalized.upper(),
        )
        return "docx"
    return normalized


class Parser:
    """Document parser facade (lightweight version).

    Converts files/URLs to markdown + image references.
    No chunking, no storage, no OCR, no VLM.
    """

    def __init__(self):
        self.registry = registry
        logger.info(
            "Parser initialized with engines: %s",
            ", ".join(self.registry.get_engine_names()),
        )

    def parse_file(
        self,
        file_name: str,
        file_type: str,
        content: bytes,
        parser_engine: Optional[str] = None,
        engine_overrides: Optional[dict[str, Any]] = None,
    ) -> Document:
        """Parse file content to markdown."""
        engine = parser_engine or ""
        overrides = engine_overrides or {}
        logger.info(
            "Parsing file: %s, type: %s, engine: %s",
            file_name,
            file_type,
            engine or "builtin",
        )

        effective_file_type, content = _validated_input(file_type, content)
        cls = self.registry.get_parser_class(engine, effective_file_type)
        logger.info(
            "Creating %s parser instance for %s file",
            cls.__name__,
            effective_file_type,
        )
        parser = cls(
            file_name=file_name,
            file_type=effective_file_type,
            **overrides,
        )

        logger.info("Starting to parse file content, size: %d bytes", len(content))
        result = parser.parse(content)

        if not result.content:
            logger.warning("Parser returned empty content for file: %s", file_name)
        logger.info("Parsed file %s, content length=%d", file_name, len(result.content))
        return result

    def parse_file_stream(
        self,
        file_name: str,
        file_type: str,
        content: bytes,
        parser_engine: Optional[str] = None,
        engine_overrides: Optional[dict[str, Any]] = None,
    ) -> ParsedDocumentStream:
        """Parse a file for ReadStream, using a parser's lazy image path when available."""
        engine = parser_engine or ""
        overrides = engine_overrides or {}
        effective_file_type, content = _validated_input(file_type, content)
        cls = self.registry.get_parser_class(engine, effective_file_type)
        parser = cls(
            file_name=file_name,
            file_type=effective_file_type,
            **overrides,
        )

        parse_stream = getattr(parser, "parse_stream", None)
        if callable(parse_stream):
            return parse_stream(content)

        # Non-streaming parsers retain their established behavior. Their images
        # are still sent one at a time by ReadStream, but parsing itself may
        # materialize them before the first frame.
        result = parser.parse(content)
        return ParsedDocumentStream(
            document=result,
            image_count=len(result.images or {}),
        )

    def parse_url(
        self,
        url: str,
        title: str,
        parser_engine: Optional[str] = None,
        engine_overrides: Optional[dict[str, Any]] = None,
    ) -> Document:
        """Parse content from a URL to markdown."""
        logger.info("Parsing URL: %s, title: %s", url, title)

        parser = WebParser(title=title)
        logger.info("Starting to parse URL content")
        result = parser.parse(url.encode())

        if not result.content:
            logger.warning("Parser returned empty content for url: %s", url)
        logger.info("Parsed url %s, content length=%d", url, len(result.content))
        return result
