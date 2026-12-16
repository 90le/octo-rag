"""Fixed IM staging helper, invoked with python3 -I -S in the inspected container."""

import errno
import hashlib
import os
import stat
import sys


root = os.fsencode(sys.argv[1])
action = sys.argv[2]
count, max_files, max_file_bytes, max_bytes = map(int, sys.argv[3:])


def directory(target, create_after=None, exclusive=False):
    """Resolve every component without following links, including the parents."""
    fd = os.open(b"/", os.O_RDONLY | os.O_DIRECTORY)
    try:
        parts = target.split(b"/")[1:]
        for index, part in enumerate(parts):
            if part in (b"", b".", b".."):
                raise ValueError("invalid directory")
            if create_after is not None and index >= create_after:
                try:
                    os.mkdir(part, 0o700, dir_fd=fd)
                except FileExistsError:
                    if exclusive and index == len(parts) - 1:
                        raise
            child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise


def stage():
    os.close(directory(root, 1 if action == "create" else None, exclusive=True))
    source = sys.stdin.buffer
    remaining = max_file_bytes
    for _ in range(count):
        path_len, size = map(int, source.readline(64).split())
        if not (0 < path_len <= 4096 and 0 <= size <= remaining):
            raise ValueError("invalid batch")
        remaining -= size
        rel = source.read(path_len)
        if len(rel) != path_len or any(p in (b"", b".", b"..") for p in rel.split(b"/")):
            raise ValueError("invalid path")
        parent, name = (root + b"/" + rel).rsplit(b"/", 1)
        fd = directory(parent, create_after=root.count(b"/"))
        try:
            out = os.open(name, os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_WRONLY, 0o600, dir_fd=fd)
        finally:
            os.close(fd)
        with os.fdopen(out, "wb") as f:
            while size:
                chunk = source.read(min(65536, size))
                if not chunk:
                    raise ValueError("short input")
                f.write(chunk)
                size -= len(chunk)
    sys.stdout.write("ok")


def identity(info):
    if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_size > max_file_bytes:
        raise ValueError("invalid resource")
    return info.st_size, info.st_ino, info.st_mtime_ns, info.st_ctime_ns


def inventory():
    files = {}
    pending = [b""]
    total = 0
    while pending:
        prefix = pending.pop()
        fd = directory((root + b"/" + prefix).rstrip(b"/"))
        try:
            empty = True
            with os.scandir(fd) as entries:
                for entry in entries:
                    empty = False
                    rel = prefix + os.fsencode(entry.name)
                    if len(root) + 1 + len(rel) > 4096:
                        raise ValueError("invalid path")
                    info = entry.stat(follow_symlinks=False)
                    if stat.S_ISDIR(info.st_mode):
                        pending.append(rel + b"/")
                    else:
                        files[rel] = identity(info)
                        total += info.st_size
                    # Every pending subtree must have at least one file.
                    if len(files) + len(pending) > max_files or total > max_bytes:
                        raise ValueError("tree exceeds limits")
            if empty:
                raise FileNotFoundError("missing resource")
        finally:
            os.close(fd)
    return files


def verify():
    files = inventory()
    digest = hashlib.sha256()
    for rel, before in sorted(files.items()):
        size = before[0]
        digest.update(b"%d:%s:%d:" % (len(rel), rel, size))
        parent, name = (root + b"/" + rel).rsplit(b"/", 1)
        fd = directory(parent)
        try:
            src = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
        finally:
            os.close(fd)
        with os.fdopen(src, "rb", buffering=0) as f:
            if identity(os.fstat(src)) != before:
                raise ValueError("file changed")
            while size:
                chunk = f.read(min(65536, size))
                if not chunk:
                    raise ValueError("short file")
                digest.update(chunk)
                size -= len(chunk)
            if identity(os.fstat(src)) != before:
                raise ValueError("file changed")
    if inventory() != files:
        raise ValueError("tree changed")
    sys.stdout.write(digest.hexdigest())


if action == "verify":
    try:
        verify()
    except FileNotFoundError:
        sys.exit(3)
elif action in ("create", "append") and 0 < count <= max_files:
    try:
        stage()
    except OSError as error:
        if error.errno in (errno.ENOSPC, errno.EDQUOT, errno.EEXIST, errno.ENOTDIR,
                           errno.EISDIR, errno.ENAMETOOLONG, errno.ELOOP, errno.EACCES, errno.EROFS):
            # Drain only this bounded upload before reporting a rejected path
            # or full workspace. A broken pipe would force a container stop.
            remaining = max_file_bytes + count * (4096 + 16)
            while remaining:
                chunk = sys.stdin.buffer.read(min(65536, remaining))
                if not chunk:
                    break
                remaining -= len(chunk)
            sys.exit(4 if error.errno in (errno.ENOSPC, errno.EDQUOT) else 1)
        raise
else:
    sys.exit(1)
