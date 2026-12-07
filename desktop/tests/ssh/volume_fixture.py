#!/usr/bin/python3
"""Docker command stand-in confined to each disposable SSH fixture's filesystem.

The real-engine rehearsal lives in internal/migration/volumes/docker_test.go.
Here the actual packaged helper and worker exercise both native SSH channels.
"""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
import sys

args = sys.argv[1:]
root = Path("/fixture-data/volume-fixture")
source_name = "dy-old-site-blue_files"
source_id = "a" * 64
source = json.loads(Path("/etc/dockyard/config.json").read_text())["server_id"] == "old"


def directory(name):
    assert name == source_name or re.fullmatch(r"dockyard-stage-[0-9a-f]{32}", name)
    return root / name


def create(name, labels):
    folder = directory(name)
    (folder / "contents").mkdir(parents=True)
    meta = {"Name": name, "Driver": "local", "Scope": "local", "Options": {}, "Labels": labels,
            "CreatedAt": "2000-01-01T00:00:00Z", "Mountpoint": str(folder / "contents")}
    (folder / "metadata").write_text(json.dumps(meta))


def provision():
    root.mkdir()
    if not source:
        return
    create(source_name, {"com.docker.compose.project": "dy-old-site-blue", "com.docker.compose.volume": "files"})
    content = directory(source_name) / "contents"
    (content / "test.bin").write_bytes(bytes(range(256)) * 65536)
    project = Path("/docker/site")
    db = sqlite3.connect("/var/lib/dockyard/state.db")
    p = json.loads(db.execute("select data from projects where id='site'").fetchone()[0])
    release = p["slots"]["blue"]
    doc = json.loads((project / "compose" / (release["compose_revision"] + ".yml")).read_bytes())
    doc["services"]["web"]["volumes"] = [{"type": "volume", "source": "files", "target": "/files"}]
    doc["volumes"] = {"files": {"name": source_name}}
    manifest = json.dumps(doc).encode()
    rev = "cmp-" + hashlib.sha256(manifest).hexdigest()
    (project / "compose" / (rev + ".yml")).write_bytes(manifest)
    shutil.copy2(project / "source" / (release["compose_revision"] + ".yml"), project / "source" / (rev + ".yml"))
    release["compose_revision"] = rev
    db.execute("update projects set data=? where id='site'", (json.dumps(p),))
    db.commit()
    db.close()


def cli():
    if args == ["provision"]:
        return provision()
    if args[0] == "ps":
        if source:
            print(source_id)
    elif args[0] == "inspect":
        assert source and args[-1] == source_id
        mounts = [{"Type": "volume", "Name": source_name, "Source": str(directory(source_name) / "contents"),
                   "Destination": "/files", "RW": True}]
        if "--format" in args:
            print(json.dumps({"ID": source_id, "Mounts": mounts, "Requested": []}))
        else:
            labels = {"com.docker.compose.project": "dy-old-site-blue", "com.docker.compose.service": "web",
                      "io.ziqx.dockyard.server": "old", "io.ziqx.dockyard.project": "site"}
            print(json.dumps([{"Id": source_id, "Name": "site-web", "Config": {"Labels": labels},
                               "State": {"Running": True}, "Mounts": mounts}]))
    elif args[:2] == ["volume", "inspect"]:
        print((directory(args[-1]) / "metadata").read_text())
    elif args[:2] == ["volume", "ls"]:
        name = args[-1].removeprefix("name=")
        if directory(name).exists():
            print(name)
    elif args[:2] == ["volume", "create"]:
        assert not source
        labels = dict(args[i+1].split("=", 1) for i, arg in enumerate(args) if arg == "--label")
        create(args[-1], labels)
        print(args[-1])
    elif args[:2] == ["volume", "rm"]:
        assert not source
        shutil.rmtree(directory(args[-1]))
        print(args[-1])
    elif args[0] == "run":
        mount = args[args.index("--mount")+1].split(",")
        volume = next(opt[4:] for opt in mount if opt.startswith("src="))
        script = args.index("-c")
        mode = args[script+2]
        assert (mode == "restore") == ("readonly" not in mount)
        assert not (source and mode == "restore")
        if "type=bind" in mount:
            target = Path(volume).resolve(strict=True)
            assert target.is_relative_to("/docker") or target.is_relative_to("/var/lib/dockyard/migration-project-folders")
            assert mode != "restore" or target.is_relative_to("/var/lib/dockyard/migration-project-folders")
        else:
            target = directory(volume) / "contents"
        program = args[script+1].replace('ROOT = "/data"', "ROOT = " + repr(str(target)))
        os.execv(sys.executable, [sys.executable, "-I", "-B", "-c", program, *args[script+2:]])
    else:
        raise ValueError("unexpected fixture command")


if __name__ == "__main__":
    cli()
