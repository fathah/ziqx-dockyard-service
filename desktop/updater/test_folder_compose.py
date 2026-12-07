import hashlib
import io
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import create_stopped
import migrator


@unittest.skipUnless(os.geteuid() == 0 and os.path.isdir("/root"), "uses trusted Linux root-owned paths")
class FolderComposeTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(dir="/root")
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        self.folder = root / "libstackz"
        self.folder.mkdir()
        self.file = self.folder / "docker-compose.yml"
        self.original = b"services: {web: {image: alpine}}\n"
        self.file.write_bytes(self.original)
        self.file.chmod(0o640)
        self.state = root / "state"
        self.state.mkdir()
        self.config = dict(projects_root=str(root), state_dir=str(self.state))
        with sqlite3.connect(self.state / "state.db") as db:
            db.execute("CREATE TABLE projects (data TEXT NOT NULL)")
        self.docker = self.enterDocker()

    def enterDocker(self):
        mock = patch("subprocess.run", return_value=subprocess.CompletedProcess([], 0, b"", b""))
        self.addCleanup(mock.stop)
        return mock.start()

    def edit(self, expected="read", content=b""):
        return migrator.edit_folder_compose(self.config, "libstackz", self.file.name, expected, io.BytesIO(content))

    def dotenv(self, expected="read", content=b""):
        return migrator.edit_folder_compose(self.config, "libstackz", ".env", expected, io.BytesIO(content))

    def test_create_private_dotenv_then_edit(self):
        initial = self.dotenv()
        self.assertEqual(initial, {"compose": "", "sha256": "absent"})
        saved = self.dotenv(initial["sha256"], b"LIBSTACKZ_POSTGRES_PASSWORD=test-value\n")
        self.assertEqual(saved, self.dotenv())
        self.assertEqual((self.folder / ".env").stat().st_mode & 0o777, 0o600)
        self.dotenv(saved["sha256"], b"KEY=other-value\n")
        self.assertEqual((self.folder / ".env").read_bytes(), b"KEY=other-value\n")
        self.assertEqual(self.file.read_bytes(), self.original)
        self.assertTrue(all(call.args[0][3:5] == ["ps", "-aq"] for call in self.docker.call_args_list))

    def test_new_dotenv_preserves_concurrent_file_even_when_empty(self):
        token = self.dotenv()["sha256"]
        (self.folder / ".env").touch()
        with self.assertRaisesRegex(migrator.Blocked, "CHANGED"):
            self.dotenv(token, b"HELLO=world")
        self.assertEqual((self.folder / ".env").read_bytes(), b"")

    def test_linked_dotenv_is_rejected(self):
        (self.folder / ".env").symlink_to(self.file)
        with self.assertRaises(migrator.Blocked):
            self.dotenv()
        self.assertEqual(self.file.read_bytes(), self.original)

    def test_save_then_read(self):
        original = self.edit()
        self.assertEqual(original["compose"], self.original.decode())
        new = b"services: {web: {image: alpine}, postgres: {image: postgres:16}}\n"
        saved = self.edit(original["sha256"], new)
        self.assertEqual(self.file.read_bytes(), new)
        self.assertEqual(self.edit(), saved)
        self.assertEqual(self.file.stat().st_mode & 0o777, 0o640)
        for call in self.docker.call_args_list:
            self.assertEqual(call.args[0][3:5], ["ps", "-aq"])

    def test_conflicting_edit(self):
        original = self.edit()
        self.file.write_text("# operator changed this\n")
        with self.assertRaisesRegex(migrator.Blocked, "CHANGED"):
            self.edit(original["sha256"], self.original)
        self.assertEqual(self.file.read_text(), "# operator changed this\n")

    def test_containers_appeared_before_save(self):
        original = self.edit()
        self.docker.return_value.stdout = b"some-id\n"
        with self.assertRaisesRegex(migrator.Blocked, "IN_USE"):
            self.edit(original["sha256"], b"new")
        self.assertEqual(self.file.read_bytes(), self.original)

    def test_managed_folder(self):
        with sqlite3.connect(self.state / "state.db") as db:
            db.execute("INSERT INTO projects VALUES (?)", (json.dumps({"id": "existing-abc", "adoption": {"source_name": "libstackz"}}),))
        with self.assertRaisesRegex(migrator.Blocked, "IN_USE"):
            self.edit()

    def test_symlink(self):
        original = self.file.with_name("private")
        self.file.rename(original)
        self.file.symlink_to(original)
        with self.assertRaises(migrator.Blocked):
            self.edit()

    def test_missing_external_network_reported_before_pull(self):
        config_path = self.state / "config.json"
        config_path.write_text(json.dumps(self.config))
        spec = {"name": "libstackz", "services": {"web": {"image": "alpine"}},
                "networks": {"shared": {"name": "ziqx-shared", "external": True}}}

        def fake_docker(args, cwd, error, timeout=60):
            if "config" in args:
                return json.dumps(spec).encode()
            if args[0] == "ps":
                return b""
            if args[:2] == ["network", "inspect"]:
                raise create_stopped.Blocked(error)
            self.fail("Unexpected Docker operation")

        with patch.object(create_stopped, "docker", side_effect=fake_docker):
            with self.assertRaisesRegex(create_stopped.Blocked, "external-network:ziqx-shared"):
                create_stopped.prepare("libstackz", hashlib.sha256(b"web").hexdigest(), config_path)


if __name__ == "__main__":
    unittest.main()
