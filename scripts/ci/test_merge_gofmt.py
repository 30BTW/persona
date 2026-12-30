"""Tests for scripts/ci/merge_gofmt.py."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import merge_gofmt  # noqa: E402

FORMATTED = "package demo\n\nfunc F() int {\n\treturn 1\n}\n"
UNFORMATTED = "package demo\n\nfunc F() int {\nreturn 1\n}\n"


class MergeGoFmtTests(unittest.TestCase):
    def setUp(self):
        self.tempdir = tempfile.TemporaryDirectory(prefix="merge-gofmt-test-")
        self.addCleanup(self.tempdir.cleanup)
        self.root = Path(self.tempdir.name)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Test")
        self.git("config", "user.email", "test@example.invalid")
        self.git("config", "commit.gpgsign", "false")
        self.write("server/base.go", FORMATTED)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "base")
        self.base = self.sha("HEAD")

    def git(self, *args):
        return subprocess.run(
            ["git", "-C", str(self.root), *args],
            check=True,
            capture_output=True,
            text=True,
            encoding="utf-8",
        ).stdout.strip()

    def sha(self, rev):
        return self.git("rev-parse", rev)

    def write(self, rel, text):
        target = self.root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(text, encoding="utf-8")

    def test_refuses_when_gofmt_exits_nonzero_with_empty_output(self):
        self.git("checkout", "-q", "-B", "pr", self.base)
        self.write("server/ok.go", FORMATTED)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "add ok.go")
        head = self.sha("HEAD")

        real_run = merge_gofmt.subprocess.run

        def fail_gofmt(argv, *args, **kwargs):
            if argv and os.path.basename(argv[0]) == "gofmt":
                return subprocess.CompletedProcess(argv, 2, "", "")
            return real_run(argv, *args, **kwargs)

        with mock.patch.object(merge_gofmt.shutil, "which", return_value="/usr/bin/gofmt"), \
                mock.patch.object(merge_gofmt.subprocess, "run", side_effect=fail_gofmt):
            lines = merge_gofmt.check(self.root, self.base, head, out=lambda _: None)
        self.assertTrue(lines, "non-zero gofmt exit with empty output must fail closed")
        self.assertIn("exited with status 2", lines[0])

    @unittest.skipUnless(shutil.which("gofmt"), "gofmt not found")
    def test_type_change_from_symlink_to_unformatted_regular_file_is_checked(self):
        # Commit a symlink at base, then replace it with an unformatted regular .go file (diff status T).
        (self.root / "server/link.go").symlink_to("base.go")
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "add symlink")
        base = self.sha("HEAD")

        self.git("checkout", "-q", "-B", "pr", base)
        (self.root / "server/link.go").unlink()
        self.write("server/link.go", UNFORMATTED)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "replace symlink with unformatted go file")
        head = self.sha("HEAD")

        self.assertEqual(merge_gofmt.changed_go_files(self.root, base, head), ["server/link.go"])
        lines = merge_gofmt.check(self.root, base, head, out=lambda _: None)
        self.assertEqual(lines, ["merge gofmt: needs formatting (run gofmt -w): server/link.go"])

    @unittest.skipUnless(shutil.which("gofmt"), "gofmt not found")
    def test_symlink_go_entry_is_skipped_instead_of_feeding_link_target_to_gofmt(self):
        self.git("checkout", "-q", "-B", "pr", self.base)
        self.write("server/other.go", FORMATTED)
        (self.root / "server/link.go").symlink_to("other.go")
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "add formatted file and symlink")
        head = self.sha("HEAD")

        self.assertEqual(merge_gofmt.changed_go_files(self.root, self.base, head), ["server/other.go"])
        lines = merge_gofmt.check(self.root, self.base, head, out=lambda _: None)
        self.assertEqual(lines, [])

    @unittest.skipUnless(shutil.which("gofmt"), "gofmt not found")
    def test_formatted_passes_and_unformatted_refuses(self):
        self.git("checkout", "-q", "-B", "pr", self.base)
        self.write("sdk/go/good.go", FORMATTED)
        self.write("docs/ignored.go", UNFORMATTED)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "formatted")
        head = self.sha("HEAD")
        self.assertEqual(merge_gofmt.check(self.root, self.base, head, out=lambda _: None), [])

        self.write("sdk/go/bad.go", UNFORMATTED)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "unformatted")
        head = self.sha("HEAD")
        self.assertEqual(
            merge_gofmt.check(self.root, self.base, head, out=lambda _: None),
            ["merge gofmt: needs formatting (run gofmt -w): sdk/go/bad.go"],
        )


if __name__ == "__main__":
    unittest.main()
