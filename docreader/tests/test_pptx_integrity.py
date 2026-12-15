import io
import struct
import unittest
import zipfile
from unittest.mock import patch

from docreader.parser import archive_limits
from docreader.parser.parser import Parser
from docreader.parser.pptx_integrity import validated_pptx


def presentation():
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        z.writestr("[Content_Types].xml", b"types", zipfile.ZIP_DEFLATED)
        z.writestr("ppt/presentation.xml", b"slides")
        z.writestr("ppt/media/image1.jpeg", b"\xff\xd8image-one\xff\xd9")
        z.writestr("ppt/media/image2.jpeg", b"\xff\xd8image-two\xff\xd9")
    return buf.getvalue()


def flip(data, token, mask=8):
    at = data.index(token)
    return data[:at] + bytes([data[at] ^ mask]) + data[at + 1:]


class PresentationIntegrityTest(unittest.TestCase):
    def test_tail_reproduces_original_and_preserves_all_entries(self):
        data = presentation()
        self.assertIs(validated_pptx(data), data)
        for lost in (1, 10, 22, 24):
            with self.subTest(lost=lost):
                self.assertEqual(validated_pptx(data[:-lost]), data)

    def test_only_one_media_bit_and_both_entry_points(self):
        data = presentation()
        broken = flip(data, b"one")
        self.assertEqual(validated_pptx(broken), data)
        self.assertNotEqual(broken, data)
        parser = Parser()
        for parse, method in [(parser.parse_file, "parse"), (parser.parse_file_stream, "parse_stream")]:
            with patch.object(parser.registry, "get_parser_class") as cls:
                cls.return_value.__name__ = 'RecordingParser'
                parse("example.pptx", ".PPTX", broken)
                getattr(cls.return_value.return_value, method).assert_called_once_with(data)
        with self.assertRaises(zipfile.BadZipFile):
            parser.parse_file("example.docx", "docx", broken)

    def test_ambiguous_or_untrusted_input_fails_closed(self):
        data = presentation()
        wrong = bytearray(flip(data, b"one"))
        pos = data.index(b"ppt/media/image1.jpeg") - 30
        struct.pack_into("<I", wrong, pos + 14, 0)
        for corrupt in (
            data[:-80], data[:-24] + b"XX", flip(data, b"slides"),
            flip(data, b"one", 3), flip(flip(data, b"one"), b"two"),
            flip(data, b"one")[:-24], bytes(wrong),
        ):
            with self.assertRaises((ValueError, zipfile.BadZipFile)):
                validated_pptx(corrupt)

    def test_recovery_still_enforces_expansion_limits(self):
        data = presentation()
        for limit in ("MAX_ENTRY", "MAX_TOTAL", "MAX_DIRECTORY", "MAX_ENTRIES"):
            with patch.object(archive_limits, limit, 2):
                for broken in (data[:-24], flip(data, b"one")):
                    with self.assertRaises(ValueError):
                        validated_pptx(broken)
