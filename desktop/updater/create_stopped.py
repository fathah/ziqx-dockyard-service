"""Create a stopped Compose stack for an inventory folder over pinned root SSH."""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys


class Blocked(Exception):
    pass


def docker(args, cwd, error, timeout=60):
    # Compose diagnostics and resolved configuration can contain environment values.
    result = subprocess.run(
        ["docker", "--host", "unix:///var/run/docker.sock", *args], cwd=cwd,
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        timeout=timeout, check=False,
    )
    if result.returncode:
        raise Blocked(error)
    return result.stdout


def trusted(path, directory=False):
    info = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    if info.st_uid != 0 or info.st_mode & 0o022 or not kind(info.st_mode):
        raise Blocked("files")


def inventory(directory, project, compose_file):
    def ids(label):
        return set(docker(["ps", "-aq", "--no-trunc", "--filter", "label=" + label],
                          directory, "docker").split())
    prefix = "com.docker.compose.project"
    owned = ids(prefix + "=" + project)
    if owned != ids(prefix + ".working_dir=" + str(directory)):
        raise Blocked("conflict")
    if not owned:
        return {}
    fmt = '{"id":{{json .Id}},"status":{{json .State.Status}},"labels":{{json .Config.Labels}}}'
    rows = docker(["inspect", "--type", "container", "--format", fmt, *sorted(owned)],
                  directory, "docker").splitlines()
    containers = [json.loads(row) for row in rows]
    services = {}
    for item in containers:
        labels = item["labels"]
        service = labels.get("com.docker.compose.service")
        if (item["status"] != "created" or
            labels.get(prefix + ".config_files") != str(compose_file) or
            labels.get("com.docker.compose.oneoff", "").lower() == "true" or
            any(k.startswith("io.ziqx.dockyard.") for k in labels) or not service):
            raise Blocked("conflict")
        services.setdefault(service, set()).add(item["id"])
    return services


def preview_ok(output, allowed):
    completed = set()
    for line in output.decode().splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            return False
        if not isinstance(event, dict):
            return False
        resource = event.get("id", "").removeprefix("DRY-RUN MODE -").strip()
        if (resource not in allowed or
            (event.get("status"), event.get("text")) not in
                {("Working", "Creating"), ("Done", "Created")}):
            return False
        if event.get("text") == "Created":
            completed.add(resource)
    return all(resource in completed for resource in allowed if resource.startswith("Container "))


def project_files(name, config_path=Path("/etc/dockyard/config.json")):
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,47}", name):
        raise Blocked("files")
    config = json.loads(config_path.read_text())
    directory = Path(config["projects_root"]) / name
    for parent in [directory, *directory.parents]:
        trusted(parent, directory=True)
    files = [directory / (base + suffix) for base in ("compose", "docker-compose")
             for suffix in (".yml", ".yaml", ".override.yml", ".override.yaml")
             if os.path.lexists(directory / (base + suffix))]
    if len(files) != 1 or ".override." in files[0].name:
        raise Blocked("files")
    file = files[0]
    trusted(file)
    if os.path.lexists(directory / ".env"):
        trusted(directory / ".env")
    args = ["compose", "--project-directory", str(directory), "-f", str(file)]
    return config, directory, file, args


def service_names(name):
    _, directory, _, args = project_files(name)
    return docker([*args, "config", "--services"], directory, "config").decode().splitlines()


def prepare(name, expected_names, config_path=Path("/etc/dockyard/config.json")):
    config, directory, file, args = project_files(name, config_path)
    def model():
        return json.loads(docker([*args, "config", "--format", "json"], directory, "config"))

    # Serialize across desktop clients and migration jobs on this destination.
    lock = os.open(config["state_dir"], os.O_RDONLY | os.O_DIRECTORY)
    try:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Blocked("busy")
        spec = model()
        services = spec["services"]
        names = sorted(services)
        if not names or hashlib.sha256("\n".join(names).encode()).hexdigest() != expected_names:
            raise Blocked("changed")
        project = spec["name"]
        before = inventory(directory, project, file)
        if set(before) - set(names):
            raise Blocked("conflict")
        allowed = set()
        missing = []
        for service in names:
            definition = services[service]
            if (not definition.get("image") or definition.get("provider") or
                definition.get("volumes_from") or definition.get("deploy", {}).get("replicas", 1) != 1 or
                definition.get("scale", 1) != 1):
                raise Blocked("unsupported")
            if service in before:
                if len(before[service]) != 1:
                    raise Blocked("conflict")
                continue
            missing.append(service)
            container = definition.get("container_name") or f"{project}-{service}-1"
            allowed.add("Container " + container)
            for mount in definition.get("volumes", []):
                if mount["type"] == "bind" and not Path(mount["source"]).exists():
                    raise Blocked("mount")
        for section, kind in (("networks", "Network"), ("volumes", "Volume")):
            for key, resource in spec.get(section, {}).items():
                if resource.get("external"):
                    external = resource.get("name", key)
                    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", external):
                        raise Blocked("unsupported")
                    docker([kind.lower(), "inspect", "--format", "{{.Name}}", external],
                           directory, "external-" + kind.lower() + ":" + external)
                else:
                    if resource.get("driver_opts") or resource.get("driver") not in (None, "", "bridge" if kind == "Network" else "local"):
                        raise Blocked("unsupported")
                    allowed.add(kind + " " + resource.get("name", project + "_" + key))
        if missing:
            docker([*args, "pull", "--policy", "missing", "--", *missing], directory, "pull", 600)
            if spec != model() or before != inventory(directory, project, file):
                raise Blocked("changed")
            create = ["up", "--no-start", "--no-deps", "--no-recreate", "--no-build",
                      "--pull", "never", "--", *missing]
            # JSON progress goes to stderr. Never return Docker's raw output.
            dry = subprocess.run(["docker", "--host", "unix:///var/run/docker.sock",
                                  *args, "--dry-run", "--progress", "json", *create],
                                 cwd=directory, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                 stderr=subprocess.STDOUT, timeout=60)
            if dry.returncode:
                raise Blocked("preview-exit")
            if not dry.stdout.strip() or not preview_ok(dry.stdout, allowed):
                raise Blocked("preview")
            docker([*args, *create], directory, "create", 120)
        after = inventory(directory, project, file)
        if (set(after) != set(names) or any(len(v) != 1 for v in after.values()) or
            any(after[k] != ids for k, ids in before.items())):
            raise Blocked("verify")
    finally:
        os.close(lock)


if __name__ == "__main__":
    try:
        if sys.argv[2] == "services":
            print(json.dumps(service_names(sys.argv[1])))
        else:
            prepare(*sys.argv[1:])
            print("created")
    except Blocked as exc:
        print(str(exc))
    except (ValueError, KeyError, OSError, subprocess.TimeoutExpired):
        print("verify")
