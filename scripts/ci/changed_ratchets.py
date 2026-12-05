#!/usr/bin/env python3
"""What main's per-file ratchets will say about the files a change touches once it merges (#7977).

scripts/ci/guards.sh fails when a Go test file has more fixed time.Sleep calls than scripts/ci/sleep_baseline.json
allows (sleep_ratchet.py), a web/src file more hard-coded px font sizes than scripts/ci/web_font_baseline.json
allows (web_font_ratchet.py), more everyday-copy violations than scripts/ci/everyday_copy_baseline.json allows, or a doc
more lines in Chinese, Japanese or Korean than scripts/ci/docs_english_baseline.json allows (docs_english_ratchet.py). Those scan the whole tree: seconds, and a failure in any file. This reads only the files
the change touches and the baseline entries it edits, from Git objects, as the merge leaves them: the change's version,
merged three ways (git merge-file) with the base's where the base changed the file too. No checkout is needed. Each
ratchet's own counting and messages apply, and only what the merge adds is reported. A count ratchet fails only when a
count rises (docs/operations/testing.md, "Count ratchets"), so a merge is refused only when a file ends further above
its baseline than the base has it: a file under its baseline merges, as the checkers pass it. A file the base already
has above its baseline is the base's failure, unless the change moves it further. A file the two sides change in
conflicting ways is left to the merge itself, which refuses it. Holding a changed file to its count at the base, as
the checkers do with --base, is not done here: a change that raises a count back into the room a fall left under the
baseline merges.

A Go test file the change adds under a review-round name (`*_review8_test.go`, `*_r6_fix_test.go`) is refused (#22918).

Every other count baseline the change edits is held to never rising (#22564): any file with "baseline" in its name
(.json or .txt), the prompt sizes and Android lint's baseline, read as counts by baseline_counts below. No entry may
rise and no new entry, line or list item may appear; a renamed source file keeps its entry, and new entries keyed by a
path may take only what other paths' entries of the same metric gave up in the same change (a split or a move). A
metric the file never had (a new count kept per path, {"<path>": {"<new metric>": n}}) is a new ratchet and starts free. The
prompt sizes keep their own rule: the pieces' total and each role's fixed prefix never grow (docs/assistant/prompts.md).
Lowering or removing entries is always allowed, and so is a new baseline file (a new ratchet).

scripts/hooks/merge-pr.sh runs it before merging, with its trusted copy of this script and of the ratchets:

  python3 scripts/ci/changed_ratchets.py --base <base sha> --head <head sha> [--root <repository>]

Exit codes: 0 the merge adds no ratchet failure, 1 it adds one (a line per file), 2 the check could not run.
"""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import sleep_ratchet  # noqa: E402
import web_font_ratchet  # noqa: E402
import everyday_copy_ratchet  # noqa: E402
import docs_english_ratchet  # noqa: E402
import wire_types_ratchet  # noqa: E402

GIT_TIMEOUT = 120  # seconds for one git command; a large change lists and reads its files in a few
LS_TREE_CHUNK = 500  # paths per git ls-tree call, well under any command-line limit
CONFLICT = object()  # a file the two sides change in ways a merge cannot combine


class CheckError(Exception):
    """The check could not be run: git failed, or a baseline is malformed."""


class Ratchet:
    """One per-file ratchet: which files it counts, how, its baseline, and its own messages."""

    def __init__(self, name, baseline, covers, count, parse, violations, errors, decode, raised=None):
        self.name = name
        self.baseline = baseline
        self.covers = covers
        self.count = count
        self.parse = parse
        self.violations = violations
        self.errors = errors
        self.decode = decode
        self.raised = raised


def _sleep_covers(path):
    """The files sleep_ratchet.scan counts: _test.go files under its roots, outside .git directories."""
    parts = path.split("/")
    return (any(path.startswith(root + "/") for root in sleep_ratchet.ROOTS) and parts[-1].endswith("_test.go")
            and ".git" not in parts[:-1])


def _font_covers(path):
    """The files web_font_ratchet.scan counts: sources under web/src, tests and node_modules excluded."""
    parts = path.split("/")
    return (path.startswith(web_font_ratchet.SOURCE + "/") and os.path.splitext(path)[1] in web_font_ratchet.SUFFIXES
            and not web_font_ratchet.is_test(parts[-1]) and "node_modules" not in parts)


def _docs_covers(path):
    """The files docs_english_ratchet.scan counts: Markdown under docs/, docs/archive/ left out."""
    return docs_english_ratchet.covers(path)


def _copy_covers(path):
    """The files everyday_copy_ratchet.scan counts: everyday web sources and locale values, with its explicit allowlist."""
    return everyday_copy_ratchet.covers(path)


RATCHETS = (
    Ratchet("fixed sleeps", sleep_ratchet.BASELINE_REL, _sleep_covers, sleep_ratchet.count_sleeps,
            sleep_ratchet.parse_baseline, sleep_ratchet.count_violations, sleep_ratchet.SleepError,
            lambda data: data.decode("utf-8", "backslashreplace"), raised=sleep_ratchet.raised_against),
    # The font ratchet has no never-raise check against an earlier commit, so none is applied here either.
    Ratchet("web font sizes", web_font_ratchet.BASELINE_REL, _font_covers, web_font_ratchet.count_sizes,
            web_font_ratchet.parse_baseline, web_font_ratchet.violations, web_font_ratchet.FontError,
            lambda data: data.decode("utf-8", "replace")),
    Ratchet("everyday web copy", everyday_copy_ratchet.BASELINE_REL, _copy_covers,
            everyday_copy_ratchet.count_findings, everyday_copy_ratchet.parse_baseline,
            everyday_copy_ratchet.violations, everyday_copy_ratchet.CopyError,
            lambda data: data.decode("utf-8", "replace"), raised=everyday_copy_ratchet.raised_against),
    # Docs are English only (#23256): a doc the change leaves with more CJK lines than its baseline is refused. The
    # baseline itself never rising is the generic baseline check below (baseline_raises).
    Ratchet("docs English only", docs_english_ratchet.BASELINE_REL, _docs_covers, docs_english_ratchet.count_lines,
            docs_english_ratchet.parse_baseline, docs_english_ratchet.violations, docs_english_ratchet.DocsEnglishError,
            lambda data: data.decode("utf-8", "replace")),
)


class Repository:
    """Read-only Git access: changed paths, blobs and three-way merges of single files."""

    def __init__(self, root):
        self.root = str(root)
        self.cache = {}

    def run(self, args, data=None):
        try:
            result = subprocess.run(["git", "-C", self.root] + args, input=data, capture_output=True,
                                    timeout=GIT_TIMEOUT)
        except subprocess.TimeoutExpired:
            raise CheckError("changed ratchets: git {0} timed out".format(" ".join(args[:3])))
        if result.returncode:
            detail = result.stderr.decode("utf-8", "replace").strip()
            raise CheckError("changed ratchets: git {0} failed{1}".format(" ".join(args[:3]),
                                                                           ": " + detail if detail else ""))
        return result.stdout

    def commit(self, rev):
        return self.run(["rev-parse", "--verify", "--quiet", "--end-of-options", rev + "^{commit}"]).decode().strip()

    def merge_base(self, base, head):
        return self.run(["merge-base", base, head]).decode().strip()

    def changed(self, old, new):
        """Paths that differ between two commits, each side of a rename on its own."""
        out = self.run(["diff", "--name-only", "--no-renames", "-z", old, new, "--"])
        return [name for name in out.decode("utf-8", "surrogateescape").split("\0") if name]

    def renames(self, old, new):
        """{new path: old path} for the files git's rename detection sees as moved between two commits."""
        out = self.run(["diff", "--name-status", "-M", "-z", old, new, "--"])
        fields = out.decode("utf-8", "surrogateescape").split("\0")
        moved, at = {}, 0
        while at < len(fields) and fields[at]:
            if fields[at].startswith(("R", "C")):
                if fields[at].startswith("R"):
                    moved[fields[at + 2]] = fields[at + 1]
                at += 3
            else:
                at += 2
        return moved

    def blobs(self, rev, paths):
        """{path: bytes} for the paths that are files at rev; a path that is absent or not a file is missing."""
        wanted = [path for path in paths if (rev, path) not in self.cache]
        oids = {}
        for start in range(0, len(wanted), LS_TREE_CHUNK):
            chunk = wanted[start:start + LS_TREE_CHUNK]
            out = self.run(["ls-tree", "-r", "-z", "--full-tree", rev, "--"] + chunk)
            for record in out.decode("utf-8", "surrogateescape").split("\0"):
                if not record:
                    continue
                meta, path = record.split("\t", 1)
                _, kind, oid = meta.split(" ")
                if kind == "blob":
                    oids[path] = oid
        if oids:
            contents = self._cat(list(oids.values()))
            for path, oid in oids.items():
                self.cache[(rev, path)] = contents[oid]
        for path in wanted:
            self.cache.setdefault((rev, path), None)
        return {path: self.cache[(rev, path)] for path in paths if self.cache[(rev, path)] is not None}

    def _cat(self, oids):
        """{oid: bytes} through one git cat-file --batch."""
        unique = list(dict.fromkeys(oids))
        out = self.run(["cat-file", "--batch"], data="".join(oid + "\n" for oid in unique).encode())
        contents, at = {}, 0
        for oid in unique:
            end = out.index(b"\n", at)
            header = out[at:end].split()
            if len(header) != 3 or header[1] != b"blob":
                raise CheckError("changed ratchets: git cat-file could not read blob {0}".format(oid))
            size = int(header[2])
            contents[oid] = out[end + 1:end + 1 + size]
            at = end + 1 + size + 1  # the content, then the newline cat-file adds after it
        return contents

    def merged(self, path, ancestor, ours, theirs):
        """The file as the merge leaves it: bytes, None when the merge removes it, or CONFLICT."""
        if ours == theirs or ancestor == theirs:
            return ours
        if ancestor == ours:
            return theirs
        if None in (ancestor, ours, theirs):
            return CONFLICT  # added on both sides, or changed on one and removed on the other
        with tempfile.TemporaryDirectory(prefix="changed-ratchets-") as temp:
            names = []
            for label, data in (("ours", ours), ("base", ancestor), ("theirs", theirs)):
                name = os.path.join(temp, label)
                with open(name, "wb") as out:
                    out.write(data)
                names.append(name)
            try:
                result = subprocess.run(["git", "merge-file", "-p", "--quiet"] + names, capture_output=True,
                                        timeout=GIT_TIMEOUT)
            except subprocess.TimeoutExpired:
                raise CheckError("changed ratchets: git merge-file timed out on " + path)
        # The exit status is the number of conflicts; a negative one (shown as 255 or more) is an error.
        if result.returncode == 0:
            return result.stdout
        if 0 < result.returncode < 128:
            return CONFLICT
        raise CheckError("changed ratchets: git merge-file failed on {0}: {1}".format(
            path, result.stderr.decode("utf-8", "replace").strip()))


class Change:
    """A head to merge onto a base, with the paths each side changed since their merge base."""

    def __init__(self, repo, base, head):
        self.repo = repo
        self.base = repo.commit(base)
        self.head = repo.commit(head)
        self.ancestor = repo.merge_base(self.base, self.head)
        self.touched = repo.changed(self.ancestor, self.head)
        self.moved_on = set(repo.changed(self.ancestor, self.base))

    def as_merged(self, paths):
        """{path: bytes, None or CONFLICT} for each path, as the merge of head onto base leaves it."""
        theirs = self.repo.blobs(self.head, paths)
        ours = self.repo.blobs(self.base, paths)
        both = [path for path in paths if path in self.moved_on]
        ancestor = self.repo.blobs(self.ancestor, both)
        result = {}
        for path in paths:
            if path in self.moved_on:
                result[path] = self.repo.merged(path, ancestor.get(path), ours.get(path), theirs.get(path))
            else:
                result[path] = theirs.get(path)
        return result


def worse(got, allowed, base_got, base_allowed):
    """Whether a file ends further above its baseline than the base has it. Under the baseline is never worse."""
    delta, base_delta = got - allowed, base_got - base_allowed
    return delta > max(base_delta, 0)


def ratchet_failures(change, ratchet):
    """(failure lines, notes) for one ratchet on the files the change touches and the entries it edits."""
    rel = ratchet.baseline
    base_text = change.repo.blobs(change.base, [rel]).get(rel)
    if base_text is None:
        return [], []  # the base has no such ratchet
    merged_text = change.as_merged([rel])[rel]
    if merged_text is CONFLICT:
        return [], ["{0}: conflicts with the base; {1} not checked".format(rel, ratchet.name)]
    if merged_text is None:
        return ["{0}: the merge removes the {1} baseline".format(rel, ratchet.name)], []
    try:
        base_counts = ratchet.parse(ratchet.decode(base_text), change.base[:12] + ":" + rel)
        merged_counts = ratchet.parse(ratchet.decode(merged_text), "the merge's " + rel)
        texts = change.repo.blobs(change.head, [rel])
        head_counts = ratchet.parse(ratchet.decode(texts[rel]), change.head[:12] + ":" + rel) if rel in texts else {}
        texts = change.repo.blobs(change.ancestor, [rel])
        ancestor_counts = (ratchet.parse(ratchet.decode(texts[rel]), change.ancestor[:12] + ":" + rel)
                           if rel in texts else {})
    except ratchet.errors as error:
        raise CheckError(str(error))
    edited = {path for path in set(head_counts) | set(ancestor_counts)
              if head_counts.get(path, 0) != ancestor_counts.get(path, 0)}
    paths = sorted({path for path in change.touched if ratchet.covers(path)} | edited)
    merged = change.as_merged(paths)
    base_files = change.repo.blobs(change.base, paths)
    failures, notes = [], []
    for path in paths:
        text = merged[path]
        if text is CONFLICT:
            notes.append("{0}: conflicts with the base; {1} not checked".format(path, ratchet.name))
            continue
        counted = ratchet.covers(path)
        got = ratchet.count(ratchet.decode(text)) if counted and text is not None else 0
        allowed = merged_counts.get(path, 0)
        base_got = ratchet.count(ratchet.decode(base_files[path])) if counted and path in base_files else 0
        if worse(got, allowed, base_got, base_counts.get(path, 0)):
            failures.extend(ratchet.violations({path: got}, {path: allowed}))
    if ratchet.raised:
        current = {path: merged_counts[path] for path in sorted(edited) if path in merged_counts}
        # A file the change only moved keeps the entry it had (sleep_ratchet.carry_renames): moving is no raise.
        moved = {new: old for new, old in change.repo.renames(change.base, change.head).items()
                 if ratchet.covers(new) and ratchet.covers(old)}
        failures.extend(ratchet.raised(current, sleep_ratchet.carry_renames(base_counts, moved), change.base[:12]))
    return failures, notes


def global_failures(change):
    """Failure lines for the wire types baseline: a global count baseline has no files to count here (the counter
    needs Go), so the merge is held to what it can check from Git alone, that the baseline never rises."""
    rel = wire_types_ratchet.BASELINE_REL
    base_text = change.repo.blobs(change.base, [rel]).get(rel)
    if base_text is None or rel not in change.touched:
        return [], []
    merged = change.as_merged([rel])[rel]
    if merged is CONFLICT:
        return [], ["{0}: conflicts with the base; wire types not checked".format(rel)]
    if merged is None:
        return ["{0}: the merge removes the wire types baseline".format(rel)], []
    try:
        previous = wire_types_ratchet.parse_baseline(base_text.decode("utf-8"), change.base[:12] + ":" + rel)
        candidate = wire_types_ratchet.parse_baseline(merged.decode("utf-8"), "the merge's " + rel)
    except wire_types_ratchet.WireTypesError as error:
        raise CheckError(str(error))
    return (wire_types_ratchet.raised_against(candidate[0], previous[0], change.base[:12], candidate[2], previous[2])
            + wire_types_ratchet.exceptions_grow(candidate[0], candidate[1], previous[0], previous[1], change.base[:12])), []


# Go test files named for the review round that added them, not for what they test (#22918): a file per round, next to
# the feature's own, left the same scenario tested in several places (73 such files were folded back in 12-2026). A new
# one is refused; the files the tree has stay. A segment of the name before _test.go: reviewN, roundN, rN_fix,
# adversarial (with _rN), final_audit / final_review / final_round, hardening, regression, gaps, fix. A feature's own
# name (project_review, supervise_review_cards) is none of them.
ROUND_NAME = re.compile(r"(?:^|_)(review\d+|round\d+|r\d+_fix|adversarial(?:_r\d+)?|final_(?:audit|review|round)|hardening"
                        r"|regression|gaps|fix)(?=_|$)")


def round_name(path):
    """The review-round part of a Go test file's name, None for any other path."""
    name = path.rsplit("/", 1)[-1]
    if not name.endswith("_test.go"):
        return None
    found = ROUND_NAME.search(name[:-len("_test.go")])
    return found.group(1) if found else None


def round_files(change):
    """Failure lines for the Go test files the change adds (or renames to) under a review-round name: absent where the
    branch started and on the base, present at the head."""
    named = [path for path in change.touched if round_name(path)]
    if not named:
        return [], []
    head = change.repo.blobs(change.head, named)
    before = change.repo.blobs(change.ancestor, named)
    base = change.repo.blobs(change.base, named)
    return ["{0}: a new test file named for a review round ({1}): put its tests in the test file of the feature they "
            "cover (docs/operations/testing.md, \"Test files by feature\")".format(path, round_name(path))
            for path in named if path in head and path not in before and path not in base], []


# Baselines with their own never-raise check above (wire types, fixed sleeps, everyday copy), and files named like a
# baseline that hold no counts (source files, Android's baseline profile, test fixtures).
OWN_CHECK = {wire_types_ratchet.BASELINE_REL, sleep_ratchet.BASELINE_REL, everyday_copy_ratchet.BASELINE_REL}
NOT_COUNTS = re.compile(r"(^|/)baseline-prof\.txt$|^spec/fixtures/")
PROMPT_SIZES = "server/internal/assistant/testdata/prompt_sizes.json"
LINT_BASELINE = re.compile(r"(^|/)lint-baseline\.xml$")
BASELINE_NAME = re.compile(r"(^|/)[^/]*baseline[^/]*\.(json|txt)$", re.IGNORECASE)
DOMAIN_LAYERS = "server/internal/archguard/testdata/domain_layers/baseline.txt"
LIST_ITEM = "[]"  # the key under which a leaf stands for an item of a list (or a line of a text baseline)


def is_baseline(path):
    """Whether a path is a count baseline the generic never-raise check reads."""
    if path in OWN_CHECK or NOT_COUNTS.search(path):
        return False
    return path == PROMPT_SIZES or bool(LINT_BASELINE.search(path) or BASELINE_NAME.search(path))


def domain_counts(text):
    """The domain rules' baseline as counts, read like lower_baselines.domain_counts: "<key> <rule> <n>" lines plus
    one per "<key> <rule> <Type> #PR ..." allowance as {"<key> <rule>": limit}, each allowance also {"<key> <rule> <Type>": 1}."""
    counts = {}
    for line in text.splitlines():
        fields = line.split()
        if not fields or fields[0].startswith("#"):
            continue
        key = " ".join(fields[:2])
        if len(fields) == 3 and fields[2].isdigit():
            counts[key] = counts.get(key, 0) + int(fields[2])
        elif len(fields) > 3 and not fields[2].isdigit():
            counts[key] = counts.get(key, 0) + 1
            counts[" ".join(fields[:3])] = 1
        else:
            raise ValueError("neither <key> <rule> <count> nor <key> <rule> <Type> #PR ...: " + line)
    return counts


def baseline_counts(path, data):
    """A baseline file as nested counts: JSON as it is; Android lint's baseline as its number of issues; the domain
    rules' counts; any other text file as the list of its lines, comments and blank lines left out."""
    text = data.decode("utf-8")
    if path.endswith(".json"):
        return json.loads(text)
    if LINT_BASELINE.search(path):
        return {"issues": len(re.findall(r"<issue\b", text))}
    if path == DOMAIN_LAYERS:
        return domain_counts(text)
    return [line.strip() for line in text.splitlines() if line.strip() and not line.lstrip().startswith("#")]


def leaves(value, keys=()):
    """{key path: number} for every number in nested dicts; any other value (a list item, a string) is an entry of its
    own, {key path + ("[]", its JSON): None}, that can be added or removed but has no number."""
    found = {}
    if isinstance(value, dict):
        for key, inner in value.items():
            found.update(leaves(inner, keys + (str(key),)))
    elif isinstance(value, list):
        for item in value:
            found.update(leaves(item, keys + (LIST_ITEM,)) if isinstance(item, dict) else
                         {keys + (LIST_ITEM, json.dumps(item, ensure_ascii=False, sort_keys=True)): None})
    elif isinstance(value, (int, float)) and not isinstance(value, bool):
        found[keys] = value
    else:
        found[keys + (LIST_ITEM, json.dumps(value, ensure_ascii=False, sort_keys=True))] = None
    return found


def entry_at(keys):
    """The position of the key that names a source path (it has a "/"), or None: entries keyed by a path may move."""
    for at, key in enumerate(keys):
        if "/" in key and (at == 0 or keys[at - 1] != LIST_ITEM):
            return at
    return None


def renamed_key(key, moved):
    """The key a path entry had before the change renamed its file, or None. Keys may hold the path relative to some
    directory ("Persona/App/X.swift" for apple/Persona/App/X.swift) and may carry a suffix ("<path>::Function")."""
    for new, old in moved.items():
        for at in range(len(key), 0, -1):
            stem = key[:at]
            if stem and new.endswith(stem) and (len(stem) == len(new) or new[-len(stem) - 1] == "/"):
                prefix = new[:len(new) - len(stem)]
                if old.startswith(prefix) and (at == len(key) or not key[at].isalnum()):
                    return old[len(prefix):] + key[at:]
    return None


def raised_entries(rel, before, after, moved):
    """Lines for what after has above before: a higher number, or a new entry, line or list item. A path entry a
    rename carries keeps its number; new path entries take only what other path entries of their metric gave up."""
    old, new = leaves(before), leaves(after)
    was = {}
    for keys in new:
        at = entry_at(keys)
        if keys not in old and at is not None:
            renamed = renamed_key(keys[at], moved)
            if renamed is not None and keys[:at] + (renamed,) + keys[at + 1:] in old:
                was[keys] = keys[:at] + (renamed,) + keys[at + 1:]
    now = {prior: keys for keys, prior in was.items()}  # an old entry -> the key that carries it on
    room = {}  # metric (the key path without the path key) -> what path entries of that metric gave up
    for keys, number in old.items():
        at = entry_at(keys)
        if at is not None and number is not None:
            metric = keys[:at] + keys[at + 1:]
            room[metric] = room.get(metric, 0) + number - (new.get(now.get(keys, keys)) or 0)
    found, added = [], {}
    for keys in sorted(new):
        number, name = new[keys], "/".join(k for k in keys if k != LIST_ITEM)
        prior = was.get(keys, keys)
        if prior in old:
            if number is not None and old[prior] is not None and number > old[prior]:
                found.append("{0}: {1}: {2} -> {3}".format(rel, name, old[prior], number))
            continue
        at = entry_at(keys)
        if number is not None and at is not None:
            metric = keys[:at] + keys[at + 1:]
            if at < len(keys) - 1 and metric not in room:
                continue  # a metric the base's file never had: a new ratchet starts at its current counts
            added.setdefault(metric, []).append((name, number))
        else:
            found.append("{0}: adds {1}{2}".format(rel, name, "" if number is None else " = {0}".format(number)))
    for metric, entries in sorted(added.items()):
        if sum(number for _, number in entries) > max(room.get(metric, 0), 0):
            found.extend("{0}: adds {1} = {2}".format(rel, name, number) for name, number in entries)
    return found


def prompt_size_raises(before, after):
    """The prompt sizes' own rule (docs/assistant/prompts.md): pieces may move between prompts, but their total never
    grows, and neither does any role's fixed prefix (fixed_prefix.*, kept out of the total)."""
    fixed = lambda key: key.startswith("fixed_prefix.")  # noqa: E731
    total = lambda counts: sum(v for k, v in counts.items() if not fixed(k))  # noqa: E731
    found = []
    if total(after) > total(before):
        found.append("{0}: total {1} -> {2}".format(PROMPT_SIZES, total(before), total(after)))
    for key in sorted(k for k in after if fixed(k) and k in before):  # a new role's prefix starts its own ratchet
        if after[key] > before[key]:
            found.append("{0}: {1}: {2} -> {3}".format(PROMPT_SIZES, key, before[key], after[key]))
    return found


def baseline_raises(change):
    """(failure lines, notes) for the count baselines the change edits, the base's against the merge's."""
    paths = sorted(path for path in change.touched if is_baseline(path))
    if not paths:
        return [], []
    base_texts = change.repo.blobs(change.base, paths)
    merged = change.as_merged(paths)
    moved = None
    failures, notes = [], []
    for path in paths:
        if path not in base_texts or merged[path] is None:
            continue  # a new baseline (a new ratchet) or one the change removes: nothing rises
        if merged[path] is CONFLICT:
            notes.append("{0}: conflicts with the base; baseline not checked".format(path))
            continue
        try:
            before = baseline_counts(path, base_texts[path])
        except (ValueError, UnicodeDecodeError) as error:
            notes.append("{0}: the base's copy does not read as counts ({1}); baseline not checked".format(path, error))
            continue
        try:
            after = baseline_counts(path, merged[path])
        except (ValueError, UnicodeDecodeError) as error:
            failures.append("{0}: the merge's copy does not read as counts: {1}".format(path, error))
            continue
        if path == PROMPT_SIZES:
            failures.extend(prompt_size_raises(before, after))
            continue
        if moved is None:
            moved = change.repo.renames(change.base, change.head)
        failures.extend(raised_entries(path, before, after, moved))
    if any(": adds " in line or " -> " in line for line in failures):
        failures.insert(0, "changed ratchets: the merge raises a baseline; baselines only go down, so fix the new "
                           "findings instead of recording them (docs/operations/testing.md, \"Count ratchets\"):")
    return failures, notes


def check(root, base, head):
    """(failure lines, notes, number of files checked) for merging head onto base."""
    change = Change(Repository(root), base, head)
    failures, notes, checked = [], [], set()
    for gate in (global_failures, baseline_raises, round_files):
        found, skipped = gate(change)
        failures.extend(found)
        notes.extend(skipped)
    for ratchet in RATCHETS:
        found, skipped = ratchet_failures(change, ratchet)
        failures.extend(found)
        notes.extend(skipped)
        checked.update(path for path in change.touched if ratchet.covers(path))
    return failures, notes, len(checked)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--base", required=True, help="the commit the change merges onto")
    parser.add_argument("--head", required=True, help="the change's head commit")
    parser.add_argument("--root", default=".", help="repository with both commits (default: the working directory)")
    args = parser.parse_args(argv)
    try:
        failures, notes, checked = check(args.root, args.base, args.head)
    except CheckError as error:
        print(error, file=sys.stderr)
        return 2
    for note in notes:
        print("changed ratchets: " + note, file=sys.stderr)
    if failures:
        print("\n".join(failures), file=sys.stderr)
        return 1
    print("changed ratchets: {0} changed file(s) under the fixed-sleep, web font, everyday-copy and docs English "
          "ratchets; the "
          "merge adds no failure and raises no baseline".format(checked))
    return 0


if __name__ == "__main__":
    sys.exit(main())
