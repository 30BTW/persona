#!/usr/bin/env python3
"""Refuse a merge that adds files or Service fields to the assistant root package without allowance rows (#22545).

scripts/hooks/merge-pr.sh runs this with the merge base and the PR head. PRs get no hosted CI, so the root package
ratchet (server/internal/archguard/assistant_root_test.go, TestAssistantRootOnlyShrinks; docs/server/architecture.md
"The assistant root package") is otherwise only run by check-fast, and PRs that skipped it put main over its limits.
This merges the head onto the base in a throwaway worktree and runs the ratchet there with CI_BASE_SHA set to the base,
so it names what the PR adds and holds the lists to the base's.

A PR that changes no root .go file and none of the ratchet's files is not counted. When the base already fails and the
PR adds nothing (the failure names no gained file or field, no list change, and no count above the merge base's), the
failure is the base's and is left to its own fix. The ratchet needs Go: without it the merge is refused, never waved
through. Exit codes: 0 pass, 1 refused, 2 could not check.
"""
import argparse
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

GIT_TIMEOUT = 300
GO_TIMEOUT = 900
ROOT_GO = re.compile(r"^server/internal/assistant/[^/]+\.go$")
RATCHET_FILES = ("server/internal/archguard/assistant_root_test.go", "server/internal/archguard/testdata/assistant_root.txt",
                 "server/internal/archguard/testdata/assistant_root_pending.txt")
TEST = "^TestAssistantRootOnlyShrinks$"
# What only a change can cause, as the ratchet words it with a merge base: new names, or edited lists.
CHANGE_MARKERS = (" gained ", " raises ", " adds the allowance ", " moves its cutoff ")
# A count over its limit names the merge base's count too: above it, the PR raised it (a line count names no file).
ROSE = re.compile(r" has (\d+) .*?; (\d+) at the merge base")


class CheckError(Exception):
    pass


def git(root, *args, check=True):
    result = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True, timeout=GIT_TIMEOUT)
    if check and result.returncode != 0:
        raise CheckError("merge assistant root: git {0} failed: {1}".format(" ".join(args), result.stderr.strip()))
    return result


def relevant(paths):
    """The changed paths the ratchet counts or reads."""
    return [p for p in paths if ROOT_GO.match(p) or p in RATCHET_FILES]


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
    env = dict(os.environ, CI_BASE_SHA=base)
    result = subprocess.run(["go", "test", "-count=1", "-run", TEST, "./internal/archguard/"], cwd=str(Path(tree) / "server"),
                            capture_output=True, text=True, timeout=GO_TIMEOUT, env=env)
    return result.returncode, result.stdout + result.stderr


def check(root, base, head, runner=run_ratchet, out=print):
    """Refusal lines for merging head onto base; empty means the merge may go ahead."""
    changed = git(root, "diff", "--name-only", base + "..." + head).stdout.split()
    if not relevant(changed):
        out("merge assistant root: the PR changes no root package file of internal/assistant; not counted")
        return []
    if shutil.which("go") is None:
        return ["merge assistant root: go is not on PATH, so the root package ratchet cannot run; run merge-pr.sh where "
                "Go is installed (source the toolchain first)"]
    with tempfile.TemporaryDirectory(prefix="merge-assistant-root-") as temp:
        tree = Path(temp) / "tree"
        git(root, "worktree", "add", "-q", "--detach", str(tree), base)
        try:
            merged = git(tree, "-c", "user.name=merge-pr", "-c", "user.email=merge-pr@example.com", "merge", "-q",
                         "--no-edit", head, check=False)
            if merged.returncode != 0:
                return ["merge assistant root: the PR does not merge cleanly onto the base; merge origin/main into it first"]
            if not (tree / RATCHET_FILES[0]).is_file():
                out("merge assistant root: the merge has no {0}; not counted".format(RATCHET_FILES[0]))
                return []
            lines, note = verdict(*runner(tree, base))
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
    except (CheckError, subprocess.TimeoutExpired) as error:
        print(error, file=sys.stderr)
        return 2
    if lines:
        print("\n".join(lines), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
