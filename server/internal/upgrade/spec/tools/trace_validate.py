#!/usr/bin/env python3
"""Refine real Go drill JSONL traces against the TLC UnifiedCutover graph.

Each JSONL file is one scenario: ordered checkpoints with an action delta and a
normalized state projection. The validator keeps the set of graph nodes
consistent with every checkpoint so far (an existential frontier), advances it
through the recorded action labels, and filters by the observed fields. A
trace is inside the legal transition graph iff the frontier never becomes
empty. Fields absent from a checkpoint are unobserved wildcards; this is the
same projection discipline as the independent BFS proof.

The built-in tamper self-test mutates genuine traces (illegal action, illegal
field, illegal jump) and requires every mutation to be rejected.

Usage:
  trace_validate.py graph.dot trace.jsonl [trace2.jsonl ...] [--json out.json]
  trace_validate.py graph.dot --trace-dir DIR [--tamper-selftest]
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import graph_check as gc  # noqa: E402

# JSON trace key -> DOT/TLC field name.
FIELD_MAP = {
    "site": "site",
    "phase": "phase",
    "marker": "marker",
    "image": "image",
    "run": "run",
    "work": "work",
    "receipt": "receipt",
    "evidence": "evidence",
    "guard_prev": "guardPrev",
    "backup": "backup",
    "count": "count",
    "crashes": "crashes",
    "old_writers": "oldW",
    "new_writers": "newW",
    "decisions": "decisions",
}


def normalize_value(key: str, value):
    if key in ("old_writers", "new_writers", "decisions"):
        return frozenset(value or [])
    return value


def observed_fields(state: dict):
    """Yield (dot_field, value) for fields the drill actually observed."""
    for jkey, dkey in FIELD_MAP.items():
        if jkey not in state:
            continue
        value = state[jkey]
        if value is None:
            continue
        if isinstance(value, str) and value == "":
            continue
        if isinstance(value, (list, dict)) and len(value) == 0:
            continue
        yield dkey, normalize_value(jkey, value)


def advance(frontier, actions, edges):
    for action in actions or []:
        base = gc.base_action(str(action))
        nxt = set()
        for a in frontier:
            for act, b in edges.get(a, []):
                if gc.base_action(act) == base:
                    nxt.add(b)
        frontier = nxt
        if not frontier:
            return frontier
    return frontier


def matches(node_fields: dict, state: dict):
    for dkey, value in observed_fields(state):
        if node_fields.get(dkey) != value:
            return False
    return True


def validate_records(records, states, edges, starts):
    """Return (ok, reason, final_run).

    A checkpoint may carry ``"seed": true``. Journal-level drills construct a
    durable precondition through the real API (for example MarkMayCommit then
    RecordCommitted) without recording the whole production pipeline; such a
    row seeds the frontier at *every* graph node matching its projection. Every
    TLC graph node is reachable from Init by construction, so a seeded state is
    still inside the graph, and every later delta is edge-checked normally.
    """
    if not records:
        return False, "empty trace", None
    frontier = set(starts)
    for i, row in enumerate(records):
        actions = row.get("actions", []) or []
        state = row.get("state", {})
        if row.get("seed"):
            frontier = set(states.keys())
        frontier = advance(frontier, actions, edges)
        if not frontier:
            return False, f"checkpoint {i}: action sequence {actions!r} has no legal edge", None
        frontier = {n for n in frontier if matches(states[n], state)}
        if not frontier:
            observed = dict(observed_fields(state))
            return False, f"checkpoint {i}: observed state {observed} matches no reached graph node", None
    final = records[-1].get("state", {})
    return True, "ok", final.get("run")


def load_trace(path: Path):
    records = []
    with path.open(encoding="utf-8") as fh:
        for ln, line in enumerate(fh, 1):
            line = line.strip()
            if not line:
                continue
            try:
                records.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise ValueError(f"{path}:{ln}: invalid JSON: {exc}") from exc
    return records


def tamper_selftest(traces, states, edges, starts):
    """Mutate real traces and confirm each illegal mutation is rejected."""
    checks = []

    # Directed tampers need a full from-Init rollback-terminal trace: a seed
    # row resets the frontier to every node, which would neutralize the
    # "first action" mutation. Pick the longest non-seed trace ending in a
    # rollback receipt; fall back to the longest non-seed trace.
    def is_full(recs):
        return recs and not any(r.get("seed") for r in recs)

    rollback = [(p, r) for p, r in traces.items()
                if is_full(r) and r[-1].get("state", {}).get("receipt") == "rollback"]
    pool = rollback or [(p, r) for p, r in traces.items() if is_full(r)]
    if not pool:
        # Only seed fragments are loaded: the universal unknown-action checks
        # below still run; directed graph-path tampers are covered by the
        # combined suite that includes a full trace.
        for path, recs in traces.items():
            m = json.loads(json.dumps(recs))
            if m:
                m[0]["actions"] = ["DefinitelyNotAnAction"]
            ok, _, _ = validate_records(m, states, edges, starts)
            checks.append((f"unknown action rejected for {Path(path).name}", not ok, "frontier empty"))
        return checks

    base_path, records = max(pool, key=lambda kv: len(kv[1]))
    ok, reason, _ = validate_records(records, states, edges, starts)
    checks.append((f"genuine trace accepted ({Path(base_path).name})", ok, reason))

    # 1. Replace the first delta with an action that is not enabled at init.
    m = json.loads(json.dumps(records))
    if m:
        m[0]["actions"] = ["Commit"]
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("illegal first action Commit rejected", not ok, reason))

    # 2. Skip the Reserve/Prepare prefix and claim directly.
    m = json.loads(json.dumps(records))
    if len(m) >= 2:
        m[1]["actions"] = ["Claim"]
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("skipped Reserve/Prepare jump rejected", not ok, reason))

    # 3. Contradict the receipt direction on the final old-image resolved state.
    m = json.loads(json.dumps(records))
    if m:
        m[-1]["state"]["receipt"] = "none"
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("receipt downgrade on old resolved state rejected", not ok, reason))

    # 4. Forge a committed+watch+up state that the fixed graph never contains.
    m = json.loads(json.dumps(records))
    if m:
        m[-1]["state"].update({"phase": "committed", "marker": "watch", "run": "up",
                               "receipt": "none"})
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("committed+watch+up forgery rejected", not ok, reason))

    # 5. Insert a stuck terminal (the ablated wedge) into a strict trace.
    m = json.loads(json.dumps(records))
    if m:
        m[-1]["state"]["run"] = "stuck"
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("stuck-terminal forgery rejected", not ok, reason))

    # 6. Every loaded trace must reject a nonexistent action name.
    for path, recs in traces.items():
        m = json.loads(json.dumps(recs))
        if not m:
            continue
        m[0]["actions"] = ["DefinitelyNotAnAction"]
        ok, _, _ = validate_records(m, states, edges, starts)
        checks.append((f"unknown action rejected for {Path(path).name}", not ok, "frontier empty"))

    return checks


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("dot", type=Path)
    ap.add_argument("traces", nargs="*", type=Path)
    ap.add_argument("--trace-dir", type=Path, default=None)
    ap.add_argument("--json", type=Path, default=None)
    ap.add_argument("--tamper-selftest", action="store_true")
    args = ap.parse_args()

    states, edges, starts = gc.parse_graph(args.dot)
    print(f"graph: {len(states)} states, {sum(len(v) for v in edges.values())} edges, "
          f"{len(starts)} initial")

    files = list(args.traces)
    if args.trace_dir:
        files += sorted(args.trace_dir.glob("*.jsonl"))
    if not files:
        print("ERROR: no trace files given")
        return 2

    traces = {}
    report = {"traces": {}}
    all_ok = True
    total_cp = 0
    for path in files:
        records = load_trace(path)
        traces[str(path)] = records
        ok, reason, final_run = validate_records(records, states, edges, starts)
        total_cp += len(records)
        scenarios = {r.get("scenario", "?") for r in records}
        print(f"TRACE {path.name:42s} checkpoints={len(records):3d} "
              f"scenario={','.join(sorted(scenarios))} final_run={final_run} "
              f"{'INSIDE' if ok else 'OUTSIDE'}")
        if not ok:
            print(f"    REJECTED: {reason}")
            all_ok = False
        report["traces"][path.name] = {"checkpoints": len(records), "ok": ok,
                                        "reason": reason, "final_run": final_run}

    if args.tamper_selftest:
        print("\ntamper self-test:")
        for label, passed, detail in tamper_selftest(traces, states, edges, starts):
            print(f"  [{'PASS' if passed else 'FAIL'}] {label} ({detail})")
            if not passed:
                all_ok = False

    if args.json:
        args.json.write_text(json.dumps(report, indent=2), encoding="utf-8")

    if all_ok:
        print(f"\nPASS: {len(files)} real drill trace(s), {total_cp} checkpoints "
              f"are inside the legal transition graph")
        return 0
    print("\nFAIL: one or more traces are outside the graph or a tamper was accepted")
    return 1


if __name__ == "__main__":
    sys.exit(main())
