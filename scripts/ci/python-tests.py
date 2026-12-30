#!/usr/bin/env python3
import argparse
import ast
import concurrent.futures
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(Path(__file__).resolve().parent))
from run import resolve, terminate
sys.path.insert(0, str(ROOT / "scripts" / "test"))
from server_test_env import clean_environment


def is_suite(path):
    """A test_*.py that runs under unittest. Some are verification scripts that take arguments (test_rolling_compatibility.py,
    test_source_development_resources.py): unittest runs no tests in them, which exits 0 on Python 3.11 but 5 ("NO TESTS
    RAN") from 3.12, so a local run on a newer Python would count them as failures."""
    text = path.read_text(encoding="utf-8", errors="replace")
    return "unittest" in text and ("TestCase" in text or "unittest.main" in text)


# Measured heavy suites (seconds on self-hosted CI runners) used only as deterministic scheduling hints so
# longest-processing-time (LPT) sharding spreads slow suites evenly across shards and splits them across workers.
# Adding/removing entries only affects balancing, never coverage: every discovered suite is still assigned to
# exactly one shard.
HEAVY_SUITE_SECONDS = {
    "scripts/ci/test_changed_ratchets.py": 184,
    "scripts/ci/test_merge_verify.py": 141,
    "scripts/ci/test_web_host_guard.py": 129,
    "scripts/ci/test_affected_drift.py": 125,
    "scripts/test/test_external_service_refs.py": 116,
    "scripts/test/test_merge_pr_sh.py": 109,
    "scripts/test/test_persona_install.py": 108,
    "scripts/test/test_apple_readiness_results.py": 94,
    "scripts/ci/test_sleep_ratchet.py": 92,
    "scripts/test/test_compatibility_identifiers.py": 91,
    "scripts/test/test_go_test_partitioned.py": 89,
    "scripts/test/test_check_fast_inputs.py": 85,
    "scripts/deploy/test_deploy_hardening.py": 85,
    "scripts/ci/test_everyday_copy_ratchet.py": 83,
    "scripts/ci/test_ci.py": 83,
    "scripts/test/test_deployment_rolling_compat.py": 80,
    "scripts/test/test_apple_readiness.py": 72,
    "scripts/test/test_new_component.py": 70,
    "scripts/test/test_apple_module_refs.py": 70,
}


def suite_weight(path):
    try:
        rel = path.relative_to(ROOT).as_posix()
    except ValueError:
        rel = str(path)
    hint = HEAVY_SUITE_SECONDS.get(rel, 0)
    size = path.stat().st_size if path.exists() else 0
    return hint * 5000 + size


def select_suites(suites, index=0, count=1):
    if count < 1 or not 0 <= index < count:
        raise ValueError("Shard count must be positive and index must be within the count")
    # Longest-processing-time-first (LPT) greedy assignment guarantees every suite lands in exactly one shard
    # while spreading the heaviest suites across all shards instead of clustering them.
    ordered = sorted(suites, key=lambda path: (-suite_weight(path), str(path)))
    loads = [0] * count
    buckets = [[] for _ in range(count)]
    for suite in ordered:
        target = min(range(count), key=lambda i: (loads[i], i))
        buckets[target].append(suite)
        loads[target] += suite_weight(suite)
    return buckets[index]


# Each suite is its own python process and most wait on subprocesses, sockets or files, not the CPU: run in turn they
# can exceed this step's budget on a loaded CI machine while their CPU time is a fraction of it. Run several
# at once, each with its own HOME, and print each suite's output in one block when it ends so logs stay readable.
DEFAULT_JOBS = 6
# A few probe-heavy suites (e.g. test_affected_drift, which plans probes across
# every lane/table pattern) take 85-105 s on a loaded CI runner but ~27 s locally;
# the hard per-suite cap must leave headroom above that edge. Override per run
# with CI_PYTHON_SUITE_SECONDS. The whole launcher step is bounded separately
# (scripts.sh gives python-tests 600 s) and suites run concurrently.
SUITE_SECONDS = int(os.environ.get("CI_PYTHON_SUITE_SECONDS", "180"))


def toolchain_homes(environment):
    """Rust shims need their installed toolchain and shared Cargo cache after HOME is isolated."""
    home = Path(environment.get("HOME") or str(Path.home()))
    homes = {key: str(Path(value).expanduser().resolve())
             for key, value in environment.items() if key in {"RUSTUP_HOME", "CARGO_HOME"} and value}
    homes.setdefault("RUSTUP_HOME", str(home / ".rustup"))
    homes.setdefault("CARGO_HOME", str(home / ".cargo"))
    return homes


# Heavy or oversized unittest files can dominate a whole shard when run serially on one worker.
# Split those files internally across multiple disjoint method-level workers within the same shard when they have
# no module-level setup/loader hooks, so wall-clock time drops by ~3x while preserving 100% test coverage.
SPLIT_MIN_BYTES = 150_000
SPLIT_PARTS = 3


def split_suite_targets(suite, parts=SPLIT_PARTS):
    """Return disjoint dotted unittest target lists for a heavy/oversized suite, or None to run the whole module."""
    try:
        rel = suite.relative_to(ROOT).as_posix()
    except ValueError:
        rel = str(suite)
    try:
        if suite.stat().st_size < SPLIT_MIN_BYTES and rel not in HEAVY_SUITE_SECONDS:
            return None
        source = suite.read_text(encoding="utf-8", errors="replace")
        tree = ast.parse(source)
    except (OSError, SyntaxError):
        return None
    for node in tree.body:
        if isinstance(node, ast.FunctionDef) and node.name in {"load_tests", "setUpModule", "tearDownModule"}:
            return None
    methods = []
    for node in tree.body:
        if isinstance(node, ast.ClassDef):
            for child in node.body:
                if isinstance(child, ast.FunctionDef) and child.name.startswith("test_"):
                    methods.append(f"{suite.stem}.{node.name}.{child.name}")
    if len(methods) < parts * 4:
        return None
    buckets = [methods[i::parts] for i in range(parts)]
    return [bucket for bucket in buckets if bucket]


def run_suite(suite, home_root, lock, homes, targets=None, part_label=None):
    """Run one suite (or one disjoint partition of an oversized suite) with captured output; return (label, exit code)."""
    label = str(suite.relative_to(ROOT))
    if part_label:
        label = f"{label} [{part_label}]"
    home = tempfile.mkdtemp(prefix="h-", dir=home_root)
    env = dict(os.environ, HOME=home, **homes)
    started = time.monotonic()
    cmd = [sys.executable, "-B", "-m", "unittest", "-q", *(targets if targets else [suite.stem])]
    with tempfile.TemporaryFile(dir=home_root) as output:
        process = subprocess.Popen(resolve(cmd), cwd=suite.parent,
                                   env=env, stdout=output, stderr=subprocess.STDOUT, start_new_session=True)
        try:
            code = process.wait(timeout=SUITE_SECONDS)
            verdict = "PASS" if code == 0 else "FAIL"
        except subprocess.TimeoutExpired:
            terminate(process)
            code, verdict = 124, "TIMEOUT"
        output.seek(0)
        text = output.read().decode("utf-8", errors="replace")
    elapsed = time.monotonic() - started
    with lock:
        print(f"::group::{label}\n{text}", end="" if text.endswith("\n") or not text else "\n", flush=True)
        print(f"::endgroup::\n{verdict} {label} ({elapsed:.1f}s, exit {code})", flush=True)
    return label, (code if code >= 0 else 128 - code)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--shard-index", type=int, default=int(os.environ.get("CI_PYTHON_SHARD_INDEX", "0")))
    parser.add_argument("--shard-count", type=int, default=int(os.environ.get("CI_PYTHON_SHARD_COUNT", "1")))
    parser.add_argument("--jobs", type=int, default=int(os.environ.get("CI_PYTHON_JOBS", str(DEFAULT_JOBS))))
    args = parser.parse_args()
    if args.jobs < 1:
        parser.error("--jobs must be positive")
    found = [path for path in ROOT.joinpath("scripts").rglob("test_*.py") if "node_modules" not in path.parts]
    suites = [path for path in found if is_suite(path)]
    if args.shard_index == 0:
        for path in sorted(set(found) - set(suites)):
            print(f"SKIP {path.relative_to(ROOT)} (not a unittest suite)", flush=True)
    try:
        suites = select_suites(suites, args.shard_index, args.shard_count)
    except ValueError as error:
        parser.error(str(error))
    if not suites:
        sys.exit("FAIL no Python script suites discovered for shard")
    print(f"Python shard {args.shard_index + 1}/{args.shard_count}: {len(suites)} suites", flush=True)
    caches = json.loads(subprocess.check_output(["go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH"], text=True, timeout=30))
    # Resolve the caller's rustup home before the launcher replaces its own HOME; doing this in run_suite would be too late.
    homes = toolchain_homes(os.environ)
    failed = []
    with tempfile.TemporaryDirectory(prefix="persona-ci-home-", dir=os.environ.get("TMPDIR")) as home:
        cleaned = clean_environment(dict(os.environ))
        os.environ.clear()
        os.environ.update(cleaned)
        os.environ.update(caches)
        os.environ.update(HOME=home)
        reservations = [socket.socket(), socket.socket()]
        try:
            for reservation in reservations:
                reservation.bind(("127.0.0.1", 0))
            os.environ["MOCK_MESH_TEST_PORTS"] = ",".join(str(reservation.getsockname()[1]) for reservation in reservations)
        finally:
            for reservation in reservations:
                reservation.close()
        # Start the heaviest suites first (by weight) so long-running suites do not start near the tail of the shard
        # and serialize on a single remaining worker. Heavy/oversized suites split into disjoint method partitions when
        # multiple workers are available so no single file caps the shard's wall-clock time.
        suites = sorted(suites, key=lambda path: (-suite_weight(path), str(path)))
        tasks = []
        for suite in suites:
            parts = split_suite_targets(suite) if args.jobs > 1 else None
            if parts:
                for idx, bucket in enumerate(parts, start=1):
                    tasks.append((suite, bucket, f"{idx}/{len(parts)}"))
            else:
                tasks.append((suite, None, None))
        lock = threading.Lock()
        with concurrent.futures.ThreadPoolExecutor(max_workers=args.jobs) as pool:
            for label, code in pool.map(lambda item: run_suite(item[0], home, lock, homes, item[1], item[2]), tasks):
                if code:
                    failed.append(label)
    print(f"Python suites: {len(suites)}; failed: {len(failed)}")
    for suite in failed:
        print(f"FAIL {suite}")
    return bool(failed)


if __name__ == "__main__":
    sys.exit(main())
