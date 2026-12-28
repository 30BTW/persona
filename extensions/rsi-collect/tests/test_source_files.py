from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import sqlite3
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from rsi_collect import sources

MANIFEST = json.loads((ROOT / "persona-extension.json").read_text(encoding="utf-8"))
DEFAULTS = {key: spec["default"] for key, spec in MANIFEST["configuration"]["properties"].items()}


def make_symlink(link, target, target_is_directory=False):
    try:
        link.symlink_to(target, target_is_directory=target_is_directory)
    except (OSError, NotImplementedError):
        return False
    return True


class SourceFilesTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="rsi source ")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.since = datetime.now(timezone.utc) - timedelta(days=14)

    def test_symlink_loops_are_skipped_across_sources(self):
        store = self.root / "store"
        valid = store / "drops" / "chat_demo_1"
        valid.mkdir(parents=True)
        (valid / "meta.json").write_text(json.dumps({
            "chat_id": "chat_demo_1", "chat_type": "group",
            "updated_at": datetime.now(timezone.utc).isoformat()}), encoding="utf-8")
        (valid / "messages.jsonl").write_text(json.dumps({"text": "kept"}) + "\n", encoding="utf-8")
        looped = store / "drops" / "chat_loop"
        looped.mkdir(parents=True)
        if not make_symlink(looped / "meta.json", looped / "meta.json"):
            self.skipTest("symlinks are unavailable")
        looped_file = store / "drops" / "chat_demo_loop_file"
        looped_file.mkdir(parents=True)
        (looped_file / "meta.json").write_text(json.dumps({
            "chat_id": "chat_demo_1", "chat_type": "group",
            "updated_at": datetime.now(timezone.utc).isoformat()}), encoding="utf-8")
        if not make_symlink(looped_file / "messages.jsonl", looped_file / "messages.jsonl"):
            self.skipTest("symlinks are unavailable")
        bundles = list(sources.file_bundles(store, ["chat_demo_1"], self.since))
        self.assertEqual([bundle["event_id"] for bundle in bundles],
                         ["chat_demo_1", "chat_demo_loop_file"])
        self.assertEqual(bundles[0]["messages"], [{"text": "kept"}])
        self.assertEqual(bundles[1]["messages"], [])

        larkx_loop = self.root / "larkx-loop.db"
        if not make_symlink(larkx_loop, larkx_loop):
            self.skipTest("symlinks are unavailable")
        self.assertEqual(list(sources.larkx_bundles(larkx_loop, ["chat_demo_1"], self.since)), [])
        self.assertEqual(list(sources.case_database(larkx_loop, ["chat_demo_1"], self.since)), [])
        self.assertIsNone(sources.read(larkx_loop))

    def test_larkx_path_resolves_symlinked_parents_and_dot_segments(self):
        real = self.root / "real"
        real.mkdir()
        cache = real / "larkx.db"
        with sqlite3.connect(cache) as db:
            db.execute("CREATE TABLE chats(id, kind)")
            db.execute("CREATE TABLE messages(id, chat, text, at)")
            db.execute("INSERT INTO chats VALUES (?, ?)", ("chat_demo_1", "group"))
            db.execute("INSERT INTO messages VALUES (?, ?, ?, ?)",
                       ("m1", "chat_demo_1", "cache kept", datetime.now(timezone.utc).timestamp()))
        alias = self.root / "alias"
        if not make_symlink(alias, real, target_is_directory=True):
            self.skipTest("symlinks are unavailable")
        config = {**DEFAULTS, "enable_larkx": True, "larkx_db_path": str(alias / "larkx.db"),
                  "chat_ids": ["chat_demo_1"]}
        bundles = list(sources.collect(config, self.since))
        self.assertEqual(len(bundles), 1)
        self.assertEqual(bundles[0]["messages"][0]["text"], "cache kept")

        config["larkx_db_path"] = str(real / ".." / "real" / "larkx.db")
        bundles = list(sources.collect(config, self.since))
        self.assertEqual(len(bundles), 1)
        self.assertEqual(bundles[0]["messages"][0]["text"], "cache kept")

        final_link = self.root / "linked.db"
        if not make_symlink(final_link, cache):
            self.skipTest("symlinks are unavailable")
        config["larkx_db_path"] = str(final_link)
        self.assertEqual(list(sources.collect(config, self.since)), [])

    def test_larkx_looped_parent_is_skipped(self):
        parent = self.root / "looped-parent"
        if not make_symlink(parent, parent, target_is_directory=True):
            self.skipTest("symlinks are unavailable")
        config = {**DEFAULTS, "enable_larkx": True, "larkx_db_path": str(parent / "larkx.db"),
                  "chat_ids": ["chat_demo_1"]}
        self.assertEqual(list(sources.collect(config, self.since)), [])

    def test_case_database_treats_null_messages_as_empty(self):
        database = self.root / "cases.db"
        with sqlite3.connect(database) as db:
            db.execute("CREATE TABLE cases(case_id, chat_id, chat_type, updated_at, messages, actions)")
            db.executemany("INSERT INTO cases VALUES (?, ?, ?, ?, ?, ?)", [
                ("empty", "chat_demo_1", "group", datetime.now(timezone.utc).timestamp(), None, "[]"),
                ("kept", "chat_demo_1", "group", datetime.now(timezone.utc).timestamp(),
                 '[{"text":"kept"}]', None),
            ])
        bundles = list(sources.case_database(database, ["chat_demo_1"], self.since))
        self.assertEqual([bundle["event_id"] for bundle in bundles], ["empty", "kept"])
        self.assertEqual(bundles[0]["messages"], [])
        self.assertEqual(bundles[0]["actions"], [])
        self.assertEqual(bundles[1]["messages"], [{"text": "kept"}])
        self.assertEqual(bundles[1]["actions"], [])

    def test_file_read_limits_and_non_regular_files(self):
        source = self.root / "source.txt"
        source.write_bytes(b"a" * 32)
        with mock.patch.object(sources, "MAX_FILE_BYTES", 32):
            self.assertEqual(sources.read(source), "a" * 32)
            source.write_bytes(b"a" * 33)
            with self.assertRaises(ValueError):
                sources.read(source)
        outside = self.root / "outside.txt"
        outside.write_text("outside", encoding="utf-8")
        link = self.root / "link.txt"
        if not make_symlink(link, outside):
            self.skipTest("symlinks are unavailable")
        self.assertIsNone(sources.read(link))
        self.assertIsNone(sources.read(self.root / "missing.txt"))
        with self.assertRaises((ValueError, OSError)):
            sources.read(self.root)
        if hasattr(os, "mkfifo"):
            fifo = self.root / "pipe.txt"
            os.mkfifo(fifo)
            with self.assertRaises(ValueError):
                sources.read(fifo)

    def test_file_reading_strips_bom_and_replaces_invalid_utf8(self):
        meta = self.root / "meta.json"
        meta.write_bytes(b"\xef\xbb\xbf" + json.dumps({
            "chat_id": "chat_demo_1", "chat_type": "group",
            "updated_at": datetime.now(timezone.utc).isoformat()}).encode("utf-8"))
        self.assertEqual(sources.header(meta)["chat_id"], "chat_demo_1")
        messages = self.root / "messages.jsonl"
        messages.write_bytes(b'\xef\xbb\xbf{"text":"bom kept"}\n{"text":"bad\xffbyte"}\n')
        rows = sources.jsonl(messages)
        self.assertEqual(rows[0], {"text": "bom kept"})
        self.assertEqual(rows[1]["text"], "bad\ufffdbyte")

    def test_recent_handles_utc_naive_and_invalid_timestamps(self):
        now = datetime.now(timezone.utc)
        self.assertTrue(sources.recent(now.isoformat().replace("+00:00", "Z"), self.since))
        self.assertTrue(sources.recent(now.replace(tzinfo=None).isoformat(), self.since))
        self.assertTrue(sources.recent(now.timestamp(), self.since))
        self.assertFalse(sources.recent((now - timedelta(days=30)).timestamp(), self.since))
        self.assertFalse(sources.recent("not-a-timestamp", self.since))
        self.assertFalse(sources.recent(None, self.since))
        self.assertFalse(sources.recent(True, self.since))

    def test_admit_requires_allowlisted_group_metadata(self):
        self.assertTrue(sources.admit("chat_demo_1", " Group ", {"chat_demo_1"}))
        self.assertFalse(sources.admit("chat_demo_1", "p2p", {"chat_demo_1"}))
        self.assertFalse(sources.admit("chat_demo_1", "", {"chat_demo_1"}))
        self.assertFalse(sources.admit("chat_demo_2", "group", {"chat_demo_1"}))
        self.assertFalse(sources.admit(123, "group", {"chat_demo_1"}))
        self.assertFalse(sources.admit("chat_demo_1", None, {"chat_demo_1"}))


if __name__ == "__main__":
    unittest.main()
