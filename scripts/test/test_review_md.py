"""Guards for the colocated REVIEW.md architecture (#39657 step 2).

Covers:

* the cross-client UX block sync (`scripts/hooks/sync_review_ux.py`): zero drift, tamper detection,
  strict marker-shape validation (count/order/exclusive lines), idempotent --write repair, byte-level
  preservation of handwritten content and CRLF/LF bytes outside the block, and blank-line/bare-CR
  preservation on insertion (including complete-byte, re-analysis and second-write regressions);
* the Code Review exclusion directory contract (official list, whole-segment, case-insensitive) with
  independent positive and negative examples;
* size / encoding / symlink limits for the root and subdirectory REVIEW.md files;
* every REVIEW.md is classified `other` / `is_core False` by schema/core-paths.txt and is protected by
  the trailing persona-review-arbiters block of .github/CODEOWNERS;
* the old flat docs/review/{app-core,server,ux}.md paths are gone with no live residual references.

Run directly (the isolated unittest dotted-path form cannot import these helpers under `python3 -I`):

    python3 -I scripts/test/test_review_md.py
"""
from __future__ import annotations

from pathlib import Path
from unittest import mock
import re
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "hooks"))
sys.path.insert(0, str(ROOT / "scripts" / "test"))

import codeowners as co  # noqa: E402
import core_paths as cp  # noqa: E402
import sync_review_ux as sync  # noqa: E402

ROOT_LIMIT = 8_000
SUB_LIMIT = 12_000
OLD_PATHS = ("docs/review/app-core.md", "docs/review/server.md", "docs/review/ux.md")
GUARD_SELF = "scripts/test/test_review_md.py"

# The governed REVIEW.md set: the root plus every file the sync script manages. The filesystem-wide
# check below additionally covers every tracked REVIEW.md so a newly added colocated guide cannot slip
# past the core/CODEOWNERS guards.
GOVERNED = ("REVIEW.md",) + sync.TARGETS

# Independent transcription of the list Code Review publishes for skipped subdirectory REVIEW.md
# files (https://code.claude.com/docs/en/code-review-customize#when-a-subdirectory-review-md-doesnt-apply),
# lower-cased because matching ignores case. The sync module must mirror this set exactly.
OFFICIAL_EXCLUDED_DIR_PARTS = frozenset({
    # Tests
    "test", "tests", "__tests__", "testdata", "fixtures", "__fixtures__",
    "golden", "corpus", "snapshots", "__snapshots__",
    # Examples
    "example", "examples", "sample", "samples", "demo", "demos",
    # Generated code
    "generated",
    # Third-party code
    "vendor", "third_party", "third-party", "thirdparty", "node_modules",
    "bower_components", "external", "extern", "deps", "godeps", "pods",
    "carthage", "site-packages", "contrib",
})

# Paths that must NOT be excluded: the official rule matches a whole segment, so suffix/prefix lookalikes
# and the governed surfaces themselves are ordinary directories.
NOT_EXCLUDED_PATHS = (
    "web/REVIEW.md",
    "apple/REVIEW.md",
    "server/REVIEW.md",
    "REVIEW.md",
    "integration-tests/REVIEW.md",
    "tests-backup/REVIEW.md",
    "testability/REVIEW.md",
    "myexamples/REVIEW.md",
    "vendorized/REVIEW.md",
    "node_modules_extra/REVIEW.md",
    "podcast/REVIEW.md",
    "contrib-docs/REVIEW.md",
    "server/internal/linktray/REVIEW.md",
)


def tracked_review_files():
    """Every git-known (including untracked-not-ignored) path whose basename is REVIEW.md."""
    return [p for p in cp.tracked(ROOT) if p.rsplit("/", 1)[-1] == "REVIEW.md"]


def codeowners_owners_for(path, text):
    """Last-matching-pattern owners for a REVIEW.md path under the CODEOWNERS forms this repo emits.

    Mirrors GitHub semantics for the patterns used by codeowners.py: anchored `/dir/`, anchored
    `/file`, and an unanchored bare name (matches the basename at any depth), with `*` inside one
    segment. The last matching rule wins.
    """
    owners = None
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        words = line.split()
        pattern, rule_owners = words[0], words[1:]
        anchored = pattern.startswith("/")
        body = pattern.lstrip("/")
        if body.endswith("/"):
            body = body.rstrip("/")
            hit = path == body or path.startswith(body + "/")
        elif "*" in body:
            regex = re.compile("".join("[^/]*" if c == "*" else re.escape(c) for c in body) + r"\Z")
            if anchored:
                hit = regex.match(path) is not None
            else:
                hit = regex.match(path.rsplit("/", 1)[-1]) is not None
        elif anchored:
            hit = path == body
        else:
            hit = path.rsplit("/", 1)[-1] == body
        if hit:
            owners = rule_owners
    return owners


class SyncBlockTests(unittest.TestCase):
    def test_single_canonical_block_in_source(self):
        block = sync.source_block(ROOT)
        self.assertTrue(block.startswith(sync.BEGIN_B))
        self.assertTrue(block.rstrip().endswith(sync.END_B))
        self.assertEqual(block.count(sync.BEGIN_B), 1)
        self.assertEqual(block.count(sync.END_B), 1)

    def test_real_repository_is_zero_drift(self):
        self.assertEqual(sync.check(ROOT), [])

    def test_cli_check_exits_zero(self):
        result = subprocess.run(
            [sys.executable, "-I", "-B", str(ROOT / "scripts/hooks/sync_review_ux.py"), "--check"],
            capture_output=True, encoding="utf-8", timeout=60)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_write_on_real_repo_is_noop_and_never_calls_write(self):
        # The real-tree no-op check must not be able to mutate the working tree when drift exists:
        # spy on the write boundary and assert it is never invoked.
        before = {rel: (ROOT / rel).read_bytes() for rel in sync.TARGETS}
        with mock.patch.object(Path, "write_bytes") as write_bytes, \
                mock.patch.object(Path, "write_text") as write_text:
            changed = sync.write(ROOT)
            self.assertEqual(changed, [])
            write_bytes.assert_not_called()
            write_text.assert_not_called()
        for rel, data in before.items():
            self.assertEqual((ROOT / rel).read_bytes(), data, f"{rel} changed during the no-op test")

    def _fixture(self, tmp, target_text, source_text=None):
        review_dir = tmp / "docs" / "review"
        review_dir.mkdir(parents=True)
        if source_text is None:
            source_text = (
                "# Source\n\n"
                + sync.BEGIN + "\nCANONICAL LINE U1\n" + sync.END + "\n\n"
                + "Outside source prose.\n"
            )
        (review_dir / "ux-invariants.md").write_text(source_text, encoding="utf-8")
        target_dir = tmp / "web"
        target_dir.mkdir(parents=True)
        (target_dir / "REVIEW.md").write_text(target_text, encoding="utf-8")

    def test_tamper_is_reported_and_write_repairs_without_touching_handwritten(self):
        handwritten = "## Web-only rule\n\nDo not rewrite my platform note.\n"
        target = (
            "# Web guide\n\nIntro.\n\n"
            + sync.BEGIN + "\nCANONICAL LINE U1\n" + sync.END + "\n\n"
            + handwritten
        )
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            self._fixture(tmp, target)
            targets = ("web/REVIEW.md",)
            self.assertEqual(sync.check(tmp, targets), [])
            drifted = target.replace("CANONICAL LINE U1", "TAMPERED LINE")
            (tmp / "web/REVIEW.md").write_text(drifted, encoding="utf-8")
            problems = sync.check(tmp, targets)
            self.assertEqual(len(problems), 1)
            self.assertIn("drifted", problems[0])
            original_bytes = (tmp / "web/REVIEW.md").read_bytes()
            changed = sync.write(tmp, targets)
            self.assertEqual(changed, ["web/REVIEW.md"])
            self.assertEqual(sync.check(tmp, targets), [])
            repaired_bytes = (tmp / "web/REVIEW.md").read_bytes()
            self.assertIn("CANONICAL LINE U1", repaired_bytes.decode("utf-8"))
            self.assertNotIn("TAMPERED LINE", repaired_bytes.decode("utf-8"))
            # Bytes outside the controlled span are untouched.
            info = sync.analyze_markers(repaired_bytes)
            self.assertEqual(info.status, "valid")
            begin_start, end_end = info.span
            self.assertEqual(repaired_bytes[:begin_start], original_bytes[:original_bytes.find(sync.BEGIN_B)])
            self.assertEqual(repaired_bytes[end_end:], original_bytes[original_bytes.find(sync.END_B) + len(sync.END_B):])
            self.assertIn(handwritten.strip().encode(), repaired_bytes)
            # Idempotent second write.
            self.assertEqual(sync.write(tmp, targets), [])

    def test_missing_block_is_reported_and_inserted_after_h1(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            self._fixture(tmp, "# Web guide\n\nJust prose without markers.\n")
            targets = ("web/REVIEW.md",)
            problems = sync.check(tmp, targets)
            self.assertTrue(any("missing" in p for p in problems), problems)
            sync.write(tmp, targets)
            text = (tmp / "web/REVIEW.md").read_text(encoding="utf-8")
            self.assertIn(sync.BEGIN, text)
            self.assertIn("CANONICAL LINE U1", text)
            self.assertIn("Just prose without markers.", text)
            self.assertEqual(sync.check(tmp, targets), [])

    def test_missing_target_is_a_problem(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            (tmp / "docs" / "review").mkdir(parents=True)
            (tmp / "docs/review/ux-invariants.md").write_text(
                sync.BEGIN + "\nx\n" + sync.END, encoding="utf-8")
            problems = sync.check(tmp, ("web/REVIEW.md",))
            self.assertTrue(any("missing managed REVIEW.md" in p for p in problems))


class ExclusionContractTests(unittest.TestCase):
    """The exclusion set must mirror the official Code Review list and semantics."""

    def test_official_list_is_complete_and_lowercased(self):
        self.assertEqual(sync.OFFICIAL_EXCLUDED_DIR_PARTS, OFFICIAL_EXCLUDED_DIR_PARTS)
        self.assertTrue(OFFICIAL_EXCLUDED_DIR_PARTS.issubset(sync.EXCLUDED_DIR_PARTS))
        # Every entry is already lower-case so case folding is the only normalization.
        self.assertTrue(all(name == name.lower() for name in sync.EXCLUDED_DIR_PARTS))

    def test_official_names_match_as_whole_segments_any_depth_and_case(self):
        for name in sorted(OFFICIAL_EXCLUDED_DIR_PARTS):
            with self.subTest(name=name):
                self.assertTrue(sync.is_excluded(f"{name}/REVIEW.md"))
                self.assertTrue(sync.is_excluded(f"{name.upper()}/REVIEW.md"))
                self.assertTrue(sync.is_excluded(f"web/{name}/nested/REVIEW.md"))
                # The exact casing the review surfaced must be caught too.
                self.assertTrue(sync.is_excluded(f"{name.capitalize()}/REVIEW.md"))

    def test_specific_surfaced_case_variants(self):
        for path in ("Tests/REVIEW.md", "examples/REVIEW.md", "generated/REVIEW.md",
                     "Pods/REVIEW.md", "Vendor/REVIEW.md", "apple/Tests/REVIEW.md",
                     "apple/Pods/Foo/REVIEW.md", "Vendor/SomeSDK/REVIEW.md"):
            with self.subTest(path=path):
                self.assertTrue(sync.is_excluded(path), path)

    def test_lookalike_segments_are_not_excluded(self):
        for path in NOT_EXCLUDED_PATHS:
            with self.subTest(path=path):
                self.assertFalse(sync.is_excluded(path), path)

    def test_local_build_trees_remain_excluded_case_insensitively(self):
        for path in ("dist/REVIEW.md", "Build/REVIEW.md", "target/REVIEW.md",
                     "__pycache__/REVIEW.md", ".gradle/REVIEW.md"):
            with self.subTest(path=path):
                self.assertTrue(sync.is_excluded(path), path)

    def test_managed_targets_are_never_excluded(self):
        for rel in sync.TARGETS:
            self.assertFalse(sync.is_excluded(rel), rel)


class StrictMarkerAndBytesTests(unittest.TestCase):
    """Finding 2/3 regressions: strict marker shape and raw-byte preservation."""

    CANON = sync.BEGIN_B + b"\nCANONICAL LINE U1\n" + sync.END_B

    def _root(self, target_bytes: bytes, source_bytes: bytes | None = None):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        root = Path(td.name)
        (root / "docs" / "review").mkdir(parents=True)
        if source_bytes is None:
            source_bytes = b"# Source\n\n" + self.CANON + b"\n"
        (root / "docs" / "review/ux-invariants.md").write_bytes(source_bytes)
        (root / "web").mkdir(parents=True)
        target = root / "web/REVIEW.md"
        target.write_bytes(target_bytes)
        return root, target

    def test_two_wellformed_blocks_after_valid_one_are_malformed_and_refused(self):
        target = b"# H\n\n" + self.CANON + b"\n\n" + sync.BEGIN_B + b"\nTAMPER\n" + sync.END_B + b"\n"
        root, path = self._root(target)
        targets = ("web/REVIEW.md",)
        problems = sync.check(root, targets)
        self.assertEqual(len(problems), 1)
        self.assertIn("malformed", problems[0])
        before = path.read_bytes()
        with self.assertRaises(sync.SyncError):
            sync.write(root, targets)
        self.assertEqual(path.read_bytes(), before)

    def test_stray_begin_then_handwritten_then_valid_block_is_refused_and_preserved(self):
        handwritten = b"## My rule\n\nNever delete me.\n"
        target = b"# H\n\n" + sync.BEGIN_B + b"\n" + handwritten + self.CANON + b"\n"
        root, path = self._root(target)
        targets = ("web/REVIEW.md",)
        problems = sync.check(root, targets)
        self.assertTrue(any("malformed" in p for p in problems), problems)
        before = path.read_bytes()
        with self.assertRaises(sync.SyncError):
            sync.write(root, targets)
        raw = path.read_bytes()
        self.assertEqual(raw, before)
        self.assertIn(handwritten, raw)

    def test_marker_with_trailing_text_is_not_exclusive_and_refused(self):
        target = b"# H\n\n" + sync.BEGIN_B + b" trailing note\n" + b"CANON\n" + sync.END_B + b"\n"
        root, path = self._root(target)
        targets = ("web/REVIEW.md",)
        problems = sync.check(root, targets)
        self.assertTrue(any("not an exclusive marker line" in p for p in problems), problems)
        before = path.read_bytes()
        with self.assertRaises(sync.SyncError):
            sync.write(root, targets)
        self.assertEqual(path.read_bytes(), before)

    def test_reversed_markers_are_malformed(self):
        target = b"# H\n\n" + sync.END_B + b"\nX\n" + sync.BEGIN_B + b"\n"
        root, path = self._root(target)
        self.assertTrue(any("malformed" in p for p in sync.check(root, ("web/REVIEW.md",))))
        before = path.read_bytes()
        with self.assertRaises(sync.SyncError):
            sync.write(root, ("web/REVIEW.md",))
        self.assertEqual(path.read_bytes(), before)

    def test_crlf_inside_block_is_drift_and_repair_keeps_outside_crlf_bytes(self):
        crlf_block = self.CANON.replace(b"\n", b"\r\n")
        target = b"# H\r\n\r\n" + crlf_block + b"\r\n\r\n## Mine\r\nline with CRLF\r\n"
        root, path = self._root(target)
        targets = ("web/REVIEW.md",)
        problems = sync.check(root, targets)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("drifted", problems[0])
        changed = sync.write(root, targets)
        self.assertEqual(changed, ["web/REVIEW.md"])
        raw = path.read_bytes()
        # The block is now the canonical LF bytes...
        self.assertIn(self.CANON, raw)
        self.assertNotIn(crlf_block, raw)
        # ...while every CRLF outside the block survives byte-for-byte.
        self.assertIn(b"## Mine\r\nline with CRLF\r\n", raw)
        self.assertTrue(raw.startswith(b"# H\r\n\r\n"))
        self.assertEqual(sync.check(root, targets), [])
        self.assertEqual(sync.write(root, targets), [])

    def test_insertion_preserves_blank_lines_and_full_suffix_bytes(self):
        original = b"# H1\n\n\nProse after two blank lines.\n"
        root, path = self._root(original)
        sync.write(root, ("web/REVIEW.md",))
        raw = path.read_bytes()
        # Every original byte survives in order; the block is inserted after the H1 blank run and
        # separator newlines are the only added bytes.
        expected = (
            b"# H1\n\n\n"
            + self.CANON
            + b"\n\n"
            + b"Prose after two blank lines.\n"
        )
        self.assertEqual(raw, expected)
        # The original blank-run bytes are all still present before the inserted block.
        self.assertTrue(raw.startswith(b"# H1\n\n\n" + sync.BEGIN_B))

    def test_insertion_uses_crlf_separators_and_keeps_crlf_suffix(self):
        original = b"# H1\r\n\r\nProse\r\n"
        root, path = self._root(original)
        sync.write(root, ("web/REVIEW.md",))
        expected = b"# H1\r\n\r\n" + self.CANON + b"\r\n\r\nProse\r\n"
        self.assertEqual(path.read_bytes(), expected)

    def test_blank_crlf_only_file_keeps_every_original_byte_and_resyncs(self):
        # Rework round 2 P1: the no-H1 blank-only fast path returned block + LF and dropped
        # the original CRLF blank lines. Every original byte must survive and the result must
        # re-analyze as valid and stay byte-stable on a second sync.
        original = b"\r\n\r\n"
        out = sync.apply_block(original, self.CANON)
        self.assertEqual(out, b"\r\n\r\n" + self.CANON + b"\r\n")
        self.assertTrue(out.startswith(original))
        begin = out.index(sync.BEGIN_B)
        self.assertEqual(out[begin - 1:begin], b"\n")
        self.assertEqual(sync.analyze_markers(out).status, "valid")
        self.assertEqual(sync.apply_block(out, self.CANON), out)

    def test_h1_followed_by_bare_cr_never_glues_marker_to_cr(self):
        # Rework round 2 P1: b"# H\n\r" produced "# H\n\r<block>", whose line 2 was a
        # CR-prefixed marker line -> malformed, so the second sync raised SyncError.
        original = b"# H\n\r"
        out = sync.apply_block(original, self.CANON)
        self.assertEqual(out, b"# H\n\r\n" + self.CANON + b"\n")
        self.assertTrue(out.startswith(original))
        begin = out.index(sync.BEGIN_B)
        self.assertEqual(out[begin - 1:begin], b"\n")
        info = sync.analyze_markers(out)
        self.assertEqual(info.status, "valid", info.reason)
        # The full check/write cycle must be green and the second write a no-op.
        root, path = self._root(original)
        targets = ("web/REVIEW.md",)
        self.assertTrue(any("missing" in p for p in sync.check(root, targets)))
        self.assertEqual(sync.write(root, targets), ["web/REVIEW.md"])
        repaired = path.read_bytes()
        self.assertEqual(repaired, out)
        self.assertEqual(sync.check(root, targets), [])
        self.assertEqual(sync.write(root, targets), [])
        self.assertEqual(path.read_bytes(), repaired)

    def test_insertion_preserves_all_bytes_across_whitespace_and_eol_matrix(self):
        cases = (
            b"",
            b"\n",
            b"\r\n",
            b"\r\n\r\n",
            b"   \n",
            b"# H",
            b"# H\r",
            b"# H\n",
            b"# H\n\r",
            b"# H\n\r\n",
            b"# H\r\n",
            b"# H\r\n\r\n",
            b"# H1\n\n\nProse after two blank lines.\n",
            b"# H1\r\n\r\nProse\r\n",
            b"Intro prose.\n",
            b"\n\nIntro\n",
            b"# H\n\rX",
        )
        for original in cases:
            with self.subTest(original=original):
                out = sync.apply_block(original, self.CANON)
                # Every original byte survives in order (pure insertion, never deletion).
                cursor = 0
                for byte in original:
                    found = out.index(bytes((byte,)), cursor)
                    cursor = found + 1
                # BEGIN is at offset 0 or immediately preceded by LF.
                begin = out.index(sync.BEGIN_B)
                self.assertTrue(begin == 0 or out[begin - 1] == 0x0A, repr(out))
                info = sync.analyze_markers(out)
                self.assertEqual(info.status, "valid", f"{original!r} -> {out!r}: {info.reason}")
                # A second application of the canonical block is byte-identical.
                self.assertEqual(sync.apply_block(out, self.CANON), out)

    def test_write_plans_all_targets_before_any_commit(self):
        # First target is a repairable drift; second is malformed. The run must raise and leave the
        # first target untouched rather than partially repairing.
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            (tmp / "docs" / "review").mkdir(parents=True)
            (tmp / "docs/review/ux-invariants.md").write_bytes(b"# S\n\n" + self.CANON + b"\n")
            (tmp / "a").mkdir(); (tmp / "b").mkdir()
            a = tmp / "a/REVIEW.md"
            a.write_bytes(b"# A\n\n" + sync.BEGIN_B + b"\nDRIFT\n" + sync.END_B + b"\n")
            b = tmp / "b/REVIEW.md"
            b.write_bytes(b"# B\n\n" + sync.BEGIN_B + b"\n" + sync.BEGIN_B + b"\n" + sync.END_B + b"\n")
            before_a = a.read_bytes()
            targets = ("a/REVIEW.md", "b/REVIEW.md")
            problems = sync.check(tmp, targets)
            self.assertTrue(any("malformed" in p and "b/REVIEW.md" in p for p in problems), problems)
            with self.assertRaises(sync.SyncError):
                sync.write(tmp, targets)
            self.assertEqual(a.read_bytes(), before_a)
            # The repairable first target is still reported as drift, never half-written.
            self.assertTrue(any("a/REVIEW.md" in p and "drifted" in p for p in problems), problems)

    def test_source_with_two_blocks_is_rejected(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            (tmp / "docs" / "review").mkdir(parents=True)
            bad = b"# S\n\n" + self.CANON + b"\n" + sync.BEGIN_B + b"\nX\n" + sync.END_B + b"\n"
            (tmp / "docs/review/ux-invariants.md").write_bytes(bad)
            with self.assertRaises(sync.SyncError):
                sync.source_block(tmp)
            problems = sync.check(tmp, ("web/REVIEW.md",))
            self.assertTrue(any("expected exactly one" in p for p in problems), problems)


class CombinedBoundaryRegressionTests(unittest.TestCase):
    """The full failure sequence from rework round 1, end to end on an isolated temp repository.

    Each boundary is asserted against raw bytes: anomalies are reported by check, refused by write with
    zero mutation, and a valid repair restores green and idempotent state.
    """

    CANON = sync.BEGIN_B + b"\nCANONICAL LINE U1\n" + sync.END_B

    def test_full_failure_sequence(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            (tmp / "docs" / "review").mkdir(parents=True)
            (tmp / "docs/review/ux-invariants.md").write_bytes(b"# Source\n\n" + self.CANON + b"\n")
            (tmp / "web").mkdir()
            target = tmp / "web/REVIEW.md"
            targets = ("web/REVIEW.md",)

            # Step 0: healthy target.
            healthy = b"# Web guide\n\nIntro.\n\n" + self.CANON + b"\n\n## Rules\nkeep\n"
            target.write_bytes(healthy)
            self.assertEqual(sync.check(tmp, targets), [])
            self.assertEqual(sync.write(tmp, targets), [])

            # Step 1: exclusion boundary — an excluded target is refused by both check and write.
            self.assertTrue(sync.is_excluded("Tests/REVIEW.md"))
            excluded = ("Tests/REVIEW.md",)
            self.assertTrue(any("excluded directory" in p for p in sync.check(tmp, excluded)))
            with self.assertRaises(sync.SyncError):
                sync.write(tmp, excluded)

            # Step 2: a second appended block after the correct one must be flagged, not ignored.
            double = healthy + sync.BEGIN_B + b"\nTAMPERED EXTRA\n" + sync.END_B + b"\n"
            target.write_bytes(double)
            problems = sync.check(tmp, targets)
            self.assertEqual(len(problems), 1)
            self.assertIn("malformed", problems[0])
            with self.assertRaises(sync.SyncError):
                sync.write(tmp, targets)
            self.assertEqual(target.read_bytes(), double)

            # Step 3: stray unmatched BEGIN + handwritten section + the normal block must not swallow
            # the handwritten bytes; write refuses and the file is unchanged.
            handwritten = b"## Web-only rule\n\nDo not rewrite my platform note.\n"
            stray = b"# Web guide\n\n" + sync.BEGIN_B + b"\n" + handwritten + self.CANON + b"\n"
            target.write_bytes(stray)
            self.assertTrue(any("malformed" in p for p in sync.check(tmp, targets)))
            with self.assertRaises(sync.SyncError):
                sync.write(tmp, targets)
            self.assertEqual(target.read_bytes(), stray)
            self.assertIn(handwritten, target.read_bytes())

            # Step 4: non-exclusive marker line is an anomaly.
            exclusive = b"# Web guide\n\n" + self.CANON + b"\n\n" + sync.BEGIN_B + b" oops\n" + sync.END_B + b"\n"
            target.write_bytes(exclusive)
            self.assertTrue(any("exclusive marker" in p for p in sync.check(tmp, targets)))
            with self.assertRaises(sync.SyncError):
                sync.write(tmp, targets)
            self.assertEqual(target.read_bytes(), exclusive)

            # Step 5: CRLF drift inside the block is detected byte-exactly; repair preserves CRLF
            # outside the block.
            crlf = self.CANON.replace(b"\n", b"\r\n")
            crlf_file = b"# Web guide\r\n\r\n" + crlf + b"\r\n\r\n## Rules\r\nkeep\r\n"
            target.write_bytes(crlf_file)
            self.assertEqual(len(sync.check(tmp, targets)), 1)
            self.assertIn("drifted", sync.check(tmp, targets)[0])
            self.assertEqual(sync.write(tmp, targets), ["web/REVIEW.md"])
            repaired = target.read_bytes()
            self.assertIn(self.CANON, repaired)
            self.assertTrue(repaired.endswith(b"## Rules\r\nkeep\r\n"))
            self.assertEqual(sync.check(tmp, targets), [])

            # Step 6: missing block insertion preserves pre-existing blank lines byte-for-byte.
            bare = b"# Web guide\n\n\nProse\n"
            target.write_bytes(bare)
            self.assertTrue(any("missing" in p for p in sync.check(tmp, targets)))
            self.assertEqual(sync.write(tmp, targets), ["web/REVIEW.md"])
            inserted = target.read_bytes()
            self.assertEqual(
                inserted,
                b"# Web guide\n\n\n" + self.CANON + b"\n\nProse\n",
            )
            self.assertEqual(sync.check(tmp, targets), [])

            # Step 7: the repaired tree is idempotent.
            self.assertEqual(sync.write(tmp, targets), [])
            self.assertEqual(target.read_bytes(), inserted)

            # Step 8 (rework round 2): a blank-only CRLF file must not lose its blank bytes.
            blank_crlf = b"\r\n\r\n"
            target.write_bytes(blank_crlf)
            self.assertTrue(any("missing" in p for p in sync.check(tmp, targets)))
            self.assertEqual(sync.write(tmp, targets), ["web/REVIEW.md"])
            blank_out = target.read_bytes()
            self.assertEqual(blank_out, b"\r\n\r\n" + self.CANON + b"\r\n")
            self.assertTrue(blank_out.startswith(b"\r\n\r\n" + sync.BEGIN_B))
            self.assertEqual(sync.check(tmp, targets), [])
            self.assertEqual(sync.write(tmp, targets), [])
            self.assertEqual(target.read_bytes(), blank_out)

            # Step 9 (rework round 2): H1 plus a lone bare CR must not glue the marker to the CR;
            # the first repair must already be analyzable and the second sync must not raise.
            bare_cr = b"# Web guide\n\r"
            target.write_bytes(bare_cr)
            self.assertTrue(any("missing" in p for p in sync.check(tmp, targets)))
            self.assertEqual(sync.write(tmp, targets), ["web/REVIEW.md"])
            cr_out = target.read_bytes()
            self.assertEqual(cr_out, b"# Web guide\n\r\n" + self.CANON + b"\n")
            self.assertEqual(sync.analyze_markers(cr_out).status, "valid")
            self.assertEqual(sync.check(tmp, targets), [])
            self.assertEqual(sync.write(tmp, targets), [])
            self.assertEqual(target.read_bytes(), cr_out)


class ReviewMdLimitsAndSafetyTests(unittest.TestCase):
    def test_root_and_subdirectory_size_limits(self):
        root_bytes = (ROOT / "REVIEW.md").read_bytes()
        self.assertLessEqual(len(root_bytes), ROOT_LIMIT,
                            f"root REVIEW.md is {len(root_bytes)} bytes (> {ROOT_LIMIT})")
        for rel in tracked_review_files():
            if rel == "REVIEW.md":
                continue
            data = (ROOT / rel).read_bytes()
            self.assertLessEqual(len(data), SUB_LIMIT,
                                  f"{rel} is {len(data)} bytes (> {SUB_LIMIT})")

    def test_all_review_files_utf8_without_nul_and_not_symlinks(self):
        for rel in tracked_review_files():
            path = ROOT / rel
            self.assertFalse(path.is_symlink(), f"{rel} must not be a symlink")
            data = path.read_bytes()
            self.assertNotIn(b"\x00", data, f"{rel} contains a NUL byte")
            data.decode("utf-8")  # raises on invalid encoding

    def test_no_review_md_under_excluded_directories(self):
        # The official set plus local build trees must all be covered by the guard.
        self.assertTrue(OFFICIAL_EXCLUDED_DIR_PARTS.issubset(sync.EXCLUDED_DIR_PARTS))
        for rel in sync.TARGETS:
            self.assertFalse(sync.is_excluded(rel), rel)
        for rel in tracked_review_files():
            self.assertFalse(sync.is_excluded(rel), f"REVIEW.md under excluded dir: {rel}")

    def test_every_review_md_is_not_core(self):
        core = cp.Core()
        for rel in tracked_review_files():
            self.assertFalse(core.is_core(rel), f"{rel} classified core: {core.tier(rel)}")
            self.assertEqual(core.tier(rel), "other", f"{rel} tier {core.tier(rel)}")

    def test_codeowners_arbiter_block_protects_every_review_md(self):
        text = (ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8")
        self.assertEqual(co.extract_arbiters(text), co.arbiters_block())
        self.assertIn(co.BEGIN_ARBITERS, text)
        self.assertIn(co.END_ARBITERS, text)
        # The arbiter block is the last block in the file so its rules win.
        self.assertEqual(text.split(co.END_ARBITERS, 1)[1].strip(), "")
        for rel in tracked_review_files():
            owners = codeowners_owners_for(rel, text)
            self.assertEqual(owners, list(co.OWNERS),
                             f"{rel} owners {owners} are not the review arbiters")

    def test_governed_targets_exist_and_are_regular_files(self):
        for rel in GOVERNED:
            path = ROOT / rel
            self.assertTrue(path.is_file(), f"missing governed {rel}")
            self.assertFalse(path.is_symlink(), f"{rel} is a symlink")


class MigrationCompletenessTests(unittest.TestCase):
    def test_old_flat_guides_are_removed_and_source_exists(self):
        for rel in OLD_PATHS:
            self.assertFalse((ROOT / rel).exists(), f"old guide still exists: {rel}")
        self.assertTrue((ROOT / "docs/review/ux-invariants.md").is_file())
        self.assertTrue((ROOT / "native/app-core/REVIEW.md").is_file())
        self.assertTrue((ROOT / "server/REVIEW.md").is_file())

    def test_no_live_residual_old_path_references(self):
        # The guard itself names the old paths as the thing it forbids; every other tracked text
        # file must have been migrated. Archive records are intentionally frozen but do not contain
        # these exact paths in this repository.
        offenders = []
        for rel in cp.tracked(ROOT):
            if rel == GUARD_SELF or not rel.endswith((".md", ".py", ".sh", ".json", ".txt", ".yml", ".yaml")):
                continue
            path = ROOT / rel
            if not path.is_file() or path.is_symlink():
                continue
            try:
                text = path.read_text(encoding="utf-8")
            except UnicodeDecodeError:
                continue
            for old in OLD_PATHS:
                if old in text:
                    offenders.append(f"{rel} references {old}")
        self.assertEqual(offenders, [], "\n".join(offenders))

    def test_docs_index_names_the_ux_source(self):
        index = (ROOT / "docs/README.md").read_text(encoding="utf-8")
        self.assertIn("`docs/review/ux-invariants.md`", index)


if __name__ == "__main__":
    unittest.main(verbosity=2)
