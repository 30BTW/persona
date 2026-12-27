#!/usr/bin/env python3
"""Count how often non-test Core code names an official extension id as a string literal.

Core should not know which extensions exist (issue #45033, part of #38391). The official ids are the
directories of ``extensions/``; they are read from there, never kept in a hand-maintained list. For every id
the check counts the string literals in ``server/internal`` that decode to exactly that id, and compares the
count at the merge base with the count in the change. Each id's total may stay the same or go down, never up.

The comparison is per id over all of Core, not per file, so moving or splitting a file changes nothing: an
unchanged file contributes the same count on both sides and cancels. Only files the change touches are read on
each side; their sum is exactly the whole-tree difference because every untouched file is identical at the base
and in the change. A new file that names an extension raises the total and fails; a mention removed passes.

What is counted (the issue's scope):

* only Go files under ``server/internal`` (the prefix is mandatory: ``extensions/``, ``server/cmd``,
  ``server/extensions`` and ``sdk/go`` are not Core and are never counted, so an extension naming its own
  id cannot fail and a Core addition cannot be offset by deleting a mention under ``extensions/``);
* non-test files (``*_test.go`` excluded);
* outside ``testdata`` directories;
* outside ``server/internal/modules/all``, which is the composition registry where the ids are registered;
* outside generated files (the ``Code generated ... DO NOT EDIT`` header);
* string literals only. Comments, rune literals and identifiers are not counted. A small Go lexer tokenizes
  comments and strings as whole tokens, so a ``//`` or quote inside a string is not mistaken for code.

A few ids are also ordinary Core vocabulary (``health`` is the built-in memory space/domain, ``mail`` the Inbox
source kind, ``archive`` an action and the ``git archive`` subcommand, ``spaces`` a JSON scope field, ``x`` a
single-letter placeholder). They are listed in ``ORDINARY_WORD_IDS`` with a reason; each was shown to produce
false alarms by replaying merged pull requests (see the PR that added this check). The list is deliberately
small: an id is excluded only when the replay shows a real false alarm for it. Ids that name a genuine coupling
(``github``, ``gitlab``, ``recording``, ``imessage``, ``briefing`` and the rest) stay counted.

There is no baseline file: the same ids are counted on both sides, so two parallel PRs never conflict over a
baseline and adding a new extension whose id is an ordinary word fails nobody.

With no base (no ``--base`` and no ``CI_BASE_SHA``) there is nothing to compare and the check passes, like
``voice_package_record.py``: a ``main`` run has no change to hold. An explicit base that does not resolve is an
error, never "no base" (``ratchet_base.resolve``). Exit codes: 0 pass, 1 a count rose, 2 the check could not run.
"""
import argparse
from collections import Counter
from dataclasses import dataclass, field
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ratchet_base  # noqa: E402

CORE_DIR = "server/internal"
EXTENSIONS_DIR = "extensions"
REGISTRY_PREFIX = CORE_DIR + "/modules/all/"

# Official extension ids that are also ordinary words in Core and were shown to produce false alarms in the
# replay of merged pull requests (issue #45033). Every entry needs a concrete reason; do not add an id without
# replay evidence. The replay numbers and examples are in the PR that introduced this check.
ORDINARY_WORD_IDS = {
    # The memory system's built-in health space/domain (work/life/health/general). Replay of 1000 merged PRs
    # showed six PRs adding "health" in memory scene/domain logic with no extension reference; the real Health
    # module coupling uses the healthhost.ModuleID constant, not the literal.
    "health": "Core's built-in memory space/domain name (work/life/health/general), not the Health extension id",
    # The Inbox source/item kind enum (KindMail = "mail") and mail connector vocabulary; Core owns the mail
    # source kind independently of the Mail extension. Replay: #41801 added a Kind comparison.
    "mail": "the Inbox source/item kind and connector family name, not the Mail extension id",
    # The archive action/capability/lane and the `git archive` subcommand. Replay: #42447 added exec.Command("git", "archive", ...).
    "archive": "the archive action/capability and the git archive subcommand, not the Internet Archive extension id",
    # The "spaces" JSON response/scope field and reserved track slug, a generic plural noun. Replay: #42592 added map[string]any{"spaces": ...}.
    "spaces": "the generic spaces JSON scope/response field and reserved slug, not the Spaces extension id",
    # A single-letter placeholder, coordinate axis and test value throughout Core. Replay: #44099 added Text: "x".
    "x": "a single-letter placeholder, coordinate axis and fixture value, not the X extension id",
}

# A Go string/comment tokenizer. Alternation order matters: at each position the longest relevant token is the
# one that matches; comments and strings are consumed whole so their contents never count as code.
_TOKEN_RE = re.compile(
    r"""
    (?P<line_comment>//[^\n]*)
  | (?P<block_comment>/\*.*?\*/)
  | (?P<raw_string>`[^`]*`)
  | (?P<interpreted_string>"(?:\\.|[^"\\\n])*")
  | (?P<rune>'(?:\\.|[^'\\\n])*')
    """,
    re.VERBOSE | re.DOTALL,
)
_GENERATED_RE = re.compile(r"^// Code generated .* DO NOT EDIT\.\s*$", re.MULTILINE)
_SIMPLE_ESCAPES = {
    "a": "\a", "b": "\b", "f": "\f", "n": "\n", "r": "\r",
    "t": "\t", "v": "\v", "\\": "\\", '"': '"', "'": "'",
}
# A source line added by a unified diff hunk: "@@ -a,b +c,d @@".
_HUNK_RE = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")

GIT_TIMEOUT = 60
LS_TREE_CHUNK = 500


class ExtensionNameError(Exception):
    """The check could not run (git failed, or the base could not be read)."""


def extension_ids(root, excluded=ORDINARY_WORD_IDS):
    """The official extension ids: the directory names under extensions/, minus the ordinary-word exclusions."""
    base = Path(root) / EXTENSIONS_DIR
    if not base.is_dir():
        raise ExtensionNameError("extension name ratchet: {0} is missing".format(EXTENSIONS_DIR))
    ids = set()
    for child in sorted(base.iterdir()):
        if child.is_dir() and not child.is_symlink():
            name = child.name
            if name in excluded:
                continue
            ids.add(name)
    if not ids:
        raise ExtensionNameError("extension name ratchet: no extension ids found under {0}".format(EXTENSIONS_DIR))
    return ids


def is_generated(text):
    """True for a generated Go file carrying the standard Code generated ... DO NOT EDIT header."""
    return bool(_GENERATED_RE.search(text[:4096]))


def counted_path(rel):
    """Whether a repo-relative path is one of the non-test Core Go files this check counts.

    The prefix is mandatory: ``merge_base.changed()`` lists every changed path in the repository, and
    without this guard the check would count Go code under ``extensions/`` (an extension naming its own
    id), ``server/cmd`` or ``sdk/go``. Only Core's own ``server/internal`` tree is in scope.
    """
    if not rel.startswith(CORE_DIR + "/"):
        return False
    if not rel.endswith(".go"):
        return False
    if rel.endswith("_test.go"):
        return False
    parts = rel.split("/")
    if "testdata" in parts:
        return False
    if rel.startswith(REGISTRY_PREFIX):
        return False
    return True


def decode_interpreted(inner):
    """Decode the body of a Go interpreted string literal (without its quotes)."""
    out = []
    i, n = 0, len(inner)
    while i < n:
        ch = inner[i]
        if ch != "\\":
            out.append(ch)
            i += 1
            continue
        i += 1
        if i >= n:
            break
        esc = inner[i]
        if esc in _SIMPLE_ESCAPES:
            out.append(_SIMPLE_ESCAPES[esc])
            i += 1
        elif esc == "x" and i + 2 < n:
            try:
                out.append(chr(int(inner[i + 1:i + 3], 16)))
            except ValueError:
                out.append(esc)
            i += 3
        elif esc == "u" and i + 4 < n:
            try:
                out.append(chr(int(inner[i + 1:i + 5], 16)))
            except (ValueError, OverflowError):
                out.append(esc)
            i += 5
        elif esc == "U" and i + 8 < n:
            try:
                out.append(chr(int(inner[i + 1:i + 9], 16)))
            except (ValueError, OverflowError):
                out.append(esc)
            i += 9
        elif "0" <= esc <= "7":
            j = i
            while j < n and j < i + 3 and "0" <= inner[j] <= "7":
                j += 1
            out.append(chr(int(inner[i:j], 8)))
            i = j
        else:
            out.append(esc)
            i += 1
    return "".join(out)


def scan_text(text, ids):
    """Count exact id string literals in one Go source text.

    Returns (counts, hits) where counts is {id: n} and hits is [(id, 1-based line)].
    Comments and runes are skipped; only literals whose decoded value is exactly an id match.
    """
    idset = set(ids)
    counts = Counter()
    hits = []
    for match in _TOKEN_RE.finditer(text):
        kind = match.lastgroup
        if kind == "interpreted_string":
            literal = match.group()
            inner = literal[1:-1]
            value = decode_interpreted(inner) if "\\" in inner else inner
        elif kind == "raw_string":
            value = match.group()[1:-1]
        else:
            continue  # comments and rune literals never count
        if value in idset:
            line = text.count("\n", 0, match.start()) + 1
            counts[value] += 1
            hits.append((value, line))
    return counts, hits


def added_line_numbers(diff_text):
    """The new-side line numbers a unified diff adds (pure; unit tested)."""
    added = set()
    new_line = 0
    for line in diff_text.splitlines():
        hunk = _HUNK_RE.match(line)
        if hunk:
            new_line = int(hunk.group(1))
            continue
        if line.startswith(("+++", "---")):
            continue
        if line.startswith("+"):
            added.add(new_line)
            new_line += 1
        elif line.startswith("-"):
            pass
        else:
            new_line += 1
    return added


def _git(root, args):
    try:
        result = subprocess.run(["git", "-C", str(root), *args], capture_output=True, timeout=GIT_TIMEOUT)
    except subprocess.TimeoutExpired:
        raise ExtensionNameError("git {0} timed out".format(" ".join(args[:3])))
    if result.returncode != 0:
        detail = (result.stderr or result.stdout).decode("utf-8", "replace").strip()
        raise ExtensionNameError("git {0} failed{1}".format(" ".join(args[:3]), ": " + detail if detail else ""))
    return result


@dataclass
class Rise:
    """One id whose total rose, with the new-side occurrences that explain it."""

    extension_id: str
    base_count: int
    head_count: int
    locations: list = field(default_factory=list)  # (path, line, source line text)


def _head_text(root, path):
    """Working-tree text for a path, or None when the file is absent (deleted)."""
    candidate = Path(root) / path
    try:
        if candidate.is_file():
            return candidate.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return None
    return None


def _diff_name_status(root, base, head):
    """Changed (status, old_path, new_path) entries between two commits, renames paired."""
    result = _git(root, ["diff", "--name-status", "-M", "-l0", "-z", base, head, "--", CORE_DIR])
    fields = result.stdout.decode("utf-8", "surrogateescape").split("\0")
    changes = []
    i = 0
    while i < len(fields) and fields[i]:
        status = fields[i]
        code = status[0]
        if code in ("R", "C"):
            old_path, new_path = fields[i + 1], fields[i + 2]
            i += 3
        else:
            old_path = new_path = fields[i + 1]
            i += 2
        changes.append((code, old_path, new_path))
    return changes


def _prefetch_core_blobs(root, base, head):
    """Batch-fetch the base/head Core blobs a blob:none CI checkout is missing.

    In a partial clone (actions/checkout ``filter: blob:none``, fetch-depth 2) the base side's blobs are
    usually absent. Reading them through ``cat-file --batch`` makes the promisor fetch each missing blob in
    its own round trip; a large memory-consolidation PR (hundreds of Core files) blew the 60s git timeout
    that way and crashed with exit 1, indistinguishable from a count rise. A ``git diff --shortstat`` over
    the same path walks both sides' blobs and triggers one batched promisor fetch; after it, the reads below
    are local. This is the only prefetch: no download logic, no retry, no larger timeout.
    """
    _git(root, ["diff", "--shortstat", "--no-renames", base, head, "--", CORE_DIR])


def _batch_blobs(root, rev, paths):
    """{path: text} for the paths that are blobs at rev; missing paths are absent."""
    if not paths:
        return {}
    oid_of = {}
    paths = list(dict.fromkeys(paths))
    for start in range(0, len(paths), LS_TREE_CHUNK):
        chunk = paths[start:start + LS_TREE_CHUNK]
        result = _git(root, ["ls-tree", "-z", "--full-tree", rev, "--", *chunk])
        for record in result.stdout.decode("utf-8", "surrogateescape").split("\0"):
            if not record:
                continue
            meta, _, name = record.partition("\t")
            fields = meta.split()
            if len(fields) == 3 and fields[1] == "blob":
                oid_of[name] = fields[2]
    if not oid_of:
        return {}
    oids = list(dict.fromkeys(oid_of.values()))
    try:
        proc = subprocess.run(["git", "-C", str(root), "cat-file", "--batch"],
                              input=("".join(oid + "\n" for oid in oids)).encode(),
                              capture_output=True, timeout=GIT_TIMEOUT)
    except subprocess.TimeoutExpired:
        # A timeout here must be a check error (exit 2), never an uncaught crash (exit 1) that looks like
        # the extension count rose. _prefetch_core_blobs is what normally prevents the lazy downloads.
        raise ExtensionNameError(
            "git cat-file --batch timed out after {0}s reading {1} blob(s) at {2}; the blob:none checkout "
            "could not fetch them in one batch".format(GIT_TIMEOUT, len(oids), rev))
    if proc.returncode != 0:
        raise ExtensionNameError("git cat-file --batch failed: "
                                + (proc.stderr or b"").decode("utf-8", "replace").strip())
    out = proc.stdout
    blob_by_oid = {}
    at = 0
    for oid in oids:
        nl = out.index(b"\n", at)
        header = out[at:nl].split()
        size = int(header[2])
        blob_by_oid[oid] = out[nl + 1:nl + 1 + size]
        at = nl + 1 + size + 1
    return {path: blob_by_oid[oid].decode("utf-8", "replace")
            for path, oid in oid_of.items() if oid in blob_by_oid}


def compare_revisions(root, base, head, ids):
    """Compare two commits with the shipped counting logic (CI and replay entry point).

    Only files under ``server/internal`` the diff touches are read on each side; every untouched file is
    identical at both revisions and cancels, so the per-id sum is exactly the whole-tree difference.
    Returns ``(rises, changed_count)``.
    """
    changes = _diff_name_status(root, base, head)
    # In a blob:none checkout, batch-fetch the two sides' Core blobs once before any cat-file read, so a
    # large change does not fetch missing blobs one round trip at a time and hit the 60s timeout.
    _prefetch_core_blobs(root, base, head)
    base_paths, head_paths, relevant = set(), set(), []
    for code, old_path, new_path in changes:
        old_counts = counted_path(old_path)
        new_counts = counted_path(new_path)
        if not (old_counts or new_counts):
            continue
        relevant.append((old_path, new_path, old_counts, new_counts))
        if old_counts:
            base_paths.add(old_path)
        if new_counts:
            head_paths.add(new_path)

    base_texts = _batch_blobs(root, base, sorted(base_paths))
    head_texts = _batch_blobs(root, head, sorted(head_paths))

    base_counts = Counter()
    head_counts = Counter()
    head_hits_by_path = {}
    for old_path, new_path, old_counts, new_counts in relevant:
        if old_counts and old_path in base_texts:
            text = base_texts[old_path]
            if not is_generated(text):
                base_counts.update(scan_text(text, ids)[0])
        if new_counts and new_path in head_texts:
            text = head_texts[new_path]
            if is_generated(text):
                continue
            counts, hits = scan_text(text, ids)
            head_counts.update(counts)
            if hits:
                head_hits_by_path[new_path] = (hits, text)

    rises = _rises(root, base, head, ids, base_counts, head_counts, head_hits_by_path)
    return rises, len(relevant)


def compare(root, merge_base, ids):
    """Compare the merge base with the working tree for the touched Core files.

    Returns a list of Rise for ids whose total increased. ``merge_base`` is a
    ``ratchet_base.MergeBase``; its ``changed()``/``texts()`` reuse the shared base reading.
    """
    changed = sorted(p for p in merge_base.changed() if counted_path(p))
    base_texts = merge_base.texts(changed, errors="replace") if changed else {}

    base_counts = Counter()
    head_counts = Counter()
    # path -> (hits, head text) for files present on the working side
    head_hits_by_path = {}

    for path in changed:
        base_text = base_texts.get(path)
        if base_text is not None and not is_generated(base_text):
            base_counts.update(scan_text(base_text, ids)[0])
        head_text = _head_text(root, path)
        if head_text is None:
            continue  # deleted in the change: its head count is zero
        if is_generated(head_text):
            continue
        counts, hits = scan_text(head_text, ids)
        head_counts.update(counts)
        if hits:
            head_hits_by_path[path] = (hits, head_text)

    rises = _rises(root, merge_base.commit, "HEAD", ids, base_counts, head_counts, head_hits_by_path)
    return rises, len(changed)


def _rises(root, base_commit, head_ref, ids, base_counts, head_counts, head_hits_by_path):
    """Build Rise objects for ids whose count grew, attributing added lines on the head side."""
    rises = []
    added_cache = {}
    for extension_id in sorted(set(head_counts) | set(base_counts)):
        base_n = base_counts.get(extension_id, 0)
        head_n = head_counts.get(extension_id, 0)
        if head_n <= base_n:
            continue
        locations = _new_locations(root, base_commit, extension_id, head_hits_by_path, added_cache)
        rises.append(Rise(extension_id, base_n, head_n, locations))
    return rises


def _added_lines(root, commit, path):
    """New-side added line numbers for one path against the base commit; None if unavailable."""
    result = _git(root, ["diff", "--unified=0", "--no-color", commit, "--", path])
    return added_line_numbers(result.stdout.decode("utf-8", "replace"))


def _new_locations(root, commit, extension_id, hits_by_path, added_cache):
    """The added occurrences of one id.

    ``hits_by_path`` maps path to ``(hits, head_text)``. For a tracked file the unified diff names the
    added new-side lines, so only those are reported. A file absent from the base (new) has no diff
    attribution; every occurrence in it is new. If attribution yields nothing for a file that clearly
    contains the id, fall back to all its occurrences rather than hide the cause of the rise.
    ``added_cache`` memoizes each path's added lines.
    """
    locations = []
    for path in sorted(hits_by_path):
        hits, text = hits_by_path[path]
        id_lines = [line for value, line in hits if value == extension_id]
        if not id_lines:
            continue
        if path not in added_cache:
            added_cache[path] = _added_lines(root, commit, path)
        added = added_cache[path]
        if added:
            chosen = [line for line in id_lines if line in added] or id_lines
        else:
            chosen = id_lines  # new file: every occurrence is added
        source_lines = text.splitlines()
        for line in chosen:
            snippet = source_lines[line - 1].strip() if 0 < line <= len(source_lines) else ""
            locations.append((path, line, snippet[:160]))
    return locations


def render(rises, base_label):
    """Human-readable failure lines naming the id, the added files/lines and what to do."""
    lines = []
    for rise in rises:
        lines.append(
            "extension name ratchet: official extension id {0!r} is named {1} time(s) in non-test Core code, "
            "up from {2} at the merge base {3}; each id's total may only stay or fall (issue #45033)".format(
                rise.extension_id, rise.head_count, rise.base_count, base_label))
        if rise.locations:
            for path, line, snippet in rise.locations[:20]:
                lines.append("  {0}:{1}: {2}".format(path, line, snippet))
            if len(rise.locations) > 20:
                lines.append("  ... and {0} more added occurrence(s)".format(len(rise.locations) - 20))
        else:
            lines.append("  (the rise is in a changed file; run the scanner with --print to list it)")
        lines.append(
            "  Fix: do not add the extension id as a Core string literal. Reach the extension through the "
            "extension/module registry or a generic seam, or move the extension-specific logic into "
            "extensions/{0}/. If this literal is genuinely unrelated ordinary Core vocabulary, add the id to "
            "ORDINARY_WORD_IDS with replay evidence and a reason in a SEPARATE PR that merges first: CI runs the "
            "merge-base copy of this checker, so editing the list in this same PR does not change the check that "
            "blocks it.".format(rise.extension_id))
    return lines


def check(root, base=None, env=None, head=None):
    """Return failure lines; an empty list means the check passes.

    With ``head`` given (a commit), compare that revision against the resolved base with the shipped
    revision logic; this is the CI/replay entry and needs no working tree. Without ``head``, compare the
    merge base with the working tree (local check-fast). None base means nothing to compare.
    """
    merge_base = ratchet_base.resolve(root, base, env)
    if merge_base is None:
        print("extension name ratchet: no base to compare (no --base/CI_BASE_SHA); nothing to check")
        return []
    ids = extension_ids(root)
    if head:
        rises, changed_files = compare_revisions(root, merge_base.commit, head, ids)
        label = merge_base.label + ".." + str(head)[:12]
    else:
        rises, changed_files = compare(root, merge_base, ids)
        label = merge_base.label
    if not rises:
        print("extension name ratchet: {0} extension id(s) compared across {1} changed Core file(s) against "
              "{2}; no id rose".format(len(ids), changed_files, label))
        return []
    return render(rises, label)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(ratchet_base.source_root(__file__)),
                        help="repository root (default: this checkout)")
    parser.add_argument("--base", help="base ref (default: CI_BASE_SHA); the merge base is compared")
    parser.add_argument("--head", help="head commit to compare against the base (CI/replay); default: working tree")
    parser.add_argument("--print", action="store_true", help="print the current per-id counts and exit")
    args = parser.parse_args(argv)
    try:
        if args.print:
            ids = extension_ids(args.root)
            counts = Counter()
            for path in (Path(args.root) / CORE_DIR).rglob("*.go"):
                rel = path.relative_to(args.root).as_posix()
                if not counted_path(rel):
                    continue
                text = path.read_text(encoding="utf-8", errors="replace")
                if is_generated(text):
                    continue
                c, _ = scan_text(text, ids)
                counts.update(c)
            for extension_id, n in sorted(counts.items()):
                print("{0:4d}  {1}".format(n, extension_id))
            return 0
        problems = check(args.root, args.base, head=args.head)
    except (ExtensionNameError, ratchet_base.BaseError, OSError, ValueError) as error:
        print("extension name ratchet: {0}".format(error), file=sys.stderr)
        return 2
    if problems:
        print("\n".join(problems), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
