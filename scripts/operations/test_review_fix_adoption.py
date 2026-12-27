"""Tests for the maintainer-local historical review fix adoption script.

Run directly:

    python3 -B scripts/operations/test_review_fix_adoption.py
"""
import contextlib
import copy
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(HERE.parent / "test"))

import fake_exe  # noqa: E402
import review_fix_adoption as adoption  # noqa: E402


SAMPLE = {
    "repository": "example/repository",
    "prs": [
        {
            "number": 1,
            "source": "pr_watch",
            "findings": [
                {"severity": "P0", "path": "server/resolved.go", "line": 2,
                 "reported_at": "2026-01-01T00:00:00Z", "resolved": True},
                {"severity": "P1", "path": "server/a.go", "line": 10,
                 "reported_at": "2026-01-01T00:00:00Z", "resolved": False},
                {"severity": "P2", "path": "server/b.go", "line": 4,
                 "reported_at": "2026-01-01T00:00:00Z"},
            ],
            "commits": [
                {"sha": "c1", "files": ["server/a.go"], "committed_at": "2026-01-02T00:00:00Z"},
            ],
        },
        {
            "number": 2,
            "source": "ma-review",
            "findings": [
                {"severity": "P0", "path": "server/x.go", "line": 1, "reported_commit": "base1"},
                {"severity": "P1", "path": "server/y.go", "line": 2, "reported_commit": "base1"},
                {"severity": "P2", "path": "server/z.go", "line": 3, "status": "fixed"},
            ],
            "commits": [
                {"sha": "base1", "files": ["server/x.go", "server/y.go"],
                 "committed_at": "2026-01-01T00:00:00Z"},
                {"sha": "next1", "files": ["server/x.go"], "committed_at": "2026-01-02T00:00:00Z"},
            ],
        },
    ],
}


class InputValidationTests(unittest.TestCase):
    def test_list_input_and_minimal_record(self):
        records = adoption.load_input([
            {"number": 7, "source": "pr_watch",
             "findings": [{"severity": "P2", "path": "server/a.go"}]},
        ])
        self.assertIsNone(records["repository"])
        self.assertEqual(len(records["prs"]), 1)
        report = adoption.evaluate(records)
        self.assertEqual(report["overall"]["by_severity"]["P2"]["total"], 1)
        self.assertEqual(report["overall"]["avg_p2_per_pr"], 1.0)
        null_files = adoption.load_input([{
            "number": 8, "source": "pr_watch",
            "findings": [{"severity": "P2", "path": "a.go"}],
            "commits": [{"sha": "c1", "files": None}],
        }])
        self.assertEqual(null_files["prs"][0]["commits"][0]["files"], [])

    def test_invalid_inputs_fail_closed(self):
        base = copy.deepcopy(SAMPLE)
        cases = [
            "not an object or list",
            {"prs": "not-a-list"},
            {"prs": [{"number": 0, "source": "pr_watch", "findings": []}]},
            {"prs": [{"number": True, "source": "pr_watch", "findings": []}]},
            {"prs": [{"number": 1, "source": "other", "findings": []}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": "x"}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": [{"severity": "P3", "path": "a"}]}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": [{"severity": "P1"}]}]},
            {"prs": [{"number": 1, "source": "pr_watch",
                      "findings": [{"severity": "P1", "path": "a", "line": 0}]}]},
            {"prs": [{"number": 1, "source": "pr_watch",
                      "findings": [{"severity": "P1", "path": "a", "resolved": "yes"}]}]},
            {"prs": [{"number": 1, "source": "pr_watch",
                      "findings": [{"severity": "P1", "path": "a", "status": "weird"}]}]},
            {"prs": [{"number": 1, "source": "pr_watch",
                      "findings": [{"severity": "P1", "path": "a", "reported_at": "yesterday"}]}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": [],
                      "commits": "x"}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": [],
                      "commits": [{"files": "x"}]}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": [],
                      "commits": [{"files": [{"other": "x"}]}]}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": []},
                     {"number": 1, "source": "pr_watch", "findings": []}]},
            {"prs": [], "pr_numbers": "not-a-list"},
            {"prs": [], "pr_numbers": [0]},
            {"prs": [], "pr_numbers": [True]},
            {"prs": [], "pr_numbers": [1, 1]},
            {"prs": [{"number": 1, "source": "pr_watch"}]},
            {"prs": [{"number": 1, "findings": []}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": [{"severity": "P1"}]}]},
            {"prs": [{"number": 1, "source": "pr_watch", "findings": [], "commits": [None]}]},
        ]
        for index, case in enumerate(cases):
            with self.subTest(case=index):
                with self.assertRaises(adoption.AdoptionError):
                    adoption.load_input(case)
        broken = copy.deepcopy(base)
        broken["prs"][0]["source"] = "unknown"
        with self.assertRaises(adoption.AdoptionError):
            adoption.load_input(broken)


class AdoptionMetricTests(unittest.TestCase):
    def test_metrics_by_source_and_severity(self):
        report = adoption.evaluate(adoption.load_input(SAMPLE))
        self.assertEqual(report["repository"], "example/repository")
        self.assertEqual(report["pr_count"], 2)

        pr_watch = report["by_source"]["pr_watch"]
        self.assertEqual(pr_watch["pr_count"], 1)
        self.assertEqual(pr_watch["avg_p2_per_pr"], 1.0)
        self.assertEqual(pr_watch["by_severity"]["P0"], {
            "total": 1, "resolved": 1, "resolved_rate": 1.0,
            "same_file_commit": 0, "same_file_commit_rate": 0.0,
            "adopted": 1, "adoption_rate": 1.0,
            "unresolved": 0, "unresolved_rate": 0.0,
        })
        self.assertEqual(pr_watch["by_severity"]["P1"]["same_file_commit"], 1)
        self.assertEqual(pr_watch["by_severity"]["P1"]["adoption_rate"], 1.0)
        self.assertEqual(pr_watch["by_severity"]["P2"]["unresolved_rate"], 1.0)
        self.assertEqual(pr_watch["total"]["total"], 3)
        self.assertEqual(pr_watch["total"]["adoption_rate"], round(2 / 3.0, 6))
        self.assertEqual(pr_watch["total"]["unresolved_rate"], round(1 / 3.0, 6))

        ma_review = report["by_source"]["ma-review"]
        self.assertEqual(ma_review["by_severity"]["P0"]["same_file_commit"], 1)
        self.assertEqual(ma_review["by_severity"]["P1"]["unresolved"], 1)
        self.assertEqual(ma_review["by_severity"]["P2"]["resolved"], 1)
        self.assertEqual(ma_review["total"]["adopted"], 2)

        overall = report["overall"]
        self.assertEqual(overall["by_severity"]["P0"]["total"], 2)
        self.assertEqual(overall["by_severity"]["P1"]["adopted"], 1)
        self.assertEqual(overall["by_severity"]["P2"]["adopted"], 1)
        self.assertEqual(overall["total"]["total"], 6)
        self.assertEqual(overall["total"]["resolved"], 2)
        self.assertEqual(overall["total"]["same_file_commit"], 2)
        self.assertEqual(overall["total"]["adopted"], 4)
        self.assertEqual(overall["total"]["unresolved"], 2)
        self.assertEqual(overall["total"]["adoption_rate"], round(4 / 6.0, 6))
        self.assertEqual(overall["total"]["unresolved_rate"], round(2 / 6.0, 6))
        self.assertEqual(overall["avg_p2_per_pr"], 1.0)

    def test_subsequent_commit_boundaries(self):
        records = adoption.load_input({"prs": [
            {"number": 10, "source": "pr_watch",
             "findings": [
                 {"severity": "P1", "path": "p.go", "reported_commit": "base"},
                 {"severity": "P1", "path": "p.go", "reported_commit": "unknown"},
                 {"severity": "P1", "path": "p.go", "reported_at": "2026-01-01T00:00:00Z"},
                 {"severity": "P1", "path": "p.go", "reported_at": "2026-01-01T00:00:01Z"},
                 {"severity": "P1", "path": "p.go"},
             ],
             "commits": [
                 {"sha": "base", "files": ["p.go"], "committed_at": "2026-01-01T00:00:00Z"},
                 {"sha": "same-time", "files": ["p.go"], "committed_at": "2026-01-01T00:00:00Z"},
                 {"sha": "later", "files": [{"filename": "p.go"}],
                  "committed_at": "2026-01-01T00:00:02Z"},
                 {"sha": "other", "files": ["other.go"], "committed_at": "2026-01-02T00:00:00Z"},
             ]},
        ]})
        report = adoption.evaluate(records)
        # 1: later commit touches p.go; 2: unknown reported_commit fails closed;
        # 3: strictly-after time matches same-time/later; 4: same-time not strictly after,
        # later at 00:00:02 is after 00:00:01; 5: no metadata accepts any same-file commit.
        self.assertEqual(report["overall"]["by_severity"]["P1"]["total"], 5)
        self.assertEqual(report["overall"]["by_severity"]["P1"]["same_file_commit"], 4)
        self.assertEqual(report["overall"]["by_severity"]["P1"]["unresolved"], 1)

    def test_explicit_false_does_not_hide_a_later_same_file_commit(self):
        report = adoption.evaluate(adoption.load_input({"prs": [
            {"number": 1, "source": "ma-review",
             "findings": [{"severity": "P1", "path": "a.go", "resolved": False,
                           "reported_at": "2026-01-01T00:00:00Z"}],
             "commits": [{"sha": "fix", "files": ["a.go"],
                          "committed_at": "2026-01-02T00:00:00Z"}]},
        ]}))
        stats = report["overall"]["by_severity"]["P1"]
        self.assertEqual(stats["resolved"], 0)
        self.assertEqual(stats["same_file_commit"], 1)
        self.assertEqual(stats["adopted"], 1)

    def test_empty_input_and_duplicate_pr_across_sources(self):
        empty = adoption.evaluate(adoption.load_input({"prs": []}))
        self.assertEqual(empty["pr_count"], 0)
        self.assertEqual(empty["finding_bearing_pr_count"], 0)
        self.assertEqual(empty["overall"]["pr_count"], 0)
        self.assertEqual(empty["overall"]["finding_bearing_pr_count"], 0)
        self.assertEqual(empty["overall"]["total"]["total"], 0)
        self.assertEqual(empty["overall"]["avg_p2_per_pr"], 0.0)
        self.assertEqual(empty["overall"]["by_severity"]["P0"]["unresolved_rate"], 0.0)

        both = adoption.evaluate(adoption.load_input({"prs": [
            {"number": 5, "source": "pr_watch",
             "findings": [{"severity": "P2", "path": "a.go"}]},
            {"number": 5, "source": "ma-review",
             "findings": [{"severity": "P1", "path": "a.go", "resolved": True}]},
        ]}))
        self.assertEqual(both["pr_count"], 1)
        self.assertEqual(both["finding_bearing_pr_count"], 1)
        self.assertEqual(both["by_source"]["pr_watch"]["pr_count"], 1)
        self.assertEqual(both["by_source"]["ma-review"]["pr_count"], 1)
        self.assertEqual(both["overall"]["avg_p2_per_pr"], 1.0)

    def test_clean_pr_numbers_stay_in_overall_denominator(self):
        report = adoption.evaluate(adoption.load_input({
            "pr_numbers": [1, 2, 3],
            "prs": [
                {"number": 1, "source": "pr_watch",
                 "findings": [{"severity": "P2", "path": "a.go"}]},
                {"number": 2, "source": "pr_watch", "findings": []},
            ],
        }))
        self.assertEqual(report["pr_count"], 3)
        self.assertEqual(report["finding_bearing_pr_count"], 1)
        self.assertEqual(report["overall"]["pr_count"], 3)
        self.assertEqual(report["overall"]["finding_bearing_pr_count"], 1)
        self.assertEqual(report["overall"]["avg_p2_per_pr"], round(1 / 3.0, 6))
        self.assertEqual(report["by_source"]["pr_watch"]["pr_count"], 2)
        self.assertEqual(report["by_source"]["pr_watch"]["finding_bearing_pr_count"], 1)
        self.assertEqual(report["by_source"]["pr_watch"]["avg_p2_per_pr"], 0.5)


class TextParserTests(unittest.TestCase):
    def test_pr_watch_inline_and_grouped_comments(self):
        parsed = adoption.parse_finding_text(
            "**P1** — missing guard\n\n**Suggestion:** add a guard",
            path_hint="server/a.go", line_hint=12, created_at="2026-01-01T00:00:00Z")
        self.assertEqual(len(parsed), 1)
        source, finding = parsed[0]
        self.assertEqual(source, "pr_watch")
        self.assertEqual(finding["severity"], "P1")
        self.assertEqual(finding["path"], "server/a.go")
        self.assertEqual(finding["line"], 12)
        self.assertEqual(finding["summary"], "missing guard")
        self.assertEqual(finding["suggestion"], "add a guard")
        self.assertEqual(finding["reported_at"], "2026-01-01T00:00:00Z")

        grouped = adoption.parse_finding_text(
            "1. **P1 `server/b.go:7`** — grouped bug\n   **Suggestion:** fix it",
            context="Automated semantic review at abc found 1 issue(s).")
        self.assertEqual(len(grouped), 1)
        source, finding = grouped[0]
        self.assertEqual(source, "pr_watch")
        self.assertEqual(finding["path"], "server/b.go")
        self.assertEqual(finding["line"], 7)
        self.assertEqual(finding["suggestion"], "fix it")

    def test_pr_watch_suggestions_do_not_bleed_across_findings(self):
        grouped_body = (
            "1. **P1 `server/a.go:10`** — first issue without suggestion\n\n"
            "2. **P2 `server/b.go:20`** — second issue\n"
            "   **Suggestion:** fix b.go\n"
        )
        grouped = adoption.parse_finding_text(
            grouped_body,
            context="Automated semantic review at abc found 2 issue(s).")
        self.assertEqual(len(grouped), 2)
        self.assertEqual(grouped[0][1]["summary"], "first issue without suggestion")
        self.assertEqual(grouped[0][1]["suggestion"], "")
        self.assertEqual(grouped[1][1]["summary"], "second issue")
        self.assertEqual(grouped[1][1]["suggestion"], "fix b.go")

        inline_body = (
            "**P1** — first inline issue\n\n"
            "**P2** — second inline issue\n\n"
            "**Suggestion:** rename helper\n"
        )
        inline = adoption.parse_finding_text(
            inline_body,
            context="Automated semantic review at abc",
            path_hint="server/a.go",
            line_hint=12)
        self.assertEqual(len(inline), 2)
        self.assertEqual(inline[0][1]["summary"], "first inline issue")
        self.assertEqual(inline[0][1]["suggestion"], "")
        self.assertEqual(inline[1][1]["summary"], "second inline issue")
        self.assertEqual(inline[1][1]["suggestion"], "rename helper")

        mixed_body = (
            "**P1** — inline header without suggestion\n\n"
            "1. **P2 `server/c.go:30`** — grouped follow-up\n"
            "   **Suggestion:** guard nil\n"
        )
        mixed = adoption.parse_finding_text(
            mixed_body,
            context="Automated semantic review at abc",
            path_hint="server/a.go",
            line_hint=12)
        self.assertEqual(len(mixed), 2)
        self.assertEqual(mixed[0][1]["suggestion"], "")
        self.assertEqual(mixed[1][1]["suggestion"], "guard nil")

    def test_single_review_body_with_multiple_findings_uses_own_segments(self):
        body = (
            "[P1] First issue\n\nLocation: `server/a.go:10`\n\n"
            "[P2] Second issue\n\nLocation: `server/b.go:20`\n"
        )
        parsed = adoption.parse_finding_text(body)
        self.assertEqual(len(parsed), 2)
        self.assertEqual([(item[0], item[1]["severity"], item[1]["path"], item[1]["line"])
                          for item in parsed],
                         [("ma-review", "P1", "server/a.go", 10),
                          ("ma-review", "P2", "server/b.go", 20)])
        missing_first = "[P1] No location here\n\n[P2] Second issue\n\n`server/b.go:20`\n"
        parsed = adoption.parse_finding_text(missing_first)
        self.assertEqual(len(parsed), 1)
        self.assertEqual((parsed[0][1]["severity"], parsed[0][1]["path"], parsed[0][1]["line"]),
                         ("P2", "server/b.go", 20))

    def test_thread_resolution_metadata_is_preserved(self):
        for value in (True, False):
            parsed = adoption.parse_finding_text(
                "**P1** — missing guard\n\n**Suggestion:** add a guard",
                path_hint="server/a.go", line_hint=12, thread_resolved=value)
            self.assertEqual(len(parsed), 1)
            self.assertIs(parsed[0][1]["thread_resolved"], value)
        parsed = adoption.parse_finding_text(
            "**P1** — missing guard\n\n**Suggestion:** add a guard",
            path_hint="server/a.go", line_hint=12)
        self.assertNotIn("thread_resolved", parsed[0][1])
        self.assertEqual(adoption.detect_source(
            "Automated independent semantic review at abc found no blocking defects."), "pr_watch")

    def test_invalid_gh_json_is_rejected(self):
        with self.assertRaises(adoption.AdoptionError):
            adoption._parse_json_values("not json")

    def test_ma_review_comments_and_unknown_bodies(self):
        parsed = adoption.parse_finding_text(
            "[P1] Missing boundary test\n\nExplain the gap.",
            path_hint="scripts/test/x.py", line_hint=3)
        self.assertEqual(len(parsed), 1)
        self.assertEqual(parsed[0][0], "ma-review")
        self.assertEqual(parsed[0][1]["path"], "scripts/test/x.py")
        self.assertEqual(parsed[0][1]["line"], 3)
        self.assertEqual(parsed[0][1]["summary"], "Missing boundary test")

        located = adoption.parse_finding_text("[P2] Minor copy `server/c.go:9`")
        self.assertEqual(len(located), 1)
        self.assertEqual(located[0][1]["path"], "server/c.go")
        self.assertEqual(located[0][1]["line"], 9)

        self.assertEqual(adoption.parse_finding_text("just a normal comment"), [])
        self.assertIsNone(adoption.detect_source("plain"))
        self.assertEqual(adoption.detect_source("[P0] title"), "ma-review")
        self.assertEqual(adoption.detect_source("**P0** — x\n\n**Suggestion:** y"), "pr_watch")


FAKE_GH = r"""
import json, os, sys
from pathlib import Path
args = sys.argv[1:]
with open(os.environ["FAKE_GH_LOG"], "a") as handle:
    handle.write(json.dumps(args) + "\n")
if os.environ.get("FAKE_GH_FAIL") == "1":
    print("boom", file=sys.stderr)
    sys.exit(1)
if not args or args[0] != "api":
    print("unexpected gh args", file=sys.stderr)
    sys.exit(2)
rest = args[1:]
if rest and rest[0] == "--paginate":
    rest = rest[1:]
responses = json.loads(Path(os.environ["FAKE_GH_RESPONSES"]).read_text())
if rest and rest[0] == "graphql":
    variables = {}
    index = 1
    while index < len(rest):
        if rest[index] in ("-f", "-F") and index + 1 < len(rest):
            key, _, value = rest[index + 1].partition("=")
            variables[key] = value
            index += 2
        else:
            index += 1
    graphql = responses.get("graphql", {})
    key = str(variables.get("number"))
    if variables.get("after"):
        key = key + ":" + variables["after"]
    if key not in graphql:
        print("unknown graphql: " + key, file=sys.stderr)
        sys.exit(3)
    print(json.dumps(graphql[key]))
    sys.exit(0)
endpoint = rest[0]
if endpoint not in responses:
    print("unknown endpoint: " + endpoint, file=sys.stderr)
    sys.exit(3)
print(json.dumps(responses[endpoint]))
"""


def thread(resolved, path, line, body, review_body=""):
    return {
        "isResolved": resolved,
        "path": path,
        "line": line,
        "comments": {"nodes": [{
            "body": body,
            "path": path,
            "line": line,
            "createdAt": "2026-01-01T00:00:00Z",
            "pullRequestReview": {"body": review_body},
        }]},
    }


def threads_payload(nodes, has_next=False, cursor=None):
    return {"data": {"repository": {"pullRequest": {"reviewThreads": {
        "nodes": nodes,
        "pageInfo": {"hasNextPage": has_next, "endCursor": cursor},
    }}}}}


class RepositoryCollectionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="review-adoption-gh-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        fake_exe.write(self.bin / "gh", fake_exe.PYTHON + FAKE_GH)
        self.log = self.root / "gh.log"
        self.responses = self.root / "responses.json"
        base = "repos/example/repo/"
        self.data = {
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=2&page=1": [
                {"number": 1, "merged_at": "2026-01-03T00:00:00Z"},
                {"number": 2, "merged_at": "2026-01-04T00:00:00Z"},
            ],
            base + "pulls/1/reviews?per_page=100": [],
            base + "issues/1/comments?per_page=100": [],
            base + "pulls/1/commits?per_page=100": [],
            base + "pulls/2/reviews?per_page=100": [],
            base + "issues/2/comments?per_page=100": [],
            base + "pulls/2/commits?per_page=100": [],
            "graphql": {
                "1": threads_payload([thread(
                    True, "server/a.go", 10,
                    "**P1** — race condition\n\n**Suggestion:** add a lock",
                    "Automated semantic review at abc found 1 issue(s).")]),
                "2": threads_payload([thread(
                    False, "server/b.go", 3,
                    "[P1] Missing regression test\n\nExplain the gap.", "")]),
            },
        }
        self.write_responses()

    def write_responses(self, data=None):
        self.responses.write_text(json.dumps(self.data if data is None else data),
                                  encoding="utf-8")

    def env(self, fail=False):
        values = {
            "PATH": str(self.bin) + os.pathsep + os.environ.get("PATH", ""),
            "FAKE_GH_LOG": str(self.log),
            "FAKE_GH_RESPONSES": str(self.responses),
        }
        if fail:
            values["FAKE_GH_FAIL"] = "1"
        return values

    def run_main(self, argv):
        stdout, stderr = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = adoption.main(argv)
        return code, stdout.getvalue(), stderr.getvalue()

    def test_collects_merged_prs_thread_resolution_and_findings(self):
        with mock.patch.dict(os.environ, self.env()):
            records = adoption.collect_repository("example/repo", 2)
            report = adoption.evaluate(adoption.load_input(records, "gh api"))
        self.assertEqual(records["repository"], "example/repo")
        self.assertEqual(records["pr_numbers"], [1, 2])
        sources = {(item["number"], item["source"]) for item in records["prs"]}
        self.assertEqual(sources, {(1, "pr_watch"), (2, "ma-review")})
        pr_watch_record = next(item for item in records["prs"] if item["number"] == 1)
        self.assertEqual(pr_watch_record["findings"][0]["path"], "server/a.go")
        self.assertIs(pr_watch_record["findings"][0]["thread_resolved"], True)
        ma_review_record = next(item for item in records["prs"] if item["number"] == 2)
        self.assertIs(ma_review_record["findings"][0]["thread_resolved"], False)
        self.assertEqual(report["by_source"]["pr_watch"]["by_severity"]["P1"]["resolved"], 1)
        self.assertEqual(report["by_source"]["pr_watch"]["by_severity"]["P1"]["adoption_rate"], 1.0)
        self.assertEqual(report["by_source"]["ma-review"]["by_severity"]["P1"]["resolved"], 0)
        self.assertEqual(report["by_source"]["ma-review"]["by_severity"]["P1"]["unresolved"], 1)
        self.assertEqual(report["pr_count"], 2)
        self.assertEqual(report["finding_bearing_pr_count"], 2)
        calls = [json.loads(line) for line in self.log.read_text().splitlines()]
        self.assertTrue(any(call[:2] == ["api", "--paginate"] for call in calls))
        self.assertTrue(any(call[:2] == ["api", "graphql"] for call in calls))
        self.assertFalse(any("pulls/1/comments" in call[-1] for call in calls))

    def test_clean_pr_denominator_multi_source_dedupe_and_files_null(self):
        base = "repos/example/repo/"
        data = {
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=3&page=1": [
                {"number": 1, "merged_at": "2026-01-03T00:00:00Z"},
                {"number": 2, "merged_at": "2026-01-04T00:00:00Z"},
                {"number": 3, "merged_at": "2026-01-05T00:00:00Z"},
            ],
            base + "pulls/1/reviews?per_page=100": [],
            base + "issues/1/comments?per_page=100": [],
            base + "pulls/1/commits?per_page=100": [
                {"sha": "c1", "commit": {"committer": {"date": "2026-01-02T00:00:00Z"}}},
                {"sha": "c2", "commit": {"committer": {"date": "2026-01-03T00:00:00Z"}}},
            ],
            base + "commits/c1": {"files": [{"filename": "server/y.go"}]},
            base + "commits/c2": {"files": None},
            base + "pulls/2/reviews?per_page=100": [{
                "body": "Automated independent semantic review at abc found no blocking defects.",
                "created_at": "2026-01-01T00:00:00Z",
            }],
            base + "issues/2/comments?per_page=100": [],
            base + "pulls/2/commits?per_page=100": [],
            base + "pulls/3/reviews?per_page=100": [],
            base + "issues/3/comments?per_page=100": [],
            base + "pulls/3/commits?per_page=100": [],
            "graphql": {
                "1": threads_payload([
                    thread(False, "server/y.go", 5,
                           "**P2** — minor naming note\n\n**Suggestion:** rename the helper"),
                    thread(True, "server/x.go", 4,
                           "[P1] Missing boundary test\n\nLocation: `server/x.go:4`"),
                ]),
                "2": threads_payload([]),
                "3": threads_payload([]),
            },
        }
        self.write_responses(data)
        with mock.patch.dict(os.environ, self.env()):
            records = adoption.collect_repository("example/repo", 3)
            report = adoption.evaluate(adoption.load_input(records, "gh api"))
        self.assertEqual(records["pr_numbers"], [1, 2, 3])
        sources = {(item["number"], item["source"]) for item in records["prs"]}
        self.assertEqual(sources, {(1, "pr_watch"), (1, "ma-review"), (2, "pr_watch")})
        self.assertEqual(report["pr_count"], 3)
        self.assertEqual(report["finding_bearing_pr_count"], 1)
        self.assertEqual(report["overall"]["avg_p2_per_pr"], round(1 / 3.0, 6))
        self.assertEqual(report["by_source"]["pr_watch"]["pr_count"], 2)
        self.assertEqual(report["by_source"]["pr_watch"]["finding_bearing_pr_count"], 1)
        self.assertEqual(report["by_source"]["pr_watch"]["avg_p2_per_pr"], 0.5)
        self.assertEqual(report["by_source"]["pr_watch"]["by_severity"]["P2"]["adopted"], 1)
        self.assertEqual(report["by_source"]["ma-review"]["pr_count"], 1)
        self.assertEqual(report["by_source"]["ma-review"]["by_severity"]["P1"]["resolved"], 1)
        pr1 = next(item for item in records["prs"] if item["number"] == 1 and item["source"] == "pr_watch")
        self.assertEqual(pr1["commits"][1]["files"], [])

    def test_pagination_collects_until_limit_merged_or_exhausted(self):
        base = "repos/example/repo/"
        data = {
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=2&page=1": [
                {"number": 1, "merged_at": None},
                {"number": 2, "merged_at": None},
            ],
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=2&page=2": [
                {"number": 10, "merged_at": "2026-01-03T00:00:00Z"},
                {"number": 11, "merged_at": None},
            ],
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=2&page=3": [
                {"number": 12, "merged_at": "2026-01-04T00:00:00Z"},
            ],
            "graphql": {"10": threads_payload([]), "12": threads_payload([])},
        }
        for number in (10, 12):
            data[base + "pulls/%d/reviews?per_page=100" % number] = []
            data[base + "issues/%d/comments?per_page=100" % number] = []
            data[base + "pulls/%d/commits?per_page=100" % number] = []
        self.write_responses(data)
        with mock.patch.dict(os.environ, self.env()):
            records = adoption.collect_repository("example/repo", 2)
        self.assertEqual(records["pr_numbers"], [10, 12])
        calls = [json.loads(line) for line in self.log.read_text().splitlines()]
        endpoints = [call[-1] for call in calls]
        self.assertTrue(any("page=1" in endpoint for endpoint in endpoints))
        self.assertTrue(any("page=2" in endpoint for endpoint in endpoints))
        self.assertTrue(any("page=3" in endpoint for endpoint in endpoints))
        report = adoption.evaluate(adoption.load_input(records, "gh api"))
        self.assertEqual(report["pr_count"], 2)
        self.assertEqual(report["finding_bearing_pr_count"], 0)

        self.log.write_text("", encoding="utf-8")
        exhausted = {
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=2&page=1": [
                {"number": 20, "merged_at": None},
            ],
        }
        self.write_responses(exhausted)
        with mock.patch.dict(os.environ, self.env()):
            records = adoption.collect_repository("example/repo", 2)
        self.assertEqual(records["pr_numbers"], [])
        endpoints = [json.loads(line)[-1] for line in self.log.read_text().splitlines()]
        self.assertEqual(len(endpoints), 1)
        self.assertIn("page=1", endpoints[0])

    def test_pagination_deduplicates_shifted_merged_prs(self):
        base = "repos/example/repo/"
        data = {
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=2&page=1": [
                {"number": 10, "merged_at": "2026-01-03T00:00:00Z"},
                {"number": 11, "merged_at": None},
            ],
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=2&page=2": [
                {"number": 10, "merged_at": "2026-01-03T00:00:00Z"},
                {"number": 12, "merged_at": "2026-01-04T00:00:00Z"},
            ],
            "graphql": {"10": threads_payload([]), "12": threads_payload([])},
        }
        for number in (10, 12):
            data[base + "pulls/%d/reviews?per_page=100" % number] = []
            data[base + "issues/%d/comments?per_page=100" % number] = []
            data[base + "pulls/%d/commits?per_page=100" % number] = []
        self.write_responses(data)
        with mock.patch.dict(os.environ, self.env()):
            records = adoption.collect_repository("example/repo", 2)
            report = adoption.evaluate(adoption.load_input(records, "gh api"))
        self.assertEqual(records["pr_numbers"], [10, 12])
        self.assertEqual(report["pr_count"], 2)
        calls = [json.loads(line) for line in self.log.read_text().splitlines()]
        pr10_review_calls = [call for call in calls if call[-1] == base + "pulls/10/reviews?per_page=100"]
        self.assertEqual(len(pr10_review_calls), 1)

    def test_duplicate_findings_promote_resolved_thread_and_suggestion(self):
        base = "repos/example/repo/"
        data = {
            base + "pulls?state=closed&sort=updated&direction=desc&per_page=1&page=1": [
                {"number": 5, "merged_at": "2026-01-05T00:00:00Z"},
            ],
            base + "pulls/5/reviews?per_page=100": [],
            base + "issues/5/comments?per_page=100": [],
            base + "pulls/5/commits?per_page=100": [],
            "graphql": {
                "5": threads_payload([
                    thread(False, "server/a.go", 12,
                           "**P1** — missing guard",
                           review_body="Automated semantic review at abc"),
                    thread(True, "server/a.go", 12,
                           "**P1** — missing guard\n\n**Suggestion:** add guard",
                           review_body="Automated semantic review at abc"),
                    thread(True, "server/b.go", 8,
                           "**P2** — stale comment\n\n**Suggestion:** update comment",
                           review_body="Automated semantic review at abc"),
                    thread(False, "server/b.go", 8,
                           "**P2** — stale comment",
                           review_body="Automated semantic review at abc"),
                    thread(None, "server/c.go", 4,
                           "**P2** — missing resolution bool",
                           review_body="Automated semantic review at abc"),
                    thread(False, "server/c.go", 4,
                           "**P2** — missing resolution bool",
                           review_body="Automated semantic review at abc"),
                ]),
            },
        }
        self.write_responses(data)
        with mock.patch.dict(os.environ, self.env()):
            records = adoption.collect_repository("example/repo", 1)
            report = adoption.evaluate(adoption.load_input(records, "gh api"))
        pr5 = next(item for item in records["prs"] if item["number"] == 5 and item["source"] == "pr_watch")
        self.assertEqual(len(pr5["findings"]), 3)
        self.assertIs(pr5["findings"][0]["thread_resolved"], True)
        self.assertEqual(pr5["findings"][0]["suggestion"], "add guard")
        self.assertIs(pr5["findings"][1]["thread_resolved"], True)
        self.assertIs(pr5["findings"][2]["thread_resolved"], False)
        self.assertEqual(report["by_source"]["pr_watch"]["total"]["resolved"], 2)
        self.assertEqual(report["by_source"]["pr_watch"]["total"]["adopted"], 2)
        self.assertEqual(report["by_source"]["pr_watch"]["total"]["unresolved"], 1)

    def test_cli_repo_mode_json_and_failures(self):
        with mock.patch.dict(os.environ, self.env()):
            code, output, stderr = self.run_main([
                "--repo", "example/repo", "--limit", "2", "--json"])
        self.assertEqual(code, 0, output + stderr)
        report = json.loads(output)
        self.assertEqual(report["pr_count"], 2)
        self.assertEqual(report["by_source"]["pr_watch"]["by_severity"]["P1"]["adoption_rate"], 1.0)

        with mock.patch.dict(os.environ, self.env(fail=True)):
            code, _, stderr = self.run_main(["--repo", "example/repo", "--limit", "2"])
        self.assertEqual(code, 2)
        self.assertIn("failed (1): boom", stderr)

    def test_invalid_repo_and_limit_are_rejected(self):
        for repo in ("bad-repo", "./repo", "../repo", "owner/.", "owner/.."):
            with self.subTest(repo=repo):
                self.assertFalse(adoption.valid_repository(repo))
                with self.assertRaises(adoption.AdoptionError):
                    adoption.collect_repository(repo, 2)
        for repo, limit in (("example/repo", 0), ("example/repo", 101),
                            ("example/repo", True)):
            with self.subTest(repo=repo, limit=limit):
                with self.assertRaises(adoption.AdoptionError):
                    adoption.collect_repository(repo, limit)
        self.assertTrue(adoption.valid_repository("example/repo"))


class CliTests(unittest.TestCase):
    def run_main(self, argv, stdin=None):
        stdout, stderr = io.StringIO(), io.StringIO()
        patches = []
        if stdin is not None:
            patches.append(mock.patch.object(sys, "stdin", io.StringIO(stdin)))
        try:
            for patch in patches:
                patch.start()
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                code = adoption.main(argv)
        finally:
            for patch in reversed(patches):
                patch.stop()
        return code, stdout.getvalue(), stderr.getvalue()

    def test_input_file_text_and_json_outputs(self):
        with tempfile.TemporaryDirectory(prefix="review-adoption-input-") as directory:
            path = Path(directory) / "input.json"
            path.write_text(json.dumps(SAMPLE), encoding="utf-8")
            code, output, stderr = self.run_main(["--input", str(path)])
            self.assertEqual(code, 0, stderr)
            self.assertIn("repository=example/repository prs=2 finding_bearing_prs=2", output)
            self.assertIn("[overall] prs=2 finding_bearing_prs=2 avg_p2_per_pr=1.000000", output)
            self.assertIn("P0 total=2 resolved=1", output)
            self.assertIn("P2 total=2 resolved=1", output)
            code, output, _ = self.run_main(["--input", str(path), "--json"])
            self.assertEqual(code, 0)
            report = json.loads(output)
            self.assertEqual(report, adoption.evaluate(adoption.load_input(SAMPLE)))

    def test_stdin_input(self):
        code, output, _ = self.run_main(["--input", "-", "--json"], stdin=json.dumps(SAMPLE))
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(output)["pr_count"], 2)

    def test_invalid_input_and_cli_errors(self):
        with tempfile.TemporaryDirectory(prefix="review-adoption-bad-") as directory:
            bad = Path(directory) / "bad.json"
            bad.write_text("{not json", encoding="utf-8")
            code, _, stderr = self.run_main(["--input", str(bad)])
            self.assertEqual(code, 2)
            self.assertIn("not valid JSON", stderr)
            code, _, stderr = self.run_main(["--input", str(Path(directory) / "missing.json")])
            self.assertEqual(code, 2)
            self.assertIn("input file not found", stderr)
        with contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit) as caught:
                adoption.main(["--input", "x.json", "--repo", "example/repo"])
        self.assertEqual(caught.exception.code, 2)
        code, _, stderr = self.run_main(["--repo", "bad-repo", "--limit", "2"])
        self.assertEqual(code, 2)
        self.assertIn("owner/name", stderr)
        code, _, stderr = self.run_main(["--repo", "example/repo", "--limit", "0"])
        self.assertEqual(code, 2)
        self.assertIn("limit", stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)
