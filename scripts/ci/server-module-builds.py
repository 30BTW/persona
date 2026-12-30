#!/usr/bin/env python3
"""Run server 'Builds without each module' with bounded parallelism.

Compiles the module-free server and executes ./internal/modules/all/... for every
server/internal/modules/<id>/module.json with tag persona_without_<id> (hyphens
mapped to underscores), then runs the untagged ./internal/archguard suite once.
"""
from __future__ import annotations

import concurrent.futures
import os
from pathlib import Path
import subprocess
import sys
import time


DEFAULT_JOBS = 4
DEFAULT_GO_PROCS = 4


def parse_positive_int(raw, name, default):
    value = default if raw is None or not str(raw).strip() else raw
    text = str(value).strip()
    if not text.isdigit() or int(text) < 1:
        raise ValueError(f"{name} must be a positive integer; got {raw!r}")
    return int(text)


def discover_modules(server_dir: Path) -> list[str]:
    modules_dir = server_dir / "internal" / "modules"
    if not modules_dir.is_dir():
        return []
    return sorted(path.parent.name for path in modules_dir.glob("*/module.json"))


def tag_for_module(module_id: str) -> str:
    return "persona_without_" + module_id.replace("-", "_")


def run_module_check(server_dir: Path, module_id: str, go_procs: int) -> tuple[str, int, float, str]:
    tag = tag_for_module(module_id)
    started = time.monotonic()
    chunks: list[str] = [f"=== module without {module_id} (tag={tag}, -p {go_procs}) ===\n"]
    commands = (
        ["go", "build", "-p", str(go_procs), "-tags", tag, "./..."],
        ["go", "test", "-p", str(go_procs), "-tags", tag, "-count=1", "-timeout=4m", "./internal/modules/all/..."],
    )
    rc = 0
    for cmd in commands:
        proc = subprocess.run(
            cmd,
            cwd=str(server_dir),
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        if proc.stdout:
            chunks.append(proc.stdout)
        if proc.returncode != 0:
            rc = proc.returncode
            chunks.append(f"FAILED ({module_id}): {' '.join(cmd)} exited {rc}\n")
            break
    elapsed = time.monotonic() - started
    return module_id, rc, elapsed, "".join(chunks)


def main(argv: list[str] | None = None) -> int:
    _ = argv
    server_dir = Path("server").resolve()
    try:
        jobs = parse_positive_int(os.environ.get("CI_SERVER_MODULE_JOBS"), "CI_SERVER_MODULE_JOBS", DEFAULT_JOBS)
        go_procs = parse_positive_int(os.environ.get("CI_SERVER_MODULE_GO_PROCS"), "CI_SERVER_MODULE_GO_PROCS", DEFAULT_GO_PROCS)
    except ValueError as error:
        print(f"server-module-builds: {error}", file=sys.stderr)
        return 2

    modules = discover_modules(server_dir)
    if not modules:
        print("server-module-builds: no server/internal/modules/*/module.json found", file=sys.stderr)
        return 1

    workers = min(jobs, len(modules))
    started = time.monotonic()
    print(f"server-module-builds: checking {len(modules)} modules with {workers} workers (-p {go_procs} each)", flush=True)

    results: dict[str, tuple[int, float, str]] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as pool:
        future_to_module = {
            pool.submit(run_module_check, server_dir, module_id, go_procs): module_id
            for module_id in modules
        }
        for future in concurrent.futures.as_completed(future_to_module):
            module_id, rc, elapsed, output = future.result()
            results[module_id] = (rc, elapsed, output)

    failures: list[str] = []
    for module_id in modules:
        rc, elapsed, output = results[module_id]
        sys.stdout.write(output)
        verdict = "PASS" if rc == 0 else f"FAIL (exit {rc})"
        print(f"--- {verdict} module without {module_id} ({elapsed:.1f}s) ---", flush=True)
        if rc != 0:
            failures.append(module_id)

    if failures:
        print(
            f"server-module-builds: {len(failures)} module build(s) failed: {' '.join(failures)}",
            file=sys.stderr,
        )
        return 1

    arch_started = time.monotonic()
    print("=== untagged ./internal/archguard ===", flush=True)
    arch = subprocess.run(
        ["go", "test", "-count=1", "-timeout=4m", "./internal/archguard"],
        cwd=str(server_dir),
    )
    if arch.returncode != 0:
        print(f"server-module-builds: ./internal/archguard failed (exit {arch.returncode})", file=sys.stderr)
        return arch.returncode

    print(
        f"server-module-builds: all {len(modules)} module-omission checks + archguard passed "
        f"(archguard {time.monotonic() - arch_started:.1f}s, total {time.monotonic() - started:.1f}s)",
        flush=True,
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
