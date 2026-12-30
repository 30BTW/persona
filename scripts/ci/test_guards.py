"""scripts/ci/guards.sh runs every guard, whatever fails, and fails when any guard did."""
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

GUARDS = Path(__file__).with_name("guards.sh")
LABELS = re.findall(r"^\s*ci_run '([^']+)'", GUARDS.read_text(encoding="utf-8"), re.M)

# Stands in for common.sh: a step prints its label to stdout (replayed in declaration order), records it to RAN,
# and fails when FAILING names it.
COMMON = """ci_run_step() {
  printf 'RAN:%s\\n' "$1"
  printf '%s\\n' "$1" >> "$RAN"
  case "|$FAILING|" in *"|$1|"*) return 1 ;; esac
}
"""


class GuardsTests(unittest.TestCase):
    def run_guards(self, *failing, jobs=None):
        with tempfile.TemporaryDirectory(prefix="guards-") as temp:
            root = Path(temp)
            shutil.copyfile(GUARDS, root / "guards.sh")
            (root / "common.sh").write_text(COMMON)
            ran = root / "ran"
            env = dict(os.environ, RAN=str(ran), FAILING="|".join(failing), CI_BASE_SHA="base")
            if jobs is not None:
                env["CI_GUARDS_JOBS"] = str(jobs)
            else:
                env.pop("CI_GUARDS_JOBS", None)
            result = subprocess.run([host_bash.bash(), str(root / "guards.sh")], env=env, capture_output=True,
                                    text=True, timeout=60)
            ran_lines = ran.read_text().splitlines() if ran.exists() else []
            replayed = [line[4:] for line in result.stdout.splitlines() if line.startswith("RAN:")]
            return result, ran_lines, replayed

    def test_all_guards_pass(self):
        result, ran, replayed = self.run_guards()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertCountEqual(ran, LABELS)
        self.assertEqual(replayed, LABELS)
        self.assertNotIn("failed", result.stdout)

    def test_a_failed_guard_does_not_stop_the_later_ones_and_still_fails_the_run(self):
        first, middle, last = LABELS[0], LABELS[len(LABELS) // 2], LABELS[-1]
        for failing in ((first,), (last,), (first, middle, last)):
            with self.subTest(failing=failing):
                result, ran, replayed = self.run_guards(*failing)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertCountEqual(ran, LABELS)
                self.assertEqual(replayed, LABELS)
                self.assertEqual(result.stdout.split("Repository guards: ")[1].splitlines(),
                                 ["{0} failed".format(len(failing)), *("  " + label for label in failing)])

    def test_invalid_jobs_value_fails_fast(self):
        for bad in ("0", "abc", "-2"):
            with self.subTest(jobs=bad):
                result, ran, _ = self.run_guards(jobs=bad)
                self.assertEqual(result.returncode, 2)
                self.assertEqual(ran, [])
                self.assertIn("CI_GUARDS_JOBS", result.stderr)

    def test_case_and_external_refs_are_separate_parallel_guards(self):
        self.assertIn("Case-sensitive paths", LABELS)
        self.assertIn("External service references", LABELS)


if __name__ == "__main__":
    unittest.main()
