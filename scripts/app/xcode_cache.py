#!/usr/bin/env python3
"""Run a local xcodebuild with a compilation cache shared by this user's worktrees."""

import os
from pathlib import Path
import re
import subprocess
import sys


DEFAULT_CACHE = "~/Library/Caches/persona/xcode-cas.noindex"


def supports_mapping(xcodebuild):
    # Use the same executable and DEVELOPER_DIR as the build, not xcode-select's default.
    try:
        version = subprocess.check_output([xcodebuild, "-version"], stderr=subprocess.DEVNULL, timeout=10)
    except (OSError, subprocess.SubprocessError):
        return False
    match = re.search(rb"^Xcode ([0-9]+)(?:\.[0-9]+)*(?:\s|$)", version, re.MULTILINE)
    return bool(match and int(match[1]) >= 27)


def prefix_mappings(args):
    # Local packages can reach a scanner by real path, even when Xcode uses a symlink.
    worktree = Path(os.path.abspath(__file__)).parents[2]
    root = worktree.resolve()
    roots = {root: "wt", worktree: "wt"}
    for option, name in (("-derivedDataPath", "dd"), ("-clonedSourcePackagesDirPath", "spm")):
        if option in args[:-1]:
            # Resolve relative arguments from the caller (e.g. apple/), not from the script.
            path = Path(args[args.index(option) + 1])
            real = path.resolve()
            if not real.is_relative_to(root):
                roots.setdefault(real, name)
                roots.setdefault(Path(os.path.abspath(path)), name)

    # OTHER_PREFIX_MAPPINGS is an Xcode string list inside one argv element.
    def mapping(path, name):
        escaped = re.sub(r"([\s\\'\"])", r"\\\1", str(path))
        return f"{escaped}=/^{name}"

    return " ".join(mapping(path, name) for path, name in roots.items())


def cache_settings(xcodebuild, args):
    if os.environ.get("PERSONA_XCODE_CAS") == "0" or not supports_mapping(xcodebuild):
        return []
    try:
        cache = Path(os.environ.get("PERSONA_XCODE_CAS_PATH") or DEFAULT_CACHE).expanduser().resolve()
        cache.mkdir(mode=0o700, parents=True, exist_ok=True)
        if not os.access(cache, os.W_OK | os.X_OK):
            raise PermissionError(cache)
        mappings = prefix_mappings(args)
    except (OSError, RuntimeError) as error:
        print(f"xcode-cache: using normal build settings: {error}", file=sys.stderr)
        return []

    settings = ["COMPILATION_CACHE_ENABLE_CACHING=YES", f"COMPILATION_CACHE_CAS_PATH={cache}",
                "COMPILER_INDEX_STORE_ENABLE=NO", "INDEX_ENABLE_DATA_STORE=NO"]
    for compiler in ("SWIFT", "CLANG"):
        settings.extend([f"{compiler}_ENABLE_PREFIX_MAPPING=YES", f"{compiler}_ENABLE_PROJECT_PREFIX_MAPPING=YES",
                         f"{compiler}_OTHER_PREFIX_MAPPINGS=$(inherited) {mappings}"])
    return settings


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit("usage: xcode_cache.py xcodebuild [arguments ...]")
    xcodebuild, *args = sys.argv[1:]
    if (os.environ.get("CI") or os.environ.get("GITHUB_ACTIONS") or "archive" in args
            or not {"build", "build-for-testing", "test"}.intersection(args)):
        os.execvp(xcodebuild, sys.argv[1:])

    # Keep the probe and build in one optional local runner, unless the caller already holds it.
    runner = os.environ.get("PERSONA_XCODE_RUNNER") or os.path.expanduser("~/.local/bin/xcode-slot")
    if os.environ.get("PERSONA_XCODE_SLOT_HELD") != "1" and os.access(runner, os.X_OK):
        os.environ["PERSONA_XCODE_SLOT_HELD"] = "1"
        os.execvp(runner, [runner, sys.executable, *sys.argv])
    os.execvp(xcodebuild, [xcodebuild, *args, *cache_settings(xcodebuild, args)])
