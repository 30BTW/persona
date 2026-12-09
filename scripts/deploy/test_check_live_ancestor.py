import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/deploy/check_live_ancestor.py"
sys.path.insert(0, str(SCRIPT.parent))
import check_live_ancestor as cla  # noqa: E402


class CheckLiveAncestorTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="persona-live-ancestor-")
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        self.remote = self.base / "origin.git"
        self.repo = self.base / "repo"
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_TERMINAL_PROMPT="0")
        self._git(self.base, "init", "-q", "--bare", "--initial-branch=main", str(self.remote))
        self._git(self.base, "init", "-q", "--initial-branch=main", str(self.repo))
        self._git(self.repo, "remote", "add", "origin", str(self.remote))
        self.c_base = self._commit(self.repo, "base.txt", "base\n", "base commit")
        self.c_main = self._commit(self.repo, "main.txt", "main\n", "main advance")
        self._git(self.repo, "push", "-q", "origin", "main")

    def _git(self, cwd, *args):
        res = subprocess.run(
            ["git", "-c", "user.name=Test", "-c", "user.email=test@example.com", *args],
            cwd=cwd,
            env=self.env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=True,
        )
        return res.stdout.strip()

    def _commit(self, cwd, name, body, msg):
        (cwd / name).write_text(body, encoding="utf-8")
        self._git(cwd, "add", name)
        self._git(cwd, "commit", "-q", "-m", msg)
        return self._git(cwd, "rev-parse", "HEAD")

    def _run_cli(self, *args, stdin_text=None, env_extra=None):
        env = dict(self.env)
        env.pop("PERSONA_ALLOW_DROP_LIVE_COMMITS", None)
        if env_extra:
            env.update(env_extra)
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            env=env,
            input=stdin_text,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            timeout=30,
        )

    def test_absent_binary_is_allowed_with_note(self):
        res = self._run_cli("--target", "box-a", "--repo-dir", str(self.repo), "--absent")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("no existing personad binary", res.stderr)

    def test_ancestor_commit_is_allowed(self):
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", self.c_base,
            "--live-modified", "false",
        )
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_unreadable_revision_on_present_binary_fails_closed(self):
        res = self._run_cli("--target", "box-a", "--repo-dir", str(self.repo), "--live-rev", "")
        self.assertEqual(res.returncode, 2)
        self.assertIn("unknown:box-a", res.stderr)
        allowed = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", "",
            "--allow-drop", "unknown:box-a",
        )
        self.assertEqual(allowed.returncode, 0, allowed.stderr)

    def test_diverged_branch_rejected_and_lists_commits_with_truncation(self):
        self._git(self.repo, "checkout", "-q", "-b", "feat-b", self.c_base)
        last = ""
        for i in range(23):
            last = self._commit(self.repo, f"f{i}.txt", f"{i}\n", f"feat-b change {i}")
        self._git(self.repo, "checkout", "-q", "main")

        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", last,
            "--live-modified", "false",
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("feat-b change 22", res.stderr)
        self.assertIn("showing first 20 commits", res.stderr)
        self.assertIn(f"PERSONA_ALLOW_DROP_LIVE_COMMITS={last[:12]}", res.stderr)

        # Prefix shorter than 7 hex chars or mismatched SHA is still rejected.
        for bad in (last[:6], "deadbeef1234"):
            denied = self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", last,
                "--live-modified", "false",
                "--allow-drop", bad,
                "--no-fetch",
            )
            self.assertEqual(denied.returncode, 2, f"unexpectedly accepted {bad}")

        # Exact >=7-char SHA prefix override via env allows overwriting.
        ok = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", last,
            "--live-modified", "false",
            "--no-fetch",
            env_extra={"PERSONA_ALLOW_DROP_LIVE_COMMITS": last[:7]},
        )
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIn("allowing overwrite", ok.stderr)

    def test_missing_unpushed_commit_rejected_unless_acknowledged(self):
        missing_sha = "1234567890abcdef1234567890abcdef12345678"
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", missing_sha,
            "--live-modified", "false",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("not present in this clone or on origin", res.stderr)
        ok = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", missing_sha,
            "--live-modified", "false",
            "--allow-drop", missing_sha[:9],
            "--no-fetch",
        )
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_dirty_live_binary_requires_target_token_and_diverged_sha(self):
        self._git(self.repo, "checkout", "-q", "-b", "feat-dirty", self.c_base)
        branch_sha = self._commit(self.repo, "d.txt", "x\n", "branch dirty base")
        self._git(self.repo, "checkout", "-q", "main")

        # Clean ancestor commit built dirty requires dirty:box-a.
        res_anc = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", self.c_base,
            "--live-modified", "true",
        )
        self.assertEqual(res_anc.returncode, 2)
        self.assertIn("PERSONA_ALLOW_DROP_LIVE_COMMITS=dirty:box-a", res_anc.stderr)
        self.assertEqual(
            self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", self.c_base,
                "--live-modified", "true",
                "--allow-drop", "dirty:box-b",
            ).returncode,
            2,
        )
        self.assertEqual(
            self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", self.c_base,
                "--live-modified", "true",
                "--allow-drop", "dirty:box-a",
            ).returncode,
            0,
        )

        # Dirty diverged binary requires both dirty:box-a and the SHA prefix.
        res_both = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", branch_sha,
            "--live-modified", "true",
            "--allow-drop", "dirty:box-a",
            "--no-fetch",
        )
        self.assertEqual(res_both.returncode, 2)
        self.assertEqual(
            self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", branch_sha,
                "--live-modified", "true",
                "--allow-drop", f"dirty:box-a,{branch_sha[:10]}",
                "--no-fetch",
            ).returncode,
            0,
        )

    def test_fetches_missing_remote_commit_before_checking(self):
        peer = self.base / "peer"
        self._git(self.base, "clone", "-q", str(self.remote), str(peer))
        self._git(peer, "checkout", "-q", "-b", "side", self.c_base)
        remote_side = self._commit(peer, "side.txt", "s\n", "remote side commit")
        self._git(peer, "push", "-q", "origin", "side")
        self._git(self.remote, "config", "uploadpack.allowAnySHA1InWant", "true")

        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", remote_side,
            "--live-modified", "false",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("remote side commit", res.stderr)

    def test_parse_probe_precedence_and_banner_noise(self):
        self._git(self.repo, "tag", "v1.2.3", self.c_base)
        probe_go = (
            "Welcome to box-a MOTD\n"
            "STATUS=absent\n"
            "PERSONA_LIVE_STATUS=present\n"
            f"PERSONA_LIVE_GO_BUILD=vcs.revision={self.c_main}\n"
            "PERSONA_LIVE_GO_BUILD=vcs.modified=false\n"
            f"PERSONA_LIVE_BIN_VERSION=v1.2.3-0-g{self.c_base[:10]}-202612090100\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed = cla.parse_probe(probe_go, str(self.repo))
        self.assertEqual(parsed["live_rev"], self.c_main)
        self.assertEqual(parsed["source"], "go-version-m")
        self.assertEqual(parsed["live_modified"], "false")

        # Mismatched manifest version is ignored; matching release tag resolves commit.
        probe_tag = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v1.2.3-202612090100\n"
            "PERSONA_LIVE_MANIFEST_VERSION=v9.9.9-202612090200\n"
            f"PERSONA_LIVE_MANIFEST_COMMIT={self.c_main}\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed_tag = cla.parse_probe(probe_tag, str(self.repo))
        self.assertEqual(parsed_tag["live_rev"], self.c_base)
        self.assertEqual(parsed_tag["source"], "binary-version-tag")

        # Matching hub API version takes precedence over manifest/describe when go is absent.
        probe_api = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v1.2.3-dirty-202612090100\n"
            "PERSONA_LIVE_HUB_API_VERSION=v1.2.3-dirty-202612090100\n"
            f"PERSONA_LIVE_HUB_API_COMMIT={self.c_main}\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed_api = cla.parse_probe(probe_api, str(self.repo))
        self.assertEqual(parsed_api["live_rev"], self.c_main)
        self.assertEqual(parsed_api["source"], "hub-api")
        self.assertEqual(parsed_api["live_modified"], "true")

        # Incomplete probe without PERSONA_LIVE_PROBE_OK=1 fails closed.
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--probe-stdin",
            stdin_text="PERSONA_LIVE_STATUS=absent\n",
        )
        self.assertEqual(res.returncode, 2)

    def test_prerelease_tag_version_and_dirty_live_version_with_rev(self):
        self._git(self.repo, "tag", "v0.7.0-beta.2", self.c_base)

        probe_beta = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v0.7.0-beta.2-202612090100\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed = cla.parse_probe(probe_beta, str(self.repo))
        self.assertEqual(parsed["live_rev"], self.c_base)
        self.assertEqual(parsed["source"], "binary-version-tag")
        self.assertEqual(parsed["live_modified"], "unknown")

        res_clean = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--probe-stdin",
            stdin_text=probe_beta,
        )
        self.assertEqual(res_clean.returncode, 0, res_clean.stderr)

        probe_dirty_beta = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v0.7.0-beta.2-dirty-202612090100\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed_dirty = cla.parse_probe(probe_dirty_beta, str(self.repo))
        self.assertEqual(parsed_dirty["live_rev"], self.c_base)
        self.assertEqual(parsed_dirty["source"], "binary-version-tag")
        self.assertEqual(parsed_dirty["live_modified"], "true")

        # Passing --live-rev with a dirty --live-version must still require dirty:<target>.
        res_dirty_with_rev = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", self.c_base,
            "--live-version", "v0.7.0-beta.2-dirty-202612090100",
        )
        self.assertEqual(res_dirty_with_rev.returncode, 2)
        self.assertIn("dirty:box-a", res_dirty_with_rev.stderr)


if __name__ == "__main__":
    unittest.main()
