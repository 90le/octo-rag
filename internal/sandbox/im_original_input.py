"""Fixed helper inside a verified IM tmpfs. Never interpret uploaded bytes."""
import errno
import hashlib
import os
import stat
import sys

directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
block_size = 256 << 10


def open_input():
    parent = os.open("/", directory_flags)
    try:
        for part in ("workspace", "input", "kb"):
            if part != "workspace":
                try:
                    os.mkdir(part, 0o700, dir_fd=parent)
                except FileExistsError:
                    pass
            child = os.open(part, directory_flags, dir_fd=parent)
            os.close(parent)
            parent = child
        return parent
    except BaseException:
        os.close(parent)
        raise


def verify(parent, name, size, digest):
    fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=parent)
    with os.fdopen(fd, "rb") as src:
        info = os.fstat(fd)
        if (not stat.S_ISREG(info.st_mode) or info.st_mode & 0o222 or
                info.st_nlink != 1 or info.st_size != size):
            raise ValueError("untrusted target")
        actual = hashlib.sha256()
        left = size
        while left:
            chunk = src.read(min(left, block_size))
            if not chunk:
                raise ValueError("short read")
            left -= len(chunk)
            actual.update(chunk)
        if actual.hexdigest() != digest:
            raise ValueError("changed input")


def stage(parent, name, size):
    digest = name.split(".")[0]
    if "/" in name or len(digest) != 64 or size <= 0:
        raise ValueError("invalid target")
    temporary = ".upload-" + os.urandom(16).hex()
    fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o400, dir_fd=parent)
    try:
        with os.fdopen(fd, "wb") as target:
            actual = hashlib.sha256()
            left = size
            while left:
                chunk = sys.stdin.buffer.read(min(left, block_size))
                if not chunk:
                    raise ValueError("short input")
                left -= len(chunk)
                actual.update(chunk)
                target.write(chunk)
            if actual.hexdigest() != digest:
                raise ValueError("wrong digest")
        try:
            os.link(temporary, name, src_dir_fd=parent, dst_dir_fd=parent, follow_symlinks=False)
        except FileExistsError:
            pass
    finally:
        os.unlink(temporary, dir_fd=parent)
    verify(parent, name, size, digest)
    sys.stdout.write(digest)


if __name__ == "__main__":
    try:
        directory = open_input()
        try:
            stage(directory, sys.argv[1], int(sys.argv[2]))
        finally:
            os.close(directory)
    except OSError as exc:
        if exc.errno in (errno.ENOSPC, errno.EDQUOT):
            # Let the foreground exec finish without a broken pipe. The
            # turn barrier still owns the container and existing results.
            while sys.stdin.buffer.read(block_size):
                pass
            raise SystemExit(4) from None
        raise SystemExit(3) from None
    except ValueError:
        raise SystemExit(3) from None
