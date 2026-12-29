"""Regression tests for scripts/operations/pr_watch_merge.py."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PRIVACY_CHECK = ROOT / "scripts" / "privacy_check.py"

sys.path.insert(0, str(HERE))
import pr_watch_merge  # noqa: E402
from pr_watch_common import WatchError  # noqa: E402

SHA_BASE = "1" * 40
SHA_HEAD = "2" * 40


def make_pr(head=SHA_HEAD, base=SHA_BASE, state="OPEN"):
    return {
        "number": 7,
        "title": "Fix widget",
        "body": "Fixes #42",
        "state": state,
        "isDraft": False,
        "mergeable": "MERGEABLE",
        "mergeStateStatus": "CLEAN",
        "reviewDecision": "APPROVED",
        "headRefOid": head,
        "baseRefOid": base,
        "baseRefName": "main",
    }


class PrWatchMergePrivacyRootTests(unittest.TestCase):
    def test_privacy_scan_sets_persona_privacy_root_to_target_checkout(self):
        with tempfile.TemporaryDirectory(prefix="pr-watch-merge-env-") as tempdir:
            target = Path(tempdir) / "other-repo"
            target.mkdir()

            def fake_checked(argv, **kwargs):
                if argv[:2] == ["git", "rev-parse"]:
                    return (SHA_BASE if "bases" in argv[2] else SHA_HEAD) + "\n"
                return ""

            with mock.patch.dict(os.environ, {"PERSONA_PRIVACY_ROOT": "/wrong/checkout"}, clear=False), \
                    mock.patch.object(pr_watch_merge, "pr_snapshot", side_effect=[make_pr(), make_pr(state="MERGED")]), \
                    mock.patch.object(pr_watch_merge, "checked", side_effect=fake_checked), \
                    mock.patch.object(pr_watch_merge, "run", return_value=subprocess.CompletedProcess([], 0, "", "")) as execute:
                pr_watch_merge.merge("example/one", 7, str(target), privacy=str(PRIVACY_CHECK),
                                     expected_head=SHA_HEAD, expected_base=SHA_BASE)

            scan_call = execute.call_args_list[0]
            scan_env = scan_call.kwargs.get("environ")
            self.assertIsNotNone(scan_env, "privacy scan must pass an explicit environ with PERSONA_PRIVACY_ROOT")
            self.assertEqual(scan_env.get("PERSONA_PRIVACY_ROOT"), str(target.resolve()))

    def test_real_privacy_check_scans_separate_target_repository(self):
        # End-to-end check: invoking this checkout's privacy_check.py from pr_watch_merge against a separate
        # repository must scan the target repository's commits rather than privacy_check.py's own checkout.
        with tempfile.TemporaryDirectory(prefix="pr-watch-merge-e2e-") as tempdir:
            tmp = Path(tempdir)
            origin = tmp / "origin.git"
            target = tmp / "target"

            def git(cwd, *args):
                return subprocess.check_output(
                    ["git", "-C", str(cwd), *args],
                    text=True,
                    stderr=subprocess.STDOUT,
                ).strip()

            subprocess.run(["git", "init", "--bare", "-q", str(origin)], check=True)
            subprocess.run(["git", "init", "-q", "-b", "main", str(target)], check=True)
            git(target, "config", "user.name", "Test")
            git(target, "config", "user.email", "test@example.invalid")
            git(target, "config", "commit.gpgsign", "false")
            git(target, "remote", "add", "origin", str(origin))
            (target / "README.md").write_text("base\n", encoding="utf-8")
            git(target, "add", "README.md")
            git(target, "commit", "-q", "-m", "base")
            base_sha = git(target, "rev-parse", "HEAD")
            git(target, "push", "-q", "origin", "main")

            git(target, "checkout", "-q", "-b", "pr-7")
            (target / "README.md").write_text("base\nclean update\n", encoding="utf-8")
            git(target, "add", "README.md")
            git(target, "commit", "-q", "-m", "clean update")
            head_sha = git(target, "rev-parse", "HEAD")
            git(target, "push", "-q", "origin", "HEAD:refs/pull/7/head")
            git(target, "checkout", "-q", "main")

            real_run = pr_watch_merge.run
            gh_calls = []

            def run_with_fake_gh(argv, **kwargs):
                if argv and argv[0] == "gh":
                    gh_calls.append(argv)
                    return subprocess.CompletedProcess(argv, 0, "", "")
                return real_run(argv, **kwargs)

            snapshots = [make_pr(head=head_sha, base=base_sha), make_pr(head=head_sha, base=base_sha, state="MERGED")]
            with mock.patch.object(pr_watch_merge, "pr_snapshot", side_effect=snapshots), \
                    mock.patch.object(pr_watch_merge, "run", side_effect=run_with_fake_gh):
                merged = pr_watch_merge.merge("example/one", 7, str(target), privacy=str(PRIVACY_CHECK),
                                              expected_head=head_sha, expected_base=base_sha)
            self.assertEqual(merged["state"], "MERGED")
            self.assertEqual(len(gh_calls), 1)


if __name__ == "__main__":
    unittest.main()
