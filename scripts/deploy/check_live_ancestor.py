#!/usr/bin/env python3
"""Guard scripts/deploy/deploy.sh against overwriting uncontained live binaries.

Checks that a target host's currently installed personad binary is a clean Git
build whose revision is an ancestor of HEAD before any installation write runs.
Fails closed (exit code 2) on dirty live binaries, unreadable revisions, or
commits not contained in HEAD unless explicitly acknowledged via --allow-drop
(wired from PERSONA_ALLOW_DROP_LIVE_COMMITS).
"""

import argparse
import os
import re
import subprocess
import sys
from typing import Dict, List, Optional, Set, Tuple

HEX_SHA_RE = re.compile(r"^[0-9a-f]{7,40}$")
DESCRIBE_HASH_RE = re.compile(r"(?:-g|^)([0-9a-fA-F]{7,40})(-dirty)?-[0-9]{12}$")
RELEASE_TAG_RE = re.compile(r"^(v[0-9][^\s]*?)(-dirty)?-[0-9]{12}$")
DIRTY_VERSION_RE = re.compile(r"-dirty-[0-9]{12}$")
MAX_LOG_COMMITS = 20
FETCH_TIMEOUT_SECONDS = 20
GIT_TIMEOUT_SECONDS = 15

PROBE_PREFIX = "PERSONA_LIVE_"


def parse_allow_drop(raw: str) -> Set[str]:
    tokens = set()  # type: Set[str]
    for part in re.split(r"[\s,]+", raw or ""):
        cleaned = part.strip().lower()
        if cleaned:
            tokens.add(cleaned)
    return tokens


def strip_dirty(rev: str) -> Tuple[str, bool]:
    cleaned = (rev or "").strip().lower()
    if cleaned.endswith("-dirty"):
        return cleaned[:-6], True
    return cleaned, False


def normalize_sha(raw: str) -> Tuple[str, bool]:
    cleaned, dirty = strip_dirty(raw)
    if HEX_SHA_RE.match(cleaned):
        return cleaned, dirty
    return "", dirty


def git_run(repo_dir: str, args: List[str], timeout: int = GIT_TIMEOUT_SECONDS) -> subprocess.CompletedProcess:
    env = dict(os.environ)
    env["GIT_TERMINAL_PROMPT"] = "0"
    return subprocess.run(
        ["git", *args],
        cwd=repo_dir,
        env=env,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=timeout,
    )


def resolve_commit(repo_dir: str, spec: str) -> Optional[str]:
    try:
        res = git_run(repo_dir, ["rev-parse", "--verify", "--quiet", f"{spec}^{{commit}}"])
    except (OSError, subprocess.TimeoutExpired):
        return None
    if res.returncode != 0:
        return None
    out = res.stdout.strip().lower()
    return out if HEX_SHA_RE.match(out) else None


def resolve_tag_commit(repo_dir: str, tag: str) -> Optional[str]:
    return resolve_commit(repo_dir, f"refs/tags/{tag}")


def is_ancestor(repo_dir: str, ancestor: str, descendant: str) -> bool:
    try:
        res = git_run(repo_dir, ["merge-base", "--is-ancestor", ancestor, descendant])
    except (OSError, subprocess.TimeoutExpired):
        return False
    return res.returncode == 0


def fetch_commit(repo_dir: str, full_sha: str) -> None:
    if len(full_sha) != 40 or not HEX_SHA_RE.match(full_sha):
        return
    try:
        git_run(
            repo_dir,
            ["fetch", "--no-tags", "--depth=1", "origin", full_sha],
            timeout=FETCH_TIMEOUT_SECONDS,
        )
    except (OSError, subprocess.TimeoutExpired):
        return


def uncontained_commits(repo_dir: str, head_sha: str, live_sha: str) -> Tuple[List[str], bool]:
    try:
        res = git_run(
            repo_dir,
            ["log", "--oneline", f"-n{MAX_LOG_COMMITS + 1}", f"{head_sha}..{live_sha}"],
        )
    except (OSError, subprocess.TimeoutExpired):
        return [], False
    if res.returncode != 0:
        return [], False
    lines = [line for line in res.stdout.splitlines() if line.strip()]
    truncated = len(lines) > MAX_LOG_COMMITS
    return lines[:MAX_LOG_COMMITS], truncated


def sha_matches_allow(rev: str, allow_tokens: Set[str]) -> Optional[str]:
    for tok in sorted(allow_tokens):
        if HEX_SHA_RE.match(tok) and (rev.startswith(tok) or (len(rev) < 40 and tok.startswith(rev))):
            return tok
    return None


def resolve_from_version(version: str, repo_dir: str) -> Tuple[str, bool, str]:
    ver = (version or "").strip()
    if not ver:
        return "", False, ""
    m = DESCRIBE_HASH_RE.search(ver)
    if m:
        return m.group(1).lower(), bool(m.group(2)), "binary-version"
    m = RELEASE_TAG_RE.match(ver)
    if m:
        tag = m.group(1)
        dirty = bool(m.group(2))
        commit = resolve_tag_commit(repo_dir, tag)
        if commit:
            return commit, dirty, "binary-version-tag"
        return "", dirty, ""
    return "", bool(DIRTY_VERSION_RE.search(ver)), ""


def parse_probe(text: str, repo_dir: str) -> Dict[str, str]:
    fields = {}  # type: Dict[str, str]
    go_build = {}  # type: Dict[str, str]
    probe_ok = False
    for raw_line in text.splitlines():
        line = raw_line.strip("\r\n")
        if not line.startswith(PROBE_PREFIX):
            continue
        rest = line[len(PROBE_PREFIX):]
        key, sep, val = rest.partition("=")
        if not sep:
            continue
        if key == "PROBE_OK" and val.strip() == "1":
            probe_ok = True
        elif key == "GO_BUILD":
            bk, bsep, bv = val.partition("=")
            if bsep:
                go_build[bk.strip()] = bv.strip()
        else:
            fields[key] = val.strip()

    if not probe_ok:
        return {"status": "probe_error", "live_rev": "", "live_modified": "unknown", "source": "none"}

    status = fields.get("STATUS", "")
    if status == "absent":
        return {"status": "absent", "live_rev": "", "live_modified": "false", "source": "none"}
    if status != "present":
        return {"status": "probe_error", "live_rev": "", "live_modified": "unknown", "source": "none"}

    bin_version = fields.get("BIN_VERSION", "")
    dirty_flag = bool(DIRTY_VERSION_RE.search(bin_version))
    go_mod = go_build.get("vcs.modified", "").lower()
    if go_mod == "true":
        dirty_flag = True

    live_rev = ""
    source = "none"

    if "vcs.revision" in go_build:
        sha, d = normalize_sha(go_build["vcs.revision"])
        dirty_flag = dirty_flag or d
        if sha:
            live_rev = sha
            source = "go-version-m"

    if not live_rev and fields.get("HUB_API_COMMIT"):
        api_ver = fields.get("HUB_API_VERSION", "")
        if not bin_version or api_ver == bin_version:
            sha, d = normalize_sha(fields["HUB_API_COMMIT"])
            dirty_flag = dirty_flag or d
            if sha:
                live_rev = sha
                source = "hub-api"

    if not live_rev and fields.get("MANIFEST_COMMIT") and bin_version:
        if fields.get("MANIFEST_VERSION", "") == bin_version:
            sha, d = normalize_sha(fields["MANIFEST_COMMIT"])
            dirty_flag = dirty_flag or d
            if sha:
                live_rev = sha
                source = "package-manifest"

    if not live_rev and bin_version:
        sha, d, vsrc = resolve_from_version(bin_version, repo_dir)
        dirty_flag = dirty_flag or d
        if sha:
            live_rev = sha
            source = vsrc

    if dirty_flag:
        live_modified = "true"
    elif go_mod == "false":
        live_modified = "false"
    else:
        live_modified = "unknown"

    return {
        "status": "present",
        "live_rev": live_rev,
        "live_modified": live_modified,
        "source": source,
    }


def evaluate(
    target: str,
    repo_dir: str,
    status: str,
    live_rev: str,
    live_modified: str,
    head: str = "HEAD",
    live_version: str = "",
    allow_drop_raw: str = "",
    no_fetch: bool = False,
) -> Tuple[int, List[str]]:
    messages = []  # type: List[str]
    target_key = target.strip().lower()
    allow_tokens = parse_allow_drop(allow_drop_raw)

    if status == "absent":
        messages.append(f"deploy: {target}: no existing personad binary; skipping live-commit ancestor check.")
        return 0, messages

    if status != "present":
        messages.append(
            f"deploy: {target}: could not inspect installed personad binary cleanly; refusing to overwrite."
        )
        return 2, messages

    head_sha = resolve_commit(repo_dir, head)
    if not head_sha:
        messages.append(f"deploy: {target}: could not resolve target deploy commit {head!r} in {repo_dir}.")
        return 2, messages

    raw_rev = (live_rev or "").strip()
    norm_rev, rev_dirty = normalize_sha(raw_rev)
    ver_dirty = bool(DIRTY_VERSION_RE.search((live_version or "").strip()))
    if not norm_rev and not raw_rev and live_version:
        norm_rev, resolved_dirty, _ = resolve_from_version(live_version, repo_dir)
        ver_dirty = ver_dirty or resolved_dirty

    is_dirty = (live_modified or "").strip().lower() == "true" or rev_dirty or ver_dirty
    reasons = []  # type: List[str]
    needed = []  # type: List[str]
    acks = []  # type: List[str]

    if is_dirty:
        dirty_token = f"dirty:{target_key}"
        if dirty_token in allow_tokens:
            acks.append(
                f"deploy: {target}: allowing overwrite of dirty live binary ({dirty_token})."
            )
        else:
            reasons.append(
                "installed personad was built with uncommitted changes (vcs.modified=true); "
                "overwriting it may discard local modifications not recorded in Git."
            )
            needed.append(dirty_token)

    if not norm_rev:
        unknown_token = f"unknown:{target_key}"
        if unknown_token in allow_tokens:
            acks.append(
                f"deploy: {target}: allowing overwrite of binary with unreadable revision ({unknown_token})."
            )
        else:
            detail = f" (raw value {raw_rev!r})" if raw_rev else ""
            reasons.append(
                f"installed personad exists on {target}, but its Git revision could not be read{detail}."
            )
            needed.append(unknown_token)
    else:
        resolved_live = resolve_commit(repo_dir, norm_rev)
        if resolved_live is None and not no_fetch and len(norm_rev) == 40:
            fetch_commit(repo_dir, norm_rev)
            resolved_live = resolve_commit(repo_dir, norm_rev)

        if resolved_live is not None and is_ancestor(repo_dir, resolved_live, head_sha):
            pass
        else:
            match_rev = resolved_live or norm_rev
            matched = sha_matches_allow(match_rev, allow_tokens)
            if matched is not None:
                acks.append(
                    f"deploy: {target}: allowing overwrite of uncontained live commit {match_rev[:12]} "
                    f"(matched {matched})."
                )
            else:
                short_live = match_rev[:12]
                short_head = head_sha[:12]
                if resolved_live is not None:
                    lines, truncated = uncontained_commits(repo_dir, head_sha, resolved_live)
                    summary = [
                        f"installed personad runs commit {short_live}, which is not an ancestor of HEAD ({short_head}).",
                    ]
                    if lines:
                        summary.append("  Commits on the target that would be dropped:")
                        for entry in lines:
                            summary.append(f"    {entry}")
                        if truncated:
                            summary.append(f"    ... (showing first {MAX_LOG_COMMITS} commits)")
                    reasons.append("\n".join(summary))
                else:
                    reasons.append(
                        f"installed personad runs commit {short_live}, which is not present in this clone or on origin "
                        f"(likely an unpushed branch commit) and cannot be verified as an ancestor of HEAD ({short_head})."
                    )
                needed.append(short_live)

    if reasons:
        messages.append(f"deploy: refusing to overwrite {target}:")
        for reason in reasons:
            messages.append(f"  - {reason}")
        override = ",".join(needed)
        messages.append(
            f"  Merge/rebase the live commit into HEAD first, or if dropping it is intentional "
            f"(for example after a squash-merge), re-run with PERSONA_ALLOW_DROP_LIVE_COMMITS={override}"
        )
        return 2, messages

    return 0, acks


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(description="Verify installed personad commit is an ancestor of HEAD.")
    parser.add_argument("--target", required=True, help="Target machine identifier.")
    parser.add_argument("--repo-dir", default=".", help="Path to the Git checkout being deployed.")
    parser.add_argument("--head", default="HEAD", help="Commit being deployed (default: HEAD).")
    parser.add_argument("--absent", action="store_true", help="Target has no existing personad binary.")
    parser.add_argument("--live-rev", default="", help="Currently installed Git revision.")
    parser.add_argument(
        "--live-modified",
        default="unknown",
        choices=("true", "false", "unknown"),
        help="Whether the currently installed binary had uncommitted modifications.",
    )
    parser.add_argument("--live-version", default="", help="Optional version output fallback when --live-rev is empty.")
    parser.add_argument("--probe-stdin", action="store_true", help="Read structured PERSONA_LIVE_* lines from stdin.")
    parser.add_argument(
        "--allow-drop",
        default=os.environ.get("PERSONA_ALLOW_DROP_LIVE_COMMITS", ""),
        help="Comma-separated exact SHA prefixes (>=7 hex chars), dirty:<target>, or unknown:<target>.",
    )
    parser.add_argument("--no-fetch", action="store_true", help="Skip fetching a missing live commit from origin.")
    args = parser.parse_args(argv)

    if args.probe_stdin:
        parsed = parse_probe(sys.stdin.read(), args.repo_dir)
        status = parsed["status"]
        live_rev = parsed["live_rev"]
        live_modified = parsed["live_modified"]
        live_version = ""
    elif args.absent:
        status = "absent"
        live_rev = ""
        live_modified = "false"
        live_version = ""
    else:
        status = "present"
        live_rev = args.live_rev
        live_modified = args.live_modified
        live_version = args.live_version

    code, messages = evaluate(
        target=args.target,
        repo_dir=args.repo_dir,
        status=status,
        live_rev=live_rev,
        live_modified=live_modified,
        head=args.head,
        live_version=live_version,
        allow_drop_raw=args.allow_drop,
        no_fetch=args.no_fetch,
    )
    for line in messages:
        print(line, file=sys.stderr)
    return code


if __name__ == "__main__":
    sys.exit(main())
