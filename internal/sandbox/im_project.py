"""Fixed helper for the controlled IM project working copy.

The caller supplies only a relative file identifier. Every directory and file
is opened component by component with O_NOFOLLOW; links, hard links, special
files, traversal and oversized trees are rejected. No document content is
interpreted or executed.
"""

import errno
import fcntl
import hashlib
import json
import os
import stat
import sys


directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
file_flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
block_size = 64 << 10
unified = False
reserved = {b"input", b".skills", b"output", b"project", b".git", b"tmp"}


def prepare_workspace(root):
    parent, name = lock_parent(root, exclusive=True)
    try:
        fd, _ = open_root_from_parent(parent, name)
        try:
            # Fixed, create-only shell alias on fresh tmpfs. No path supplied
            # by a caller is used to create or follow a link.
            os.symlink(b".", b"project", dir_fd=fd)
            sys.stdout.write("ready")
        finally:
            os.close(fd)
    finally:
        os.close(parent)


class ConflictError(Exception):
    pass


class CapacityError(Exception):
    pass


def identity(info):
    return (info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns,
            info.st_ctime_ns, info.st_nlink, info.st_mode)


def validate_relative(rel, max_path):
    if not isinstance(rel, bytes) or not rel or len(rel) > max_path or b"\\" in rel or b"\x00" in rel:
        raise ValueError("invalid relative path")
    if rel.startswith(b"/") or rel.endswith(b"/"):
        raise ValueError("invalid relative path")
    try:
        text = rel.decode("utf-8")
    except UnicodeDecodeError:
        raise ValueError("invalid relative path") from None
    if any(ord(char) < 32 or ord(char) == 127 for char in text):
        raise ValueError("invalid relative path")
    parts = rel.split(b"/")
    if any(not part or part in (b".", b"..") or len(part) > 255 or part.lower() == b".git"
           for part in parts):
        raise ValueError("invalid relative path")
    if unified and parts[0].lower() in reserved:
        raise ValueError("reserved workspace path")
    return parts


def open_parent(path):
    if not isinstance(path, bytes) or not path.startswith(b"/"):
        raise ValueError("invalid root")
    parts = path.split(b"/")[1:]
    if not parts or any(not part or part in (b".", b"..") for part in parts):
        raise ValueError("invalid root")
    fd = os.open(b"/", directory_flags)
    try:
        for part in parts[:-1]:
            child = os.open(part, directory_flags, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd, parts[-1]
    except BaseException:
        os.close(fd)
        raise


def lock_parent(root, exclusive):
    parent, name = open_parent(root)
    try:
        fcntl.flock(parent, fcntl.LOCK_EX if exclusive else fcntl.LOCK_SH)
    except BaseException:
        os.close(parent)
        raise
    return parent, name


def open_root_from_parent(parent, name, create=False):
    try:
        return os.open(name, directory_flags, dir_fd=parent), False
    except FileNotFoundError:
        if not create:
            raise
    try:
        os.mkdir(name, 0o700, dir_fd=parent)
    except FileExistsError:
        return os.open(name, directory_flags, dir_fd=parent), False
    try:
        return os.open(name, directory_flags, dir_fd=parent), True
    except BaseException:
        try:
            os.rmdir(name, dir_fd=parent)
        except OSError:
            pass
        raise


def duplicate_dir(fd):
    return os.dup(fd)


def open_relative_dir(root_fd, parts, create=False, created=None):
    fd = duplicate_dir(root_fd)
    try:
        for index, part in enumerate(parts):
            if create:
                try:
                    os.mkdir(part, 0o700, dir_fd=fd)
                except FileExistsError:
                    pass
                else:
                    if created is not None:
                        created.append(parts[:index + 1])
            child = os.open(part, directory_flags, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise


def cleanup_created(parent_fd, root_name, root_fd, created_root, created_dirs):
    if root_fd is not None:
        for prefix in reversed(created_dirs):
            try:
                parent = open_relative_dir(root_fd, prefix[:-1], create=False)
                try:
                    os.rmdir(prefix[-1], dir_fd=parent)
                except OSError:
                    pass
                finally:
                    os.close(parent)
            except OSError:
                pass
    if created_root:
        try:
            os.rmdir(root_name, dir_fd=parent_fd)
        except OSError:
            pass


def inventory(root_fd, max_entries, max_depth, max_file, max_total, max_path):
    if unified and os.readlink(b"project", dir_fd=root_fd) != b".":
        raise ValueError("workspace alias changed")
    files = []
    entries = 0
    total = 0

    def walk(parent, prefix, depth):
        nonlocal entries, total
        with os.scandir(parent) as children:
            for entry in children:
                name = os.fsencode(entry.name)
                if unified and not prefix and name in reserved:
                    if name != b"project":
                        info = os.stat(name, dir_fd=parent, follow_symlinks=False)
                        if not stat.S_ISDIR(info.st_mode):
                            raise ValueError("invalid reserved directory")
                    continue
                entries += 1
                if entries > max_entries:
                    raise CapacityError("project entry limit")
                if b"/" in name or name in (b"", b".", b"..", b"\x00"):
                    raise ValueError("invalid entry")
                rel = name if not prefix else prefix + b"/" + name
                if len(rel) > max_path:
                    raise CapacityError("project path limit")
                validate_relative(rel, max_path)
                info = os.stat(name, dir_fd=parent, follow_symlinks=False)
                if stat.S_ISDIR(info.st_mode):
                    if depth >= max_depth:
                        raise CapacityError("project depth limit")
                    child = os.open(name, directory_flags, dir_fd=parent)
                    try:
                        walk(child, rel, depth + 1)
                    finally:
                        os.close(child)
                elif stat.S_ISREG(info.st_mode):
                    if info.st_nlink != 1:
                        raise ValueError("hard link rejected")
                    if info.st_size > max_file:
                        raise CapacityError("project file limit")
                    total += info.st_size
                    if total > max_total:
                        raise CapacityError("project total limit")
                    files.append((rel, info.st_size, identity(info)))
                else:
                    raise ValueError("non-regular entry rejected")

    walk(root_fd, b"", 0)
    files.sort(key=lambda item: item[0])
    return files, entries, total


def hash_relative(root_fd, rel, max_file, expected_identity=None):
    parts = validate_relative(rel, 1 << 20)
    parent = open_relative_dir(root_fd, parts[:-1], create=False)
    try:
        fd = os.open(parts[-1], file_flags, dir_fd=parent)
    finally:
        os.close(parent)
    try:
        before = os.fstat(fd)
        if (not stat.S_ISREG(before.st_mode) or before.st_nlink != 1 or
                before.st_size > max_file or
                (expected_identity is not None and identity(before) != expected_identity)):
            raise ValueError("untrusted project file")
        digest = hashlib.sha256()
        left = before.st_size
        while left:
            chunk = os.read(fd, min(block_size, left))
            if not chunk:
                raise ValueError("short project file")
            digest.update(chunk)
            left -= len(chunk)
        if os.read(fd, 1):
            raise ValueError("project file grew")
        after = os.fstat(fd)
        if identity(after) != identity(before):
            raise ValueError("project file changed")
        return digest.hexdigest(), before.st_size
    finally:
        os.close(fd)


def canonical_digest(files):
    digest = hashlib.sha256()
    for rel, size, sha in files:
        digest.update(b"%d:%s:%d:%s\n" % (len(rel), rel, size, sha.encode("ascii")))
    return digest.hexdigest()


def inspect(root, max_entries, max_depth, max_path, max_file, max_total, max_manifest):
    try:
        parent_fd, root_name = lock_parent(root, exclusive=False)
    except FileNotFoundError:
        empty = hashlib.sha256().hexdigest()
        sys.stdout.write(json.dumps({
            "present": False, "digest": empty, "total_bytes": 0, "files": [],
        }, ensure_ascii=True, separators=(",", ":"), sort_keys=True))
        return
    root_fd = None
    try:
        try:
            root_fd, _ = open_root_from_parent(parent_fd, root_name, create=False)
        except FileNotFoundError:
            empty = hashlib.sha256().hexdigest()
            sys.stdout.write(json.dumps({
                "present": False, "digest": empty, "total_bytes": 0, "files": [],
            }, ensure_ascii=True, separators=(",", ":"), sort_keys=True))
            return
        before, _, total = inventory(root_fd, max_entries, max_depth, max_file, max_total, max_path)
        hashed = []
        for rel, size, info in before:
            sha, actual_size = hash_relative(root_fd, rel, max_file, info)
            if actual_size != size:
                raise ValueError("project file changed")
            hashed.append((rel, size, sha))
        after, _, after_total = inventory(root_fd, max_entries, max_depth, max_file, max_total, max_path)
        if after != before or after_total != total:
            raise ValueError("project tree changed")
        files = [
            {"path": rel.decode("utf-8"), "size": size, "sha256": sha}
            for rel, size, sha in hashed
        ]
        encoded = json.dumps({
            "present": True,
            "digest": canonical_digest(hashed),
            "total_bytes": total,
            "files": files,
        }, ensure_ascii=True, separators=(",", ":"), sort_keys=True)
        if len(encoded.encode("ascii")) > max_manifest:
            raise CapacityError("project manifest limit")
        sys.stdout.write(encoded)
    finally:
        if root_fd is not None:
            os.close(root_fd)
        os.close(parent_fd)


def drain_stdin(limit):
    remaining = limit
    while remaining > 0:
        chunk = sys.stdin.buffer.read(min(block_size, remaining))
        if not chunk:
            break
        remaining -= len(chunk)


def restore(root, rel, expected, size, max_entries, max_depth, max_path, max_file, max_total,
            replace=False, previous=""):
    if size < 0 or len(expected) != 64 or expected.lower() != expected:
        raise ValueError("invalid restore request")
    if size > max_file:
        raise CapacityError("project file limit")
    try:
        bytes.fromhex(expected)
    except ValueError:
        raise ValueError("invalid restore request") from None
    parts = validate_relative(rel, max_path)
    if len(parts) - 1 > max_depth:
        raise CapacityError("project depth limit")
    parent_fd = None
    root_name = None
    root_fd = None
    target_parent = None
    target_created = False
    created_root = False
    created_dirs = []
    success = False
    try:
        parent_fd, root_name = lock_parent(root, exclusive=True)
        root_fd, created_root = open_root_from_parent(parent_fd, root_name, create=True)
        files, entries, total = inventory(
            root_fd, max_entries, max_depth, max_file, max_total, max_path
        )
        missing_dirs = 0
        missing = False
        probe = duplicate_dir(root_fd)
        try:
            for part in parts[:-1]:
                if missing:
                    missing_dirs += 1
                    continue
                try:
                    child = os.open(part, directory_flags, dir_fd=probe)
                except FileNotFoundError:
                    missing = True
                    missing_dirs += 1
                    continue
                os.close(probe)
                probe = child
        finally:
            os.close(probe)
        old = next((item for item in files if item[0] == rel), None) if replace else None
        if previous and (not old or hash_relative(root_fd, rel, max_file, old[2])[0] != previous):
            raise ConflictError("project file changed before edit")
        if old:
            entries -= 1
            total -= old[1]
        if entries + missing_dirs + 1 > max_entries:
            raise CapacityError("project entry limit")
        if total + size > max_total:
            raise CapacityError("project total limit")
        target_parent = open_relative_dir(root_fd, parts[:-1], create=True, created=created_dirs)
        # Replace only a verified regular file. Never truncate a model-controlled
        # inode. Restore and first creation retain create-only semantics.
        name = b".write-" + os.urandom(16).hex().encode("ascii") if old else parts[-1]
        try:
            fd = os.open(
                name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                0o600, dir_fd=target_parent,
            )
        except FileExistsError:
            raise FileExistsError("project path exists") from None
        target_created = True
        try:
            digest = hashlib.sha256()
            left = size
            with os.fdopen(fd, "wb", buffering=0) as target:
                while left:
                    chunk = sys.stdin.buffer.read(min(block_size, left))
                    if not chunk:
                        raise ValueError("short project input")
                    target.write(chunk)
                    digest.update(chunk)
                    left -= len(chunk)
            if sys.stdin.buffer.read(1):
                raise ValueError("extra project input")
            if digest.hexdigest() != expected:
                raise ValueError("project digest mismatch")
            staged = b"/".join(parts[:-1] + [name])
            actual, _ = hash_relative(root_fd, staged, max_file)
            if actual != expected:
                raise ValueError("project verification failed")
            if old:
                current = os.stat(parts[-1], dir_fd=target_parent, follow_symlinks=False)
                if identity(current) != old[2]:
                    raise ValueError("project file changed before replacement")
                os.replace(name, parts[-1], src_dir_fd=target_parent, dst_dir_fd=target_parent)
            target_created = False
            success = True
            sys.stdout.write(expected)
        finally:
            if target_created:
                try:
                    os.unlink(name, dir_fd=target_parent)
                except FileNotFoundError:
                    pass
    finally:
        if target_parent is not None:
            os.close(target_parent)
        if not success and parent_fd is not None:
            cleanup_created(parent_fd, root_name, root_fd, created_root, created_dirs)
        if root_fd is not None:
            os.close(root_fd)
        if parent_fd is not None:
            os.close(parent_fd)


def read(root, rel, expected, size, max_path, max_file):
    working = expected is None
    if not working and (size < 0 or len(expected) != 64 or expected.lower() != expected):
        raise ValueError("invalid read request")
    if size > max_file:
        raise CapacityError("project file limit")
    try:
        if not working:
            bytes.fromhex(expected)
    except ValueError:
        raise ValueError("invalid read request") from None
    parts = validate_relative(rel, max_path)
    parent_fd, root_name = lock_parent(root, exclusive=False)
    try:
        root_fd, _ = open_root_from_parent(parent_fd, root_name, create=False)
        try:
            parent = open_relative_dir(root_fd, parts[:-1], create=False)
            try:
                fd = os.open(parts[-1], file_flags, dir_fd=parent)
            finally:
                os.close(parent)
            try:
                before = os.fstat(fd)
                if working:
                    if before.st_size > size:
                        raise CapacityError("project file limit")
                    size = before.st_size
                if (not stat.S_ISREG(before.st_mode) or before.st_nlink != 1 or
                        before.st_size != size):
                    raise ValueError("project file metadata mismatch")
                digest = hashlib.sha256()
                left = size
                while left:
                    chunk = os.read(fd, min(block_size, left))
                    if not chunk:
                        raise ValueError("short project file")
                    sys.stdout.buffer.write(chunk)
                    digest.update(chunk)
                    left -= len(chunk)
                if os.read(fd, 1):
                    raise ValueError("project file grew")
                after = os.fstat(fd)
                if identity(after) != identity(before) or (not working and digest.hexdigest() != expected):
                    raise ValueError("project file changed")
                if working:
                    sys.stdout.buffer.write(digest.hexdigest().encode("ascii"))
                sys.stdout.buffer.flush()
            finally:
                os.close(fd)
        finally:
            os.close(root_fd)
    finally:
        os.close(parent_fd)


def main():
    root = os.fsencode(sys.argv[1])
    global unified
    action = sys.argv[2]
    unified = action.startswith("unified-")
    if unified:
        action = action[len("unified-"):]
    drain_limit = 0
    try:
        if unified and action == "prepare":
            prepare_workspace(root)
        elif action == "inspect":
            values = list(map(int, sys.argv[3:9]))
            inspect(root, *values)
        elif action in ("restore", "write"):
            rel = os.fsencode(sys.argv[3])
            expected = sys.argv[4]
            drain_limit = int(sys.argv[5]) + 1
            values = list(map(int, sys.argv[5:11]))
            if action == "write":
                restore(root, rel, expected, *values, replace=True, previous=sys.argv[11])
            else:
                restore(root, rel, expected, *values)
        elif action == "working-stat":
            rel = os.fsencode(sys.argv[3])
            validate_relative(rel, int(sys.argv[5]))
            parent, name = lock_parent(root, exclusive=False)
            try:
                fd, _ = open_root_from_parent(parent, name)
                try:
                    digest, size = hash_relative(fd, rel, int(sys.argv[4]))
                    sys.stdout.write(json.dumps({"size": size, "sha256": digest}))
                finally:
                    os.close(fd)
            finally:
                os.close(parent)
        elif action == "working-read":
            read(root, os.fsencode(sys.argv[3]), None, *map(int, sys.argv[4:7]))
        elif action == "read":
            rel = os.fsencode(sys.argv[3])
            expected = sys.argv[4]
            values = list(map(int, sys.argv[5:8]))
            read(root, rel, expected, *values)
        else:
            raise ValueError("unknown action")
    except ConflictError:
        drain_stdin(drain_limit)
        raise SystemExit(6) from None
    except FileExistsError:
        if action in ("restore", "write"):
            drain_stdin(drain_limit)
        raise SystemExit(5) from None
    except CapacityError:
        if action in ("restore", "write"):
            drain_stdin(drain_limit)
        raise SystemExit(4) from None
    except OSError as exc:
        if action in ("restore", "write"):
            drain_stdin(drain_limit)
        if exc.errno in (errno.ENOSPC, errno.EDQUOT):
            raise SystemExit(4) from None
        raise SystemExit(3) from None
    except (ValueError, UnicodeError):
        if action in ("restore", "write"):
            drain_stdin(drain_limit)
        raise SystemExit(3) from None


if __name__ == "__main__":
    main()
