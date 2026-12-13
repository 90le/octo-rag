import io
import struct
import unittest
import zipfile
from unittest.mock import patch

from docreader.config import CONFIG
from docreader.parser import archive_limits as limits
from docreader.parser.parser import Parser


def sample(first_name="a"):
    data = io.BytesIO()
    with zipfile.ZipFile(data, "w", zipfile.ZIP_DEFLATED) as out:
        out.writestr(first_name, b"a" * 16)
        out.writestr("b", b"b" * 16)
        out.writestr("empty", b"")
    return data.getvalue()


class ArchiveLimitsTest(unittest.TestCase):
    def test_limits_and_normal_documents(self):
        data = sample()
        limits.validate_archive(b"plain text")
        limits.validate_archive(data)
        for key, cap in (
            ("MAX_ENTRY", 15),
            ("MAX_TOTAL", 31),
            ("MAX_ENTRIES", 2),
            ("MAX_DIRECTORY", 10),
        ):
            with self.subTest(key=key), patch.object(limits, key, cap):
                with self.assertRaises(ValueError):
                    limits.validate_archive(data)
                with self.assertRaises(ValueError):
                    limits.read_converted(io.BytesIO(data))

    def test_underreported_size(self):
        data = bytearray(sample())
        struct.pack_into("<I", data, data.index(b"PK\x01\x02") + 24, 15)
        with self.assertRaises((ValueError, zipfile.BadZipFile)):
            limits.validate_archive(bytes(data))

    def test_byte_limits_follow_the_accepted_file_size(self):
        # A document at the size limit is never refused for its size alone,
        # and the limits never drop below the upstream defaults.
        accepted = CONFIG.grpc_max_file_size_mb
        self.assertEqual(limits.MAX_ENTRY, max(64 << 20, 2 * accepted))
        self.assertEqual(limits.MAX_TOTAL, max(256 << 20, 2 * accepted))
        self.assertEqual(limits.MAX_CONVERTED, max(128 << 20, 2 * accepted))

    def test_before_dispatch_even_with_wrong_extension(self):
        for parse in (Parser.parse_file, Parser.parse_file_stream):
            with patch.object(limits, "MAX_TOTAL", 31):
                with self.assertRaisesRegex(ValueError, "expanded size"):
                    parse(None, "image.png", "png", b"prefix" + sample())

    def test_kingsoft_and_converted_ooxml_share_expansion_limit(self):
        for ext, entry in (
            ("wps", "word/document.xml"),
            ("et", "xl/workbook.xml"),
            ("dps", "ppt/presentation.xml"),
        ):
            data = sample(entry)
            with self.subTest(ext=ext), patch.object(limits, "MAX_TOTAL", 31):
                for parse in (Parser.parse_file, Parser.parse_file_stream):
                    with self.assertRaisesRegex(ValueError, "expanded size"):
                        parse(None, "file." + ext, ext, data)
                with self.assertRaisesRegex(ValueError, "expanded size"):
                    limits.read_converted(io.BytesIO(data), required_entry=entry)

    def test_kingsoft_rejects_unknown_bytes_and_unrelated_zip_before_dispatch(self):
        for parse in (Parser.parse_file, Parser.parse_file_stream):
            for ext in ("wps", "et", "dps"):
                with self.subTest(method=parse.__name__, ext=ext):
                    with self.assertRaisesRegex(ValueError, "expected OLE or OOXML"):
                        parse(None, "file." + ext, ext, b"plain text")
                    with self.assertRaisesRegex(ValueError, "Office archive"):
                        parse(None, "file." + ext, ext, sample())

    def test_converted_output_must_match_the_expected_ooxml_family(self):
        for data in (b"not OOXML", sample()):
            with self.assertRaises(ValueError):
                limits.read_converted(io.BytesIO(data), required_entry="word/document.xml")
        with patch.object(limits, "MAX_CONVERTED", 3):
            with self.assertRaisesRegex(ValueError, "Converted document exceeds"):
                limits.read_converted(io.BytesIO(sample()), required_entry="word/document.xml")
