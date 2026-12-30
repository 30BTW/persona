"""Protected family owners use the same version and name rules at publication and install."""
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock

import hub_tools


class ProtectedOwnerTests(unittest.TestCase):
    def check(self, *names, owner="note-pad", engines=">=202612310000"):
        manifest = {"id": owner, "engines": {"persona": engines},
                    "contributes": {"mcp_tools": [{"id": name} for name in names]}}
        return hub_tools.check_manifest(owner, manifest, ["notepad_builtin"],
                                        {"note-pad": ["notepad_host"]})

    def test_new_names_require_the_exact_owner_and_a_free_name(self):
        self.assertEqual(self.check("notepad_find", "notepad_save"), [])
        for name in ("notepad_", "other_find", "notepad_builtin", "notepad_host"):
            with self.subTest(name=name):
                self.assertTrue(self.check(name))
        self.assertTrue(self.check("notepad_find", owner="notepad"))
        self.assertTrue(self.check("notepad_find", "notepad_host", engines=""))

    def test_effective_engine_floor(self):
        for value in ("", ">=202612302359", "<202612310001", ">=202612310000 <202612310000", "bad"):
            with self.subTest(value=value):
                self.assertIn("engines.persona", " ".join(self.check("notepad_find", engines=value)))
        self.assertEqual(self.check("notepad_find", engines=">=1 <202701010000 >=202612310001"), [])
        self.assertEqual(self.check(engines=""), [])

    def test_sparse_checkout_reserves_current_names_and_snapshot(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(hub_tools, "ROOT", tmp):
            root = pathlib.Path(tmp)
            directory = root / hub_tools.PROMPTS_MCP / "example"
            directory.mkdir(parents=True)
            (directory / "notepad_builtin.md").write_text("Example")
            git = ["git", "-C", tmp, "-c", "user.name=Test", "-c", "user.email=test@example.com"]
            for args in (["init", "-q"], ["add", "server"], ["commit", "-qm", "Fixture"]):
                subprocess.run(git + args, check=True, capture_output=True)
            full = hub_tools.current_tools()
            subprocess.run(git + ["sparse-checkout", "set", "--cone", "scripts"], check=True, capture_output=True)
            self.assertFalse(directory.exists())
            self.assertEqual(hub_tools.current_tools(), full)
            self.assertIn("notepad_builtin", full)
            self.assertIn("ask_user", full)

    def test_unreadable_prompt_tree_never_silently_uses_only_the_snapshot(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(hub_tools, "ROOT", tmp):
            with self.assertRaises(ValueError):
                hub_tools.current_tools()
