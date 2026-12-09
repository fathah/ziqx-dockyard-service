"""Appended to project_admin.py for reviewed permanent removal."""
import datetime
import shutil
import sqlite3
import subprocess

if "ProjectError" not in globals():
    # The desktop sends both modules in one SSH request.
    from project_admin import (ProjectError, Path, contextlib, fsync_directory, hashlib, json,
                               locked_file, os, re, trusted_path, write_json)


def run_checked(args, message, timeout=60):
    result = subprocess.run(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, timeout=timeout, check=False)
    if result.returncode:
        raise ProjectError(message)
    return result.stdout


def docker(cfg, *args):
    return run_checked([cfg["docker_binary"], "--host", "unix:///var/run/docker.sock", *args],
                       "Docker could not finish the operation. Review the project again.")


def inside(path, root):
    return path == root or root in path.parents


def observe_containers(cfg):
    ids = docker(cfg, "ps", "--all", "--quiet", "--no-trunc").decode().split()
    fmt = ('{"id":{{json .Id}},"name":{{json .Name}},"labels":{{json .Config.Labels}},'
           '"mounts":{{json .Mounts}},"networks":{{json .NetworkSettings.Networks}}}')
    rows = []
    for start in range(0, len(ids), 64):
        rows.extend(json.loads(line) for line in docker(cfg, "inspect", "--type", "container",
                    "--format", fmt, *ids[start:start+64]).splitlines())
    return rows


def volume_identity(cfg, name):
    fmt = '{"created":{{json .CreatedAt}},"driver":{{json .Driver}},"options":{{json .Options}},"labels":{{json .Labels}}}'
    info = json.loads(docker(cfg, "volume", "inspect", "--format", fmt, name))
    if info["driver"] != "local" or info["options"] or not info["created"]:
        return None
    return fingerprint(info)


def compose_declarations(rows, directory):
    """Only explicitly local Compose resources may be discarded with a stack."""
    definitions = {}
    prefix = "com.docker.compose.project"
    configs = {((row["labels"] or {}).get(prefix), (row["labels"] or {}).get(prefix + ".config_files", ""))
               for row in rows}
    for group, files in configs:
        if not group:
            continue
        local = definitions.setdefault(group, {"volume": {}, "network": {"default": True}})
        if local is None:
            continue
        try:
            import yaml
            for name in files.split(","):
                path = Path(name)
                if not path.is_absolute() or not inside(path, directory) or trusted_path(path).st_size > 1_048_576:
                    raise ValueError()
                doc = yaml.safe_load(path.read_bytes())
                if not isinstance(doc, dict) or "include" in doc:
                    raise ValueError()
                for kind in ("network", "volume"):
                    for key, spec in (doc.get(kind + "s") or {}).items():
                        if spec is None:
                            spec = {}
                        local[kind][key] = local[kind].get(key, True) and isinstance(spec, dict) and spec.get("external", False) is False
        except Exception:
            # Folder and container removal still works when an external resource
            # cannot be distinguished from one created by this Compose stack.
            definitions[group] = None
    return definitions


def resources(rows, cfg, project, directory, managed):
    prefix = "com.docker.compose.project"
    owned, foreign = [], []
    for row in rows:
        labels = row["labels"] or {}
        wd = labels.get(prefix + ".working_dir", "")
        files = labels.get(prefix + ".config_files", "").split(",")
        tagged = labels.get("io.ziqx.dockyard.project")
        server = labels.get("io.ziqx.dockyard.server")
        same_folder = bool(wd) and inside(Path(wd).resolve(), directory)
        managed_owner = managed and tagged == project and server == cfg["server_id"]
        compose_owner = (wd == str(directory) and labels.get(prefix) and labels.get("com.docker.compose.service")
                         and all(f and Path(f).is_absolute() and inside(Path(f).resolve(), directory) for f in files))
        if managed_owner or (not tagged and not server and compose_owner):
            owned.append(row)
        else:
            if same_folder or any(m.get("Type") == "bind" and inside(Path(m["Source"]).resolve(), directory)
                                  for m in row["mounts"] or []):
                raise ProjectError("Another container uses this project folder. Move its mount or resolve its Compose ownership first.")
            foreign.append(row)
    groups = {(r["labels"] or {}).get(prefix) for r in owned} - {None, ""}
    shared_groups = {(r["labels"] or {}).get(prefix) for r in foreign}
    volumes = {m["Name"] for r in owned for m in (r["mounts"] or []) if m.get("Type") == "volume"}
    volumes -= {m["Name"] for r in foreign for m in (r["mounts"] or []) if m.get("Type") == "volume"}
    networks = {net["NetworkID"] for r in owned for net in (r["networks"] or {}).values() if net.get("NetworkID")}
    networks -= {net.get("NetworkID") for r in foreign for net in (r["networks"] or {}).values()}
    declarations = compose_declarations(owned, directory) if volumes or networks else {}
    # Only conventional Compose-owned resources qualify. Custom/external storage is retained.
    def owned_resource(kind, resource):
        row = json.loads(docker(cfg, kind, "inspect", "--format",
                                '{"id":{{json .Name}},"labels":{{json .Labels}}}', resource))
        labels = row["labels"] or {}
        group, key = labels.get(prefix), labels.get("com.docker.compose." + kind)
        declaration = declarations.get(group)
        return (key and group in groups - shared_groups and row["id"] == f"{group}_{key}" and
                declaration and declaration[kind].get(key))
    return (sorted(({"id": r["id"], "name": r["name"].lstrip("/")} for r in owned), key=lambda r: r["id"]),
            {v: stamp for v in sorted(volumes) if owned_resource("volume", v) and (stamp := volume_identity(cfg, v))},
            sorted(n for n in networks if owned_resource("network", n)))


def mount_check(directory):
    for line in Path("/proc/self/mountinfo").read_text().splitlines():
        raw = line.split()[4]
        mount = Path(re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), raw))
        if inside(mount, directory):
            raise ProjectError("Unmount filesystems inside the project folder before deleting it.")


def location(project):
    return project.get("storage_folder") or (project.get("adoption") or {}).get("source_name") or project["id"]


def inventory_document(db):
    row = db.execute("SELECT data FROM inventory WHERE id=1").fetchone()
    return json.loads(row[0]) if row else {}


def removal_plan(db, cfg, project, pending=None):
    projects = {pid: json.loads(data) for pid, data in db.execute("SELECT id,data FROM projects")}
    observed = inventory_document(db).get("projects") or []
    item = next((p for p in observed if p["id"] == project), None)
    managed = projects.get(project)
    if not managed and not item:
        raise ProjectError("This project is no longer listed on this server.")
    folder = location(managed) if managed else item["name"]
    if not folder or Path(folder).name != folder or folder.startswith(".") or any(ord(c) < 32 for c in folder):
        raise ProjectError("The project folder is invalid.")
    observed_id = "existing-" + hashlib.sha256(folder.encode()).hexdigest()[:24]
    if (not managed and project != observed_id) or any(location(other) == folder and pid != project for pid, other in projects.items()):
        raise ProjectError("The project folder is associated with a different project.")
    root = Path(cfg["projects_root"])
    trusted_path(root, True)
    directory = root / folder
    if root == Path("/") or any(inside(Path(cfg[k]), directory) for k in ("state_dir", "caddy_sites", "caddyfile")):
        raise ProjectError("The project folder overlaps a server management directory.")
    inode = None
    if os.path.lexists(directory):
        info = trusted_path(directory, True)
        inode = [info.st_dev, info.st_ino]
        mount_check(directory)
        same_attempt = pending and pending["inode"] == inode
        if not managed and not same_attempt and not any(
            (directory / name).is_file() and not (directory / name).is_symlink()
            for name in ("compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml")
        ):
            raise ProjectError("The observed folder no longer contains a Compose file. Refresh its inventory before deleting it.")
    rows = observe_containers(cfg)
    containers, volumes, networks = resources(rows, cfg, project, directory, bool(managed))
    state_hash = fingerprint(managed)
    if (pending and pending["state_hash"] == state_hash and pending["folder"] == folder and
            (not inode or pending["inode"] == inode)):
        # A container may already be gone after an interrupted deletion. Recover only
        # previously reviewed detached objects whose identity can still be proven.
        used_volumes = {m.get("Name") for r in rows for m in r["mounts"] or []}
        used_networks = {n.get("NetworkID") for r in rows for n in (r["networks"] or {}).values()}
        existing_volumes = set(docker(cfg, "volume", "ls", "--quiet").decode().split())
        for name, stamp in pending["volume_identity"].items():
            if name in existing_volumes - used_volumes and volume_identity(cfg, name) == stamp:
                volumes[name] = stamp
        existing_networks = set(docker(cfg, "network", "ls", "--quiet", "--no-trunc").decode().split())
        networks = sorted(set(networks) | (set(pending["networks"]) & existing_networks - used_networks))
    snippet = Path(cfg["caddy_sites"]) / (project + ".caddy")
    route = None
    backup = snippet.with_name("." + snippet.name + ".removing")
    if managed and (os.path.lexists(snippet) or os.path.lexists(backup)):
        route_file = snippet if os.path.lexists(snippet) else backup
        if trusted_path(route_file).st_size > 1_048_576:
            raise ProjectError("The project route is too large to review.")
        route = hashlib.sha256(route_file.read_bytes()).hexdigest()
        if os.path.lexists(backup) and (route_file != backup or not pending or pending["route"] != route):
            raise ProjectError("Inspect the pending Caddy route file before deleting this project.")
        if route_file.read_bytes().strip():
            adapted = json.loads(run_checked([cfg["caddy_binary"], "adapt", "--adapter", "caddyfile",
                                              "--config", str(route_file)], "Caddy could not read the project route."))
            allowed = set(managed.get("domains") or [])
            for http_server in adapted.get("apps", {}).get("http", {}).get("servers", {}).values():
                for entry in http_server.get("routes") or []:
                    matches = entry.get("match") or []
                    if not matches or any(not m.get("host") or set(m["host"]) - allowed for m in matches):
                        raise ProjectError("The Caddy file serves hostnames outside this project. Review that file first.")
    return {"project": project, "folder": folder, "path": str(directory), "managed": bool(managed),
            "inode": inode, "observed_id": observed_id, "containers": containers,
            "networks": networks, "volumes": sorted(volumes), "volume_identity": volumes, "route": route,
            "domains": sorted(managed.get("domains") or []) if managed else [],
            "state_hash": state_hash}


def fingerprint(plan):
    return hashlib.sha256(json.dumps(plan, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def delete_metadata(db, plan, actor):
    project = plan["project"]
    ids = {project, plan["observed_id"]}
    inv = inventory_document(db)
    if inv:
        inv["projects"] = [p for p in inv.get("projects") or [] if p["id"] not in ids]
        for site in inv.get("sites") or []:
            site["project_ids"] = [pid for pid in site.get("project_ids") or [] if pid not in ids]
        docker_info = inv.get("containers") or {}
        for field in ("by_project", "project_issues"):
            for pid in ids:
                (docker_info.get(field) or {}).pop(pid, None)
        db.execute("UPDATE inventory SET data=? WHERE id=1", (json.dumps(inv).encode(),))
    db.execute("DELETE FROM requests WHERE job_id IN (SELECT id FROM jobs WHERE project_id=?)", (project,))
    for table in ("jobs", "ports", "domains", "project_domains", "project_slots",
                  "project_targets", "dns_records", "compose_revisions"):
        db.execute(f"DELETE FROM {table} WHERE project_id=?", (project,))
    db.execute("DELETE FROM projects WHERE id=?", (project,))
    event = {"ProjectID": project, "Action": "delete_project", "ActorID": actor, "Status": "succeeded",
             "Phase": "removed", "Time": datetime.datetime.now(datetime.timezone.utc).isoformat()}
    db.execute("INSERT INTO audit(event) VALUES(?)", (json.dumps(event).encode(),))


def detach_route(cfg, plan):
    if not plan["route"]:
        return
    path = Path(cfg["caddy_sites"]) / (plan["project"] + ".caddy")
    backup = path.with_name("." + path.name + ".removing")
    recovering = not os.path.lexists(path)
    if hashlib.sha256((backup if recovering else path).read_bytes()).hexdigest() != plan["route"]:
        raise ProjectError("The project route changed. Review it again.")
    recipe = ["--config", cfg["caddyfile"], "--adapter", "caddyfile"]
    address = cfg["caddy_admin_socket"]
    cmd = cfg["caddy_binary"]
    expected = run_checked([cmd, "adapt", *recipe], "Caddy could not read its configuration.")
    active = run_checked(["curl", "--fail", "--silent", "--max-time", "10", "--unix-socket", address,
                          "http://localhost/config/"], "Caddy's active configuration is unavailable.")
    if recovering:
        if json.loads(expected) == json.loads(active):
            backup.unlink()
            return
        os.rename(backup, path)
        expected = run_checked([cmd, "adapt", *recipe], "Caddy could not read its restored configuration.")
    if json.loads(expected) != json.loads(active):
        raise ProjectError("Caddy has pending changes. Reconcile them before removing this route.")
    if os.path.lexists(backup):
        raise ProjectError("There is a pending Caddy route backup. Inspect it before continuing.")
    os.rename(path, backup)
    try:
        run_checked([cmd, "validate", *recipe], "Caddy rejected the route change.")
        run_checked([cmd, "reload", *recipe, "--address", "unix/" + address], "Caddy could not reload the route change.")
    except Exception:
        os.rename(backup, path)
        run_checked([cmd, "reload", *recipe, "--address", "unix/" + address],
                    "The original route file was restored. Check Caddy's running configuration.")
        raise
    backup.unlink()


def check_idle(db, project):
    if db.execute("SELECT 1 FROM jobs WHERE status IN ('queued','running') OR "
                  "(project_id=? AND status='recovery_required') LIMIT 1", (project,)).fetchone():
        raise ProjectError("Wait for active operations to finish and resolve this project's recovery jobs before deleting it.")


def apply_removal(db, cfg, request, plan, jobs):
    detach_route(cfg, plan)
    for row in plan["containers"]:
        docker(cfg, "stop", row["id"])
        docker(cfg, "rm", row["id"])
    for network in plan["networks"]:
        docker(cfg, "network", "rm", network)
    if request.get("remove_volumes") is True:
        for volume in plan["volumes"]:
            if volume_identity(cfg, volume) != plan["volume_identity"][volume]:
                raise ProjectError("The volume was replaced. Review the project again.")
            docker(cfg, "volume", "rm", volume)
    path = Path(plan["path"])
    if resources(observe_containers(cfg), cfg, plan["project"], path, plan["managed"])[0]:
        raise ProjectError("The project containers changed. Review the project again.")
    if plan["inode"]:
        info = trusted_path(path, True)
        if [info.st_dev, info.st_ino] != plan["inode"]:
            raise ProjectError("The project folder was replaced. Review the project again.")
        mount_check(path)
    elif os.path.lexists(path):
        raise ProjectError("A new project folder appeared. Review the project again.")
    if plan["inode"]:
        # Keep the top-level project visible until erasure succeeds so partial failures can be retried.
        shutil.rmtree(path)
        fsync_directory(path.parent)
    logs = Path(cfg["state_dir"]) / "job-logs"
    if jobs and os.path.lexists(logs):
        trusted_path(logs, True)
        for job in jobs:
            if not re.fullmatch(r"job-[a-zA-Z0-9_-]+", job):
                raise ProjectError("Unexpected deployment log ID.")
            (logs / (job + ".log")).unlink(missing_ok=True)
    delete_metadata(db, plan, request["actor"])


def remove_project(cfg, request):
    project = request["project"]
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,47}", project):
        raise ProjectError("Invalid project ID.")
    state = Path(cfg["state_dir"])
    database = state / "state.db"
    trusted_path(database)
    receipt = state / ("project-removal-" + project + ".json")
    saved = {}
    if os.path.lexists(receipt):
        trusted_path(receipt)
        saved = json.loads(receipt.read_bytes())
    with contextlib.closing(sqlite3.connect(database.as_uri() + "?mode=rw", uri=True, timeout=5)) as db:
        db.execute("PRAGMA foreign_keys=ON")
        still_listed = db.execute("SELECT 1 FROM projects WHERE id=?", (project,)).fetchone() or any(
            p["id"] == project for p in inventory_document(db).get("projects") or [])
        if saved and not still_listed and not os.path.lexists(Path(cfg["projects_root"]) / saved["folder"]):
            return {"removed": project, "observed_id": saved["observed_id"], "removed_jobs": saved["jobs"]}
        pending = saved.get("plan")
        if request["action"] == "delete-preview":
            plan = removal_plan(db, cfg, project, pending)
            return dict(plan, review=fingerprint(plan))
        if request["action"] != "delete":
            raise ProjectError("Unknown project operation.")
        plan = removal_plan(db, cfg, project, pending)
        def confirm(current):
            if fingerprint(current) != request["review"] or current["folder"] != request["confirmation"]:
                raise ProjectError("The project or its resources changed. Review the current list and confirm its folder name.")
        confirm(plan)
        with locked_file(state / "maintenance.lock"):
            check_idle(db, project)
            run_checked(["systemctl", "is-active", "--quiet", "dockyard"], "Start the Dockyard service before deleting a project.")
            try:
                run_checked(["systemctl", "stop", "dockyard"], "Dockyard could not pause project management.")
                db.execute("BEGIN IMMEDIATE")
                check_idle(db, project)
                plan = removal_plan(db, cfg, project, pending)
                confirm(plan)
                jobs = [row[0] for row in db.execute("SELECT id FROM jobs WHERE project_id=?", (project,))]
                # Check schema and constraints before stopping any containers.
                db.execute("SAVEPOINT metadata_check")
                delete_metadata(db, plan, request["actor"])
                db.execute("ROLLBACK TO metadata_check")
                db.execute("RELEASE metadata_check")
                saved = {"folder": plan["folder"], "observed_id": plan["observed_id"], "jobs": jobs}
                write_json(receipt, dict(saved, plan=plan))
                apply_removal(db, cfg, request, plan, jobs)
                db.commit()
                write_json(receipt, saved)
            finally:
                db.rollback()
                run_checked(["systemctl", "start", "dockyard"], "Check the project and restart the Dockyard control service.")
            return {"removed": project, "observed_id": plan["observed_id"], "removed_jobs": jobs}
