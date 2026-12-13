"""Container signatures shared by Office routing and isolated converters."""

OLE_MAGIC = bytes.fromhex("d0cf11e0a1b11ae1")
ZIP_MAGIC = b"PK\x03\x04"

# An OOXML export with a Kingsoft extension must match the declared document
# family. Check the directory during archive validation, never before it.
KINGSOFT_OOXML_ENTRY = {
    "wps": "word/document.xml",
    "et": "xl/workbook.xml",
    "dps": "ppt/presentation.xml",
}


def is_ole_compound(content: bytes) -> bool:
    return content.startswith(OLE_MAGIC)


def is_zip_openxml(content: bytes) -> bool:
    return content.startswith(ZIP_MAGIC)
