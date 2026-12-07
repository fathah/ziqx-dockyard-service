"""Runs only inside the pinned, networkless volume worker. stdout is protocol data."""
import hashlib
import json
import os
import resource
import stat
import struct
import subprocess
import sys

ROOT = "/data"
PG_MARKERS = {b"PG_VERSION", b"pg_wal", b"pg_xlog", b"pg_control"}


class Blocked(Exception):
    def __init__(self, status):
        self.status = status


def field(h, data):
    h.update(struct.pack(">Q", len(data)))
    h.update(data)


def scan():
    tree = hashlib.sha256(b"dockyard-volume-v1")
    witness = hashlib.sha256()
    counts = {"bytes": 0, "entries": 0}
    links = {}
    linked_counts = {}
    rootdev = os.stat(ROOT).st_dev
    # Bind mounts may share their parent's device number. A folder archive
    # must not silently follow a mount into an external dataset.
    prefix = os.fsencode(ROOT.rstrip("/") + "/")
    with open("/proc/self/mountinfo", "rb") as mounts:
        if any(line.split()[4].startswith(prefix) for line in mounts):
            raise Blocked(43)

    def visit(parent, name, rel):
        before = os.stat(name, dir_fd=parent, follow_symlinks=False)
        mode = before.st_mode
        if before.st_dev != rootdev or not (stat.S_ISREG(mode) or stat.S_ISDIR(mode) or stat.S_ISLNK(mode)):
            raise Blocked(43)
        if name in (b"WiredTiger.wt", b"WiredTiger.turtle"):
            raise Blocked(47)
        if name in PG_MARKERS:
            raise Blocked(42)
        field(tree, rel)
        field(tree, str((mode, before.st_uid, before.st_gid, before.st_mtime_ns)).encode())
        field(witness, str((before.st_dev, before.st_ino, before.st_ctime_ns, before.st_nlink)).encode())
        counts["entries"] += 1
        # Keep the parent pinned even if the application renames a directory.
        path = b"/proc/self/fd/%d/" % parent + name
        attrs = sorted(os.fsencode(x) for x in os.listxattr(path, follow_symlinks=False))
        field(tree, str(len(attrs)).encode())
        for attr in attrs:
            if not (attr.startswith(b"user.") or attr in (b"system.posix_acl_access", b"system.posix_acl_default")):
                raise Blocked(43)
            field(tree, attr)
            field(tree, os.getxattr(path, attr, follow_symlinks=False))
        key = (before.st_dev, before.st_ino)
        if not stat.S_ISDIR(mode) and before.st_nlink > 1:
            if key in links:
                linked_counts[key] += 1
                field(tree, b"link")
                field(tree, links[key][0])
                return
            links[key] = (rel, before.st_nlink)
            linked_counts[key] = 1
        field(tree, b"entry")
        if stat.S_ISLNK(mode):
            field(tree, os.readlink(name, dir_fd=parent))
        else:
            flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
            if stat.S_ISDIR(mode):
                flags |= os.O_DIRECTORY
            fd = os.open(name, flags, dir_fd=parent)
            try:
                if not os.path.samestat(before, os.fstat(fd)):
                    raise Blocked(41)
                if stat.S_ISDIR(mode):
                    for child in sorted(os.fsencode(n) for n in os.listdir(fd)):
                        visit(fd, child, rel + b"/" + child)
                else:
                    h = hashlib.sha256()
                    size = 0
                    while chunk := os.read(fd, 1 << 20):
                        size += len(chunk)
                        h.update(chunk)
                    if size != before.st_size:
                        raise Blocked(41)
                    counts["bytes"] += size
                    field(tree, h.digest())
            finally:
                os.close(fd)
        after = os.stat(name, dir_fd=parent, follow_symlinks=False)
        if not os.path.samestat(before, after) or before.st_ctime_ns != after.st_ctime_ns:
            raise Blocked(41)

    parent = os.open(os.path.dirname(ROOT), os.O_RDONLY | os.O_DIRECTORY)
    try:
        visit(parent, os.fsencode(os.path.basename(ROOT)), b".")
    finally:
        os.close(parent)
    if any(linked_counts[k] != count for k, (_, count) in links.items()):
        raise Blocked(43)
    print(json.dumps({**counts, "digest": tree.hexdigest(), "witness": witness.hexdigest()}))


def restore(args, size, entries):
    if os.listdir(ROOT):
        raise Blocked(44)
    fs = os.statvfs(ROOT)
    reserve = max(256 << 20, fs.f_blocks * fs.f_frsize // 20)
    needed = size + entries * (fs.f_frsize + 512)
    if fs.f_bavail * fs.f_frsize < needed + reserve or (fs.f_files and fs.f_favail < entries + 64):
        raise Blocked(45)
    # A growing source must not expand a staged file beyond the scanned size.
    resource.setrlimit(resource.RLIMIT_FSIZE, (size, size))
    with subprocess.Popen(args, cwd=ROOT) as child:
        while True:
            try:
                code = child.wait(timeout=0.25)
                break
            except subprocess.TimeoutExpired:
                fs = os.statvfs(ROOT)
                if fs.f_bavail * fs.f_frsize < reserve or (fs.f_files and fs.f_favail < 64):
                    child.kill()
                    raise Blocked(45)
        if code:
            raise Blocked(46)
    # Make only the newly restored files/directories durable before readback.
    for _, _, names, parent in os.fwalk(ROOT, topdown=False):
        for name in names:
            if stat.S_ISREG(os.stat(name, dir_fd=parent, follow_symlinks=False).st_mode):
                fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=parent)
                try:
                    os.fsync(fd)
                finally:
                    os.close(fd)
        os.fsync(parent)


def main():
    os.nice(10)
    mode = sys.argv[1]
    if mode == "scan":
        return scan()
    flags = ["--numeric-owner", "--acls", "--xattrs", "--xattrs-include=user.*"]
    if mode == "export":
        opts = ["--format=pax", "--sort=name", "--one-file-system", "--sparse", "-cf", "-", "."]
    elif mode == "restore":
        opts = ["--same-owner", "--same-permissions", "--delay-directory-restore", "-xpf", "-"]
        return restore(["/usr/bin/tar", *flags, *opts], *map(int, sys.argv[2:]))
    else:
        raise Blocked(43)
    os.chdir(ROOT)
    os.execv("/usr/bin/tar", ["tar", *flags, *opts])


if __name__ == "__main__":
    try:
        main()
    except Blocked as e:
        sys.exit(e.status)
    except (OSError, ValueError, RecursionError):
        sys.exit(43)
