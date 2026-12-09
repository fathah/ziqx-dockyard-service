"""Pin and run the migrator independently of the Dockyard daemon."""
import errno
import hashlib
import json
import os
import platform
import re
import ssl
import stat
import sys
import tempfile
from pathlib import Path

# Desktop prepends release_asset.py to the single SSH bootstrap command.
if "fetch_release_asset" not in globals():
    from release_asset import fetch_release_asset, ReleaseUnavailable, ReleaseMismatch

MANAGED = Path("/usr/local/lib/dockyard-migrators")
STANDARD = Path("/usr/local/bin/dockyard-migrator")
POLICY = Path("/etc/dockyard/config.json")
MAX_BINARY = 32 << 20


class Blocked(Exception):
    pass


def trusted(path, directory=False):
    # Check every component before following a path as root.
    for parent in reversed(path.parents):
        info = parent.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid or info.st_mode & 0o022:
            raise Blocked("MIGRATION_HOST_UNSAFE")
    info = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    if not kind(info.st_mode) or info.st_uid or info.st_mode & 0o022:
        raise Blocked("MIGRATION_HOST_UNSAFE")
    return info


def identity(server, key, pin):
    trusted(POLICY)
    cfg = json.loads(POLICY.read_bytes())
    cert = Path(cfg["tls_cert"])
    if not cert.is_absolute() or ".." in cert.parts:
        raise Blocked("MIGRATION_IDENTITY")
    trusted(cert)
    first = cert.read_text().split("-----END CERTIFICATE-----", 1)[0] + "-----END CERTIFICATE-----"
    if cfg["server_id"] != server or hashlib.sha256(ssl.PEM_cert_to_DER_cert(first)).hexdigest() != pin:
        raise Blocked("MIGRATION_IDENTITY")
    grants = {"deploy.read", "deploy.environment", "compose.admin"}
    if not any(k.get("id") == key and "*" in k.get("projects", []) and
               grants.issubset(k.get("scopes", [])) for k in cfg["keys"]):
        raise Blocked("MIGRATION_ACCESS_REQUIRED")


def matches(path, expected):
    try:
        st = trusted(path)
    except FileNotFoundError:
        return False
    if not st.st_mode & 0o100 or st.st_size > MAX_BINARY:
        return False
    with path.open("rb") as f:
        h = hashlib.sha256()
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest() == expected


def install(expected, commit):
    if not re.fullmatch(r"[a-f0-9]{40}", commit):
        raise Blocked("MIGRATION_REQUEST_INVALID")
    trusted(MANAGED.parent, directory=True)
    MANAGED.mkdir(mode=0o700, exist_ok=True)
    trusted(MANAGED, directory=True)
    target = MANAGED / expected
    # Concurrent installs may publish only complete, identical binaries.
    with tempfile.NamedTemporaryFile(dir=MANAGED) as f:
        try:
            fetch_release_asset(commit, "dockyard-migrator", expected, f, MAX_BINARY)
        except ReleaseUnavailable:
            raise Blocked("MIGRATION_DOWNLOAD_FAILED")
        except ReleaseMismatch:
            raise Blocked("MIGRATION_BINARY_INVALID")
        f.flush()
        os.fchmod(f.fileno(), 0o700)
        os.fsync(f.fileno())
        try:
            os.link(f.name, target)
        except FileExistsError:
            pass
    if not matches(target, expected):
        raise Blocked("MIGRATION_BINARY_INVALID")
    fd = os.open(MANAGED, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)
    return target


def edit_folder_compose(config, folder, filename, expected, stream):
    import fcntl
    import sqlite3
    import subprocess
    from contextlib import closing

    names = [base + suffix for base in ("compose", "docker-compose")
             for suffix in (".yml", ".yaml", ".override.yml", ".override.yaml")]
    dotenv = filename == ".env"
    missing = dotenv and expected == "absent"
    if (not re.fullmatch(r"[a-z][a-z0-9-]{0,47}", folder) or (not dotenv and filename not in names) or
            ".override." in filename or (expected != "read" and not missing and not re.fullmatch("[a-f0-9]{64}", expected))):
        raise Blocked("MIGRATION_REQUEST_INVALID")
    directory = Path(config["projects_root"]) / folder
    state = Path(config["state_dir"])
    for path in (directory, state):
        if not path.is_absolute() or ".." in path.parts:
            raise Blocked("MIGRATION_FILE_UNSAFE")
        trusted(path, directory=True)
    lock = os.open(state, os.O_RDONLY | os.O_DIRECTORY)
    try:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Blocked("PROJECT_BUSY")
        database = state / "state.db"
        trusted(database)
        with closing(sqlite3.connect(database.as_uri() + "?mode=ro", uri=True, timeout=2)) as conn:
            for (data,) in conn.execute("SELECT data FROM projects"):
                project = json.loads(data)
                if folder in (project["id"], project.get("storage_folder"),
                              (project.get("adoption") or {}).get("source_name")):
                    raise Blocked("FOLDER_COMPOSE_IN_USE")
        result = subprocess.run(
            ["docker", "--host", "unix:///var/run/docker.sock", "ps", "-aq", "--filter",
             "label=com.docker.compose.project.working_dir=" + str(directory)],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=15,
        )
        if result.returncode:
            raise Blocked("FOLDER_COMPOSE_DOCKER")
        if result.stdout.strip():
            raise Blocked("FOLDER_COMPOSE_IN_USE")
        manifests = [name for name in names if os.path.lexists(directory / name)]
        if len(manifests) != 1 or ".override." in manifests[0] or (not dotenv and manifests[0] != filename):
            raise Blocked("MIGRATION_SOURCE_CHANGED")
        path = directory / filename
        info = trusted(path) if not dotenv or os.path.lexists(path) else None
        limit = 64 << 10
        if info and (info.st_nlink != 1 or info.st_size > limit):
            raise Blocked("MIGRATION_FILE_UNSAFE")
        data = path.read_bytes() if info else b""
        digest = hashlib.sha256(data).hexdigest() if info else "absent"
        if expected == "read":
            return {"compose": data.decode("utf-8"), "sha256": digest}
        if expected != digest:
            raise Blocked("FOLDER_COMPOSE_CHANGED")
        new = stream.read(limit + 1)
        if len(new) > limit or (not new.decode("utf-8").strip() and not dotenv) or b"\x00" in new:
            raise Blocked("FOLDER_COMPOSE_INVALID")
        fd, candidate = tempfile.mkstemp(prefix=".dockyard-compose-", dir=directory)
        try:
            with os.fdopen(fd, "wb") as output:
                output.write(new)
                output.flush()
                if info:
                    os.fchown(output.fileno(), info.st_uid, info.st_gid)
                os.fchmod(output.fileno(), 0o600 if dotenv else stat.S_IMODE(info.st_mode))
                os.fsync(output.fileno())
            if info:
                if path.lstat().st_ctime_ns != info.st_ctime_ns or hashlib.sha256(path.read_bytes()).hexdigest() != expected:
                    raise Blocked("FOLDER_COMPOSE_CHANGED")
                os.replace(candidate, path)
            else:
                try:
                    os.link(candidate, path)
                except FileExistsError:
                    raise Blocked("FOLDER_COMPOSE_CHANGED")
            parent = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(parent)
            finally:
                os.close(parent)
        finally:
            Path(candidate).unlink(missing_ok=True)
        return {"compose": new.decode("utf-8"), "sha256": hashlib.sha256(new).hexdigest()}
    finally:
        os.close(lock)


def capture_folder(argv, state, output):
    """Finish the release helper's integrity checks locally before starting SSH delivery."""
    import shutil
    import subprocess

    with tempfile.TemporaryFile(dir=state) as archive, tempfile.TemporaryFile(dir=state) as diagnostic:
        for attempt in range(2):
            with subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=diagnostic) as child:
                try:
                    with child.stdout as stream:
                        while chunk := stream.read(1 << 20):
                            fs = os.fstatvfs(archive.fileno())
                            reserve = max(256 << 20, fs.f_blocks * fs.f_frsize // 20)
                            if fs.f_bavail * fs.f_frsize < reserve + len(chunk):
                                raise Blocked("MIGRATION_FOLDER_SOURCE_SPACE")
                            archive.write(chunk)
                    archive.flush()
                except BaseException:
                    child.terminate()
                    raise
                status = child.wait()
            if status == 0:
                archive.seek(0)
                shutil.copyfileobj(archive, output, length=1 << 20)
                return

            diagnostic.seek(0)
            code = diagnostic.read(256).strip()
            if code != b"MIGRATION_SOURCE_CHANGED":
                raise Blocked(code.decode("ascii") if re.fullmatch(rb"[A-Z][A-Z0-9_]{1,95}", code)
                              else "MIGRATION_UNAVAILABLE")
            if attempt == 1:
                raise Blocked("MIGRATION_FOLDER_CAPTURE_CHANGED")
            for stream in (archive, diagnostic):
                stream.seek(0)
                stream.truncate()


def folder_upload(mode, server, selection):
    """Stage encrypted-in-transit SFTP bytes privately, then feed the pinned helper."""
    import time

    apply = mode == "db-folder-upload-apply"
    if len(selection) != (8 if apply else 7) or selection[1] != server:
        raise Blocked("MIGRATION_REQUEST_INVALID")
    ticket = selection[6]
    if not re.fullmatch(r"[a-f0-9]{32}", ticket) or (apply and not re.fullmatch(r"[a-f0-9]{64}", selection[7])):
        raise Blocked("MIGRATION_REQUEST_INVALID")
    state = Path(json.loads(POLICY.read_bytes())["state_dir"])
    if not state.is_absolute() or ".." in state.parts:
        raise Blocked("MIGRATION_HOST_UNSAFE")
    trusted(state, directory=True)
    directory = state / "migration-folder-uploads"
    directory.mkdir(mode=0o700, exist_ok=True)
    if trusted(directory, directory=True).st_mode & 0o077:
        raise Blocked("MIGRATION_HOST_UNSAFE")
    path = directory / ticket
    if not apply:
        # A terminated desktop may leave an unfinished private file behind.
        cutoff = time.time() - 86400
        for entry in directory.iterdir():
            if re.fullmatch(r"[a-f0-9]{32}", entry.name):
                try:
                    if entry.lstat().st_mtime < cutoff:
                        entry.unlink(missing_ok=True)
                except FileNotFoundError:
                    pass
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        os.close(fd)
        print(json.dumps(str(path)))
        return
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as packet:
        st = os.fstat(packet.fileno())
        if not stat.S_ISREG(st.st_mode) or st.st_uid or st.st_nlink != 1 or st.st_mode & 0o077:
            raise Blocked("MIGRATION_HOST_UNSAFE")
        path.unlink()
        checksum = hashlib.sha256()
        for chunk in iter(lambda: packet.read(1 << 20), b""):
            checksum.update(chunk)
        if checksum.hexdigest() != selection[7]:
            raise Blocked("MIGRATION_FOLDER_UPLOAD_CHECKSUM")
        packet.seek(0)
        os.dup2(packet.fileno(), 0)


def saved_folder(mode, path, server, key, selection):
    """Rehash the selected saved capture on the destination using its original inventory."""
    import subprocess

    source, dest, project, service, release = selection[:5]
    if dest != server or len(selection) != (6 if mode == "db-folder-confirm" else 5):
        raise Blocked("MIGRATION_REQUEST_INVALID")
    state = Path(json.loads(POLICY.read_bytes())["state_dir"])
    if not state.is_absolute() or ".." in state.parts:
        raise Blocked("MIGRATION_HOST_UNSAFE")
    trusted(state, directory=True)
    fields = ("source", "destination", "project", "release")
    match = (source, dest, project, release)
    token = hashlib.sha256(json.dumps(match).encode()).hexdigest()
    record = state / (".folder-backup-" + token)
    if mode == "db-folder-confirm":
        head = json.loads(sys.stdin.buffer.readline(16384))
    else:
        # Older helpers (including the Terminal launcher) recorded installed copies here.
        candidates = []
        for item in [record, *state.glob(".project-folder-*")]:
            if item != record and not re.fullmatch(r"\.project-folder-[0-9a-f]{64}", item.name):
                continue
            try:
                st = trusted(item)
            except FileNotFoundError:
                continue
            if st.st_mode & 0o077 or st.st_size > 16384:
                raise Blocked("MIGRATION_HOST_UNSAFE")
            data = json.loads(item.read_bytes())
            if tuple(data.get(k) for k in fields) == match:
                candidates.append((st.st_mtime_ns, item.name, data))
        if not candidates:
            print("null")
            return
        head = max(candidates, key=lambda item: item[:2])[2]
    if tuple(head.get(k) for k in fields) != match:
        raise Blocked("MIGRATION_IDENTITY")
    digest = head["config_digest"]
    if mode == "db-folder-confirm" and (head["service"] != service or digest != selection[5]):
        raise Blocked("MIGRATION_IDENTITY")
    base = [str(path), "-server", server, "-key", key, "-source", source, "-destination", dest,
            "-project", project, "-service", head["service"], "-digest", digest, "-operation"]
    def checked(argv, payload=None):
        proc = subprocess.run(argv, input=payload, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        if proc.returncode:
            code = proc.stderr.strip()
            raise Blocked(code.decode() if re.fullmatch(rb"[A-Z][A-Z0-9_]{1,95}", code) else "MIGRATION_VERIFY_FAILED")
        return json.loads(proc.stdout)
    verified = checked([*base, "db-folder-verify", "-release", release], json.dumps(head).encode())
    if mode == "db-folder-confirm":
        with tempfile.NamedTemporaryFile(dir=state, delete=False) as tmp:
            try:
                tmp.write(json.dumps(verified).encode())
                tmp.flush()
                os.fsync(tmp.fileno())
                os.replace(tmp.name, record)
            finally:
                Path(tmp.name).unlink(missing_ok=True)
        print(json.dumps(verified))
    else:
        cfg = (checked([*base, "verify"]) if digest != "folder" else
               dict(source=source, destination=dest, project=project, service=head["service"],
                    release=release, digest=digest, files=[]))
        print(json.dumps(dict(**cfg, folder_copy=verified)))


def main(args):
    mode, digest, server, key, pin, *selection = args
    if mode == "folder-compose":
        identity(server, key, pin)
        if len(selection) != 3:
            raise Blocked("MIGRATION_REQUEST_INVALID")
        print(json.dumps(edit_folder_compose(json.loads(POLICY.read_bytes()), *selection, sys.stdin.buffer)))
        return
    volume_ops = {"volume-plan", "volume-scan", "volume-export", "volume-stage", "volume-verify"}
    db_ops = {
        "db-sources": [], "db-catalog": ["-endpoint"], "db-dumps": [],
        "db-export": ["-endpoint", "-digest"], "db-stage": ["-endpoint", "-digest"],
        "db-targets": ["-archive"], "db-restore": ["-archive", "-endpoint", "-cluster", "-database-hex"],
        "db-setup-plan": ["-archive", "-service", "-digest"],
        "db-setup-apply": ["-archive", "-service", "-digest", "-db-service", "-approval"],
    }
    db_ops["db-folder-config"] = ["-service", "-release"]
    db_ops.update({op: ["-service", "-release", "-digest"] for op in
                   ("db-folder-scan", "db-folder-export", "db-folder-stage", "db-folder-verify")})
    mongo = ["-service", "-digest", "-db-service", "-database-hex", "-endpoint"]
    db_ops.update({"db-mongo-catalog": ["-db-service"], "db-mongo-plan": mongo,
                   "db-mongo-export": mongo + ["-approval"], "db-mongo-import": mongo + ["-approval"]})
    target_flags = ["-archive", "-endpoint", "-cluster", "-database-hex"]
    db_ops.update({"db-cut-" + op: [] for op in ("control", "status", "state", "bind", "freeze", "frozen", "promote", "refreeze", "reverse-target", "reopen", "plan", "apply", "check", "export", "project", "health")})
    db_ops["db-cut-target"] = target_flags
    db_ops.update({"db-sync-plan": target_flags, "db-sync-apply": target_flags,
                   "db-sync-export": [], "db-sync-check": []})
    browse_ops = {"browse-instances": [], "browse-catalog": ["-endpoint"],
                  "browse-tables": ["-endpoint", "-digest"],
                  "browse-rows": ["-endpoint", "-digest", "-relation", "-offset", "-column-offset"]}
    browse_ops["browse-cell"] = browse_ops["browse-rows"] + ["-row-version"]
    browse_ops.update({mode.replace("browse-", "browse-project-", 1): ["-project", *args] for mode, args in list(browse_ops.items())})
    browse_ops["browse-project-backup"] = ["-project", "-endpoint", "-digest"]
    browse_ops.update({"app-plan": ["-project"], "app-prepare": ["-project", "-approval"]})
    upload_ops = {"db-folder-upload-start", "db-folder-upload-apply"}
    if mode not in {"db-folder-confirm", "db-folder-saved"} | upload_ops | volume_ops | db_ops.keys() | browse_ops.keys() | {"check", "setup", "fingerprint", "export", "stage", "verify"} or not all(
        re.fullmatch(r"[0-9a-f]{64}", v) for v in (pin, digest)
    ):
        raise Blocked("MIGRATION_REQUEST_INVALID")
    if os.geteuid() or platform.system() != "Linux" or platform.machine() != "x86_64":
        raise Blocked("MIGRATION_HOST_UNSUPPORTED")
    identity(server, key, pin)
    path = next((p for p in (MANAGED / digest, STANDARD) if matches(p, digest)), None)
    if mode == "setup":
        if len(selection) != 1 or not re.fullmatch(r"[a-f0-9]{40}", selection[0]):
            raise Blocked("MIGRATION_REQUEST_INVALID")
        if path is None:
            try:
                path = install(digest, selection[0])
            except OSError:
                raise Blocked("MIGRATION_INSTALL_STORAGE")
    if path is None:
        if mode == "check":
            print(json.dumps({"state": "setup_required", "server": server}))
            return
        raise Blocked("MIGRATION_HELPER_REQUIRED")
    if mode in {"db-folder-confirm", "db-folder-saved"}:
        saved_folder(mode, path, server, key, selection)
        return
    if mode in upload_ops:
        folder_upload(mode, server, selection)
        if mode == "db-folder-upload-start":
            return
        mode = "db-folder-stage"
        selection = selection[:6]
    op = "ready" if mode in {"check", "setup"} else mode
    argv = [str(path), "-operation", op, "-server", server, "-key", key]
    if op != "ready":
        flags = ["-source", "-destination", "-project"]
        if mode in browse_ops:
            flags = browse_ops[mode]
        elif mode in db_ops:
            flags.extend(db_ops[mode])
        else:
            flags.append("-service")
            if mode in volume_ops:
                flags.append("-release")
            if mode not in {"fingerprint", "volume-plan"}:
                flags.append("-digest")
        if len(selection) != len(flags):
            raise Blocked("MIGRATION_REQUEST_INVALID")
        for flag, value in zip(flags, selection):
            argv.extend([flag, value])
    if mode == "db-folder-export":
        cfg = json.loads(POLICY.read_bytes())
        state = Path(cfg["state_dir"])
        if not state.is_absolute() or ".." in state.parts or state.is_relative_to(Path(cfg["projects_root"])):
            raise Blocked("MIGRATION_HOST_UNSAFE")
        trusted(state, directory=True)
        try:
            capture_folder(argv, state, sys.stdout.buffer)
        except OSError as exc:
            if exc.errno in (errno.ENOSPC, errno.EDQUOT):
                raise Blocked("MIGRATION_FOLDER_SOURCE_SPACE")
            raise
        return
    os.execv(path, argv)


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except Blocked as exc:
        sys.exit(str(exc))
    except (OSError, ValueError, KeyError, TypeError):
        sys.exit("MIGRATION_UNAVAILABLE")
