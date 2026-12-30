"""Fixed workspace CAS helper. Stdin is data only."""
import fcntl
import hashlib
import os
import stat
import sys


def main():
    path, expected, digest, size = sys.argv[1:]
    create_only = expected == "absent"
    limit = 8 << 20
    body = sys.stdin.buffer.read(limit + 1)
    if len(body) > limit or len(body) != int(size) or hashlib.sha256(body).hexdigest() != digest:
        return 3
    parts = path.split("/")
    if parts.pop(0) or not parts or any(p in ("", ".", "..") for p in parts):
        return 3
    flags = os.O_DIRECTORY | os.O_RDONLY | os.O_NOFOLLOW
    parent = os.open("/", flags)
    for name in parts[:-1]:
        try:
            child = os.open(name, flags, dir_fd=parent)
        except FileNotFoundError:
            if expected and not create_only:
                return 6
            try:
                os.mkdir(name, 0o700, dir_fd=parent)
            except FileExistsError:
                pass
            child = os.open(name, flags, dir_fd=parent)
        os.close(parent)
        parent = child
    # The directory inode stays stable when the file is replaced.
    fcntl.flock(parent, fcntl.LOCK_EX)
    name = parts[-1]
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=parent)
    except FileNotFoundError:
        if expected and not create_only:
            return 6
        info = None
    except OSError:
        if create_only:
            return 6
        raise
    else:
        with os.fdopen(fd, "rb") as old:
            if create_only:
                return 6
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
                return 3
            if expected:
                data = old.read(limit + 1)
                if len(data) > limit or hashlib.sha256(data).hexdigest() != expected:
                    return 6
    tmp = ".cas-" + os.urandom(16).hex()
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=parent)
    try:
        with os.fdopen(fd, "wb") as out:
            out.write(body)
            out.flush()
            os.fchmod(fd, info.st_mode & 0o777 if info else 0o600)
        if info is None:
            # Publish only if the file is still absent, without following links.
            try:
                os.link(tmp, name, src_dir_fd=parent, dst_dir_fd=parent, follow_symlinks=False)
            except FileExistsError:
                return 6
        else:
            try:
                current = os.stat(name, dir_fd=parent, follow_symlinks=False)
            except FileNotFoundError:
                return 6
            if (current.st_ino, current.st_dev, current.st_ctime_ns, current.st_nlink) != (
                    info.st_ino, info.st_dev, info.st_ctime_ns, 1):
                return 6
            os.replace(tmp, name, src_dir_fd=parent, dst_dir_fd=parent)
            tmp = None
    finally:
        if tmp:
            os.unlink(tmp, dir_fd=parent)
    sys.stdout.write(digest)
    return 0


try:
    sys.exit(main())
except (OSError, ValueError):
    sys.exit(3)
