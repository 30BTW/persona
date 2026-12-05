"""What main's ratchets will say about a change's files once it merges (#7977).

Each case builds a throwaway repository: main with both baselines, a branch named change from it, and sometimes more
commits on main after the branch. It then checks change merged onto main.
"""
import contextlib
import io
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets  # noqa: E402
import docs_english_ratchet  # noqa: E402
import everyday_copy_ratchet  # noqa: E402
import sleep_ratchet  # noqa: E402
import web_font_ratchet  # noqa: E402
import wire_types_ratchet  # noqa: E402

GO = "server/internal/demo/demo_test.go"
NEW_GO = "server/internal/demo/new_test.go"
WEB = "web/src/views/Demo.tsx"
NEW_WEB = "web/src/views/DemoPart.tsx"


def go(first, second=0, note=False):
    """A Go test file: first fixed sleeps in TestFirst, second in TestSecond, far enough apart to merge separately."""
    def test(name, sleeps, extra=""):
        calls = "".join("\ttime.Sleep(time.Second)\n" for _ in range(sleeps))
        return "func {0}(t *testing.T) {{\n{1}{2}\tt.Log(\"done\")\n}}\n".format(name, calls, extra)
    return ("package demo\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\n" + test("TestFirst", first)
            + "\n// TestSecond waits for the same thing.\n\n" + test("TestSecond", second, "\t// noted\n" if note else ""))


def tsx(sizes):
    """A web component with that many hard-coded px font sizes."""
    spans = "".join("    <span className=\"text-[13px]\">a</span>\n" for _ in range(sizes))
    return "export function Demo() {\n  return (\n" + spans + "  );\n}\n"


class RepositoryCase(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="changed-ratchets-")
        self.addCleanup(temp.cleanup)
        self.repo = Path(temp.name)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "t@example.com")
        self.git("config", "user.name", "t")
        self.git("config", "commit.gpgSign", "false")
        self.write(GO, go(1))
        self.write(WEB, tsx(2))
        self.baselines(sleeps={GO: 1}, fonts={WEB: 2})
        self.commit("main")
        self.git("checkout", "-q", "-b", "change")

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), *args], check=True, capture_output=True, text=True,
                              timeout=30).stdout.strip()

    def write(self, path, text):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)

    def baselines(self, sleeps=None, fonts=None):
        if sleeps is not None:
            self.write(sleep_ratchet.BASELINE_REL, sleep_ratchet.render(sleeps))
        if fonts is not None:
            self.write(web_font_ratchet.BASELINE_REL, web_font_ratchet.render(fonts))

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)

    def on_main(self, edit):
        """Commit edit on main after the branch, then come back to the branch."""
        self.git("checkout", "-q", "main")
        edit()
        self.commit("main moves on")
        self.git("checkout", "-q", "change")


class CheckTests(RepositoryCase):
    def check(self):
        failures, notes, _ = changed_ratchets.check(self.repo, "main", "change")
        return failures, notes

    def test_a_sleep_added_to_a_file_fails_with_the_ratchets_own_message(self):
        self.write(GO, go(2))
        self.commit("one more sleep")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 2, 1)], []))

    def test_a_new_file_starts_at_zero_unless_marked_sleep_ok(self):
        self.write(NEW_GO, go(1))
        self.commit("a new test that sleeps")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(NEW_GO, 1, 0)], []))
        self.write(NEW_GO, go(1).replace("time.Sleep(time.Second)", "time.Sleep(time.Second) // sleep-ok: a real tick"))
        self.commit("marked")
        self.assertEqual(self.check(), ([], []))

    def test_sleeps_taken_out_merge_with_or_without_the_baseline_lowered(self):
        self.write(GO, go(0))
        self.commit("no more sleeps")
        self.assertEqual(self.check(), ([], []))
        self.baselines(sleeps={})
        self.commit("lowered")
        self.assertEqual(self.check(), ([], []))

    def test_a_raised_baseline_fails_against_the_base(self):
        self.write(GO, go(2))
        self.baselines(sleeps={GO: 2})
        self.commit("raised")
        base = self.git("rev-parse", "main")
        self.assertEqual(self.check(), (sleep_ratchet.raised_against({GO: 2}, {GO: 1}, base[:12]), []))

    def test_a_raised_wire_types_baseline_fails_and_a_lowered_one_merges(self):
        import json
        rel = wire_types_ratchet.BASELINE_REL
        self.git("checkout", "-q", "main")
        self.write(rel, json.dumps({"metrics": {"bare-id": {"A.ID": 1}}}))
        self.commit("main has the baseline")
        self.git("checkout", "-q", "change")
        self.git("merge", "-q", "main")
        self.write(rel, json.dumps({"metrics": {"bare-id": {}}}))
        self.commit("lowered")
        self.assertEqual(self.check(), ([], []))
        self.write(rel, json.dumps({"metrics": {"bare-id": {"A.ID": 1, "B.ID": 1}}}))
        self.commit("raised")
        failures, _ = self.check()
        self.assertEqual(1, len(failures))
        self.assertIn("B.ID", failures[0])

    def test_a_moved_file_keeps_its_entry_and_a_moved_raise_still_fails(self):
        moved = "server/internal/modules/demo/demo_test.go"
        (self.repo / moved).parent.mkdir(parents=True)
        self.git("mv", GO, moved)
        self.baselines(sleeps={moved: 1})
        self.commit("moved")
        self.assertEqual(self.check(), ([], []))
        self.write(moved, go(2))
        self.baselines(sleeps={moved: 2})
        self.commit("moved and raised")
        base = self.git("rev-parse", "main")
        self.assertEqual(self.check(), (sleep_ratchet.raised_against({moved: 2}, {moved: 1}, base[:12]), []))

    def test_an_entry_lowered_for_a_file_the_change_does_not_touch_is_checked(self):
        self.baselines(sleeps={})
        self.commit("lowered by hand")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 1, 0)], []))

    def test_a_deleted_file_merges_with_or_without_its_baseline_entry(self):
        self.git("rm", "-q", GO)
        self.commit("deleted")
        self.assertEqual(self.check(), ([], []))
        self.baselines(sleeps={})
        self.commit("entry removed")
        self.assertEqual(self.check(), ([], []))

    def test_a_lowered_count_merges_and_a_raised_one_still_does_not(self):
        self.write(GO, go(0))
        self.write(WEB, tsx(1))
        self.commit("fewer sleeps and sizes, baselines left")
        self.assertEqual(self.check(), ([], []))
        self.write(GO, go(2))
        self.write(WEB, tsx(3))
        self.commit("more of both")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 2, 1)]
                                        + web_font_ratchet.violations({WEB: 3}, {WEB: 2}), []))

    def test_a_count_raised_back_into_room_a_fall_left_merges(self):
        # Merge time holds a file to its baseline only, never to its count at the base: re-adding what main took out
        # without lowering the baseline merges ("Count ratchets" in docs/operations/testing.md). The checkers' --base
        # mode refuses it; a merge-time refusal would be a separate change.
        self.on_main(lambda: (self.write(GO, go(0)), self.write(WEB, tsx(1))))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(GO, go(1))
        self.write(WEB, tsx(2))
        self.commit("adds back what main took out")
        self.assertEqual(self.check(), ([], []))

    def test_worse_refuses_only_a_rise_above_what_the_base_has(self):
        worse = changed_ratchets.worse
        self.assertFalse(worse(0, 1, 1, 1))  # lowered under the baseline
        self.assertFalse(worse(1, 1, 1, 1))  # unchanged
        self.assertTrue(worse(2, 1, 1, 1))  # raised over the baseline
        self.assertFalse(worse(3, 1, 3, 1))  # the base is already over by as much
        self.assertTrue(worse(4, 1, 3, 1))  # and the change adds more
        self.assertFalse(worse(2, 1, 3, 1))  # or takes some of it back
        self.assertFalse(worse(0, 3, 1, 3))  # the base is under and the change goes further under

    def test_a_file_main_already_fails_is_mains_unless_the_change_makes_it_worse(self):
        self.on_main(lambda: self.write(NEW_GO, go(3)))  # merged without a baseline entry: main is red
        self.write("README.md", "unrelated\n")
        self.commit("unrelated")
        self.assertEqual(self.check(), ([], []))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(NEW_GO, go(3, note=True))
        self.commit("touches the red file, no new sleep")
        self.assertEqual(self.check(), ([], []))
        self.write(NEW_GO, go(3, 1, note=True))
        self.commit("adds a sleep to it")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(NEW_GO, 4, 0)], []))
        self.write(NEW_GO, go(0, 0, note=True))
        self.commit("fixes it")
        self.assertEqual(self.check(), ([], []))

    def test_the_file_is_counted_as_the_merge_leaves_it(self):
        def main_drops_the_sleep():
            self.write(GO, go(0))
            self.baselines(sleeps={})
        self.on_main(main_drops_the_sleep)
        self.write(GO, go(1, note=True))
        self.commit("edits TestSecond on the old base")
        self.assertEqual(self.check(), ([], []))  # the branch alone still has main's old sleep
        self.write(GO, go(1, 1, note=True))
        self.commit("and adds a sleep there")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 1, 0)], []))

    def test_conflicting_edits_are_left_to_the_merge(self):
        def main_drops_the_sleep():
            self.write(GO, go(0))
            self.baselines(sleeps={})
        self.on_main(main_drops_the_sleep)
        self.write(GO, go(3))
        self.commit("edits the same lines")
        self.assertEqual(self.check(), ([], [GO + ": conflicts with the base; fixed sleeps not checked"]))

    def test_web_font_sizes_count_outside_tests(self):
        self.write(WEB, tsx(3))
        self.write("web/src/views/Demo.test.tsx", tsx(4))
        self.commit("one more size, and a test with sizes")
        self.assertEqual(self.check(), (web_font_ratchet.violations({WEB: 3}, {WEB: 2}), []))

    def test_everyday_copy_uses_its_own_counter_and_allowlist(self):
        self.on_main(lambda: self.write(everyday_copy_ratchet.BASELINE_REL, everyday_copy_ratchet.render({})))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(WEB, "export const Demo = () => <p>herdr</p>;\n")
        self.write("web/src/views/chat/BotmuxMessages.tsx", "export const Raw = () => <p>botmux</p>;\n")
        self.commit("new jargon, and an allowlisted diagnostic view")
        self.assertEqual(self.check(), (everyday_copy_ratchet.violations({WEB: 1}, {}), []))
        self.write(everyday_copy_ratchet.BASELINE_REL, everyday_copy_ratchet.render({WEB: 1}))
        self.commit("attempt to admit the new jargon")
        base = self.git("rev-parse", "main")
        self.assertEqual(self.check(), (everyday_copy_ratchet.raised_against({WEB: 1}, {}, base[:12]), []))

    def test_a_doc_with_more_cjk_lines_than_its_baseline_is_refused(self):
        doc, archived = "docs/demo.md", "docs/archive/old.md"
        self.on_main(lambda: (self.write(docs_english_ratchet.BASELINE_REL, docs_english_ratchet.render({doc: 1})),
                              self.write(doc, "Intro\n\u4e2d\u6587\n")))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(doc, "Intro\n\u4e2d\u6587\n\u53e6\u4e00\u884c\n<!-- i18n-ignore --> \u5f15\u7528\n")
        self.write(archived, "\u65e7\u6587\u6863\n")
        self.commit("one more CJK line, a marked quote and an archived doc")
        self.assertEqual(self.check(), (docs_english_ratchet.violations({doc: 2}, {doc: 1}), []))
        self.write(doc, "Intro\n\u4e2d\u6587\n")
        self.commit("back to its baseline")
        self.assertEqual(self.check(), ([], []))

    def test_font_sizes_that_move_to_a_new_file_with_the_baseline_pass(self):
        self.write(WEB, tsx(0))
        self.write(NEW_WEB, tsx(2))
        self.commit("split")
        self.assertEqual(self.check(), (web_font_ratchet.violations({WEB: 0, NEW_WEB: 2}, {WEB: 2}), []))
        self.baselines(fonts={NEW_WEB: 2})  # what web_font_ratchet.py --update writes for a move
        self.commit("baseline follows the sizes")
        self.assertEqual(self.check(), ([], []))

    def test_files_outside_the_ratchets_are_not_counted(self):
        self.write("tools/demo/demo_test.go", go(4))
        self.write("web/app/Demo.tsx", tsx(4))
        self.commit("outside")
        self.assertEqual(changed_ratchets.check(self.repo, "main", "change"), ([], [], 0))

    def test_nothing_is_checked_against_a_base_without_the_baselines(self):
        def no_ratchets():
            self.git("rm", "-q", sleep_ratchet.BASELINE_REL, web_font_ratchet.BASELINE_REL)
        self.on_main(no_ratchets)
        self.write(NEW_GO, go(2))
        self.write(NEW_WEB, tsx(2))
        self.commit("sleeps and sizes")
        self.assertEqual(self.check(), ([], []))


ROUND = "server/internal/demo/demo_review3_test.go"


class RoundFileTests(RepositoryCase):
    """New Go test files named for a review round are refused; the ones the tree has stay (#22918)."""

    def check(self):
        failures, notes, _ = changed_ratchets.check(self.repo, "main", "change")
        return failures, notes

    def refused(self, path, part):
        return ("{0}: a new test file named for a review round ({1}): put its tests in the test file of the feature they "
                "cover (docs/operations/testing.md, \"Test files by feature\")".format(path, part))

    def test_a_new_round_file_is_refused(self):
        self.write(ROUND, go(0))
        self.commit("a review round's tests in a file of their own")
        self.assertEqual(self.check(), ([self.refused(ROUND, "review3")], []))

    def test_each_round_name_is_refused_and_a_features_name_is_not(self):
        rounds = {"demo_adversarial_r4_test.go": "adversarial_r4", "demo_r6_fix_test.go": "r6_fix",
                  "demo_final_audit_test.go": "final_audit", "demo_hardening_test.go": "hardening",
                  "demo_review9_policy_test.go": "review9", "demo_regression_test.go": "regression"}
        features = ["project_review_test.go", "supervise_review_cards_test.go", "r2_upload_test.go",
                    "final_reply_test.go", "prefix_test.go"]
        for name in [*rounds, *features]:
            self.write("server/internal/demo/" + name, go(0))
        self.commit("rounds and features")
        failures, notes = self.check()
        self.assertEqual(sorted(failures), sorted(self.refused("server/internal/demo/" + name, part)
                                                  for name, part in rounds.items()))
        self.assertEqual(notes, [])

    def test_a_round_file_the_tree_has_may_change(self):
        self.git("checkout", "-q", "main")
        self.write(ROUND, go(0))
        self.commit("an old round file")
        self.git("checkout", "-q", "-B", "change", "main")
        self.write(ROUND, go(0, note=True))
        self.commit("edited")
        self.assertEqual(self.check(), ([], []))

    def test_a_file_renamed_to_a_round_name_is_refused(self):
        self.git("mv", GO, "server/internal/demo/demo_r2_fix_test.go")
        self.write(sleep_ratchet.BASELINE_REL, sleep_ratchet.render({"server/internal/demo/demo_r2_fix_test.go": 1}))
        self.commit("renamed")
        self.assertEqual(self.check(), ([self.refused("server/internal/demo/demo_r2_fix_test.go", "r2_fix")], []))


TOKENS = "apple/PersonaTests/TokenBaseline.json"
SHOTS = "scripts/test/committed_screenshots_baseline.txt"
PROMPTS = changed_ratchets.PROMPT_SIZES


class BaselineRaiseTests(RepositoryCase):
    """Any count baseline the change edits never rises (#22564); lowering, moving and new ratchets merge."""

    def setUp(self):
        super().setUp()
        self.git("checkout", "-q", "main")
        self.write("apple/Persona/App/Signpost.swift", "// counted\n")
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.write(SHOTS, "# only shrinks\ndocs/a.png\ndocs/b.png\n")
        self.json("scripts/ci/migration_enum_baseline.json", {"hub": ["devices.kind"]})
        self.json("scripts/test/apple_module_refs_baseline.json", {})
        self.json(PROMPTS, {"a#head": 100, "b#head": 50, "fixed_prefix.main": 400})
        self.write("android/app/lint-baseline.xml", "<issues>\n<issue id=\"A\"/>\n</issues>\n")
        self.write("android/app/src/main/baseline-prof.txt", "Lfoo;\n")
        self.commit("baselines")
        self.git("checkout", "-q", "change")
        self.git("merge", "-q", "main")

    def json(self, path, value):
        self.write(path, __import__("json").dumps(value, indent=1) + "\n")

    def raised(self):
        failures, notes, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertEqual(notes, [])
        return failures[1:] if failures else []

    def test_a_raised_count_fails_and_a_lowered_one_merges(self):
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 3, "padding": 0},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("raise one, lower another")
        failures, _, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertIn("baselines only go down", failures[0])
        self.assertEqual(failures[1:], [TOKENS + ": Persona/App/Signpost.swift/fixedFrame: 2 -> 3"])
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 1}, "Persona/App/Other.swift": {"padding": 3}})
        self.commit("only lower")
        self.assertEqual(self.raised(), [])

    def test_a_new_entry_needs_room_another_entry_gave_up(self):
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}, "Persona/App/New.swift": {"padding": 1}})
        self.commit("a new file's entry")
        self.assertEqual(self.raised(), [TOKENS + ": adds Persona/App/New.swift/padding = 1"])
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2},
                           "Persona/App/Other.swift": {"padding": 2}, "Persona/App/New.swift": {"padding": 2}})
        self.commit("split: two paddings move to the new file")
        self.assertEqual(self.raised(), [])

    def test_a_renamed_file_keeps_its_entry(self):
        (self.repo / "apple/Persona/Perf").mkdir()
        self.git("mv", "apple/Persona/App/Signpost.swift", "apple/Persona/Perf/Signpost.swift")
        self.json(TOKENS, {"Persona/Perf/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("move")
        self.assertEqual(self.raised(), [])
        self.json(TOKENS, {"Persona/Perf/Signpost.swift": {"fixedFrame": 3, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("moved and raised")
        self.assertEqual(self.raised(), [TOKENS + ": Persona/Perf/Signpost.swift/fixedFrame: 2 -> 3"])

    def test_a_new_metric_is_a_new_ratchet_but_an_empty_baseline_stays_empty(self):
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1, "glass": 4},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("a new metric")
        self.assertEqual(self.raised(), [])
        self.json("scripts/test/apple_module_refs_baseline.json", {"apple/Persona/App/Signpost.swift": 1})
        self.commit("an entry in an empty baseline")
        self.assertEqual(self.raised(), ["scripts/test/apple_module_refs_baseline.json: adds "
                                         "apple/Persona/App/Signpost.swift = 1"])

    def test_lines_list_items_and_lint_issues_never_grow(self):
        self.write(SHOTS, "# only shrinks\ndocs/a.png\ndocs/c.png\n")
        self.json("scripts/ci/migration_enum_baseline.json", {"hub": ["devices.kind", "devices.role"]})
        self.write("android/app/lint-baseline.xml", "<issues>\n<issue id=\"A\"/>\n<issue id=\"B\"/>\n</issues>\n")
        self.write("android/app/src/main/baseline-prof.txt", "Lfoo;\nLbar;\n")  # a baseline profile, no counts
        self.commit("additions")
        self.assertEqual(self.raised(), ["android/app/lint-baseline.xml: issues: 1 -> 2",
                                         'scripts/ci/migration_enum_baseline.json: adds hub/"devices.role"',
                                         'scripts/test/committed_screenshots_baseline.txt: adds "docs/c.png"'])
        self.write(SHOTS, "# only shrinks\ndocs/a.png\n")
        self.json("scripts/ci/migration_enum_baseline.json", {"hub": []})
        self.write("android/app/lint-baseline.xml", "<issues>\n</issues>\n")
        self.commit("only removals")
        self.assertEqual(self.raised(), [])

    def test_prompt_sizes_may_move_but_the_total_and_fixed_prefixes_never_grow(self):
        self.json(PROMPTS, {"a#head": 120, "b#head": 20, "fixed_prefix.main": 400, "fixed_prefix.side": 900})
        self.commit("text moves from b to a; a new role's prefix")
        self.assertEqual(self.raised(), [])
        self.json(PROMPTS, {"a#head": 120, "b#head": 50, "fixed_prefix.main": 401})
        self.commit("growth")
        self.assertEqual(self.raised(), [PROMPTS + ": total 150 -> 170", PROMPTS + ": fixed_prefix.main: 400 -> 401"])

    def test_a_new_baseline_file_and_a_removed_one_merge(self):
        self.json("scripts/ci/new_ratchet_baseline.json", {"web/src/a.ts": 9})
        self.git("rm", "-q", SHOTS)
        self.commit("a new ratchet; an old one done")
        self.assertEqual(self.raised(), [])

    def test_the_raise_is_judged_as_the_merge_leaves_the_baseline(self):
        self.on_main(lambda: self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 1, "padding": 1},
                                                "Persona/App/Other.swift": {"padding": 3}}))
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 2}})
        self.commit("lower Other on a branch that still has main's old fixedFrame")
        self.assertEqual(self.raised(), [])  # the merge keeps main's 1 and the branch's 2: both lower

    def test_a_merge_copy_that_is_not_counts_fails(self):
        self.write(SHOTS.replace(".txt", ".json").replace("committed_screenshots", "apple_perf"), "{")
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "a new broken file is a new ratchet: not compared")
        self.write(TOKENS, "{")
        self.commit("broken")
        failures, _, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertEqual(len(failures), 1)
        self.assertIn(TOKENS + ": the merge's copy does not read as counts", failures[0])

    def test_main_refuses_a_raise_with_exit_1(self):
        self.write(SHOTS, "# only shrinks\ndocs/a.png\ndocs/b.png\ndocs/c.png\n")
        self.commit("one more screenshot")
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = changed_ratchets.main(["--root", str(self.repo), "--base", "main", "--head", "change"])
        self.assertEqual(code, 1)
        self.assertIn("the merge raises a baseline", err.getvalue())
        self.assertIn('adds "docs/c.png"', err.getvalue())

    def test_the_discovery_skips_files_that_hold_no_counts(self):
        for path in ("android/app/src/main/baseline-prof.txt", "spec/fixtures/screen-tiers/signals/baseline_window.json",
                     sleep_ratchet.BASELINE_REL, wire_types_ratchet.BASELINE_REL, everyday_copy_ratchet.BASELINE_REL,
                     "android/core/designsystem/src/main/kotlin/persona/core/designsystem/BaselineAlignment.kt"):
            self.assertFalse(changed_ratchets.is_baseline(path), path)
        for path in (TOKENS, SHOTS, PROMPTS, "android/module-guard-baseline.txt", "android/app/lint-baseline.xml",
                     "server/internal/archguard/testdata/domain_layers/baseline.txt", web_font_ratchet.BASELINE_REL,
                     "server/internal/i18n/hardcoded-baseline.json", "scripts/ci/apple_stack_frames_baseline.json"):
            self.assertTrue(changed_ratchets.is_baseline(path), path)

    def test_domain_rules_count_their_allowances(self):
        self.assertEqual(changed_ratchets.domain_counts("# c\ninternal/x core-y 2\ninternal/x core-y T #9\n"),
                         {"internal/x core-y": 3, "internal/x core-y T": 1})
        with self.assertRaises(ValueError):
            changed_ratchets.domain_counts("internal/x core-y\n")

    def test_renamed_keys_follow_the_move_relative_to_any_directory(self):
        moved = {"apple/Persona/Perf/A.swift": "apple/Persona/App/A.swift",
                 "android/feature/x/src/B.kt": "android/app/src/B.kt"}
        self.assertEqual(changed_ratchets.renamed_key("Persona/Perf/A.swift", moved), "Persona/App/A.swift")
        self.assertEqual(changed_ratchets.renamed_key("apple/Persona/Perf/A.swift", moved), "apple/Persona/App/A.swift")
        self.assertEqual(changed_ratchets.renamed_key("android/feature/x/src/B.kt::Screen", moved),
                         "android/app/src/B.kt::Screen")
        self.assertIsNone(changed_ratchets.renamed_key("Persona/Perf/AB.swift", moved))


class MainTests(RepositoryCase):
    def run_main(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = changed_ratchets.main(["--root", str(self.repo), "--base", "main", *args])
        return code, out.getvalue(), err.getvalue()

    def test_exit_codes(self):
        self.write(NEW_GO, "package demo\n")
        self.commit("no sleeps")
        code, out, _ = self.run_main("--head", "change")
        self.assertEqual(code, 0)
        self.assertIn("1 changed file(s)", out)
        self.write(NEW_GO, go(1))
        self.commit("a sleep")
        code, _, err = self.run_main("--head", "change")
        self.assertEqual(code, 1)
        self.assertIn(sleep_ratchet.over_message(NEW_GO, 1, 0), err)
        code, _, err = self.run_main("--head", "no-such-branch")
        self.assertEqual(code, 2)
        self.assertIn("rev-parse", err)

    def test_a_broken_baseline_is_an_error(self):
        self.write(sleep_ratchet.BASELINE_REL, "{")
        self.commit("broken")
        code, _, err = self.run_main("--head", "change")
        self.assertEqual(code, 2)
        self.assertIn("not valid JSON", err)


if __name__ == "__main__":
    unittest.main()
