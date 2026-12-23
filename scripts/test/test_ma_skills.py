"""Repository MA skills stay discoverable with valid metadata and checked rule references."""
from pathlib import Path
import re
import subprocess
import unittest


ROOT = Path(__file__).resolve().parents[2]
SKILLS = ("ma-review", "ma-merge")


def git(*args):
    return subprocess.run(["git", "-C", str(ROOT), *args], check=True, capture_output=True,
                          text=True, timeout=30).stdout


class ManagedAgentSkillsTests(unittest.TestCase):
    def test_frontmatter_and_english_single_source(self):
        for name in SKILLS:
            with self.subTest(skill=name):
                source = (ROOT / ".claude/skills" / name / "SKILL.md").read_text(encoding="utf-8")
                match = re.match(r"\A---\nname: ([\w-]+)\ndescription: ([^\n]+)\n---\n", source)
                self.assertIsNotNone(match, "Expected standard name/description YAML frontmatter")
                self.assertEqual(name, match.group(1))
                self.assertGreater(len(match.group(2).strip()), 20)
                self.assertIsNone(re.search(r"[぀-ヿ㐀-鿿]", source))

    def test_agents_skill_alias_discovers_both_sources(self):
        entry = git("ls-files", "-s", "--", ".agents/skills").split()
        self.assertEqual("120000", entry[0])
        self.assertEqual("../.claude/skills", git("cat-file", "-p", entry[1]))
        alias = ROOT / ".agents/skills"
        if not alias.is_symlink():
            self.assertEqual("../.claude/skills", alias.read_text(encoding="utf-8"))
            return  # Git's no-symlink checkout still records the canonical alias.
        for name in SKILLS:
            with self.subTest(skill=name):
                self.assertEqual((ROOT / ".claude/skills" / name / "SKILL.md").resolve(),
                                 (alias / name / "SKILL.md").resolve(strict=True))

    def test_existing_doc_guards_discover_both_skills(self):
        # The shared discovery also feeds section checks; no second path index is needed.
        import test_doc_paths as paths
        discovered = set(paths.agent_instructions())
        for name in SKILLS:
            with self.subTest(skill=name):
                self.assertIn(f".claude/skills/{name}/SKILL.md", discovered)

    def test_ux_sync_check_is_orchestrator_evidence_not_reviewer_execution(self):
        # ma-review is strictly read-only and forbids executing repository scripts; the sync
        # zero-drift check must be consumed as SHA-isolated orchestrator evidence, not run by
        # the semantic reviewer. Missing evidence must be reported explicitly.
        review = (ROOT / ".claude/skills/ma-review/SKILL.md").read_text(encoding="utf-8")
        flat = re.sub(r"\s+", " ", review)
        self.assertNotIn("python3 scripts/hooks/sync_review_ux.py", flat)
        self.assertIn("must never execute `scripts/hooks/sync_review_ux.py`", flat)
        self.assertIn("SHA-isolated `sync_review_ux.py --check` evidence", flat)
        self.assertIn("report the gap explicitly in the JSON result", flat)

        # ma-merge owns the trusted gate run and must still require the exact-head result.
        merge = (ROOT / ".claude/skills/ma-merge/SKILL.md").read_text(encoding="utf-8")
        merge_flat = re.sub(r"\s+", " ", merge)
        self.assertIn("exact-head verification result of `scripts/hooks/sync_review_ux.py --check`",
                      merge_flat)

        # The watcher loop attributes the guard to its verification lane, not semantic review.
        loop = (ROOT / ".claude/skills/pr-review-merge-loop/SKILL.md").read_text(encoding="utf-8")
        loop_flat = re.sub(r"\s+", " ", loop)
        self.assertNotIn("python3 scripts/hooks/sync_review_ux.py", loop_flat)
        self.assertIn("run by the verification lane", loop_flat)


if __name__ == "__main__":
    unittest.main()
