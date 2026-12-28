"""Regression tests for scripts/operations/main_watch_verify.py."""
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import main_watch_verify as mvv  # noqa: E402


class MainWatchVerifyTimeoutTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.worktree = Path(self.temp.name)
        (self.worktree / "server").mkdir()
        (self.worktree / "server/go.mod").write_text("module example.com/test\n", encoding="utf-8")

    def test_default_persona_and_extra_lane_timeouts_are_preserved(self):
        resolved = mvv.commands({"profile": "persona", "extra_lanes": ["server"]}, self.worktree)
        by_name = {name: timeout for name, _, timeout in resolved}
        self.assertEqual(by_name["Go build"], 3600)
        self.assertEqual(by_name["Go vet"], 3600)
        self.assertEqual(by_name["Repository guards"], 900)
        self.assertEqual(by_name["Script and documentation guards"], 1800)
        self.assertEqual(by_name["server"], 7200)

    def test_commands_profile_extra_lane_uses_7200_when_timeout_omitted(self):
        config = {
            "profile": "commands",
            "commands": [
                {"name": "fast", "argv": ["true"], "timeout_seconds": 120},
                {"name": "default-cmd", "argv": ["true"]},
            ],
            "extra_lanes": ["runtimes"],
        }
        resolved = mvv.commands(config, self.worktree)
        by_name = {name: timeout for name, _, timeout in resolved}
        self.assertEqual(by_name["fast"], 120)
        self.assertEqual(by_name["default-cmd"], 3600)
        self.assertEqual(by_name["runtimes"], 7200)

    def test_explicit_config_timeout_overrides_persona_and_extra_lanes(self):
        resolved = mvv.commands(
            {"profile": "persona", "extra_lanes": ["server"], "timeout_seconds": 1200},
            self.worktree,
        )
        self.assertTrue(all(timeout == 1200 for _, _, timeout in resolved))

    def test_invalid_config_timeout_is_rejected(self):
        for bad in (0, 59, 21601, True, None, "600"):
            with self.subTest(timeout=bad), self.assertRaises(mvv.WatchError):
                mvv.commands({"profile": "persona", "timeout_seconds": bad}, self.worktree)


if __name__ == "__main__":
    unittest.main()
