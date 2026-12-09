#!/usr/bin/env python3
"""Refuse a merge that adds files or Service fields to the assistant root package without allowance rows (#22545).

scripts/hooks/merge-pr.sh runs this with the merge base and the PR head. PRs get no hosted CI, so the root package
ratchet (server/internal/archguard/assistant_root_test.go, TestAssistantRootOnlyShrinks; docs/server/architecture.md
"The assistant root package") is otherwise only run by check-fast, and PRs that skipped it put main over its limits.
This merges the head onto the base in a throwaway worktree and counts the merge against the base, so it names what the
PR adds and holds the lists to the base's.

The base's copy of the ratchet counts it, never the PR's own: a PR could edit the ratchet or a helper it calls, or add
an archguard file whose TestMain exits 0, and so pass its own growth. As changed_ratchets.py does for the domain
records, the files go to a temporary directory and trusted archguard code runs over them: the root package's .go files
and the ratchet's lists, at the base and as the merge leaves them (base/ and merged/, read from Git objects), and
`go test -run '^TestAssistantRootMerge$' ./internal/archguard/ -args -assistant-root-merge <dir>` in the worktree,
checked out at the base again after the merge and holding nothing else. A PR that changes archguard's code is counted
by the base's code all the same, and is told so; its own code counts the merges after it lands. No git hook runs here:
with core.hooksPath set to the repository's scripts/hooks, as docs/operations/testing.md sets it up, git would run the
merge's hooks, the PR's own, which could leave a file the base's go test compiles. A root .go file or a list that is
not a regular file (a symbolic link, say) is refused: Go compiles the file a link points to, but Git holds only the
link's target name, so the base's copy would count that instead.

A base whose ratchet cannot count a merge from outside yet (no archguard file there defines -assistant-root-merge, from
before it could) has the merge counted as before: the merge's own TestAssistantRootOnlyShrinks with CI_BASE_SHA set to
the base, and a merge without that test is not counted. A base whose own copy of this script counts merges from outside
must have the flag: without it the merge could not be checked, never quietly counted by the PR's own copy again.

A PR that changes no root .go file and none of the ratchet's lists or its test file is not counted. The changed paths
are read NUL-separated (git diff -z), so a file name with spaces or non-ASCII letters counts like any other. When the
base already fails and the PR adds nothing (the failure names no gained file, field or lines, no list change, and no
count above the merge base's), the failure is the base's and is left to its own fix. The ratchet needs Go: without it
the merge is refused, never waved through. Exit codes: 0 pass, 1 refused, 2 could not check.
"""
import argparse
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets  # noqa: E402  (its Repository: changed paths with -z, files and blobs at a commit)

GIT_TIMEOUT = 300
GO_TIMEOUT = 900
ROOT_DIR = "server/internal/assistant"
ROOT_GO = re.compile(r"^server/internal/assistant/[^/]+\.go$")
ARCHGUARD = "server/internal/archguard/"
RATCHET_FILES = ("server/internal/archguard/assistant_root_test.go", "server/internal/archguard/testdata/assistant_root.txt",
                 "server/internal/archguard/testdata/assistant_root_pending.txt")
# This script as the base has it: when it counts merges from outside, the base's ratchet must too.
SCRIPT = "scripts/ci/merge_assistant_root.py"
# Git's modes of a regular file; a symbolic link is 120000 and a submodule 160000.
REGULAR = ("100644", "100755")
# No git hook runs: a relative core.hooksPath (scripts/hooks) would run the hooks of the tree git works in, the merge's.
NO_HOOKS = ("-c", "core.hooksPath=" + os.devnull)
TEST = "^TestAssistantRootOnlyShrinks$"
# The base's ratchet counting the merge from outside (assistant_root_test.go, TestAssistantRootMerge).
MERGE_TEST = "^TestAssistantRootMerge$"
MERGE_FLAG = "assistant-root-merge"
DEFINES_MERGE_FLAG = ('"' + MERGE_FLAG + '"').encode()
MERGE_RAN = re.compile(r"(?m)^--- (?:PASS|FAIL): TestAssistantRootMerge ")
# What only a change can cause, as the ratchet words it with a merge base: new names, or edited lists.
CHANGE_MARKERS = (" gained ", " raises ", " adds the allowance ", " moves its cutoff ")
# A count over its limit names the merge base's count too: above it, the PR raised it (a line count names no file).
ROSE = re.compile(r" has (\d+) .*?; (\d+) at the merge base")


class CheckError(Exception):
    pass


def git(root, *args, check=True):
    result = subprocess.run(["git", *NO_HOOKS, "-C", str(root), *args], capture_output=True, text=True,
                            timeout=GIT_TIMEOUT)
    if check and result.returncode != 0:
        raise CheckError("merge assistant root: git {0} failed: {1}".format(" ".join(args), result.stderr.strip()))
    return result


def relevant(paths):
    """The changed paths the ratchet counts or reads."""
    return [p for p in paths if ROOT_GO.match(p) or p in RATCHET_FILES]


def ratchet_code(paths):
    """The changed paths that are archguard's code (its tests and the helpers they share), which the base's copy
    stands in for."""
    return [p for p in paths if p.startswith(ARCHGUARD) and p.endswith(".go")
            and "testdata" not in p[len(ARCHGUARD):].split("/")[:-1]]


def changed_paths(repo, base, head):
    """The paths the PR changes since its merge base with base, each side of a rename, read NUL-separated (any name)."""
    return repo.changed(repo.merge_base(base, head), head)


def counts_merges(repo, base):
    """Whether the base's ratchet counts a merge from outside: an archguard .go file there defines -assistant-root-merge
    (TestAssistantRootMerge), in whichever file it has moved to. A base whose own copy of this script counts merges
    that way but whose ratchet defines no such flag is an error: the merge's own copy, which the PR controls, never
    counts it again without a word."""
    code = [p for p in repo.files_in(base, [ARCHGUARD.rstrip("/")]) if p.endswith(".go")]
    if any(DEFINES_MERGE_FLAG in text for text in repo.blobs(base, code).values()):
        return True
    script = repo.blobs(base, [SCRIPT]).get(SCRIPT)
    if script is not None and DEFINES_MERGE_FLAG in script:
        raise CheckError("merge assistant root: the base's {0} counts merges with the base's ratchet, but no file in "
                         "{1} at the base defines -{2} (TestAssistantRootMerge), so the merge cannot be counted; "
                         "give the ratchet its flag back, or this script its fallback".format(
                             SCRIPT, ARCHGUARD, MERGE_FLAG))
    return False


def irregular(repo, rev):
    """The root package's .go files and the ratchet's lists at rev that are not regular files: Go compiles the file a
    symbolic link points to, but Git holds only the link's target name, which is what the base's copy would count."""
    out = repo.run(["ls-tree", "-z", "--full-tree", rev, "--", ROOT_DIR + "/"] + list(RATCHET_FILES[1:]))
    found = []
    for record in out.decode("utf-8", "surrogateescape").split("\0"):
        if record:
            meta, path = record.split("\t", 1)
            mode, kind = meta.split(" ")[:2]
            if (ROOT_GO.match(path) or path in RATCHET_FILES[1:]) and kind != "tree" and mode not in REGULAR:
                found.append(path)
    return found


def write_side(repo, rev, work, side):
    """Write the root package's .go files and the ratchet's lists at rev to work/side, at their paths from server/, as
    TestAssistantRootMerge reads them."""
    paths = [p for p in repo.files_in(rev, [ROOT_DIR]) if p.endswith(".go")] + list(RATCHET_FILES[1:])
    os.makedirs(os.path.join(work, side, *ROOT_DIR[len("server/"):].split("/")), exist_ok=True)
    for path, data in repo.blobs(rev, paths).items():
        target = os.path.join(work, side, *path[len("server/"):].split("/"))
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with open(target, "wb") as out:
            out.write(data)


def rule_lines(output):
    return [line.strip() for line in output.splitlines() if "RULE " in line and "notice:" not in line]


def rose(line):
    """Whether a RULE line says the count is above the merge base's."""
    match = ROSE.search(line)
    return match is not None and int(match.group(1)) > int(match.group(2))


def verdict(returncode, output):
    """(refusal lines, note) for the ratchet's run on the merge: refused only for what the PR itself adds."""
    if returncode == 0:
        return [], "merge assistant root: the merge keeps the root package within its limits"
    rules = rule_lines(output)
    if not rules:
        return ["merge assistant root: the ratchet failed without a RULE line:\n" + output.strip()[-2000:]], ""
    caused = [line for line in rules if any(m in line for m in CHANGE_MARKERS) or rose(line)]
    if caused:
        return caused + ["merge assistant root: give the new code a component package, or ask for an allowance in "
                         "#7891 (docs/server/architecture.md \"The assistant root package\")"], ""
    return [], ("merge assistant root: the base already fails the ratchet and this PR adds nothing to the root "
                "package; left to its own fix:\n  " + "\n  ".join(rules))


def run_ratchet(tree, base):
    """The merge's own TestAssistantRootOnlyShrinks with CI_BASE_SHA, for a base that cannot count a merge from outside."""
    env = dict(os.environ, CI_BASE_SHA=base)
    result = subprocess.run(["go", "test", "-count=1", "-run", TEST, "./internal/archguard/"], cwd=str(Path(tree) / "server"),
                            capture_output=True, text=True, timeout=GO_TIMEOUT, env=env)
    return result.returncode, result.stdout + result.stderr


def run_trusted(tree, work):
    """The base's TestAssistantRootMerge over work (write_side's base/ and merged/), run in tree, checked out at the
    base. -v prints the test's own PASS or FAIL line, so a run that tested nothing is told from a pass."""
    result = subprocess.run(["go", "test", "-count=1", "-v", "-run", MERGE_TEST, "./internal/archguard/", "-args",
                             "-" + MERGE_FLAG, str(work)], cwd=str(Path(tree) / "server"), capture_output=True,
                            text=True, timeout=GO_TIMEOUT)
    return result.returncode, result.stdout + result.stderr


def check(root, base, head, runner=run_ratchet, trusted=run_trusted, out=print):
    """Refusal lines for merging head onto base; empty means the merge may go ahead."""
    repo = changed_ratchets.Repository(root)
    changed = changed_paths(repo, base, head)
    if not relevant(changed):
        out("merge assistant root: the PR changes no root package file of internal/assistant; not counted")
        return []
    if shutil.which("go") is None:
        return ["merge assistant root: go is not on PATH, so the root package ratchet cannot run; run merge-pr.sh where "
                "Go is installed (source the toolchain first)"]
    from_base = counts_merges(repo, base)
    with tempfile.TemporaryDirectory(prefix="merge-assistant-root-") as temp:
        tree = Path(temp) / "tree"
        git(root, "worktree", "add", "-q", "--detach", str(tree), base)
        try:
            merged = git(tree, "-c", "user.name=merge-pr", "-c", "user.email=merge-pr@example.com", "merge", "-q",
                         "--no-edit", "--no-verify", head, check=False)
            if merged.returncode != 0:
                return ["merge assistant root: the PR does not merge cleanly onto the base; merge origin/main into it first"]
            merge = git(tree, "rev-parse", "HEAD").stdout.strip()
            links = irregular(repo, merge)
            if links:
                return ["merge assistant root: {0} is not a regular file in the merge (a symbolic link, say): Go "
                        "compiles what it points to, but the ratchet counts the root package from Git, where it is "
                        "only a name; make it a regular file".format(path) for path in links]
            if from_base:
                work = Path(temp) / "trees"
                write_side(repo, base, str(work), "base")
                write_side(repo, merge, str(work), "merged")
                git(tree, "checkout", "-q", "--detach", base)
                left = git(tree, "status", "--porcelain", "--ignored", "--untracked-files=all").stdout.strip()
                if left:
                    raise CheckError("merge assistant root: the worktree is not the base's after the merge, so the "
                                     "base's ratchet does not run in it:\n" + left[:2000])
                code = ratchet_code(changed)
                if code:
                    out("merge assistant root: the PR changes archguard's code ({0}); the base's copy of the ratchet "
                        "counts this merge, not the PR's, which counts the merges after it lands".format(", ".join(code)))
                returncode, output = trusted(tree, work)
                if returncode == 0 and not MERGE_RAN.search(output):
                    raise CheckError("merge assistant root: the base's TestAssistantRootMerge did not run:\n" +
                                     output.strip()[-2000:])
            else:
                out("merge assistant root: the base's ratchet cannot count a merge from outside yet (no -{0}); the "
                    "merge's own copy counts it".format(MERGE_FLAG))
                if not (tree / RATCHET_FILES[0]).is_file():
                    out("merge assistant root: the merge has no {0}; not counted".format(RATCHET_FILES[0]))
                    return []
                returncode, output = runner(tree, base)
            lines, note = verdict(returncode, output)
            if note:
                out(note)
            return lines
        finally:
            git(root, "worktree", "remove", "--force", str(tree), check=False)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[2]))
    parser.add_argument("--base", required=True)
    parser.add_argument("--head", required=True)
    args = parser.parse_args(argv)
    try:
        lines = check(args.root, args.base, args.head)
    except (CheckError, changed_ratchets.CheckError, subprocess.TimeoutExpired) as error:
        print(error, file=sys.stderr)
        return 2
    if lines:
        print("\n".join(lines), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
