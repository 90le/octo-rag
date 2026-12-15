"""Bounded recovery for two PPTX container defects, never editing the source."""

import io
import logging
import re
import struct
import zipfile
import zlib

from docreader.parser import archive_limits as limits

logger = logging.getLogger(__name__)


def _directory_tail(data: bytes) -> bytes | None:
    # Walk exact offsets, never search inside embedded workbooks or media.
    # Require matching local and central headers for every entry. Only the
    # last name suffix and the fixed zero-comment end record are derivable.
    offset = 0
    local = []
    names = set()
    budget = 0
    while data.startswith(b"PK\x03\x04", offset):
        if len(local) >= limits.MAX_ENTRIES or offset + 30 > len(data):
            return None
        flags, method, _, _, _, packed, size, n, extra = struct.unpack_from(
            "<HHHHIIIHH", data, offset + 6
        )
        budget += 46 + n
        if (flags & ~0x806 or method not in (0, 8) or not n
                or size > limits.MAX_ENTRY or budget > limits.MAX_DIRECTORY):
            return None
        name = data[offset + 30:offset + 30 + n]
        if name in names or len(name) != n or b"\x00" in name:
            return None
        names.add(name)
        local.append((offset, name))
        offset += 30 + n + extra + packed
    if not {b"[Content_Types].xml", b"ppt/presentation.xml"} <= names:
        return None
    start = offset
    for pos, name in local:
        if offset + 46 > len(data) or not data.startswith(b"PK\x01\x02", offset):
            return None
        if data[pos + 4:pos + 28] != data[offset + 6:offset + 30]:
            return None
        if any(struct.unpack_from("<HHH", data, offset + 30)):
            return None
        if struct.unpack_from("<I", data, offset + 42)[0] != pos:
            return None
        offset += 46
        actual = data[offset:offset + len(name)]
        if not name.startswith(actual):
            return None
        offset += len(name)
    end = struct.pack("<4s4H2IH", b"PK\x05\x06", 0, 0, len(local), len(local),
                      offset - start, start, 0)
    if offset > len(data):
        return data + local[-1][1][len(actual):] + end
    tail = data[offset:]
    if len(tail) < len(end) and end.startswith(tail):
        return data + end[len(tail):]
    return None


def _single_bit(payload: bytes, expected: int) -> tuple[int, int] | None:
    # The XOR of two equal-length CRCs evolves linearly. Undo one zero-byte
    # shift per position. A one-bit syndrome gives the only candidate here.
    zero = zlib.crc32(b"\x00")
    table = [zlib.crc32(bytes([i])) ^ zero for i in range(256)]
    reverse = {v >> 24: i for i, v in enumerate(table)}
    delta = zlib.crc32(payload) ^ expected
    match = None
    for index in reversed(range(len(payload))):
        low = reverse[delta >> 24]
        delta = ((delta ^ table[low]) << 8) | low
        if delta < 256 and delta.bit_count() == 1:
            if match is not None:
                return None
            match = (index, delta)
    return match


def _jpeg_bit(data: bytes, error: zipfile.BadZipFile) -> bytes | None:
    # Called only after the standard directory/expansion gate reached CRC
    # verification. Never repair slide XML, embedded code or compressed data.
    with zipfile.ZipFile(io.BytesIO(data)) as archive:
        if len(archive.namelist()) != len(set(archive.namelist())):
            return None
        for item in archive.infolist():
            name = item.filename
            if not re.fullmatch(r"ppt/media/image[0-9]+\.jpe?g", name, re.I):
                continue
            if str(error) != f"Bad CRC-32 for file {name!r}":
                continue
            if (item.flag_bits & ~0x800 or item.compress_type != zipfile.ZIP_STORED
                    or item.compress_size != item.file_size or item.file_size > 2 << 20):
                return None
            pos = item.header_offset
            crc, packed, size, n, extra = struct.unpack_from("<IIIHH", data, pos + 14)
            if (crc, packed, size) != (item.CRC, item.file_size, item.file_size):
                return None
            start = pos + 30 + n + extra
            payload = data[start:start + size]
            if not payload.startswith(b"\xff\xd8") or not payload.endswith(b"\xff\xd9"):
                return None
            match = _single_bit(payload, crc)
            if match is None:
                return None
            index, bit = match
            if index < 2 or index >= size - 2:
                return None
            offset = start + index
            return b"".join((memoryview(data)[:offset], bytes([data[offset] ^ bit]),
                             memoryview(data)[offset + 1:]))
    return None


def validated_pptx(data: bytes) -> bytes:
    try:
        limits.validate_archive(data)
        return data
    except ValueError as exc:
        if str(exc) not in ("Incomplete ZIP archive", "Truncated ZIP directory"):
            raise
        candidate = _directory_tail(data)
        if candidate is None:
            raise
        reason = "directory tail"
    except zipfile.BadZipFile as exc:
        if not str(exc).startswith("Bad CRC-32 for file "):
            raise
        candidate = _jpeg_bit(data, exc)
        if candidate is None:
            raise
        reason = "single JPEG bit"
    # No chained recovery, changed CRC fields or skipped entries.
    limits.validate_archive(candidate, required_entry="ppt/presentation.xml")
    logger.warning("PPTX recovered in memory after full archive validation (%s)", reason)
    return candidate
