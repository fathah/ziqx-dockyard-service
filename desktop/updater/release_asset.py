"""Fetch immutable Dockyard release assets into a caller-owned staging file."""
import hashlib
import http.client
import re
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path


class ReleaseUnavailable(Exception):
    pass


class ReleaseMismatch(Exception):
    pass


def fetch_release_asset(commit, name, digest, output, limit):
    if (not re.fullmatch("[0-9a-f]{40}", commit) or not re.fullmatch("[0-9a-f]{64}", digest)
            or name not in {"dockyard", "dockyardctl", "dockyard-migrator"}):
        raise ValueError("Invalid Dockyard release asset")
    url = (f"https://github.com/fathah/ziqx-dockyard-service/releases/download/"
           f"release-{commit}/{name}-linux-amd64")
    deadline = time.monotonic() + 90
    try:
        response = urllib.request.urlopen(url, timeout=15)
    except (OSError, http.client.HTTPException, urllib.error.URLError) as exc:
        raise ReleaseUnavailable from exc
    with response:
        size = 0
        checksum = hashlib.sha256()
        while True:
            try:
                chunk = response.read(65536)
            except (OSError, http.client.HTTPException) as exc:
                raise ReleaseUnavailable from exc
            if time.monotonic() > deadline:
                raise ReleaseUnavailable
            if not chunk:
                break
            size += len(chunk)
            if size > limit:
                raise ReleaseMismatch
            checksum.update(chunk)
            output.write(chunk)
        if checksum.hexdigest() != digest:
            raise ReleaseMismatch


def stage_update(attempt, commit, name, digest):
    if not re.fullmatch("[0-9a-f]{32}", attempt) or name not in {"dockyard", "dockyardctl"}:
        raise ValueError("Invalid update staging request")
    stage = Path("/var/lib/dockyard-desktop-updates") / attempt
    with tempfile.NamedTemporaryFile(dir=stage) as f:
        try:
            fetch_release_asset(commit, name, digest, f, 32 << 20)
        except ReleaseUnavailable:
            return "unavailable"
        except ReleaseMismatch:
            return "mismatch"
        f.flush()
        (stage / name).hardlink_to(f.name)
    return "ready"
