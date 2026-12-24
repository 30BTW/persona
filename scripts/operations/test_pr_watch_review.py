"""Tests for the trusted-base ancestor REVIEW.md loader and hardened review loop (#39657 step 3).

Covers:

* parity of the excluded-directory set with ``scripts/hooks/sync_review_ux.py``;
* one-shot ``git ls-tree -r -z`` index parsing: NUL records, exact REVIEW.md basename,
  mode/kind/OID validation and path-traversal/newline rejection;
* trusted-base isolation (guides read from base objects, never head/worktree);
* deterministic ancestor discovery and ordering (root -> shallow -> deep, POSIX tie-break);
* case-insensitive whole-segment exclusion and lookalike non-exclusion;
* strict size precheck, exact EOF byte count, UTF-8/NUL validation and safe degradation;
* per-chunk total byte budget with explicit truncation diagnostics;
* the five reused hardening results: dedupe_findings, Read/Grep/Glob tools, lock/generated
  skipping, per-PR P2 <= 2 cap and the cross-chunk shared deadline.

Run directly (the isolated unittest dotted-path form cannot import these helpers under -I):

    PYTHONDONTWRITEBYTECODE=1 python3 -B scripts/operations/test_pr_watch_review.py
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(ROOT / "scripts" / "hooks"))

import pr_watch_common  # noqa: E402
import pr_watch_review as r  # noqa: E402
import sync_review_ux as sync  # noqa: E402

BASE_OID = "b" * 40
OID = "c" * 40
SHA256_OID = "d" * 64


def envelope(findings, permission_denials=None):
    return json.dumps({"subtype": "success", "is_error": False,
                       "permission_denials": permission_denials or [],
                       "structured_output": {"findings": findings}})


class ExclusionParityTests(unittest.TestCase):
    def test_loader_set_is_the_hooks_single_source_set(self):
        self.assertIs(r.EXCLUDED_DIR_PARTS, sync.EXCLUDED_DIR_PARTS)
        self.assertEqual(r.EXCLUDED_DIR_PARTS, sync.EXCLUDED_DIR_PARTS)
        self.assertEqual(r.EXCLUDED_DIR_PARTS,
                         sync.OFFICIAL_EXCLUDED_DIR_PARTS | sync.EXTRA_EXCLUDED_DIR_PARTS)

    def test_independent_official_transcription_matches_hook(self):
        official = frozenset({
            "test", "tests", "__tests__", "testdata", "fixtures", "__fixtures__",
            "golden", "corpus", "snapshots", "__snapshots__",
            "example", "examples", "sample", "samples", "demo", "demos",
            "generated",
            "vendor", "third_party", "third-party", "thirdparty", "node_modules",
            "bower_components", "external", "extern", "deps", "godeps", "pods",
            "carthage", "site-packages", "contrib",
        })
        self.assertEqual(official, sync.OFFICIAL_EXCLUDED_DIR_PARTS)
        # The loader inherits every official name too.
        self.assertTrue(official.issubset(r.EXCLUDED_DIR_PARTS))

    def test_case_insensitive_whole_segment_matching(self):
        for path in ("web/__tests__/REVIEW.md", "web/TESTS/REVIEW.md",
                     "Vendor/REVIEW.md", "a/Node_Modules/b/REVIEW.md",
                     "server/FIXTURES/REVIEW.md", "dist/REVIEW.md",
                     "build/REVIEW.md", ".git/REVIEW.md"):
            self.assertTrue(r.is_excluded_guide_path(path), path)

    def test_lookalike_segments_are_not_excluded(self):
        for path in ("web/REVIEW.md", "apple/REVIEW.md", "server/REVIEW.md", "REVIEW.md",
                     "integration-tests/REVIEW.md", "tests-backup/REVIEW.md",
                     "testability/REVIEW.md", "myexamples/REVIEW.md",
                     "vendorized/REVIEW.md", "node_modules_extra/REVIEW.md",
                     "podcast/REVIEW.md", "contrib-docs/REVIEW.md",
                     "server/internal/linktray/REVIEW.md"):
            self.assertFalse(r.is_excluded_guide_path(path), path)


class IndexParserTests(unittest.TestCase):
    def _record(self, mode, kind, oid, path):
        if isinstance(path, str):
            path = path.encode("utf-8")
        return ("%s %s %s\t" % (mode, kind, oid)).encode("utf-8") + path + b"\0"

    def test_parses_root_and_nested_review_blobs(self):
        raw = b"".join([
            self._record("100644", "blob", OID, "REVIEW.md"),
            self._record("100755", "blob", SHA256_OID, "web/REVIEW.md"),
            self._record("100644", "blob", OID, "web/src/notes.md"),
        ])
        entries, diags = r.parse_review_index(raw)
        self.assertEqual(set(entries), {"REVIEW.md", "web/REVIEW.md"})
        self.assertEqual(entries["REVIEW.md"].depth, 0)
        self.assertEqual(entries["web/REVIEW.md"].depth, 1)
        self.assertEqual(entries["web/REVIEW.md"].mode, "100755")
        self.assertEqual(entries["web/REVIEW.md"].oid, SHA256_OID)
        self.assertEqual(diags, [])

    def test_accepts_40_and_64_hex_oids(self):
        for oid in (OID, SHA256_OID, OID.upper()):
            entries, _ = r.parse_review_index(self._record("100644", "blob", oid, "REVIEW.md"))
            self.assertIn("REVIEW.md", entries)

    def test_rejects_symlink_gitlink_and_tree_entries(self):
        for mode, kind in (("120000", "blob"), ("160000", "commit"), ("040000", "tree")):
            entries, diags = r.parse_review_index(self._record(mode, kind, OID, "REVIEW.md"))
            self.assertNotIn("REVIEW.md", entries)
            self.assertTrue(any(d["reason"] == "unsupported_entry_type" for d in diags),
                            (mode, kind, diags))

    def test_rejects_bad_oid_lengths_and_chars(self):
        for bad in ("c" * 41, "c" * 63, "g" * 40, "", "c" * 40 + "x"):
            entries, diags = r.parse_review_index(self._record("100644", "blob", bad, "REVIEW.md"))
            self.assertNotIn("REVIEW.md", entries)
            self.assertTrue(any(d["reason"] == "bad_oid" for d in diags), bad)

    def test_rejects_path_traversal_absolute_and_injection(self):
        bad_paths = ("../REVIEW.md", "a/../../REVIEW.md", "/REVIEW.md", "a//REVIEW.md",
                     "a/./REVIEW.md", "a/../REVIEW.md", "REVIEW.md\n", "a/REVIEW.md\r\n",
                     "a\\REVIEW.md")
        for path in bad_paths:
            raw = ("100644 blob %s\t" % OID).encode() + path.encode("utf-8") + b"\0"
            entries, diags = r.parse_review_index(raw)
            self.assertNotIn("REVIEW.md", entries, path)
            self.assertTrue(diags, path)

    def test_nul_in_path_is_rejected_at_path_validation(self):
        relpath, reason = r._parse_review_path(b"a/REV\x00IEW.md")
        self.assertIsNone(relpath)
        self.assertEqual(reason, "unsafe_path")

    def test_newline_in_path_cannot_break_record_parsing(self):
        # A path containing a newline is still one NUL record; it must be rejected
        # as an unsafe path rather than interpreted as a second ls-tree line.
        raw = self._record("100644", "blob", OID, "evil\n100644 blob %s\tREVIEW.md" % OID)
        entries, diags = r.parse_review_index(raw)
        self.assertEqual(entries, {})
        self.assertTrue(any(d["reason"] in ("control_char_path", "unsafe_path") for d in diags))

    def test_non_review_records_are_ignored_without_diagnostics(self):
        raw = b"".join([
            self._record("100644", "blob", OID, "web/src/a.ts"),
            self._record("100644", "blob", OID, "README.md"),
        ])
        entries, diags = r.parse_review_index(raw)
        self.assertEqual(entries, {})
        self.assertEqual(diags, [])

    def test_build_index_uses_exactly_one_ls_tree_and_passes_cwd(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append((list(argv), kwargs.get("cwd")))
            if argv[:4] == ["git", "ls-tree", "-r", "-z"]:
                return subprocess.CompletedProcess(argv, 0, self._record(
                    "100644", "blob", OID, "REVIEW.md"), b"")
            raise AssertionError("unexpected argv %r" % (argv,))

        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            index = r.build_review_index("/repo/wt", BASE_OID)
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][0][:5], ["git", "ls-tree", "-r", "-z", BASE_OID])
        self.assertEqual(calls[0][1], "/repo/wt")
        self.assertIn("REVIEW.md", index.entries)

    def test_invalid_base_or_worktree_runs_no_git(self):
        with mock.patch.object(r.subprocess, "run", side_effect=AssertionError("must not run")):
            for base in ("", "-x", "a b", "a\nb", None, 123):
                index = r.build_review_index("/wt", base)
                self.assertEqual(index.entries, {})
                self.assertTrue(index.diagnostics)
            index = r.build_review_index(None, BASE_OID)
            self.assertTrue(index.diagnostics)


class AncestorSelectionTests(unittest.TestCase):
    def _index(self, paths):
        entries = {}
        for path in paths:
            entries[path] = r.ReviewGuideEntry(path, "100644", OID, path.count("/"))
        return r.ReviewIndex(entries=entries)

    def test_ancestor_candidates_root_first(self):
        self.assertEqual(r.ancestor_guide_paths("web/src/views/X.tsx"),
                         ["REVIEW.md", "web/REVIEW.md", "web/src/REVIEW.md",
                          "web/src/views/REVIEW.md"])

    def test_named_real_chains(self):
        idx = self._index([
            "REVIEW.md", "server/REVIEW.md", "server/internal/linktray/REVIEW.md",
            "native/app-core/REVIEW.md", "apple/REVIEW.md", "web/REVIEW.md",
            "server/internal/assistant/uiplacements/REVIEW.md",
            "server/internal/assistant/navprefs/REVIEW.md",
        ])
        cases = {
            "web/src/X.ts": ["REVIEW.md", "web/REVIEW.md"],
            "server/internal/linktray/x.go": [
                "REVIEW.md", "server/REVIEW.md", "server/internal/linktray/REVIEW.md"],
            "native/app-core/crates/r/src/lib.rs": ["REVIEW.md", "native/app-core/REVIEW.md"],
            "apple/Persona/X.swift": ["REVIEW.md", "apple/REVIEW.md"],
            "server/internal/assistant/uiplacements/x.go": [
                "REVIEW.md", "server/REVIEW.md",
                "server/internal/assistant/uiplacements/REVIEW.md"],
            "server/internal/assistant/navprefs/x.go": [
                "REVIEW.md", "server/REVIEW.md",
                "server/internal/assistant/navprefs/REVIEW.md"],
        }
        for changed, expected in cases.items():
            got = [e.relpath for e in r.select_chunk_guides(idx.entries, [changed])]
            self.assertEqual(got, expected, changed)

    def test_deduplicates_across_files_and_orders_by_depth_then_lexicographic(self):
        idx = self._index(["REVIEW.md", "apple/REVIEW.md", "server/REVIEW.md",
                           "web/REVIEW.md", "server/internal/linktray/REVIEW.md"])
        # Two files in the same web area plus a server file; root + shared ancestors dedupe.
        selected = r.select_chunk_guides(
            idx.entries, ["web/a.ts", "web/b.ts", "server/internal/linktray/x.go"])
        self.assertEqual([e.relpath for e in selected],
                         ["REVIEW.md", "server/REVIEW.md", "web/REVIEW.md",
                          "server/internal/linktray/REVIEW.md"])
        # Depth-1 tie is POSIX lexicographic: server before web.
        depth1 = [e.relpath for e in selected if e.depth == 1]
        self.assertEqual(depth1, ["server/REVIEW.md", "web/REVIEW.md"])

    def test_excluded_ancestor_guide_is_skipped_but_parent_remains(self):
        idx = self._index(["REVIEW.md", "web/REVIEW.md", "web/__tests__/REVIEW.md"])
        diags = []
        selected = r.select_chunk_guides(idx.entries, ["web/__tests__/x.test.ts"], diags)
        self.assertEqual([e.relpath for e in selected], ["REVIEW.md", "web/REVIEW.md"])
        self.assertTrue(any(d["reason"] == "excluded_directory" for d in diags))

    def test_unsafe_changed_path_is_ignored_not_raised(self):
        idx = self._index(["REVIEW.md"])
        diags = []
        selected = r.select_chunk_guides(idx.entries, ["../escape.py", "ok.py"], diags)
        self.assertEqual([e.relpath for e in selected], ["REVIEW.md"])
        self.assertTrue(any(d["reason"] == "unsafe_changed_path" for d in diags))


class GitFixture:
    def __init__(self, testcase):
        self.tc = testcase
        self._tmp = tempfile.TemporaryDirectory(prefix="review-loader-test-")
        testcase.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                        GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.com",
                        GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.com")

    def git(self, *args):
        return subprocess.run(["git"] + list(args), cwd=self.root, env=self.env,
                             check=True, capture_output=True, text=True).stdout

    def write(self, relpath, content):
        target = self.root / relpath
        if content is None:
            target.unlink()
        else:
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content, encoding="utf-8")

    def commit(self, files):
        for relpath, content in files.items():
            self.write(relpath, content)
        self.git("add", "-A")
        self.git("commit", "-qm", "commit")
        return self.git("rev-parse", "HEAD").strip()

    def init(self):
        self.git("init", "-q", "-b", "main")


class TrustedBaseTests(unittest.TestCase):
    def test_guides_are_read_from_base_not_head_or_worktree(self):
        fx = GitFixture(self)
        fx.init()
        base = fx.commit({"REVIEW.md": "BASE-ROOT\n", "web/REVIEW.md": "BASE-WEB\n", "a.py": "one\n"})
        # Candidate head changes and even removes guides; the loader must keep base bytes.
        fx.commit({"REVIEW.md": "HEAD-ROOT\n", "web/REVIEW.md": None, "a.py": "two\n"})
        index = r.build_review_index(fx.root, base)
        bundle = r.build_guide_bundle(fx.root, base, ["web/a.ts"], index=index)
        text = r.format_guide_section(base, bundle.blocks)
        self.assertIn("BASE-ROOT", text)
        self.assertIn("BASE-WEB", text)
        self.assertNotIn("HEAD-ROOT", text)

    def test_never_reads_working_tree(self):
        fx = GitFixture(self)
        fx.init()
        base = fx.commit({"REVIEW.md": "BASE\n", "a.py": "one\n"})
        # Mutate the worktree file after the commit without committing.
        (fx.root / "REVIEW.md").write_text("WORKTREE-UNTRUSTED\n")
        index = r.build_review_index(fx.root, base)
        bundle = r.build_guide_bundle(fx.root, base, ["a.py"], index=index)
        self.assertIn("BASE", r.format_guide_section(base, bundle.blocks))
        self.assertNotIn("WORKTREE-UNTRUSTED", r.format_guide_section(base, bundle.blocks))

    def test_symlink_review_md_is_rejected_in_real_git(self):
        fx = GitFixture(self)
        fx.init()
        (fx.root / "real.md").write_text("real\n")
        (fx.root / "REVIEW.md").symlink_to("real.md")
        fx.git("add", "-A")
        fx.git("commit", "-qm", "base")
        base = fx.git("rev-parse", "HEAD").strip()
        index = r.build_review_index(fx.root, base)
        self.assertNotIn("REVIEW.md", index.entries)
        self.assertTrue(any(d["reason"] == "unsupported_entry_type" for d in index.diagnostics))
        bundle = r.build_guide_bundle(fx.root, base, ["a.py"], index=index)
        self.assertEqual(bundle.blocks, [])


class BlobSafetyTests(unittest.TestCase):
    def _entry(self, path="REVIEW.md", oid=OID):
        return r.ReviewGuideEntry(path, "100644", oid, path.count("/"))

    def test_root_over_limit_skipped_and_blob_not_read(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(list(argv))
            if argv[:3] == ["git", "cat-file", "-s"]:
                return subprocess.CompletedProcess(argv, 0, str(r.REVIEW_ROOT_LIMIT + 1).encode() + b"\n", b"")
            raise AssertionError("must not read blob: %r" % (argv,))

        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            text, diag = r.load_guide_entry("/wt", self._entry("REVIEW.md"))
        self.assertEqual(text, "")
        self.assertEqual(diag["reason"], "oversize")
        self.assertFalse(any(a[:3] == ["git", "cat-file", "blob"] for a in calls))

    def test_subdir_limit_is_12288(self):
        entry = self._entry("web/REVIEW.md")
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(list(argv))
            if argv[:3] == ["git", "cat-file", "-s"]:
                return subprocess.CompletedProcess(argv, 0, str(r.REVIEW_SUBDIR_LIMIT + 1).encode() + b"\n", b"")
            raise AssertionError("must not read blob")

        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            _, diag = r.load_guide_entry("/wt", entry)
        self.assertEqual(diag["reason"], "oversize")
        self.assertEqual(r.REVIEW_SUBDIR_LIMIT, 12288)
        self.assertEqual(r.REVIEW_ROOT_LIMIT, 8192)

    def test_exact_byte_mismatch_is_truncated_diagnostic(self):
        def fake_run(argv, **kwargs):
            if argv[:3] == ["git", "cat-file", "-s"]:
                return subprocess.CompletedProcess(argv, 0, b"5\n", b"")
            if argv[:3] == ["git", "cat-file", "blob"]:
                return subprocess.CompletedProcess(argv, 0, b"abcd", b"")  # 4 != 5
            raise AssertionError(argv)

        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            text, diag = r.load_guide_entry("/wt", self._entry())
        self.assertEqual(text, "")
        self.assertEqual(diag["reason"], "truncated")

    def test_invalid_utf8_is_rejected(self):
        payload = b"root \xff\xfe guide"

        def fake_run(argv, **kwargs):
            if argv[:3] == ["git", "cat-file", "-s"]:
                return subprocess.CompletedProcess(argv, 0, str(len(payload)).encode() + b"\n", b"")
            return subprocess.CompletedProcess(argv, 0, payload, b"")

        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            text, diag = r.load_guide_entry("/wt", self._entry())
        self.assertEqual(text, "")
        self.assertEqual(diag["reason"], "invalid_utf8")

    def test_nul_byte_is_rejected(self):
        payload = b"root\x00guide"

        def fake_run(argv, **kwargs):
            if argv[:3] == ["git", "cat-file", "-s"]:
                return subprocess.CompletedProcess(argv, 0, str(len(payload)).encode() + b"\n", b"")
            return subprocess.CompletedProcess(argv, 0, payload, b"")

        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            _, diag = r.load_guide_entry("/wt", self._entry())
        self.assertEqual(diag["reason"], "nul_byte")

    def test_cat_file_failure_degrades_safely(self):
        for size_out, rc, blob_out in ((b"5\n", 1, b""), (b"-1\n", 0, b""),
                                       (b"5x\n", 0, b""), (b"", 0, b"")):
            def fake_run(argv, **kwargs):
                if argv[:3] == ["git", "cat-file", "-s"]:
                    return subprocess.CompletedProcess(argv, 0, size_out, b"")
                if argv[:3] == ["git", "cat-file", "blob"]:
                    return subprocess.CompletedProcess(argv, rc, blob_out, b"")
                raise AssertionError(argv)

            with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
                text, diag = r.load_guide_entry("/wt", self._entry())
            self.assertEqual(text, "")
            self.assertIn(diag["reason"], ("bad_size_output", "size_unreadable", "truncated", "read_failed"))

    def test_successful_strict_load(self):
        payload = "hello guide\n".encode()

        def fake_run(argv, **kwargs):
            if argv[:3] == ["git", "cat-file", "-s"]:
                return subprocess.CompletedProcess(argv, 0, str(len(payload)).encode() + b"\n", b"")
            return subprocess.CompletedProcess(argv, 0, payload, b"")

        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            text, diag = r.load_guide_entry("/wt", self._entry())
        self.assertIsNone(diag)
        self.assertEqual(text, "hello guide")

    def test_cache_avoids_second_blob_read(self):
        payload = b"cached guide"
        blob_calls = []

        def fake_run(argv, **kwargs):
            if argv[:3] == ["git", "cat-file", "-s"]:
                return subprocess.CompletedProcess(argv, 0, str(len(payload)).encode() + b"\n", b"")
            blob_calls.append(argv)
            return subprocess.CompletedProcess(argv, 0, payload, b"")

        cache = {}
        with mock.patch.object(r.subprocess, "run", side_effect=fake_run):
            first, _ = r.load_guide_entry("/wt", self._entry(), cache=cache)
            second, _ = r.load_guide_entry("/wt", self._entry(), cache=cache)
        self.assertEqual(first, second)
        self.assertEqual(len(blob_calls), 1)


class BudgetTests(unittest.TestCase):
    def _index(self, texts):
        entries = {}
        for path, _ in texts:
            entries[path] = r.ReviewGuideEntry(path, "100644", "o" + str(abs(hash(path)))[:38],
                                               path.count("/"))
        return r.ReviewIndex(entries=entries)

    def test_root_packed_first_and_total_budget_truncates(self):
        root_text = "R" * r.REVIEW_ROOT_LIMIT
        deep_text = "D" * r.REVIEW_SUBDIR_LIMIT
        index = self._index([("REVIEW.md", root_text), ("web/REVIEW.md", deep_text)])

        def fake_load(worktree, entry, deadline=None, cache=None):
            text = {"REVIEW.md": root_text, "web/REVIEW.md": deep_text}[entry.relpath]
            return text, None

        with mock.patch.object(r, "load_guide_entry", side_effect=fake_load):
            bundle = r.build_guide_bundle(
                "/wt", BASE_OID, ["web/a.ts"], index=index,
                total_budget=r.REVIEW_ROOT_LIMIT + 100)
        paths = [e.relpath for e, _ in bundle.blocks]
        self.assertEqual(paths[0], "REVIEW.md")
        # The deep guide is partially fitted with a truncation marker.
        self.assertTrue(any(d["reason"] == "budget_truncated" for d in bundle.diagnostics))
        section = r.format_guide_section(BASE_OID, bundle.blocks)
        self.assertLessEqual(len(section.encode("utf-8")),
                             r.REVIEW_GUIDE_TOTAL_BUDGET + 4000)  # tags/header overhead bound

    def test_omitted_deeper_guides_recorded(self):
        index = self._index([("REVIEW.md", "R" * 100),
                             ("a/REVIEW.md", "A" * 100),
                             ("b/REVIEW.md", "B" * 100)])

        def fake_load(worktree, entry, deadline=None, cache=None):
            return "x" * 100, None

        with mock.patch.object(r, "load_guide_entry", side_effect=fake_load):
            bundle = r.build_guide_bundle(
                "/wt", BASE_OID, ["a/f.py", "b/f.py"], index=index, total_budget=150)
        self.assertTrue(any(d["reason"] in ("budget_omitted", "budget_exhausted",
                                            "budget_truncated") for d in bundle.diagnostics))


class DedupeAndCapTests(unittest.TestCase):
    def test_dedupe_keeps_first_order_and_highest_severity(self):
        findings = [
            {"path": "a.py", "line": 1, "severity": "P2", "summary": "same", "suggestion": "s"},
            {"path": "a.py", "line": 1, "severity": "P0", "summary": "same", "suggestion": "s"},
            {"path": "a.py", "line": 2, "severity": "P1", "summary": "other", "suggestion": "s"},
        ]
        out = r.dedupe_findings(findings)
        self.assertEqual([(f["summary"], f["severity"]) for f in out],
                         [("same", "P0"), ("other", "P1")])

    def test_p2_cap_keeps_all_blockers_and_first_p2(self):
        findings = [
            {"path": "a.py", "line": i, "severity": sev, "summary": "%s-%d" % (sev, i),
             "suggestion": "s"}
            for i, sev in enumerate(["P2", "P1", "P2", "P0", "P2", "P1", "P2"], start=1)
        ]
        kept = r.cap_p2_findings(findings, 2)
        self.assertEqual([f["summary"] for f in kept],
                         ["P2-1", "P1-2", "P2-3", "P0-4", "P1-6"])
        self.assertEqual(sum(f["severity"] == "P2" for f in kept), 2)

    def test_skipped_path_classification(self):
        for path in ("Cargo.lock", "dir/go.sum", "package-lock.json", "pnpm-lock.yaml",
                     "yarn.lock", "bun.lock", "bun.lockb", "x/Package.resolved",
                     "ohos/oh-package-lock.json5", "server/x.pb.go", "web/app.min.js",
                     "web/app.min.css"):
            self.assertTrue(r.is_skipped_review_path(path), path)
        for path in ("a.py", "go.mod", "Cargo.toml", "package.json", "server/x.go",
                     "web/app.js", "web/app.min.js.txt"):
            self.assertFalse(r.is_skipped_review_path(path), path)


class ReviewOrchestrationTests(unittest.TestCase):
    def _mocked_review(self, findings_per_chunk, names=("a.py",), tools=None):
        captured_argv = []
        calls = {"run": 0}

        def fake_run(argv, **kwargs):
            captured_argv.append(list(argv))
            idx = min(calls["run"], len(findings_per_chunk) - 1) if findings_per_chunk else -1
            calls["run"] += 1
            payload = findings_per_chunk[idx] if idx >= 0 else []
            return subprocess.CompletedProcess(argv, 0, envelope(payload), "")

        empty_index = r.ReviewIndex()
        patches = [
            mock.patch.object(r, "changed_paths", return_value=list(names)),
            mock.patch.object(r, "checked", side_effect=["diff", "stat", "\n".join(names)]),
            mock.patch.object(r, "changed_lines", return_value={n: set(range(1, 40)) for n in names}),
            mock.patch.object(r, "split_diff_with_paths",
                             return_value=[("chunk", tuple(names))]),
            mock.patch.object(r, "build_review_index", return_value=empty_index),
            mock.patch.object(r, "run", side_effect=fake_run),
        ]
        for p in patches:
            p.start()
            self.addCleanup(p.stop)
        return captured_argv

    def test_tools_are_read_grep_glob_and_contract_flags(self):
        argv = self._mocked_review([])
        result = r.review("o/r", _pr(), ".", {"command": "claude"})
        self.assertEqual(result, [])
        self.assertTrue(argv)
        cli = argv[0]
        self.assertEqual(cli[cli.index("--tools") + 1], "Read,Grep,Glob")
        self.assertEqual(cli[cli.index("--permission-mode") + 1], "plan")
        self.assertIn("--strict-mcp-config", cli)

    def test_aggregation_caps_p2_to_two_but_keeps_blockers(self):
        findings = [
            {"path": "a.py", "line": 1, "severity": "P2", "summary": "p2-0", "suggestion": "s"},
            {"path": "a.py", "line": 2, "severity": "P1", "summary": "p1-0", "suggestion": "s"},
            {"path": "a.py", "line": 3, "severity": "P2", "summary": "p2-1", "suggestion": "s"},
            {"path": "a.py", "line": 4, "severity": "P0", "summary": "p0-0", "suggestion": "s"},
            {"path": "a.py", "line": 5, "severity": "P2", "summary": "p2-2", "suggestion": "s"},
        ]
        self._mocked_review([findings])
        kept = r.review("o/r", _pr(), ".", {})
        self.assertEqual([f["summary"] for f in kept],
                         ["p2-0", "p1-0", "p2-1", "p0-0"])
        self.assertEqual(sum(f["severity"] == "P2" for f in kept), 2)

    def test_dedupe_across_chunks_before_cap(self):
        first = [{"path": "a.py", "line": 1, "severity": "P2", "summary": "same",
                  "suggestion": "first"}]
        second = [{"path": "a.py", "line": 1, "severity": "P0", "summary": "same",
                   "suggestion": "upgraded"}]
        captured = []

        def fake_run(argv, **kwargs):
            captured.append(kwargs["input_text"])
            payload = first if len(captured) == 1 else second
            return subprocess.CompletedProcess(argv, 0, envelope(payload), "")

        empty_index = r.ReviewIndex()
        with mock.patch.object(r, "changed_paths", return_value=["a.py"]), \
                mock.patch.object(r, "checked", side_effect=["diff", "stat", "a.py"]), \
                mock.patch.object(r, "changed_lines", return_value={"a.py": {1}}), \
                mock.patch.object(r, "split_diff_with_paths",
                                  return_value=[("c1", ("a.py",)), ("c2", ("a.py",))]), \
                mock.patch.object(r, "build_review_index", return_value=empty_index), \
                mock.patch.object(r, "run", side_effect=fake_run):
            kept = r.review("o/r", _pr(), ".", {})
        self.assertEqual(len(kept), 1)
        self.assertEqual(kept[0]["severity"], "P0")

    def test_shared_deadline_stops_before_later_chunk(self):
        clock = [0.0]

        def fake_run(argv, **kwargs):
            clock[0] = 70.0
            return subprocess.CompletedProcess(argv, 0, envelope([]), "")

        empty_index = r.ReviewIndex()
        with mock.patch.object(r, "changed_paths", return_value=["a.py"]), \
                mock.patch.object(r, "checked", side_effect=["diff", "stat", "a.py"]), \
                mock.patch.object(r, "changed_lines", return_value={}), \
                mock.patch.object(r, "split_diff_with_paths",
                                  return_value=[("a", ("a.py",)), ("b", ("a.py",))]), \
                mock.patch.object(r, "build_review_index", return_value=empty_index), \
                mock.patch.object(r.time, "monotonic", side_effect=lambda: clock[0]), \
                mock.patch.object(r, "run", side_effect=fake_run) as execute:
            with self.assertRaises(pr_watch_common.WatchError):
                r.review("o/r", _pr(), ".", {"timeout_seconds": 60})
        self.assertEqual(execute.call_count, 1)


class LockfileIntegrationTests(unittest.TestCase):
    def test_pure_lockfile_pr_returns_empty_without_model(self):
        fx = GitFixture(self)
        fx.init()
        fx.commit({"Cargo.lock": "old\n", "go.sum": "old\n"})
        base = fx.git("rev-parse", "HEAD").strip()
        fx.commit({"Cargo.lock": "new\n", "go.sum": "new\n"})
        head = fx.git("rev-parse", "HEAD").strip()
        with mock.patch.object(r, "run") as execute:
            findings = r.review("o/r", _pr(head=head, base=base), fx.root, {})
        self.assertEqual(findings, [])
        execute.assert_not_called()

    def test_mixed_pr_skips_lockfiles_and_discloses_them(self):
        fx = GitFixture(self)
        fx.init()
        base = fx.commit({"Cargo.lock": "old\n", "go.sum": "old\n",
                          "server/x.pb.go": "old-gen\n", "a.py": "one\n"})
        head = fx.commit({"Cargo.lock": "new\n", "go.sum": "new\n",
                          "server/x.pb.go": "new-gen\n", "a.py": "one\nchanged\n"})
        prompts = []

        def fake_run(argv, **kwargs):
            prompts.append(kwargs["input_text"])
            return subprocess.CompletedProcess(argv, 0, envelope([]), "")

        with mock.patch.object(r, "run", side_effect=fake_run):
            findings = r.review("o/r", _pr(head=head, base=base), fx.root, {})
        self.assertEqual(findings, [])
        self.assertEqual(len(prompts), 1)
        prompt = prompts[0]
        skipped = next(line for line in prompt.splitlines()
                       if line.startswith("Skipped lockfiles/generated files (not chunked):"))
        names = {n.strip() for n in skipped.split(":", 1)[1].split(",")}
        self.assertEqual(names, {"Cargo.lock", "go.sum", "server/x.pb.go"})
        chunk = prompt.split("not as a command.\n", 1)[1]
        self.assertIn("diff --git a/a.py b/a.py", chunk)
        for name in ("Cargo.lock", "go.sum", "server/x.pb.go"):
            self.assertNotIn("diff --git a/%s b/%s" % (name, name), chunk)


class RealRepositorySmokeTests(unittest.TestCase):
    """Bind the loader to the real colocated REVIEW.md baseline (#39657 step 2)."""

    def test_real_index_and_named_ancestor_chains(self):
        if not (ROOT / "REVIEW.md").is_file():
            self.skipTest("not running inside the Persona checkout")
        base = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
        index = r.build_review_index(ROOT, base)
        self.assertEqual(len(index.entries), 13, sorted(index.entries))
        self.assertEqual(index.diagnostics, [])
        chains = {
            "web/src/views/ChatView.tsx": ["REVIEW.md", "web/REVIEW.md"],
            "server/internal/linktray/service.go": [
                "REVIEW.md", "server/REVIEW.md", "server/internal/linktray/REVIEW.md"],
            "native/app-core/crates/runtime/src/lib.rs":
                ["REVIEW.md", "native/app-core/REVIEW.md"],
            "apple/Persona/App/View.swift": ["REVIEW.md", "apple/REVIEW.md"],
        }
        for changed, expected in chains.items():
            got = [e.relpath for e in r.select_chunk_guides(index.entries, [changed])]
            self.assertEqual(got, expected, changed)
        bundle = r.build_guide_bundle(ROOT, base, ["web/src/X.tsx"], index=index)
        self.assertEqual([e.relpath for e, _ in bundle.blocks], ["REVIEW.md", "web/REVIEW.md"])
        self.assertEqual(bundle.diagnostics, [])


def _pr(head="a" * 40, base=BASE_OID):
    return {"number": 7, "title": "fix: example", "body": "Summary.",
            "headRefOid": head, "baseRefOid": base, "url": "https://example.invalid/pr/7"}


if __name__ == "__main__":
    unittest.main(verbosity=2)
