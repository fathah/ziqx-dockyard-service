import io
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

from migrator import Blocked, capture_folder


class FolderCaptureTests(unittest.TestCase):
    def test_transient_change_discards_partial_export(self):
        with tempfile.TemporaryDirectory() as state:
            marker = Path(state) / "attempt"
            script = """
import pathlib, sys
marker = pathlib.Path(sys.argv[1])
if not marker.exists():
    marker.touch()
    print('unsealed partial output')
    sys.exit('MIGRATION_SOURCE_CHANGED')
print('verified on second capture')
"""
            delivered = io.BytesIO()
            capture_folder([sys.executable, "-c", script, str(marker)], state, delivered)
            self.assertEqual(delivered.getvalue(), b"verified on second capture\n")
            self.assertEqual(list(Path(state).iterdir()), [marker])

    def test_only_source_change_is_retried_and_no_failed_bytes_escape(self):
        for code, count, expected in [
                ("MIGRATION_SOURCE_CHANGED", 2, "MIGRATION_FOLDER_CAPTURE_CHANGED"),
                ("PROJECT_BUSY", 1, "PROJECT_BUSY")]:
            with self.subTest(code=code), tempfile.TemporaryDirectory() as state:
                attempts = Path(state) / "attempts"
                script = ("import sys; open(sys.argv[1], 'a').write('1'); "
                          "print('incomplete'); sys.exit(sys.argv[2])")
                delivered = io.BytesIO()
                with self.assertRaisesRegex(Blocked, expected):
                    capture_folder([sys.executable, "-c", script, str(attempts), code], state, delivered)
                self.assertEqual(attempts.read_text(), "1" * count)
                self.assertEqual(delivered.getvalue(), b"")

    def test_disk_reserve_stops_capture_and_cleans_up(self):
        with tempfile.TemporaryDirectory() as state, patch("os.fstatvfs") as fs:
            fs.return_value.f_bavail = 1
            fs.return_value.f_frsize = 4096
            fs.return_value.f_blocks = 65536
            delivered = io.BytesIO()
            with self.assertRaisesRegex(Blocked, "MIGRATION_FOLDER_SOURCE_SPACE"):
                capture_folder([sys.executable, "-c", "print('partial')"], state, delivered)
            self.assertEqual(delivered.getvalue(), b"")
            self.assertEqual(list(Path(state).iterdir()), [])
