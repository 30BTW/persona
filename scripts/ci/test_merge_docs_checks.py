"""Which PRs get the docs checks at merge time (#23256)."""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import merge_docs_checks  # noqa: E402


class ChangesDocsTests(unittest.TestCase):
    def test_docs_markdown_and_agent_instructions_count(self):
        for path in ("docs/operations/testing.md", "CLAUDE.md", "server/internal/CLAUDE.md", "AGENTS.md",
                     "docs/archive/old.md"):
            self.assertTrue(merge_docs_checks.changes_docs([path]), path)

    def test_other_files_do_not(self):
        for path in ("README.md", "web/src/App.tsx", "docs/assets/shot.png", "server/internal/hub/hub.go",
                     "scripts/ci/guards.sh"):
            self.assertFalse(merge_docs_checks.changes_docs([path]), path)

    def test_the_checks_name_files_the_repository_has(self):
        root = Path(__file__).resolve().parents[2]
        for name, script in merge_docs_checks.CHECKS:
            self.assertTrue((root / script[0]).is_file(), name)


if __name__ == "__main__":
    unittest.main()
