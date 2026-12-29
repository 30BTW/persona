#!/usr/bin/env python3
"""Sync the canonical cross-client UX invariants block into colocated REVIEW.md files (#39657 step 2).

``docs/review/ux-invariants.md`` is the single editable source for all shared UX invariants, R4-R5 and
review boundaries. The block between the ``persona-ux-invariants`` markers is copied byte-for-byte into every
client and server UI-projection ``REVIEW.md`` that carries the controlled block. Everything outside a
target's markers (the platform-specific rules and any handwritten notes) is preserved untouched, at the
byte level: CRLF/LF bytes outside the block and blank lines are never normalized or removed.

    python3 scripts/hooks/sync_review_ux.py --check   # exit 1 when any block is missing, drifted or malformed
    python3 scripts/hooks/sync_review_ux.py --write     # insert/refresh every managed block, idempotently

The marker protocol is strict. In the source and every target the markers must each occupy a line by
themselves, in the order BEGIN then END, with exactly one pair. Any extra, reversed, unmatched or
non-exclusive marker line makes the file malformed: ``--check`` reports it and ``--write`` refuses the
whole run before touching any file, so a handwritten section can never be swallowed by a fuzzy match.

The script is pure standard library and never writes outside the managed REVIEW.md targets. It refuses to
manage files under the directory names Code Review skips for subdirectory REVIEW.md files (matched as a
whole segment at any depth, case-insensitively, per
https://code.claude.com/docs/en/code-review-customize#when-a-subdirectory-review-md-doesnt-apply), plus a
small set of local build/output trees.
"""
from __future__ import annotations

import argparse
import sys
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SOURCE_REL = Path("docs/review/ux-invariants.md")

BEGIN = "<!-- BEGIN persona-ux-invariants -->"
END = "<!-- END persona-ux-invariants -->"
BEGIN_B = BEGIN.encode("utf-8")
END_B = END.encode("utf-8")
PROTOCOL_NAME = b"persona-ux-invariants"

# Every surface that receives the shared block. Entries are repository-relative paths; each must be a
# real UX surface (verified before adding) and live outside EXCLUDED_DIR_PARTS.
TARGETS = (
    "web/REVIEW.md",
    "apple/REVIEW.md",
    "android/REVIEW.md",
    "harmony/REVIEW.md",
    "desktop/REVIEW.md",
    "browser-extension/REVIEW.md",
    "site/REVIEW.md",
    # Server UI projections: these packages decide the cards, placements and navigation every client
    # renders, so the same invariants apply at the projection source.
    "server/internal/linktray/REVIEW.md",
    "server/internal/assistant/uiplacements/REVIEW.md",
    "server/internal/assistant/navprefs/REVIEW.md",
)

# Directory names Code Review skips when looking for subdirectory REVIEW.md files. The documentation
# states that each name matches a whole subdirectory name at any depth, ignoring case (so ``Tests``
# matches but ``integration-tests`` does not). Kept as the lower-cased canonical set; do not add names
# here unless the upstream list changes.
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

# Additional local dependency/build/output/tool trees this repository never governs. These are not part
# of the upstream Code Review list but are equally unsafe places for a managed REVIEW.md.
EXTRA_EXCLUDED_DIR_PARTS = frozenset({
    ".git", "dist", "build", "target", "__pycache__", ".gradle", ".idea", ".vscode",
})

EXCLUDED_DIR_PARTS = OFFICIAL_EXCLUDED_DIR_PARTS | EXTRA_EXCLUDED_DIR_PARTS


class SyncError(RuntimeError):
    pass


@dataclass(frozen=True)
class LineRecord:
    """One physical line: ``content`` excludes its LF (and a preceding CR for CRLF); ``start``/``end``
    are byte offsets of the whole line including the line terminator."""

    content: bytes
    start: int
    end: int


@dataclass(frozen=True)
class MarkerInfo:
    status: str  # "absent" | "valid" | "malformed"
    reason: str | None = None
    # Byte span of the controlled block, from the first BEGIN marker byte to the last END marker byte.
    span: tuple[int, int] | None = None


def is_excluded(rel: str | Path) -> bool:
    """True when any directory segment is an excluded name.

    Mirrors Code Review semantics: a name matches a whole directory segment at any depth and ignores
    case. The final ``REVIEW.md`` file-name segment is not treated as a directory.
    """
    parts = Path(rel).parts
    if parts and parts[-1].lower() == "review.md":
        parts = parts[:-1]
    return any(part.lower() in EXCLUDED_DIR_PARTS for part in parts)


def _physical_lines(data: bytes) -> list[LineRecord]:
    """Split on LF only, retaining byte offsets so original bytes can be sliced back untouched."""
    lines: list[LineRecord] = []
    start = 0
    for index, byte in enumerate(data):
        if byte == 0x0A:  # LF
            raw = data[start:index]
            content = raw[:-1] if raw.endswith(b"\r") else raw
            lines.append(LineRecord(content=content, start=start, end=index + 1))
            start = index + 1
    if start < len(data):
        raw = data[start:]
        content = raw[:-1] if raw.endswith(b"\r") else raw
        lines.append(LineRecord(content=content, start=start, end=len(data)))
    return lines


def analyze_markers(data: bytes) -> MarkerInfo:
    """Validate the marker protocol in ``data`` strictly.

    Returns ``absent`` when no marker line exists, ``valid`` with the block span for exactly one
    BEGIN/END pair in order, and ``malformed`` with a human-readable reason otherwise. Marker lines
    must be exclusive (the line content is exactly the marker, apart from its CR/LF ending).
    """
    exact: list[tuple[str, int, int, int]] = []  # kind, 1-based line, marker start, marker end
    malformed: list[str] = []
    for line_no, line in enumerate(_physical_lines(data), start=1):
        content = line.content
        if content == BEGIN_B:
            exact.append(("BEGIN", line_no, line.start, line.start + len(content)))
        elif content == END_B:
            exact.append(("END", line_no, line.start, line.start + len(content)))
        elif PROTOCOL_NAME in content and (b"BEGIN" in content or b"END" in content):
            # A marker-shaped line that is not the exact exclusive marker (trailing text, indentation,
            # truncation, ...) must never be silently matched by a fuzzy regex.
            malformed.append(f"line {line_no} is not an exclusive marker line")

    if malformed:
        return MarkerInfo("malformed", "; ".join(malformed))

    if not exact:
        return MarkerInfo("absent")

    sequence = [kind for kind, *_ in exact]
    if len(exact) != 2 or sequence != ["BEGIN", "END"]:
        detail = ", ".join(f"{kind} at line {line_no}" for kind, line_no, _, _ in exact)
        return MarkerInfo(
            "malformed",
            f"expected exactly one BEGIN followed by one END marker line, found {detail}",
        )

    _begin_kind, _begin_line, begin_start, _ = exact[0]
    _end_kind, _end_line, _end_start, end_end = exact[1]
    return MarkerInfo("valid", span=(begin_start, end_end))


def _read_utf8_bytes(path: Path, rel: str) -> bytes:
    try:
        data = path.read_bytes()
    except OSError as exc:
        raise SyncError(f"cannot read {rel}: {exc}") from exc
    if b"\x00" in data:
        raise SyncError(f"{rel}: contains a NUL byte")
    try:
        data.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise SyncError(f"{rel}: not valid UTF-8: {exc}") from exc
    return data


def source_block(root: Path = ROOT) -> bytes:
    """The canonical block bytes (markers included) read from the single source document."""
    rel = SOURCE_REL.as_posix()
    path = root / SOURCE_REL
    data = _read_utf8_bytes(path, rel)
    info = analyze_markers(data)
    if info.status != "valid" or info.span is None:
        raise SyncError(f"{rel}: {info.reason or 'expected exactly one controlled block'}")
    return data[info.span[0]:info.span[1]]


def _h1_line(lines: list[LineRecord]) -> int | None:
    """Index of the first ATX H1 line (``# `` at line start, exactly as the historical insertion)."""
    for index, line in enumerate(lines):
        if line.content.startswith(b"# "):
            return index
    return None


def _eol_of_line(data: bytes, line: LineRecord) -> bytes:
    """Return the EOL style of a physical line (CRLF when its terminator is CRLF, else LF)."""
    if line.end - line.start >= 2 and data[line.end - 2:line.end] == b"\r\n":
        return b"\r\n"
    return b"\n"


def _boundary_lead(prefix: bytes, lead: bytes, eol: bytes) -> bytes:
    """Make sure the bytes immediately before the block end with LF.

    Every original byte is kept: when the prefix already ends in LF nothing is added; a bare CR at
    the boundary is completed to CRLF by adding LF; any other unterminated boundary line gets the
    file EOL. The block's BEGIN marker must never share a line with preceding bytes.
    """
    head = prefix + lead
    if not head or head.endswith(b"\n"):
        return lead
    if head.endswith(b"\r"):
        return lead + b"\n"
    return lead + eol


def _insert_without_h1(data: bytes, lines: list[LineRecord], block: bytes) -> bytes:
    """Insert the block at the top, after any leading blank lines, never dropping bytes."""
    eol = b"\r\n" if b"\r\n" in data else b"\n"
    first_content = 0
    while first_content < len(lines) and lines[first_content].content == b"":
        first_content += 1
    # Offset just past the last leading blank line (0 when the file starts with content).
    pos = 0 if first_content == 0 else lines[first_content - 1].end
    prefix = data[:pos]
    suffix = data[pos:]
    lead = _boundary_lead(prefix, b"", eol)
    post = eol
    if suffix:
        post += eol
    return prefix + lead + block + post + suffix


def insert_block(data: bytes, block: bytes) -> bytes:
    """Insert ``block`` after the first H1 and its following blank run, preserving every byte.

    All original bytes survive in order; only separator bytes are added. The block is always placed
    at a line boundary: the byte immediately before BEGIN is LF (or the block starts at offset 0),
    and an EOL terminates the END marker line. This keeps the result analyzable and idempotent on
    the next run even for CRLF files, blank-only files and files whose last blank line is a bare CR.
    Files without an H1 get the block after any leading blank run (or prepended when they start with
    content).
    """
    lines = _physical_lines(data)
    h1_index = _h1_line(lines)
    if h1_index is None:
        return _insert_without_h1(data, lines, block)

    h1 = lines[h1_index]
    eol = _eol_of_line(data, h1)

    # Consume the run of blank lines directly under the H1 by moving the insertion point past them;
    # those bytes stay in the prefix and are preserved verbatim.
    insert_after = h1_index
    while insert_after + 1 < len(lines) and lines[insert_after + 1].content == b"":
        insert_after += 1
    pos = lines[insert_after].end
    prefix = data[:pos]
    suffix = data[pos:]

    if insert_after == h1_index:
        if prefix.endswith(b"\n"):
            # The H1 line is terminated: add one EOL to create the blank separator line.
            lead = eol
        else:
            # The H1 is the final unterminated line: terminate it, then add the blank line.
            lead = eol + eol
    else:
        # A blank line already sits between the H1 and the insertion point (preserved in prefix).
        lead = b""

    lead = _boundary_lead(prefix, lead, eol)

    # Terminate the END marker line and separate it from the (non-blank) suffix content.
    post = eol
    if suffix:
        post += eol
    return prefix + lead + block + post + suffix


def apply_block(data: bytes, block: bytes) -> bytes:
    """Replace a valid block span, or insert the block when the file has no markers."""
    info = analyze_markers(data)
    if info.status == "malformed":
        raise SyncError(info.reason or "malformed marker block")
    if info.status == "absent":
        return insert_block(data, block)
    assert info.span is not None
    begin_start, end_end = info.span
    return data[:begin_start] + block + data[end_end:]


def _validate_targets(targets: tuple[str, ...]) -> list[str]:
    problems: list[str] = []
    for rel in targets:
        if is_excluded(rel):
            problems.append(f"managed target {rel} is inside an excluded directory")
    return problems


def check(root: Path = ROOT, targets: tuple[str, ...] = TARGETS) -> list[str]:
    """Return the list of drift/missing/malformed problems (empty when every target is in sync)."""
    problems = _validate_targets(targets)
    try:
        canonical = source_block(root)
    except SyncError as exc:
        return problems + [str(exc)]
    for rel in targets:
        path = root / rel
        if is_excluded(rel):
            # Already reported by _validate_targets.
            continue
        if not path.is_file():
            problems.append(f"{rel}: missing managed REVIEW.md (run sync_review_ux.py --write)")
            continue
        if path.is_symlink():
            problems.append(f"{rel}: REVIEW.md must be a regular file, not a symlink")
            continue
        try:
            data = _read_utf8_bytes(path, rel)
        except SyncError as exc:
            problems.append(str(exc))
            continue
        info = analyze_markers(data)
        if info.status == "malformed":
            problems.append(
                f"{rel}: malformed persona-ux-invariants markers ({info.reason}); "
                "fix the marker lines by hand before running --write"
            )
        elif info.status == "absent":
            problems.append(f"{rel}: missing the {BEGIN} ... {END} block")
        else:
            assert info.span is not None
            current = data[info.span[0]:info.span[1]]
            if current != canonical:
                problems.append(f"{rel}: UX block is drifted from {SOURCE_REL} (run sync_review_ux.py --write)")
    return problems


def plan_write(root: Path = ROOT, targets: tuple[str, ...] = TARGETS,
               canonical: bytes | None = None) -> list[tuple[Path, bytes]]:
    """Validate every target and compute its new bytes without writing anything.

    Raises SyncError on the first invalid target; because all planning happens before any write, an
    anomaly never leaves a partially repaired tree.
    """
    problems = _validate_targets(targets)
    if problems:
        raise SyncError("; ".join(problems))
    if canonical is None:
        canonical = source_block(root)
    plans: list[tuple[Path, bytes]] = []
    for rel in targets:
        path = root / rel
        if not path.is_file():
            raise SyncError(f"{rel}: target REVIEW.md does not exist; author it before syncing")
        if path.is_symlink():
            raise SyncError(f"{rel}: refusing to write through a symlink")
        data = _read_utf8_bytes(path, rel)
        info = analyze_markers(data)
        if info.status == "malformed":
            raise SyncError(
                f"{rel}: refusing to write malformed persona-ux-invariants markers ({info.reason}); "
                "repair the marker lines by hand first"
            )
        if info.status == "valid":
            assert info.span is not None
            current = data[info.span[0]:info.span[1]]
            if current == canonical:
                continue
        updated = apply_block(data, canonical)
        if updated != data:
            plans.append((path, updated))
    return plans


def write(root: Path = ROOT, targets: tuple[str, ...] = TARGETS) -> list[str]:
    """Insert or refresh every managed block; return the paths whose content changed."""
    canonical = source_block(root)
    plans = plan_write(root, targets, canonical)
    changed: list[str] = []
    for path, updated in plans:
        path.write_bytes(updated)
        changed.append(path.relative_to(root).as_posix())
    return changed


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--check", action="store_true", help="verify zero drift")
    mode.add_argument("--write", action="store_true", help="write canonical blocks")
    parser.add_argument("--root", default=str(ROOT), help="repository root (tests)")
    args = parser.parse_args(argv)
    root = Path(args.root)
    if args.check:
        problems = check(root)
        if problems:
            for problem in problems:
                print(f"sync_review_ux: {problem}", file=sys.stderr)
            return 1
        print(f"sync_review_ux: {len(TARGETS)} REVIEW.md targets in sync with {SOURCE_REL}")
        return 0
    changed = write(root)
    if changed:
        print("sync_review_ux: updated " + ", ".join(changed))
    else:
        print("sync_review_ux: all managed blocks already in sync")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
