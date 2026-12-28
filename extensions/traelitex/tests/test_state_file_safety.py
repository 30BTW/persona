"""Local SQLite state file and sidecar validation: symlinks, FIFOs and private permissions."""
import os
import shutil
import sqlite3
import tempfile
import unittest

import helpers  # noqa: F401
from traelite_persona.store import Store


class StateFileSafetyTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="traelite-state-")
        self.addCleanup(shutil.rmtree, self.dir, True)

    def symlink_or_skip(self, target, link):
        try:
            os.symlink(target, link)
        except (OSError, NotImplementedError, AttributeError) as exc:
            self.skipTest("symlinks are unavailable here: %s" % type(exc).__name__)

    def test_database_symlink_is_refused_without_touching_the_target(self):
        victim = os.path.join(self.dir, "other.db")
        con = sqlite3.connect(victim)
        con.execute("CREATE TABLE notes(x TEXT)")
        con.execute("INSERT INTO notes VALUES ('keep')")
        con.commit()
        con.close()
        os.chmod(victim, 0o644)
        link = os.path.join(self.dir, "traelite.db")
        self.symlink_or_skip(victim, link)
        with self.assertRaises((ValueError, OSError)):
            Store(link)
        self.assertTrue(os.path.islink(link))
        self.assertEqual(os.stat(victim).st_mode & 0o777, 0o644)
        con = sqlite3.connect(victim)
        try:
            tables = [r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='table'")]
            self.assertEqual(tables, ["notes"])
            self.assertEqual(con.execute("SELECT x FROM notes").fetchall(), [("keep",)])
        finally:
            con.close()

    def test_non_regular_sqlite_sidecars_are_refused_before_opening(self):
        for side in ("-journal", "-wal", "-shm"):
            with self.subTest(side=side):
                directory = tempfile.mkdtemp(prefix="traelite-side-", dir=self.dir)
                db = os.path.join(directory, "traelite.db")
                with open(db, "wb"):
                    pass
                victim = os.path.join(directory, "victim.bin")
                with open(victim, "wb") as f:
                    f.write(b"V" * 64)
                os.chmod(victim, 0o644)
                self.symlink_or_skip(victim, db + side)
                with self.assertRaises(ValueError):
                    Store(db)
                self.assertTrue(os.path.islink(db + side))
                with open(victim, "rb") as f:
                    self.assertEqual(f.read(), b"V" * 64)
                self.assertEqual(os.stat(victim).st_mode & 0o777, 0o644)

    def test_hardlinked_database_path_is_refused_without_touching_the_target(self):
        victim = os.path.join(self.dir, "other.db")
        con = sqlite3.connect(victim)
        con.execute("CREATE TABLE notes(x TEXT)")
        con.execute("INSERT INTO notes VALUES ('keep')")
        con.commit()
        con.close()
        os.chmod(victim, 0o644)
        link = os.path.join(self.dir, "traelite.db")
        try:
            os.link(victim, link)
        except (OSError, NotImplementedError, AttributeError) as exc:
            self.skipTest("hard links are unavailable here: %s" % type(exc).__name__)
        with self.assertRaises(ValueError):
            Store(link)
        self.assertEqual(os.stat(victim).st_mode & 0o777, 0o644)
        con = sqlite3.connect(victim)
        try:
            tables = [r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='table'")]
            self.assertEqual(tables, ["notes"])
        finally:
            con.close()

    def test_fifo_database_path_is_refused(self):
        db = os.path.join(self.dir, "traelite.db")
        try:
            os.mkfifo(db)
        except (OSError, AttributeError, NotImplementedError) as exc:
            self.skipTest("FIFOs are unavailable here: %s" % type(exc).__name__)
        with self.assertRaises(ValueError):
            Store(db)

    def test_regular_database_and_sidecars_are_private(self):
        db = os.path.join(self.dir, "traelite.db")
        store = Store(db)
        self.addCleanup(store.close)
        store.set_meta("probe", "1")
        self.assertEqual(store.meta("probe"), "1")
        self.assertEqual(os.stat(self.dir).st_mode & 0o777, 0o700)
        self.assertEqual(os.stat(db).st_mode & 0o777, 0o600)
        for side in ("-wal", "-shm"):
            path = db + side
            if os.path.exists(path):
                self.assertEqual(os.stat(path).st_mode & 0o777, 0o600)
