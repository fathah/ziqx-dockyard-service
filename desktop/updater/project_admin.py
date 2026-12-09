"""Project display metadata and reviewed removal on the enrolled server."""
import base64
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import ssl
import stat
import tempfile


class ProjectError(Exception):
    pass


def trusted_path(path, directory=False):
    if not path.is_absolute() or ".." in path.parts:
        raise ProjectError("The server configuration contains an unsafe path.")
    for item in (*reversed(path.parents), path):
        info = item.lstat()
        kind = stat.S_ISDIR if item != path or directory else stat.S_ISREG
        if not kind(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o022:
            raise ProjectError("A project management path has unexpected ownership or permissions.")
    return info


def authority(request):
    path = Path("/etc/dockyard/config.json")
    trusted_path(path)
    cfg = json.loads(path.read_bytes())
    cert = Path(cfg["tls_cert"])
    trusted_path(cert)
    pem = cert.read_text().partition("-----END CERTIFICATE-----")[0] + "-----END CERTIFICATE-----"
    digest = hashlib.sha256(ssl.PEM_cert_to_DER_cert(pem)).hexdigest()
    if cfg["server_id"] != request["server"] or digest != request["pin"]:
        raise ProjectError("The selected server identity changed. Reconnect and review the project.")
    required = {"deploy.read"}
    if request["action"].startswith("delete"):
        required.update(("projects.write", "compose.admin"))
    if not any(key["id"] == request["key"] and "*" in key["projects"] and
               required.issubset(key["scopes"]) for key in cfg["keys"]):
        raise ProjectError("This enrollment lacks the required project permissions.")
    trusted_path(Path(cfg["state_dir"]), directory=True)
    return cfg


def fsync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def write_json(path, value):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        temp = Path(stream.name)
        try:
            stream.write((json.dumps(value, indent=2, ensure_ascii=False) + "\n").encode())
            stream.flush()
            os.fsync(stream.fileno())
            os.replace(temp, path)
            fsync_directory(path.parent)
        finally:
            temp.unlink(missing_ok=True)


@contextlib.contextmanager
def locked_file(path):
    fd = os.open(path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
            raise ProjectError("The server lock file is unsafe.")
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise ProjectError("Another operation is in progress. Retry when it finishes.") from None
        yield
    finally:
        os.close(fd)


def valid_names(entries):
    if not isinstance(entries, dict) or len(entries) > 2000:
        raise ProjectError("The project name backup is invalid.")
    for key, entry in entries.items():
        if not re.fullmatch(r"[a-z][a-z0-9-]{0,47}", key) or not isinstance(entry, dict):
            raise ProjectError("The backup contains an invalid project ID.")
        for field, limit in (("name", 100), ("folder", 255)):
            value = entry.get(field)
            if not isinstance(value, str) or len(value) > limit or any(ord(c) < 32 or ord(c) == 127 for c in value):
                raise ProjectError("The backup contains an invalid project name.")
    return entries


def names(cfg, action, entries):
    path = Path(cfg["state_dir"]) / "project-names.json"
    with locked_file(path.with_suffix(".lock")):
        previous = {}
        if os.path.lexists(path):
            if trusted_path(path).st_size > 2_000_000:
                raise ProjectError("The server name backup is too large.")
            saved = json.loads(path.read_bytes())
            if saved["version"] != 1 or saved["server"] != cfg["server_id"]:
                raise ProjectError("The backup belongs to a different server or version.")
            previous = valid_names(saved["projects"])
        elif action == "restore":
            raise ProjectError("This server has no friendly name backup yet.")
        if action == "backup":
            previous.update(valid_names(entries))
            write_json(path, {"version": 1, "server": cfg["server_id"], "projects": valid_names(previous)})
        if action == "forget" and any(key in previous for key in entries):
            for key in entries:
                previous.pop(key, None)
            write_json(path, {"version": 1, "server": cfg["server_id"], "projects": previous})
        return previous


def project_command(payload):
    request = json.loads(base64.b64decode(payload, validate=True))
    try:
        cfg = authority(request)
        if request["action"] in {"backup", "restore"}:
            result = names(cfg, request["action"], request.get("entries", {}))
        else:
            result = remove_project(cfg, request)
            if request["action"] == "delete" and "removed" in result and (Path(cfg["state_dir"]) / "project-names.json").exists():
                try:
                    names(cfg, "forget", (result["removed"], result["observed_id"]))
                except (ProjectError, OSError, ValueError, KeyError):
                    result["warning"] = "The server name backup still needs to be updated."
        print(json.dumps({"value": result}))
    except ProjectError as error:
        print(json.dumps({"error": str(error)}))
    except Exception:
        print(json.dumps({"error": "The server could not complete the project operation. Check the project and retry."}))
