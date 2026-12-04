#!/usr/bin/env python3
"""Tests for scripts/ci/merge_assistant_root.py: which PRs it counts and what it refuses (#22545)."""
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import merge_assistant_root as m  # noqa: E402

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


class RepositoryTests(unittest.TestCase):
    """check() on a real repository with a fake ratchet runner."""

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
        (self.root / m.RATCHET_FILES[0]).write_text("package archguard\n")
        (self.root / "server/internal/assistant/a.go").write_text("package assistant\n")
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        self.base = self.sha("HEAD")

    def tearDown(self):
        self.dir.cleanup()

    def sha(self, rev):
        return subprocess.run(["git", "-C", str(self.root), "rev-parse", rev], check=True, capture_output=True,
                              text=True).stdout.strip()

    def commit(self, path, text):
        self.git("checkout", "-q", "-B", "pr", self.base)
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
        seen = []

        def runner(tree, base):
            seen.append(((Path(tree) / "server/internal/assistant/x.go").is_file(), base))
            return 1, GAINED
        lines = m.check(self.root, self.base, head, runner=runner, out=lambda s: None)
        self.assertEqual(seen, [(True, self.base)])
        self.assertIn("gained x.go", lines[0])


if __name__ == "__main__":
    unittest.main()
