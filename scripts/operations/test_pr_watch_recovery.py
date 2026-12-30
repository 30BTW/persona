"""Real-Git recovery tests using only temporary watcher-owned directories."""
import os
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import pr_watch_common
import pr_watch_recovery
import pr_watch_repair


class RecoveryIntegrationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="pr-watch-recovery-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.checkout = self.root / "checkout"
        self.checkout.mkdir()
        self.state = self.root / "state.json"
        self.worktrees = pr_watch_recovery.owned_root(self.state)
        self.worktrees.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"version": 1, "prs": {}, "worktree_leases": {}})
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        subprocess.run(["git", "init", "-q"], cwd=self.checkout, env=env, check=True, capture_output=True)

    def test_owned_path_rejects_external_and_symlinked_directories(self):
        (self.root / "outside").mkdir()
        for path in (self.root, self.root / "outside", self.worktrees, self.root / "state.json"):
            with self.subTest(path=path):
                if not path.exists():
                    path.touch()
                try:
                    pr_watch_recovery.owned_path(self.state, path)
                except pr_watch_common.WatchError:
                    pass
                else:
                    self.fail("accepted unsafe cleanup path: %s" % path)
        link = self.root / "link"
        link.symlink_to(self.worktrees, target_is_directory=True)
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.owned_path(self.state, link / "entry")

    def test_disk_pressure_reclaims_only_inactive_watcher_worktrees(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        os.utime(stale, (1, 1))
        active = self.worktrees / "persona-8-active"
        active.mkdir()
        outside = self.root / "outside"
        outside.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"version": 1, "prs": {}, "worktree_leases": {
            str(stale): {"active": False, "heartbeat": 1},
            str(active): {"active": True, "heartbeat": 1},
        }})
        def fake_run(argv, **kwargs):
            code = 1 if argv[:3] == ["git", "worktree", "remove"] else 0
            return subprocess.CompletedProcess(argv, code, "", "stale registration" if code else "")
        with patch.object(pr_watch_recovery, "run", side_effect=fake_run):
            self.assertTrue(pr_watch_recovery.recover_worktree_failure(
                self.checkout, self.state, "fatal: Out of diskspace", protected=[active]))
        self.assertFalse(stale.exists())
        self.assertTrue(active.exists())
        self.assertTrue(outside.exists())

    def test_unregistered_and_active_worktrees_are_never_bulk_deleted(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        os.utime(stale, (1, 1))
        active = self.worktrees / "persona-8-active"
        active.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(active): {"active": True, "heartbeat": 1}}})
        self.assertFalse(pr_watch_recovery.recover_worktree_failure(
            self.checkout, self.state, "fatal: no space left", protected=[active]))
        self.assertTrue(stale.exists())
        self.assertTrue(active.exists())

    def test_registered_worktree_is_not_recursively_deleted_after_a_remove_failure(self):
        registered = self.worktrees / "persona-7-live"
        registered.mkdir()
        (registered / ".git").write_text("gitdir: " + str(self.checkout / ".git/worktrees/persona-7-live") + "\n")
        registration = self.checkout / ".git/worktrees/persona-7-live"
        registration.parent.mkdir(parents=True)
        registration.mkdir()
        with patch.object(pr_watch_recovery, "run", return_value=subprocess.CompletedProcess([], 1, "", "registered")):
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_recovery.remove_worktree(self.checkout, self.state, registered)
        self.assertTrue(registered.exists())
        self.assertTrue(registration.exists())

    def test_unregistered_failed_worktree_can_be_removed(self):
        broken = self.worktrees / "persona-7-broken"
        broken.mkdir()
        (broken / "partial-artifact").write_text("from failed checkout")
        with patch.object(pr_watch_recovery, "run", side_effect=[
                subprocess.CompletedProcess([], 128, "", "not a working tree"),
                subprocess.CompletedProcess([], 0, "", ""),
                subprocess.CompletedProcess([], 0, "", "")]):
            pr_watch_recovery.remove_worktree(self.checkout, self.state, broken)
        self.assertFalse(broken.exists())

    def test_empty_mkdtemp_reservation_can_be_removed(self):
        broken = self.worktrees / "persona-7-empty"
        broken.mkdir()
        with patch.object(pr_watch_recovery, "run", side_effect=[
                subprocess.CompletedProcess([], 128, "", "not a working tree"),
                subprocess.CompletedProcess([], 0, "", ""),
                subprocess.CompletedProcess([], 0, "", "")]):
            pr_watch_recovery.remove_worktree(self.checkout, self.state, broken)
        self.assertFalse(broken.exists())

    def test_successful_git_remove_with_a_remaining_directory_is_not_reclaimed(self):
        remaining = self.worktrees / "persona-7-remaining"
        remaining.mkdir()
        with patch.object(pr_watch_recovery, "run", return_value=subprocess.CompletedProcess([], 0, "", "")):
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_recovery.remove_worktree(self.checkout, self.state, remaining)
        self.assertTrue(remaining.exists())

    def test_failed_worktree_removal_is_not_counted_as_reclaimed(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(stale): {"active": False, "heartbeat": 1}}})
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=pr_watch_common.WatchError("registered")):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 0)
        self.assertTrue(stale.exists())

    def test_successful_removal_counts_even_if_lease_persistence_fails(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(stale): {"active": False, "heartbeat": 1}}})
        state = type("State", (), {"lock": __import__("threading").RLock(),
                                   "data": json.loads(self.state.read_text())})()
        def remove(checkout, state_file, path):
            stale.rmdir()
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=remove), \
                patch.object(pr_watch_recovery, "atomic_leases", side_effect=OSError("disk full")):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, state=state), 1)
        self.assertFalse(stale.exists())
        self.assertNotIn(str(stale), state.data["worktree_leases"])

    def test_companion_is_reclaimed_with_its_main_worktree(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        companion = Path(str(stale) + "-base-check")
        companion.mkdir()
        (companion / "evidence").write_text("full base checkout")
        state = type("State", (), {"lock": __import__("threading").RLock(),
                                   "data": {"worktree_leases": {
                                       str(stale): {"active": False, "heartbeat": 1},
                                       str(companion): {"active": False, "heartbeat": 1},
                                   }}})()
        removed = []
        def remove(checkout, state_file, path):
            removed.append(path)
            (companion / "evidence").unlink(missing_ok=True)
            path.rmdir()
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=remove):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, state=state), 1)
        self.assertEqual(removed, [companion, stale])
        self.assertNotIn(str(companion), state.data["worktree_leases"])
        self.assertNotIn(str(stale), state.data["worktree_leases"])

    def test_orphaned_base_check_worktree_without_main_lease_is_reclaimed(self):
        companion = self.worktrees / "persona-7-old-base-check"
        companion.mkdir()
        (companion / "evidence").write_text("left behind after main worktree removal")
        state = type("State", (), {"lock": __import__("threading").RLock(),
                                   "data": {"worktree_leases": {
                                       str(companion): {"repository": "example/one", "active": False, "heartbeat": 1},
                                   }}})()
        removed = []

        def remove(checkout, state_file, path):
            removed.append(path)
            (companion / "evidence").unlink(missing_ok=True)
            path.rmdir()

        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=remove):
            self.assertEqual(
                pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, state=state, repo="example/one"),
                1,
            )
        self.assertEqual(removed, [companion])
        self.assertFalse(companion.exists())
        self.assertNotIn(str(companion), state.data["worktree_leases"])

    def test_reclaim_worktrees_persists_removed_leases_when_state_is_none(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        active = self.worktrees / "persona-8-active"
        active.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(stale): {"active": False, "heartbeat": 1},
            str(active): {"active": True, "heartbeat": 1},
        }})
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=lambda c, s, p: p.rmdir()):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 1)
        persisted = json.loads(self.state.read_text(encoding="utf-8"))["worktree_leases"]
        self.assertNotIn(str(stale), persisted)
        self.assertIn(str(active), persisted)

    def test_companion_removal_failure_retains_the_lease(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        companion = Path(str(stale) + "-base-check")
        companion.mkdir()
        (companion / "evidence").write_text("do not forget")
        state = type("State", (), {"lock": __import__("threading").RLock(),
                                   "data": {"worktree_leases": {
                                       str(stale): {"active": False, "heartbeat": 1},
                                       str(companion): {"active": False, "heartbeat": 1},
                                   }}})()
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=pr_watch_common.WatchError("still registered")):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, state=state), 0)
        self.assertIn(str(companion), state.data["worktree_leases"])
        self.assertTrue(companion.exists())

    def test_recent_main_lease_without_companion_is_not_reclaimed(self):
        recent = self.worktrees / "persona-7-recent"
        recent.mkdir()
        state = type("State", (), {"lock": __import__("threading").RLock(),
                                   "data": {"worktree_leases": {
                                       str(recent): {"active": False, "heartbeat": time.time()},
                                   }}})()
        with patch.object(pr_watch_recovery, "remove_worktree") as remove:
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, state=state), 0)
        remove.assert_not_called()
        self.assertTrue(recent.exists())

    def test_reclamation_skips_leases_from_other_repositories(self):
        other = self.worktrees / "persona-extensions-7-old"
        other.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(other): {"repository": "example/other", "active": False, "heartbeat": 1}}})
        with patch.object(pr_watch_recovery, "remove_worktree") as remove:
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, repo="example/one"), 0)
        remove.assert_not_called()
        self.assertTrue(other.exists())

    def test_one_failed_lease_does_not_abort_other_reclamation(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        broken = self.worktrees / "persona-8-broken"
        broken.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(stale): {"active": False, "heartbeat": 1},
            str(broken): {"active": False, "heartbeat": 1}}})
        def remove(checkout, state, path):
            if path == stale:
                raise OSError("read failure")
            broken.rmdir()
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=remove):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 1)

    def test_only_empty_loose_objects_are_removed_and_pack_temps_are_preserved(self):
        loose = self.checkout / ".git/objects/ab"
        loose.mkdir(parents=True)
        empty = loose / ("c" * 38)
        empty.touch()
        nonempty = loose / ("d" * 38)
        nonempty.write_bytes(b"do-not-remove")
        pack = self.checkout / ".git/objects/pack"
        pack.mkdir(exist_ok=True)
        temporary = pack / "tmp_pack_test"
        temporary.touch()
        old = 1
        os.utime(temporary, (old, old))
        self.assertEqual(pr_watch_recovery.recover_object_debris(self.checkout), 1)
        self.assertFalse(empty.exists())
        self.assertTrue(nonempty.exists())
        self.assertTrue(temporary.exists())
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.recover_object_debris(self.worktrees)

    def test_rename_refusal_can_be_resolved_from_the_exact_remote_ref(self):
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.com",
                   GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.com")
        origin = self.root / "origin.git"
        subprocess.run(["git", "init", "-q", "--bare", str(origin)], cwd=self.root, env=env, check=True, capture_output=True)
        subprocess.run(["git", "remote", "add", "origin", str(origin)], cwd=self.checkout, env=env, check=True, capture_output=True)
        commits = {}
        for letter, ref in (("a", "refs/heads/main"), ("b", "refs/pull/7/head"), ("c", "refs/pull/7/head")):
            (self.checkout / "fixture").write_text(letter + "\n")
            subprocess.run(["git", "add", "fixture"], cwd=self.checkout, env=env, check=True, capture_output=True)
            subprocess.run(["git", "commit", "-qm", letter], cwd=self.checkout, env=env, check=True, capture_output=True)
            sha = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=self.checkout, env=env, text=True).strip()
            commits[letter] = sha
            subprocess.run(["git", "push", "-q", "origin", "HEAD:" + ref], cwd=self.checkout, env=env, check=True, capture_output=True)
        original_run = pr_watch_common.run
        for letter, refspec in (("a", "refs/heads/main"), ("b", "+refs/pull/7/head:refs/pr-watch/heads/7"), ("c", "pull/7/head")):
            remote_ref = "refs/heads/main" if letter == "a" else "refs/pull/7/head"
            calls = []
            def controlled(argv, **kwargs):
                calls.append(argv)
                if argv[:2] == ["git", "fetch"] and "diff.renames=false" not in argv:
                    return subprocess.CompletedProcess(argv, 2, "", "exhaustive rename detection was skipped")
                if argv[:2] == ["git", "ls-remote"]:
                    return subprocess.CompletedProcess(argv, 0, commits[letter] + "\t" + remote_ref + "\n", "")
                return original_run(argv, **kwargs)
            with patch.object(pr_watch_common, "run", side_effect=controlled):
                self.assertEqual(pr_watch_common.checked(["git", "fetch", "-q", "origin", refspec], cwd=self.checkout),
                                 commits[letter] + "\n")
            self.assertEqual(calls[1], ["git", "ls-remote", "origin", remote_ref])
            self.assertEqual(calls[2][:8], ["git", "-c", "diff.renames=false", "fetch", "-q", "--no-write-fetch-head", "origin", commits[letter]])
            if ":" in refspec:
                self.assertEqual(subprocess.check_output(["git", "rev-parse", "refs/pr-watch/heads/7"], cwd=self.checkout, text=True).strip(), commits[letter])
            else:
                self.assertEqual(subprocess.check_output(["git", "rev-parse", "FETCH_HEAD"], cwd=self.checkout, text=True).strip(), commits[letter])

    def test_fetch_recovery_rejects_ambiguous_or_unrelated_errors(self):
        with patch.object(pr_watch_common, "run", side_effect=[
                subprocess.CompletedProcess([], 2, "", "rename detection was skipped"),
                subprocess.CompletedProcess([], 0, "a" * 40 + "\trefs/heads/main^{}\n" + "b" * 40 + "\trefs/heads/main\n", "")]):
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_common.checked(["git", "fetch", "-q", "origin", "refs/heads/main"])
        with patch.object(pr_watch_common, "run", return_value=subprocess.CompletedProcess([], 128, "", "fatal: corrupt")) as execute:
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_common.checked(["git", "fetch", "-q", "origin", "refs/heads/main"])
        self.assertEqual(execute.call_count, 1)

    def test_fetch_recovery_writes_a_real_linked_worktree_fetch_head(self):
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.com",
                   GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.com")
        (self.checkout / "fixture").write_text("base\n")
        subprocess.run(["git", "add", "fixture"], cwd=self.checkout, env=env, check=True, capture_output=True)
        subprocess.run(["git", "commit", "-qm", "base"], cwd=self.checkout, env=env, check=True, capture_output=True)
        sha = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=self.checkout, env=env, text=True).strip()
        linked = self.root / "linked"
        subprocess.run(["git", "worktree", "add", "--detach", str(linked), sha], cwd=self.checkout,
                       env=env, check=True, capture_output=True)
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", str(linked)],
                                              cwd=self.checkout, env=env, capture_output=True))
        subprocess.run(["git", "remote", "add", "origin", str(self.checkout)], cwd=linked,
                       env=env, check=True, capture_output=True)
        git_path = subprocess.check_output(["git", "rev-parse", "--git-path", "FETCH_HEAD"],
                                           cwd=linked, env=env, text=True).strip()
        destination = (linked / git_path).resolve()
        self.assertEqual(destination.parent, (self.checkout / ".git/worktrees/linked").resolve())
        original_run = pr_watch_common.run
        def controlled(argv, **kwargs):
            if argv[:2] == ["git", "fetch"] and "diff.renames=false" not in argv:
                return subprocess.CompletedProcess(argv, 2, "", "exhaustive rename detection was skipped")
            if argv[:2] == ["git", "ls-remote"]:
                return subprocess.CompletedProcess(argv, 0, sha + "\trefs/heads/main\n", "")
            return original_run(argv, **kwargs)
        # The repair helpers' empty-refmap fetch (#10584) takes the same recovery.
        for argv in (["git", "fetch", "-q", "origin", "refs/heads/main"], pr_watch_repair.fetch_branch("main")):
            with self.subTest(argv=argv):
                destination.unlink(missing_ok=True)
                with patch.object(pr_watch_common, "run", side_effect=controlled):
                    self.assertEqual(pr_watch_common.checked(argv, cwd=linked), sha + "\n")
                self.assertEqual(subprocess.check_output(["git", "rev-parse", "FETCH_HEAD"],
                                                        cwd=linked, env=env, text=True).strip(), sha)
                self.assertTrue(destination.is_file())

    def test_repair_fetch_leaves_the_shared_tracking_ref_alone(self):
        # Worktrees share the checkout's refs; concurrent repair fetches must not
        # race to update refs/remotes/origin/main (#10584).
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.com",
                   GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.com")
        def git(*args, cwd=self.checkout):
            return subprocess.run(["git", *args], cwd=cwd, env=env, check=True,
                                  capture_output=True, text=True).stdout.strip()
        upstream = self.root / "upstream.git"
        git("init", "-q", "--bare", "-b", "main", str(upstream), cwd=self.root)
        git("commit", "-q", "--allow-empty", "-m", "base")
        base = git("rev-parse", "HEAD")
        git("remote", "add", "origin", str(upstream))
        git("push", "-q", "origin", "HEAD:refs/heads/main")
        git("fetch", "-q", "origin")
        self.assertEqual(git("rev-parse", "refs/remotes/origin/main"), base)
        git("commit", "-q", "--allow-empty", "-m", "later")
        later = git("rev-parse", "HEAD")
        git("push", "-q", "origin", "HEAD:refs/heads/main")
        # A push updates the tracking ref itself; start from the stale value.
        git("update-ref", "refs/remotes/origin/main", base)
        linked = self.root / "linked"
        git("worktree", "add", "-q", "--detach", str(linked), base)
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", str(linked)],
                                              cwd=self.checkout, env=env, capture_output=True))
        with patch.dict(os.environ, {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull}):
            tip = pr_watch_repair.fetch_current_main({"baseRefName": "main"}, str(linked), base)
        self.assertEqual(tip, later)
        self.assertEqual(git("rev-parse", "refs/remotes/origin/main"), base)

    def test_repair_commit_message_has_no_tool_attribution(self):
        source = (HERE / "pr_watch_repair.py").read_text()
        self.assertNotIn("Co-Authored-By:", source)
        self.assertNotIn("Kimi", source)
        self.assertNotIn("Moonshot", source)

    def _init_commit(self, repo):
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.com",
                   GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.com")
        subprocess.run(["git", "commit", "-q", "--allow-empty", "-m", "base"],
                       cwd=repo, env=env, check=True, capture_output=True)
        return env

    def test_suffixed_worktree_registration_is_removed_without_conflicting_with_sibling(self):
        env = self._init_commit(self.checkout)
        sibling = self.root / "elsewhere" / "persona-7-live"
        sibling.parent.mkdir()
        subprocess.run(["git", "worktree", "add", "-q", "--detach", str(sibling), "HEAD"],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", str(sibling)],
                                               cwd=self.checkout, env=env, capture_output=True))
        registered = self.worktrees / "persona-7-live"
        subprocess.run(["git", "worktree", "add", "-q", "--detach", str(registered), "HEAD"],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        self.assertTrue((self.checkout / ".git/worktrees/persona-7-live").is_dir())
        self.assertTrue((self.checkout / ".git/worktrees/persona-7-live1").is_dir())

        pr_watch_recovery.remove_worktree(self.checkout, self.state, registered)
        self.assertFalse(registered.exists())
        self.assertFalse((self.checkout / ".git/worktrees/persona-7-live1").exists())
        self.assertTrue(sibling.exists())
        self.assertTrue((self.checkout / ".git/worktrees/persona-7-live").is_dir())

    def test_suffixed_worktree_registration_is_not_deleted_when_git_remove_fails(self):
        env = self._init_commit(self.checkout)
        sibling = self.root / "elsewhere" / "persona-7-live"
        sibling.parent.mkdir()
        subprocess.run(["git", "worktree", "add", "-q", "--detach", str(sibling), "HEAD"],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        registered = self.worktrees / "persona-7-live"
        subprocess.run(["git", "worktree", "add", "-q", "--detach", str(registered), "HEAD"],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", str(registered)],
                                               cwd=self.checkout, env=env, capture_output=True))
        subprocess.run(["git", "worktree", "remove", "--force", str(sibling)],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        self.assertFalse((self.checkout / ".git/worktrees/persona-7-live").exists())
        suffixed = self.checkout / ".git/worktrees/persona-7-live1"
        self.assertTrue(suffixed.is_dir())

        with patch.object(pr_watch_recovery, "run",
                          return_value=subprocess.CompletedProcess([], 1, "", "locked")):
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_recovery.remove_worktree(self.checkout, self.state, registered)
        self.assertTrue(registered.exists())
        self.assertTrue(suffixed.exists())

    def test_foreign_repo_worktree_is_rejected_even_without_same_named_registration(self):
        other = self.root / "other-checkout"
        other.mkdir()
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        subprocess.run(["git", "init", "-q"], cwd=other, env=env, check=True, capture_output=True)
        env = self._init_commit(other)
        foreign = self.worktrees / "persona-9-foreign"
        subprocess.run(["git", "worktree", "add", "-q", "--detach", str(foreign), "HEAD"],
                       cwd=other, env=env, check=True, capture_output=True)
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", str(foreign)],
                                               cwd=other, env=env, capture_output=True))
        self.assertFalse((self.checkout / ".git/worktrees/persona-9-foreign").exists())

        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.remove_worktree(self.checkout, self.state, foreign)
        self.assertTrue(foreign.exists())

    def test_suffixed_worktree_without_dotgit_marker_still_detects_registration(self):
        env = self._init_commit(self.checkout)
        sibling = self.root / "elsewhere" / "persona-7-markerless"
        sibling.parent.mkdir()
        subprocess.run(["git", "worktree", "add", "-q", "--detach", str(sibling), "HEAD"],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        registered = self.worktrees / "persona-7-markerless"
        subprocess.run(["git", "worktree", "add", "-q", "--detach", str(registered), "HEAD"],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        subprocess.run(["git", "worktree", "remove", "--force", str(sibling)],
                       cwd=self.checkout, env=env, check=True, capture_output=True)
        suffixed = self.checkout / ".git/worktrees/persona-7-markerless1"
        self.assertTrue(suffixed.is_dir())
        (registered / ".git").unlink()

        with patch.object(pr_watch_recovery, "run",
                          return_value=subprocess.CompletedProcess([], 1, "", "still registered")):
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_recovery.remove_worktree(self.checkout, self.state, registered)
        self.assertTrue(registered.exists())
        self.assertTrue(suffixed.exists())

    def test_atomic_leases_ignores_fixed_tmp_symlink_and_sets_0600_before_write(self):
        victim = self.root / "victim.txt"
        victim.write_text("do-not-overwrite", encoding="utf-8")
        fixed_tmp = self.state.with_name(self.state.name + ".tmp")
        fixed_tmp.symlink_to(victim)

        observed_mode = []
        original_fdopen = os.fdopen

        def spy_fdopen(fd, *args, **kwargs):
            observed_mode.append(os.fstat(fd).st_mode & 0o777)
            return original_fdopen(fd, *args, **kwargs)

        with patch.object(pr_watch_recovery.os, "fdopen", side_effect=spy_fdopen):
            pr_watch_recovery.atomic_leases(self.state, {"version": 1, "worktree_leases": {}})

        self.assertEqual(victim.read_text(encoding="utf-8"), "do-not-overwrite")
        self.assertEqual(os.stat(self.state).st_mode & 0o777, 0o600)
        self.assertEqual(observed_mode, [0o600])

    def test_atomic_leases_cleans_up_temp_file_on_replace_failure(self):
        before = set(self.root.iterdir())
        with patch.object(pr_watch_recovery.os, "replace", side_effect=OSError("replace boom")):
            with self.assertRaisesRegex(OSError, "replace boom"):
                pr_watch_recovery.atomic_leases(self.state, {"version": 1, "worktree_leases": {}})
        after = set(self.root.iterdir())
        self.assertEqual(after - before, set())

    def test_reclaim_worktrees_handles_non_dict_worktree_leases(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": ["corrupt"]})
        self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 0)
        self.assertTrue(stale.exists())

    def test_watcher_lease_methods_handle_non_dict_worktree_leases(self):
        import pr_watch
        import threading

        watcher = object.__new__(pr_watch.Watcher)
        watcher.config = {"state": str(self.state)}
        watcher.state = type("State", (), {
            "lock": threading.RLock(),
            "path": self.state,
            "data": {"worktree_leases": ["corrupt"]},
        })()
        wt = self.worktrees / "persona-7-wt"
        wt.mkdir()

        self.assertEqual(watcher.active_worktrees(), [])
        watcher.release_worktree(wt)
        with self.assertRaises(pr_watch_common.WatchError):
            watcher.lease_worktree(wt, "example/one", 7, "a" * 40)

    def test_reclaim_worktrees_canonicalizes_aliases_and_removes_all_raw_keys(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        companion = Path(str(stale) + "-base-check")
        companion.mkdir()
        raw_a = str(stale) + "/"
        raw_b = str(stale) + "/."
        raw_comp = str(companion) + "/"
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            raw_a: {"active": False, "heartbeat": 1},
            raw_b: {"active": False, "heartbeat": 1},
            raw_comp: {"active": False, "heartbeat": 1},
        }})
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=lambda c, s, p: p.rmdir()):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 1)
        persisted = json.loads(self.state.read_text(encoding="utf-8"))["worktree_leases"]
        self.assertEqual(persisted, {})

    def test_reclaim_worktrees_traversal_alias_protects_without_deleting(self):
        live = self.worktrees / "persona-7-live"
        live.mkdir()
        companion = Path(str(live) + "-base-check")
        companion.mkdir()
        traversal_alias = str(self.worktrees / "dir" / ".." / "persona-7-live")
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(live): {"active": False, "heartbeat": 1},
            traversal_alias: {"active": True, "heartbeat": time.time()},
        }})
        with patch.object(pr_watch_recovery, "remove_worktree") as remove:
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 0)
        remove.assert_not_called()
        self.assertTrue(live.exists())
        self.assertTrue(companion.exists())

    def test_reclaim_worktrees_orphan_companion_protected_by_traversal_parent_alias(self):
        companion = self.worktrees / "persona-7-live-base-check"
        companion.mkdir()
        traversal_parent = str(self.worktrees / "dir" / ".." / "persona-7-live")
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(companion): {"active": False, "heartbeat": 1},
            traversal_parent: {"active": True, "heartbeat": time.time()},
        }})
        with patch.object(pr_watch_recovery, "remove_worktree") as remove:
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 0)
        remove.assert_not_called()
        self.assertTrue(companion.exists())

    def test_reclaim_worktrees_malformed_lease_protects_self_not_others(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        malformed = self.worktrees / "persona-8-bad"
        malformed.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(stale): {"active": False, "heartbeat": 1},
            str(malformed): {"active": False, "heartbeat": 1},
            str(malformed) + "/": "not-a-dict",
        }})
        removed = []
        with patch.object(pr_watch_recovery, "remove_worktree", side_effect=lambda c, s, p: (removed.append(p), p.rmdir())):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 1)
        self.assertEqual(removed, [stale])
        self.assertFalse(stale.exists())
        self.assertTrue(malformed.exists())

    def test_reclaim_worktrees_rejects_boolean_and_non_finite_heartbeats(self):
        cases = [True, False, float("inf"), float("-inf"), float("nan"), "-inf", "nan"]
        for idx, bad_hb in enumerate(cases):
            with self.subTest(heartbeat=bad_hb):
                wt = self.worktrees / f"persona-{idx}-hb"
                wt.mkdir()
                state = type("State", (), {
                    "lock": __import__("threading").RLock(),
                    "data": {"worktree_leases": {
                        str(wt): {"active": False, "heartbeat": bad_hb},
                    }},
                })()
                with patch.object(pr_watch_recovery, "remove_worktree") as remove:
                    self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, state=state), 0)
                remove.assert_not_called()
                self.assertTrue(wt.exists())

    def test_reclaim_worktrees_companion_alias_protects_parent(self):
        parent = self.worktrees / "persona-7-parent"
        parent.mkdir()
        companion = Path(str(parent) + "-base-check")
        companion.mkdir()
        for bad_comp in (
            {"active": True, "heartbeat": 1},
            {"active": False, "heartbeat": time.time()},
            {"repository": "example/other", "active": False, "heartbeat": 1},
            "not-a-dict",
        ):
            with self.subTest(companion_lease=bad_comp):
                state = type("State", (), {
                    "lock": __import__("threading").RLock(),
                    "data": {"worktree_leases": {
                        str(parent): {"repository": "example/one", "active": False, "heartbeat": 1},
                        str(companion) + "/": bad_comp,
                    }},
                })()
                with patch.object(pr_watch_recovery, "remove_worktree") as remove:
                    self.assertEqual(
                        pr_watch_recovery.reclaim_worktrees(self.checkout, self.state, state=state, repo="example/one"),
                        0,
                    )
                remove.assert_not_called()

    def test_owned_path_and_reclaim_handle_symlink_loop_runtime_error(self):
        stale = self.worktrees / "persona-7-old"
        stale.mkdir()
        original_resolve = Path.resolve

        def looping_resolve(self_path, strict=False):
            if "loop-entry" in str(self_path):
                raise RuntimeError(f"Symlink loop from {self_path}")
            return original_resolve(self_path, strict=strict)

        with patch.object(Path, "resolve", looping_resolve):
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_recovery.owned_path(self.state, self.worktrees / "loop-entry")
            pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
                str(stale): {"active": False, "heartbeat": 1},
                str(self.worktrees / "loop-entry"): {"active": False, "heartbeat": 1},
            }})
            with patch.object(pr_watch_recovery, "remove_worktree", side_effect=lambda c, s, p: p.rmdir()):
                self.assertEqual(
                    pr_watch_recovery.reclaim_worktrees(
                        self.checkout, self.state, protected=[self.worktrees / "loop-entry"]),
                    1,
                )
        self.assertFalse(stale.exists())

    def test_registration_path_fails_closed_on_directory_and_malformed_git_marker(self):
        candidate = self.worktrees / "persona-7-bad"
        candidate.mkdir()
        git_dir = candidate / ".git"
        git_dir.mkdir()
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.registration_path(self.checkout, candidate)
        git_dir.rmdir()

        for content in (b"", b"not-a-gitdir", b"gitdir:", b"gitdir:   ", b"\xff\xfe"):
            with self.subTest(content=content):
                git_dir.write_bytes(content)
                with self.assertRaises(pr_watch_common.WatchError):
                    pr_watch_recovery.registration_path(self.checkout, candidate)

        git_dir.write_text("gitdir: " + str(self.checkout / ".git/worktrees/persona-7-bad") + "\n")
        with patch.object(Path, "read_text", side_effect=OSError("unreadable")):
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_recovery.registration_path(self.checkout, candidate)

    def test_registration_path_parses_gitdir_without_space_and_rejects_symlinks(self):
        candidate = self.worktrees / "persona-7-nospace"
        candidate.mkdir()
        reg_dir = self.checkout / ".git/worktrees/persona-7-nospace"
        reg_dir.mkdir(parents=True)
        (reg_dir / "gitdir").write_text(str(candidate / ".git") + "\n")
        (candidate / ".git").write_text("gitdir:" + str(reg_dir) + "\n")
        self.assertEqual(pr_watch_recovery.registration_path(self.checkout, candidate), reg_dir.resolve())

        symlink_reg = self.checkout / ".git/worktrees/persona-7-symreg"
        symlink_reg.symlink_to(reg_dir)
        (candidate / ".git").write_text("gitdir: " + str(symlink_reg) + "\n")
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.registration_path(self.checkout, candidate)

        markerless = self.worktrees / "persona-7-symfallback"
        markerless.mkdir()
        fallback = self.checkout / ".git/worktrees/persona-7-symfallback"
        fallback.symlink_to(self.root / "missing-target")
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.registration_path(self.checkout, markerless)

    def test_registration_path_rejects_extra_nonempty_lines_and_allows_blank_trailing_lines(self):
        candidate = self.worktrees / "persona-7-multiline"
        candidate.mkdir()
        reg_dir = self.checkout / ".git/worktrees/persona-7-multiline"
        reg_dir.mkdir(parents=True)
        (reg_dir / "gitdir").write_text(str(candidate / ".git") + "\n")

        for content in (
            f"gitdir: {reg_dir}\ncorrupt-extra-line\n",
            f"gitdir:{reg_dir}\ncorrupt-extra-line\n",
            f"gitdir: {reg_dir}\n\n# trailing junk\n",
            f"gitdir:{reg_dir}\n\ntrailing\n",
        ):
            with self.subTest(content=content):
                (candidate / ".git").write_text(content, encoding="utf-8")
                with self.assertRaises(pr_watch_common.WatchError):
                    pr_watch_recovery.registration_path(self.checkout, candidate)

        for content in (
            f"gitdir: {reg_dir}\n\n",
            f"gitdir:{reg_dir}\n   \n",
        ):
            with self.subTest(valid_content=content):
                (candidate / ".git").write_text(content, encoding="utf-8")
                self.assertEqual(pr_watch_recovery.registration_path(self.checkout, candidate), reg_dir.resolve())

    def test_registration_path_rejects_leading_blank_lines_and_skips_rmtree(self):
        candidate = self.worktrees / "persona-7-leading"
        candidate.mkdir()
        missing_reg = self.checkout / ".git/worktrees/persona-7-leading"
        for content in (
            f"\ngitdir: {missing_reg}\n",
            f"\ngitdir:{missing_reg}\n",
            f"   \ngitdir: {missing_reg}\n",
        ):
            with self.subTest(content=content):
                (candidate / ".git").write_text(content, encoding="utf-8")
                with self.assertRaises(pr_watch_common.WatchError):
                    pr_watch_recovery.registration_path(self.checkout, candidate)
                with patch.object(pr_watch_recovery, "run",
                                  return_value=subprocess.CompletedProcess([], 1, "", "refused")), \
                        patch.object(pr_watch_recovery.shutil, "rmtree") as rmtree:
                    with self.assertRaises(pr_watch_common.WatchError):
                        pr_watch_recovery.remove_worktree(self.checkout, self.state, candidate)
                rmtree.assert_not_called()
        self.assertTrue(candidate.exists())

    def test_registration_path_checks_reverse_registration_when_gitdir_missing(self):
        candidate = self.worktrees / "persona-7-stale-ref"
        candidate.mkdir()
        missing_reg = self.checkout / ".git/worktrees/persona-7-stale-ref"
        suffixed_reg = self.checkout / ".git/worktrees/persona-7-stale-ref1"
        suffixed_reg.mkdir(parents=True)
        (suffixed_reg / "gitdir").write_text(str(candidate / ".git") + "\n", encoding="utf-8")
        (candidate / ".git").write_text(f"gitdir: {missing_reg}\n", encoding="utf-8")

        self.assertEqual(pr_watch_recovery.registration_path(self.checkout, candidate), suffixed_reg.resolve())
        with patch.object(pr_watch_recovery, "run",
                          return_value=subprocess.CompletedProcess([], 1, "", "still registered")), \
                patch.object(pr_watch_recovery.shutil, "rmtree") as rmtree:
            with self.assertRaises(pr_watch_common.WatchError):
                pr_watch_recovery.remove_worktree(self.checkout, self.state, candidate)
        rmtree.assert_not_called()
        self.assertTrue(candidate.exists())

        symlink_entry = self.checkout / ".git/worktrees/persona-7-symlink-entry"
        symlink_entry.symlink_to(suffixed_reg)
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.registration_path(self.checkout, candidate)

    def test_reclaim_worktrees_indexes_leases_once(self):
        for idx in range(4):
            wt = self.worktrees / f"persona-{idx}-old"
            wt.mkdir()
        pr_watch_recovery.atomic_leases(self.state, {"worktree_leases": {
            str(self.worktrees / f"persona-{idx}-old"): {"active": False, "heartbeat": 1}
            for idx in range(4)
        }})
        with patch.object(pr_watch_recovery, "_index_leases", wraps=pr_watch_recovery._index_leases) as index_spy, \
                patch.object(pr_watch_recovery, "remove_worktree", side_effect=lambda c, s, p: p.rmdir()):
            self.assertEqual(pr_watch_recovery.reclaim_worktrees(self.checkout, self.state), 4)
        self.assertEqual(index_spy.call_count, 1)

    def test_recover_object_debris_rejects_symlink_and_tolerates_file_not_found(self):
        objects = self.checkout / ".git/objects"
        backup = self.root / "objects-real"
        objects.rename(backup)
        objects.symlink_to(backup, target_is_directory=True)
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_recovery.recover_object_debris(self.checkout)
        objects.unlink()
        backup.rename(objects)

        fanout = objects / "aa"
        fanout.mkdir(parents=True)
        gone = fanout / ("1" * 38)
        gone.touch()
        kept = fanout / ("2" * 38)
        kept.touch()

        original_unlink = Path.unlink

        def flaky_unlink(self_path, *args, **kwargs):
            if self_path == gone:
                raise FileNotFoundError("vanished")
            return original_unlink(self_path, *args, **kwargs)

        with patch.object(Path, "unlink", flaky_unlink):
            self.assertEqual(pr_watch_recovery.recover_object_debris(self.checkout), 1)
        self.assertFalse(kept.exists())


if __name__ == "__main__":
    unittest.main()
