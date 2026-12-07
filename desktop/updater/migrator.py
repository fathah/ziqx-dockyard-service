"""Pin and run the migrator independently of the Dockyard daemon."""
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


def install(expected, stream):
    trusted(MANAGED.parent, directory=True)
    MANAGED.mkdir(mode=0o700, exist_ok=True)
    trusted(MANAGED, directory=True)
    target = MANAGED / expected
    # No rename over an existing helper. Concurrent installers can publish only
    # the identical verified bytes. Failed uploads never become executable.
    with tempfile.NamedTemporaryFile(dir=MANAGED) as f:
        h = hashlib.sha256()
        size = 0
        while chunk := stream.read(65536):
            size += len(chunk)
            if size > MAX_BINARY:
                raise Blocked("MIGRATION_BINARY_INVALID")
            h.update(chunk)
            f.write(chunk)
        if h.hexdigest() != expected:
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


def main(args):
    mode, digest, server, key, pin, *selection = args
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
    browse_ops.update({"app-plan": ["-project"], "app-prepare": ["-project", "-approval"]})
    if mode not in volume_ops | db_ops.keys() | browse_ops.keys() | {"check", "setup", "fingerprint", "export", "stage", "verify"} or not all(
        re.fullmatch(r"[0-9a-f]{64}", v) for v in (pin, digest)
    ):
        raise Blocked("MIGRATION_REQUEST_INVALID")
    if os.geteuid() or platform.system() != "Linux" or platform.machine() != "x86_64":
        raise Blocked("MIGRATION_HOST_UNSUPPORTED")
    identity(server, key, pin)
    path = next((p for p in (MANAGED / digest, STANDARD) if matches(p, digest)), None)
    if mode == "setup":
        # Consume the upload even if a concurrent setup installed it first.
        path = install(digest, sys.stdin.buffer)
    if path is None:
        if mode == "check":
            print(json.dumps({"state": "setup_required", "server": server}))
            return
        raise Blocked("MIGRATION_HELPER_REQUIRED")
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
    os.execv(path, argv)


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except Blocked as exc:
        sys.exit(str(exc))
    except (OSError, ValueError, KeyError, TypeError):
        sys.exit("MIGRATION_UNAVAILABLE")
