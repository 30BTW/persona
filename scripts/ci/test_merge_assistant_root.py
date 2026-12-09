#!/usr/bin/env python3
"""Tests for scripts/ci/merge_assistant_root.py: which PRs it counts and what it refuses (#22545)."""
import contextlib
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import merge_assistant_root as m  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]

GAINED = ("    assistant_root_test.go:630: RULE assistant-root-files internal/assistant gained x.go (1061 source files, "
          "limit 1060: baseline 1057 + 3 allowances in the tree; 1060 at the merge base). WHY ...\nFAIL\n")
OVER = ("    assistant_root_test.go:630: RULE assistant-root-files internal/assistant has 1061 source files, above its "
        "limit 1060: baseline 1057 + 3 allowances in the tree; 1061 at the merge base. WHY ...\nFAIL\n")
NOTICE = "    assistant_root_test.go:627: notice: RULE assistant-root-src-lines internal/assistant has 5 source lines\n"


class VerdictTests(unittest.TestCase):
    def test_counts_only_root_files_and_the_ratchet(self):
        self.assertEqual(m.relevant(["server/internal/assistant/a.go", "server/internal/assistant/kb/a.go",
                                     "server/internal/archguard/testdata/assistant_root_pending.txt", "docs/a.md",
                                     "server/internal/assistant/testdata/x.go.txt"]),
                         ["server/internal/assistant/a.go", "server/internal/archguard/testdata/assistant_root_pending.txt"])

    def test_refuses_what_the_pr_adds(self):
        lines, _ = m.verdict(1, NOTICE + GAINED)
        self.assertIn("gained x.go", lines[0])
        self.assertIn("#7891", lines[-1])
        lines, _ = m.verdict(1, "    RULE assistant-root-files testdata/assistant_root.txt raises src_files from 2 to 3\n")
        self.assertTrue(lines)

    def test_refuses_a_count_the_pr_raised(self):
        lines, _ = m.verdict(1, "    RULE assistant-root-src-lines internal/assistant has 409750 source lines, above its "
                                "limit 409702: baseline 409702 + 0 allowances in the tree; 409702 at the merge base. WHY ...\n")
        self.assertIn("409750 source lines", lines[0])
        lines, note = m.verdict(1, "    RULE assistant-root-src-lines internal/assistant has 409750 source lines, above "
                                   "its limit 409702: baseline 409702 + 0 allowances in the tree; 409760 at the merge base. WHY ...\n")
        self.assertEqual(lines, [])
        self.assertIn("left to its own fix", note)

    def test_leaves_the_bases_own_failure(self):
        lines, note = m.verdict(1, NOTICE + OVER)
        self.assertEqual(lines, [])
        self.assertIn("left to its own fix", note)

    def test_passes_and_refuses_an_unexplained_failure(self):
        self.assertEqual(m.verdict(0, NOTICE)[0], [])
        self.assertIn("without a RULE line", m.verdict(1, "build failed\n")[0][0])


class PathTests(unittest.TestCase):
    def test_archguard_code_is_its_go_files_outside_testdata(self):
        self.assertEqual(m.ratchet_code(["server/internal/archguard/assistant_root_test.go",
                                         "server/internal/archguard/main_test.go",
                                         "server/internal/archguard/domainrules/load.go",
                                         "server/internal/archguard/testdata/assistant_root.txt",
                                         "server/internal/archguard/testdata/scaffold/x.go",
                                         "server/internal/assistant/a.go"]),
                         ["server/internal/archguard/assistant_root_test.go", "server/internal/archguard/main_test.go",
                          "server/internal/archguard/domainrules/load.go"])

    def test_this_repository_counts_merges_with_the_bases_ratchet(self):
        # This script counts merges with the base's TestAssistantRootMerge, so the ratchet here must define its flag:
        # without it merge-pr.sh could not check a merge (counts_merges), and the merge's own copy never counts again.
        self.assertIn(m.DEFINES_MERGE_FLAG, (ROOT / m.SCRIPT).read_bytes())
        self.assertTrue(any(m.DEFINES_MERGE_FLAG in path.read_bytes() for path in (ROOT / m.ARCHGUARD).glob("*.go")),
                        "no archguard file defines -" + m.MERGE_FLAG)


class RepositoryTests(unittest.TestCase):
    """check() on a real repository with a fake ratchet runner; the base's ratchet here predates the merge test, so the
    merge's own copy counts it."""

    RATCHET = "package archguard\n"

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.root = Path(self.dir.name)
        git = lambda *a: subprocess.run(["git", "-C", str(self.root), *a], check=True, capture_output=True)  # noqa: E731
        self.git = git
        git("init", "-q", "-b", "main")
        git("config", "user.email", "t@example.com")
        git("config", "user.name", "t")
        (self.root / "server/internal/archguard").mkdir(parents=True)
        (self.root / "server/internal/assistant").mkdir(parents=True)
        (self.root / "server/internal/archguard/testdata").mkdir()
        (self.root / m.RATCHET_FILES[0]).write_text(self.RATCHET)
        (self.root / m.RATCHET_FILES[1]).write_text("src_files 1\n")
        (self.root / m.RATCHET_FILES[2]).write_text("cutoff 9\n")
        (self.root / "server/internal/assistant/a.go").write_text("package assistant\n")
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        self.base = self.sha("HEAD")

    def tearDown(self):
        self.dir.cleanup()

    def sha(self, rev):
        return subprocess.run(["git", "-C", str(self.root), "rev-parse", rev], check=True, capture_output=True,
                              text=True).stdout.strip()

    def commit(self, path, text, *more):
        """The head of a PR on the base that writes path (and more's path, text pairs)."""
        self.git("checkout", "-q", "-B", "pr", self.base)
        for path, text in [(path, text)] + list(zip(more[::2], more[1::2])):
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            (self.root / path).write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "pr")
        return self.sha("HEAD")

    def test_not_counted_without_a_root_file(self):
        head = self.commit("docs/a.md", "x\n")
        ran = []
        self.assertEqual(m.check(self.root, self.base, head, runner=lambda t, b: ran.append(t) or (0, ""),
                                 out=lambda s: None), [])
        self.assertEqual(ran, [])

    def test_runs_on_the_merge_and_refuses(self):
        head = self.commit("server/internal/assistant/x.go", "package assistant\n")
        seen, said = [], []

        def runner(tree, base):
            seen.append(((Path(tree) / "server/internal/assistant/x.go").is_file(), base))
            return 1, GAINED
        lines = m.check(self.root, self.base, head, runner=runner, trusted=lambda t, w: self.fail("no merge test"),
                        out=said.append)
        self.assertEqual(seen, [(True, self.base)])
        self.assertIn("gained x.go", lines[0])
        self.assertIn("cannot count a merge from outside yet", said[0])

    def test_counts_any_file_name(self):
        # git diff --name-only quotes non-ASCII names and splitting on whitespace breaks names with spaces: neither
        # would have been counted as a root file (#22545).
        for name in ("with space.go", "na\u00efve.go"):
            with self.subTest(name=name):
                head = self.commit("server/internal/assistant/" + name, "package assistant\n")
                self.assertIn("server/internal/assistant/" + name,
                              m.changed_paths(m.changed_ratchets.Repository(self.root), self.base, head))
                seen = []

                def runner(tree, base):
                    seen.append((Path(tree) / "server/internal/assistant" / name).is_file())
                    return 1, GAINED
                lines = m.check(self.root, self.base, head, runner=runner, out=lambda s: None)
                self.assertEqual(seen, [True])
                self.assertIn("gained x.go", lines[0])

    def test_main_says_when_it_could_not_check(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            self.assertEqual(m.main(["--root", str(self.root), "--base", self.base, "--head", "no-such-head"]), 2)
        self.assertIn("merge-base", err.getvalue())

    def test_runs_no_hook_of_the_pr(self):
        # With the repository's documented core.hooksPath (scripts/hooks), git would run the merge's hooks, the PR's:
        # a post-merge hook could leave an archguard file that fakes the ratchet's pass. None runs, fast-forward or not.
        mark = self.root / ".git" / "hook-ran"
        planted = "server/internal/archguard/zz_hook_test.go"
        hooks = ("post-merge", "pre-merge-commit", "commit-msg", "post-checkout")
        hook = "#!/bin/sh\necho ran >> '{0}'\necho 'package archguard' > {1}\n".format(mark, planted)
        self.commit("server/internal/assistant/x.go", "package assistant\n",
                    *[text for name in hooks for text in ("scripts/hooks/" + name, hook)])
        for name in hooks:
            os.chmod(self.root / "scripts/hooks" / name, 0o755)
        self.git("add", "-A")
        self.git("commit", "-q", "--amend", "--no-verify", "-m", "pr")
        head = self.sha("HEAD")
        self.git("checkout", "-q", "main")
        (self.root / "docs").mkdir(exist_ok=True)
        (self.root / "docs/later.md").write_text("x\n")
        self.git("add", "-A")
        self.git("commit", "-q", "--no-verify", "-m", "later")
        self.git("config", "core.hooksPath", "scripts/hooks")
        for base in (self.base, self.sha("main")):
            with self.subTest(fast_forward=base == self.base):
                seen = []

                def run(tree, *_):
                    seen.append((Path(tree) / planted).exists())
                    return 1, MERGE_FAIL
                lines = m.check(self.root, base, head, runner=run, trusted=run, out=lambda s: None)
                self.assertEqual(seen, [False])
                self.assertFalse(mark.exists(), "a hook of the PR ran")
                self.assertIn("gained x.go", lines[0])

    def test_refuses_a_root_file_or_list_that_is_a_link(self):
        # Go compiles the file a symbolic link points to; Git holds only the link's target name, so the base's copy
        # would count one line for it, and a link could hide any growth.
        for path in ("server/internal/assistant/a.go", m.RATCHET_FILES[1]):
            with self.subTest(path=path):
                self.git("checkout", "-q", "-B", "pr", self.base)
                target = self.root / (path + ".txt")
                target.write_text((self.root / path).read_text() + "// more\n" * 50)
                (self.root / path).unlink()
                os.symlink(target.name, self.root / path)
                self.git("add", "-A")
                self.git("commit", "-q", "--no-verify", "-m", "pr")
                ran = []
                lines = m.check(self.root, self.base, self.sha("HEAD"), runner=lambda *a: ran.append(a) or (0, ""),
                                trusted=lambda *a: ran.append(a) or (0, MERGE_PASS), out=lambda s: None)
                self.assertEqual(ran, [])
                self.assertEqual(len(lines), 1)
                self.assertIn(path + " is not a regular file in the merge (a symbolic link, say)", lines[0])



# What TestAssistantRootMerge prints, with -v, when it refuses and when it passes.
MERGE_FAIL = "=== RUN   TestAssistantRootMerge\n" + GAINED.replace("\nFAIL\n", "\n") + \
    "--- FAIL: TestAssistantRootMerge (0.01s)\nFAIL\n"
MERGE_PASS = "=== RUN   TestAssistantRootMerge\n" + NOTICE + "--- PASS: TestAssistantRootMerge (0.01s)\nPASS\n"


class TrustedCopyTests(RepositoryTests):
    """The base's ratchet counts the merge from outside (TestAssistantRootMerge): the PR's own ratchet code never runs,
    whatever it changes in archguard, and any file name counts."""

    RATCHET = 'package archguard\n\nvar assistantRootMerge = flag.String("assistant-root-merge", "", "")\n'

    def test_runs_on_the_merge_and_refuses(self):
        cheat = "package archguard\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n"
        head = self.commit("server/internal/assistant/x.go", "package assistant\n",
                           m.RATCHET_FILES[0], "package archguard // the PR's own\n",
                           "server/internal/archguard/main_test.go", cheat,
                           m.RATCHET_FILES[1], "src_files 2\n")
        seen, said = [], []

        def trusted(tree, work):
            tree, work = Path(tree), Path(work)
            seen.append({
                "code": (tree / m.RATCHET_FILES[0]).read_text(),
                "planted": (tree / "server/internal/archguard/main_test.go").exists(),
                "base": sorted(p.name for p in (work / "base/internal/assistant").iterdir()),
                "merged": sorted(p.name for p in (work / "merged/internal/assistant").iterdir()),
                "lists": [(work / side / "internal/archguard/testdata/assistant_root.txt").read_text()
                          for side in ("base", "merged")],
            })
            return 1, MERGE_FAIL
        lines = m.check(self.root, self.base, head, runner=lambda t, b: self.fail("the PR's own ratchet ran"),
                        trusted=trusted, out=said.append)
        self.assertEqual(seen, [{"code": self.RATCHET, "planted": False, "base": ["a.go"], "merged": ["a.go", "x.go"],
                                 "lists": ["src_files 1\n", "src_files 2\n"]}])
        self.assertIn("gained x.go", lines[0])
        self.assertIn("#7891", lines[-1])
        self.assertEqual(len(said), 1)
        self.assertIn("the PR changes archguard's code (" + m.RATCHET_FILES[0] +
                      ", server/internal/archguard/main_test.go); the base's copy of the ratchet counts this merge", said[0])

    def test_passes_a_merge_the_base_passes(self):
        head = self.commit("server/internal/assistant/a.go", "")
        said = []
        self.assertEqual(m.check(self.root, self.base, head, trusted=lambda t, w: (0, MERGE_PASS), out=said.append), [])
        self.assertEqual(said, ["merge assistant root: the merge keeps the root package within its limits"])

    def test_a_run_that_tested_nothing_is_no_pass(self):
        head = self.commit("server/internal/assistant/x.go", "package assistant\n")
        nothing = "testing: warning: no tests to run\nPASS\nok  \tarchguard\t0.01s [no tests to run]\n"
        with self.assertRaises(m.CheckError) as caught:
            m.check(self.root, self.base, head, trusted=lambda t, w: (0, nothing), out=lambda s: None)
        self.assertIn("did not run", str(caught.exception))

    def test_counts_any_file_name(self):
        # git diff --name-only quotes non-ASCII names and splitting on whitespace breaks names with spaces: neither
        # would have been counted as a root file (#22545).
        for name in ("with space.go", "na\u00efve.go"):
            with self.subTest(name=name):
                head = self.commit("server/internal/assistant/" + name, "package assistant\n")
                self.assertIn("server/internal/assistant/" + name,
                              m.changed_paths(m.changed_ratchets.Repository(self.root), self.base, head))
                seen = []

                def trusted(tree, work):
                    seen.append(sorted(p.name for p in (Path(work) / "merged/internal/assistant").iterdir()))
                    return 1, MERGE_FAIL
                lines = m.check(self.root, self.base, head, trusted=trusted, out=lambda s: None)
                self.assertEqual(seen, [sorted(["a.go", name])])
                self.assertIn("gained x.go", lines[0])


    def test_the_base_runs_alone_in_its_worktree(self):
        # Whatever the merge left beside the base's files (nothing, with no hook) would be compiled with its test: a
        # worktree that is not the base's alone is "could not check".
        head = self.commit("server/internal/assistant/x.go", "package assistant\n")
        git = m.git

        def leaves_a_file(root, *args, **kwargs):
            result = git(root, *args, **kwargs)
            if args[:1] == ("checkout",):
                (Path(root) / "server/internal/archguard/zz_left_test.go").write_text("package archguard\n")
            return result
        with mock.patch.object(m, "git", leaves_a_file), self.assertRaises(m.CheckError) as caught:
            m.check(self.root, self.base, head, trusted=lambda t, w: self.fail("the base's ratchet ran"),
                    out=lambda s: None)
        self.assertIn("not the base's after the merge", str(caught.exception))
        self.assertIn("zz_left_test.go", str(caught.exception))

    def advance(self, *files):
        """Commit files (path, text pairs; text None removes the file) on main and make that the base."""
        self.git("checkout", "-q", "main")
        for path, text in zip(files[::2], files[1::2]):
            if text is None:
                (self.root / path).unlink()
                continue
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            (self.root / path).write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "--no-verify", "-m", "main")
        self.base = self.sha("HEAD")

    def test_finds_the_flag_in_any_archguard_file(self):
        self.advance(m.RATCHET_FILES[0], "package archguard\n", "server/internal/archguard/merge_test.go", self.RATCHET)
        head = self.commit("server/internal/assistant/x.go", "package assistant\n")
        lines = m.check(self.root, self.base, head, runner=lambda t, b: self.fail("the merge's own ratchet ran"),
                        trusted=lambda t, w: (1, MERGE_FAIL), out=lambda s: None)
        self.assertIn("gained x.go", lines[0])

    def test_a_base_that_counts_merges_from_outside_never_falls_back(self):
        # The base's own copy of this script counts merges with the base's ratchet: a ratchet that lost the flag (a
        # rename, a move out of archguard) cannot count the merge, and the PR's own copy does not count it instead.
        self.advance(m.RATCHET_FILES[0], "package archguard\n", m.SCRIPT, (ROOT / m.SCRIPT).read_text())
        head = self.commit("server/internal/assistant/x.go", "package assistant\n")
        with self.assertRaises(m.CheckError) as caught:
            m.check(self.root, self.base, head, runner=lambda t, b: self.fail("the merge's own ratchet ran"),
                    trusted=lambda t, w: self.fail("no flag"), out=lambda s: None)
        self.assertIn("no file in server/internal/archguard/ at the base defines -assistant-root-merge",
                      str(caught.exception))
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            self.assertEqual(m.main(["--root", str(self.root), "--base", self.base, "--head", head]), 2)


@unittest.skipIf(shutil.which("go") is None, "go is not on PATH")
class RealRatchetTests(unittest.TestCase):
    """write_side and run_trusted with this repository's own ratchet and Go: TestAssistantRootMerge reads the trees
    where write_side writes them, holds a planted root file, and passes a merge that adds nothing."""

    def test_the_ratchet_reads_what_write_side_writes(self):
        repo = m.changed_ratchets.Repository(ROOT)
        with tempfile.TemporaryDirectory(prefix="merge-assistant-root-test-") as temp:
            for side in ("base", "merged"):
                m.write_side(repo, "HEAD", temp, side)
            code, output = m.run_trusted(ROOT, temp)
            self.assertRegex(output, m.MERGE_RAN)
            self.assertEqual(m.verdict(code, output)[0], [], output[-3000:])  # within its limits, or the base's failure
            Path(temp, "merged/internal/assistant/zz_planted.go").write_text("package assistant\n\nfunc planted() {}\n")
            code, output = m.run_trusted(ROOT, temp)
            self.assertRegex(output, m.MERGE_RAN)
            lines, _ = m.verdict(code, output)
            self.assertTrue(lines, output[-3000:])
            self.assertIn("internal/assistant gained zz_planted.go", lines[0])


if __name__ == "__main__":
    unittest.main()
