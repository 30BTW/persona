import os
import subprocess
import sys
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
import n1_compat  # noqa: E402

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "test"))
import fake_exe  # noqa: E402


class ChoosePreviousTests(unittest.TestCase):
    def test_newest_stable_tag_not_at_head(self):
        tags = [("v0.15.0", "head"), ("v0.14.0", "old"), ("v0.13.0", "older")]
        self.assertEqual("v0.14.0", n1_compat.choose_previous(tags, "head"))

    def test_prerelease_tags_are_skipped(self):
        self.assertEqual("v0.13.0", n1_compat.choose_previous([("v0.14.0-beta.1", "x"), ("v0.13.0", "y")], "head"))

    def test_no_previous_release(self):
        self.assertIsNone(n1_compat.choose_previous([("v0.13.0-beta.5", "head")], "head"))


class WorkflowTagTests(unittest.TestCase):
    """server-test.yml checks out one commit without tags; its build shards fetch what choose_previous needs."""

    def git(self, *args):
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.com", *args],
                              capture_output=True, text=True, check=True, timeout=60).stdout.strip()

    def fetch_steps(self):
        workflow = yaml.safe_load((n1_compat.ROOT / ".github/workflows/server-test.yml").read_text(encoding="utf-8"))
        for name in ("build",):
            steps = workflow["jobs"][name]["steps"]
            names = [step.get("name") for step in steps]
            at = names.index("Fetch the latest stable release tags for the N-1 check")
            self.assertLess(at, names.index("Server checks"))
            self.assertEqual(steps[at]["if"], "matrix.shard == 'build-n1'")
            yield name, steps[at]["run"]

    def test_the_build_shards_fetch_the_previous_stable_release_into_a_shallow_checkout(self):
        for job, script in self.fetch_steps():
            for head_tag, expected in ((None, "v0.10.0"), ("v0.11.0", "v0.10.0")):
                with self.subTest(job=job, head_tag=head_tag), tempfile.TemporaryDirectory() as directory:
                    origin, checkout = Path(directory) / "origin", Path(directory) / "checkout"
                    self.git("init", "-q", "-b", "main", str(origin))
                    for tag in ("v0.8.0", "v0.9.0", "v0.10.0", "v0.11.0-beta.1", "android-v0.12.0", head_tag):
                        self.git("-C", str(origin), "commit", "-q", "--allow-empty", "-m", tag or "head")
                        if tag:
                            self.git("-C", str(origin), "tag", tag)
                    self.git("clone", "-q", "--depth=1", "--no-tags", origin.as_uri(), str(checkout))
                    subprocess.run([host_bash.bash(), "-eo", "pipefail", "-c", script], cwd=checkout, check=True,
                                   capture_output=True, timeout=60)
                    with patch.object(n1_compat, "ROOT", checkout):
                        tags = n1_compat.stable_tags_with_commits()
                    self.assertEqual(len(tags), 2)
                    head = self.git("-C", str(checkout), "rev-parse", "HEAD")
                    self.assertEqual(n1_compat.choose_previous(tags, head), expected)

    def test_stable_tags_with_commits_ignores_non_stable_tags_and_disambiguates_refs(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory) / "repo"
            self.git("init", "-q", "-b", "main", str(repo))
            self.git("-C", str(repo), "config", "commit.gpgsign", "false")
            self.git("-C", str(repo), "commit", "-q", "--allow-empty", "-m", "v0.10.0")
            tag_commit = self.git("-C", str(repo), "rev-parse", "HEAD")
            self.git("-C", str(repo), "tag", "v0.10.0")
            self.git("-C", str(repo), "commit", "-q", "--allow-empty", "-m", "v0.11.0")
            head_commit = self.git("-C", str(repo), "rev-parse", "HEAD")
            self.git("-C", str(repo), "tag", "v0.11.0")
            # A branch sharing a stable tag name must not shadow refs/tags/<tag>.
            self.git("-C", str(repo), "branch", "v0.10.0", head_commit)
            # A non-stable v* tag pointing at a blob must not abort tag discovery.
            blob_sha = subprocess.run(
                ["git", "-C", str(repo), "hash-object", "-w", "--stdin"],
                input="not a commit\n", text=True, capture_output=True, check=True, timeout=60,
            ).stdout.strip()
            self.git("-C", str(repo), "tag", "v-blob", blob_sha)
            with patch.object(n1_compat, "ROOT", repo):
                tags = n1_compat.stable_tags_with_commits()
            self.assertEqual(tags, [("v0.11.0", head_commit), ("v0.10.0", tag_commit)])

    def test_git_disables_repository_hooks_when_adding_worktree(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory) / "repo"
            worktree = Path(directory) / "previous"
            marker = Path(directory) / "hook-ran"
            self.git("init", "-q", "-b", "main", str(repo))
            self.git("-C", str(repo), "config", "commit.gpgsign", "false")
            hooks_dir = repo / "scripts" / "hooks"
            hooks_dir.mkdir(parents=True)
            hook = hooks_dir / "post-checkout"
            fake_exe.write(hook, f"#!/bin/sh\necho ran > '{marker}'\n")
            self.git("-C", str(repo), "add", "-A")
            self.git("-C", str(repo), "commit", "-q", "-m", "v0.10.0")
            self.git("-C", str(repo), "tag", "v0.10.0")
            self.git("-C", str(repo), "config", "core.hooksPath", "scripts/hooks")
            with patch.object(n1_compat, "ROOT", repo):
                try:
                    n1_compat.git("worktree", "add", "--detach", str(worktree), "v0.10.0")
                finally:
                    n1_compat.git("worktree", "remove", "--force", str(worktree), check=False)
            self.assertFalse(marker.exists(), "post-checkout hook must not execute in the disposable worktree")


class WireTests(unittest.TestCase):
    def test_release_recorder_compares_typed_frames_and_replays_captures_separately(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            probe = Path("server/internal/compatprobe")
            previous = root / "previous"
            (previous / probe).mkdir(parents=True)
            (root / probe / "testdata").mkdir(parents=True)
            (root / probe / "wire_corpus_test.go").touch()
            frozen = root / probe / "testdata/wire-corpus-v0.16.0.json"
            frozen.write_text('{"nodeproto.handshake":{"version":1},"app.hello":{"protocol":1}}')
            with patch.object(n1_compat, "ROOT", root), patch.object(n1_compat, "go_test") as run:
                recorded = root / "wire.json"
                recorded.write_text('{"nodeproto.handshake":{"version":1}}')
                n1_compat.check_wire("v0.16.0", previous, {})
                run.assert_any_call(previous / "server", "^TestRecordWireCorpus$", {"PERSONA_WIRE_CORPUS_OUT": str(recorded)},
                                    "release wire recorder", "compatprobe")
                run.assert_called_with(root / "server", "^TestWireCorpusReplay$", {}, "wire replay", "compatprobe")
                recorded.write_text('{"nodeproto.handshake":{"version":2}}')
                with self.assertRaisesRegex(n1_compat.Failed, "differ from the frozen corpus"):
                    n1_compat.check_wire("v0.16.0", previous, {})


class PostgresCleanupTests(unittest.TestCase):
    def test_start_postgres_removes_container_when_readiness_times_out(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(argv)
            if argv[1] == "exec":
                return subprocess.CompletedProcess(argv, 1, "", "starting")
            return subprocess.CompletedProcess(argv, 0, "", "")

        with patch.object(n1_compat.subprocess, "run", side_effect=fake_run), \
                patch.object(n1_compat.time, "monotonic", side_effect=[0.0, 91.0]), \
                patch.object(n1_compat.time, "sleep"):
            with self.assertRaisesRegex(n1_compat.Failed, "readiness timed out"):
                n1_compat.start_postgres("persona-n1-timeout")
        self.assertIn([n1_compat.DOCKER, "rm", "-f", "persona-n1-timeout"], calls)

    def test_start_postgres_removes_container_when_port_lookup_fails(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(argv)
            if argv[1] == "port":
                raise subprocess.CalledProcessError(1, argv)
            return subprocess.CompletedProcess(argv, 0, "", "")

        with patch.object(n1_compat.subprocess, "run", side_effect=fake_run):
            with self.assertRaises(subprocess.CalledProcessError):
                n1_compat.start_postgres("persona-n1-portfail")
        self.assertIn([n1_compat.DOCKER, "rm", "-f", "persona-n1-portfail"], calls)

    def test_main_removes_container_if_setup_fails_before_worktree_step(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(argv)
            return subprocess.CompletedProcess(argv, 0, "", "")

        expected_container = f"persona-n1-{os.getpid()}"
        with patch.dict(os.environ, {"N1_PREVIOUS_TAG": "v0.16.0"}, clear=False), \
                patch.object(n1_compat, "git", return_value=subprocess.CompletedProcess([], 0, "a" * 40 + "\n", "")), \
                patch.object(n1_compat, "start_postgres", return_value="postgres://persona:n1-only@127.0.0.1:5432/persona"), \
                patch.object(n1_compat, "clean_environment", side_effect=OSError("env failed")), \
                patch.object(n1_compat.subprocess, "run", side_effect=fake_run):
            os.environ.pop("PERSONA_N1_DATABASE_URL", None)
            with self.assertRaisesRegex(OSError, "env failed"):
                n1_compat.main()
        self.assertIn([n1_compat.DOCKER, "rm", "-f", expected_container], calls)


if __name__ == "__main__":
    unittest.main()
