"""Run the optional Docker case with DOCKYARD_FIXTURE_DOCKER=1 on Docker Desktop."""
import contextlib
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "updater"))
import project_admin as admin
import project_removal as removal


class ProjectFixture(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name).resolve()
        directory = root / "projects"
        self.state = root / "state"
        self.folder = directory / "sample"
        self.state.mkdir()
        self.folder.mkdir(parents=True)
        (self.folder / "compose.yaml").write_text("services: {}")
        self.cfg = {"state_dir": str(self.state), "projects_root": str(directory), "caddy_sites": str(root / "sites"),
                    "caddyfile": str(root / "Caddyfile"), "server_id": "server"}
        self.observed = "existing-" + hashlib.sha256(b"sample").hexdigest()[:24]
        self.db = sqlite3.connect(self.state / "state.db")
        self.addCleanup(self.db.close)
        self.db.executescript("""
            CREATE TABLE projects (id TEXT PRIMARY KEY, data BLOB NOT NULL);
            CREATE TABLE jobs (id TEXT PRIMARY KEY,project_id TEXT REFERENCES projects(id),status TEXT);
            CREATE TABLE requests (key TEXT PRIMARY KEY,job_id TEXT REFERENCES jobs(id));
            CREATE TABLE inventory (id INTEGER PRIMARY KEY,data BLOB);
            CREATE TABLE audit (event BLOB);
        """)
        for table in ("ports", "domains", "project_domains", "project_slots", "project_targets", "dns_records", "compose_revisions"):
            self.db.execute(f"CREATE TABLE {table} (project_id TEXT REFERENCES projects(id))")
        inv = {"projects": [{"id": self.observed, "name": "sample"}, {"id": "other", "name": "other"}],
               "sites": [{"project_ids": [self.observed, "other"]}],
               "containers": {"by_project": {self.observed: ["sample"], "other": ["other"]}}}
        self.db.execute("INSERT INTO inventory VALUES (1,?)", (json.dumps(inv),))
        self.db.execute("INSERT INTO projects VALUES ('other',?)", (json.dumps({"id": "other"}),))
        self.db.commit()
        self.stack = contextlib.ExitStack()
        self.addCleanup(self.stack.close)
        def fixture_path(path, directory=False):
            self.assertTrue(path.is_relative_to(root))
            self.assertFalse(path.is_symlink())
            return path.lstat()
        for module in (admin, removal):
            self.stack.enter_context(patch.object(module, "trusted_path", fixture_path))
        self.stack.enter_context(patch.object(removal, "mount_check"))
        self.commands = self.stack.enter_context(patch.object(removal, "run_checked", return_value=b""))
        self.stack.enter_context(patch.object(removal, "observe_containers", return_value=[]))
        self.stack.enter_context(patch.object(removal, "docker", return_value=b""))

    def review(self, project=None):
        return removal.remove_project(self.cfg, {"action": "delete-preview", "project": project or self.observed})

    def apply(self, review, **changes):
        request = {"action": "delete", "project": review["project"], "review": review["review"],
                   "confirmation": review["folder"], "actor": "fixture", **changes}
        return removal.remove_project(self.cfg, request)

    def test_observed_project_and_inventory_are_removed_only_after_confirmation(self):
        review = self.review()
        self.assertTrue(self.folder.exists())
        with self.assertRaisesRegex(admin.ProjectError, "confirm"):
            self.apply(review, confirmation="other")
        self.commands.assert_not_called()
        self.assertEqual(self.apply(review)["removed"], self.observed)
        self.assertFalse(self.folder.exists())
        inv = removal.inventory_document(self.db)
        self.assertEqual([p["id"] for p in inv["projects"]], ["other"])
        self.assertEqual(inv["sites"][0]["project_ids"], ["other"])
        self.assertEqual(list(inv["containers"]["by_project"]), ["other"])
        self.assertEqual(self.apply(review)["removed"], self.observed)
        self.assertEqual(self.db.execute("SELECT count(*) FROM audit").fetchone()[0], 1)

    def test_managed_project_with_existing_folder_and_job(self):
        project = {"id": "managed", "storage_folder": "sample"}
        self.db.execute("INSERT INTO projects VALUES ('managed',?)", (json.dumps(project),))
        self.db.execute("INSERT INTO jobs VALUES ('job-test','managed','succeeded')")
        self.db.execute("INSERT INTO requests VALUES ('key','job-test')")
        self.db.execute("INSERT INTO ports VALUES ('managed')")
        self.db.commit()
        (self.state / "job-logs").mkdir()
        log = self.state / "job-logs/job-test.log"
        log.write_text("mock")
        result = self.apply(self.review("managed"))
        self.assertEqual(result["removed_jobs"], ["job-test"])
        self.assertFalse(log.exists())
        self.assertEqual(self.db.execute("SELECT id FROM projects").fetchall(), [("other",)])
        for table in ("jobs", "requests", "ports"):
            self.assertEqual(self.db.execute(f"SELECT count(*) FROM {table}").fetchone()[0], 0)

    def test_busy_server_or_replaced_folder_cannot_use_an_old_review(self):
        review = self.review()
        self.db.execute("INSERT INTO jobs VALUES ('job-busy','other','running')")
        self.db.commit()
        with self.assertRaisesRegex(admin.ProjectError, "active operations"):
            self.apply(review)
        self.commands.assert_not_called()
        self.folder.rename(self.folder.with_name("old"))
        self.folder.mkdir()
        (self.folder / "compose.yaml").write_text("services: {}")
        with self.assertRaisesRegex(admin.ProjectError, "changed"):
            self.apply(review)
        self.assertTrue(self.folder.is_dir())

    def test_foreign_container_using_the_folder_blocks_removal(self):
        row = {"id": "another", "name": "/other", "labels": {}, "mounts": [{"Type":"bind", "Source": str(self.folder / "data")}],
               "networks": {}}
        with patch.object(removal, "observe_containers", return_value=[row]), self.assertRaisesRegex(admin.ProjectError, "Another container"):
            self.review()

    def test_names_merge_and_restore_independently_of_folder_names(self):
        entry = {"folder": "sample", "name": "My shop"}
        other = {"folder": "other", "name": "Other project"}
        admin.names(self.cfg, "backup", {self.observed: entry})
        admin.names(self.cfg, "backup", {"other": other})
        self.assertEqual(admin.names(self.cfg, "restore", {}), {self.observed: entry, "other": other})
        admin.names(self.cfg, "forget", (self.observed,))
        self.assertEqual(admin.names(self.cfg, "restore", {}), {"other": other})
        self.assertEqual((self.state / "project-names.json").stat().st_mode & 0o777, 0o600)

    @unittest.skipUnless(os.environ.get("DOCKYARD_FIXTURE_DOCKER") == "1", "requires local disposable Docker resources")
    def test_real_compose_deletion_and_interrupted_volume_cleanup(self):
        group = "dockyard-test-" + uuid.uuid4().hex[:16]
        external = group + "_shared"
        cli = ["docker", "--context", "desktop-linux"]
        compose = [*cli, "compose", "-p", group, "-f", str(self.folder / "compose.yaml")]
        def run(cmd):
            return subprocess.run(cmd, capture_output=True, check=True).stdout
        def cleanup():
            subprocess.run([*compose, "down", "--volumes"], capture_output=True)
            subprocess.run([*cli, "volume", "rm", external, group + "_data"], capture_output=True)
            subprocess.run([*cli, "network", "rm", group + "_default"], capture_output=True)
        self.addCleanup(cleanup)
        (self.folder / "compose.yaml").write_text(
            f"services:\n  test:\n    image: postgres:16-alpine\n    entrypoint: [sleep, '240']\n"
            f"    labels: [dockyard.fixture={group}]\n    volumes: [data:/var/lib/postgresql/data, shared:/shared]\n"
            f"volumes:\n  data: {{}}\n  shared: {{external: true, name: {external}}}\n")
        run([*cli, "volume", "create", "--label", "com.docker.compose.project=" + group, "--label", "com.docker.compose.volume=shared", external])
        run([*compose, "up", "-d", "--pull", "never"])
        # Each read is limited to our fixture. A real Docker client performs all Docker mutations.
        interrupted = False
        def fixture_docker(cfg, *args):
            nonlocal interrupted
            args = list(args)
            if args[0] == "ps":
                args += ["--filter", "label=dockyard.fixture=" + group]
            if args[:2] in (["network", "ls"], ["volume", "ls"]):
                args += ["--filter", "label=com.docker.compose.project=" + group]
            if args[:2] == ["volume", "rm"] and not interrupted:
                interrupted = True
                raise admin.ProjectError("simulated transport interruption")
            return run(cli + args)
        # Restore the actual observer for this test while keeping the server and database disposable.
        with patch.object(removal, "observe_containers", REAL_OBSERVER), patch.object(removal, "docker", fixture_docker):
            review = self.review()
            self.assertEqual(review["volumes"], [group + "_data"])
            self.assertEqual(len(review["containers"]), 1)
            with self.assertRaisesRegex(admin.ProjectError, "simulated"):
                self.apply(review, remove_volumes=True)
            retry = self.review()
            self.assertEqual(retry["containers"], [])
            self.assertEqual(retry["volumes"], [group + "_data"])
            self.apply(retry, remove_volumes=True)
        self.assertFalse(self.folder.exists())
        self.assertTrue(run([*cli, "volume", "inspect", "--format", "{{.Name}}", external]).strip())
        self.assertNotEqual(subprocess.run([*cli, "volume", "inspect", group + "_data"], capture_output=True).returncode, 0)


REAL_OBSERVER = removal.observe_containers
if __name__ == "__main__":
    unittest.main()
