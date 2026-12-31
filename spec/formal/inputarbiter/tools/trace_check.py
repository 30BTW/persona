#!/usr/bin/env python3
"""Align real Go arbiter JSONL traces with the InputArbiterU1 TLA+ model.

Checks per stream:
  * contiguous seq 0..N-1 within one scenario;
  * every recorded action is declared in the TLA+ spec (action-name alignment);
  * the eight safety invariants hold over the exported state (the Python mirror
    of AllSafe), using the Go implementation's queue capacity.

Standard library only. Used by scripts/ci/verify_formal_inputarbiter.sh.
"""
from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path

GO_QUEUE_CAPACITY = 32

ACTION_RE = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*)\s*==", re.MULTILINE)


def declared_actions(spec_text: str) -> set[str]:
    return set(ACTION_RE.findall(spec_text))


def _as_list(value) -> list:
    return value if isinstance(value, list) else []


def check_state(state: dict, violations: list[str], where: str) -> None:
    owner = state.get("owner", "") or ""
    epoch = int(state.get("leaseEpoch", 0) or 0)
    closed = int(state.get("closedEpoch", 0) or 0)
    human = int(state.get("humanEpoch", 0) or 0)
    approval = int(state.get("approvalRevision", 0) or 0)
    protected = bool(state.get("protected", False))
    stopped = bool(state.get("stopped", False))
    depth = int(state.get("queueDepth", 0) or 0)
    canceled = bool(state.get("queueCanceled", False))
    mods = _as_list(state.get("heldModifiers", []))
    buttons = _as_list(state.get("heldButtons", []))

    # 1. Single owner / owner-epoch consistency.
    if not (owner == "" or epoch > 0):
        violations.append(f"{where}: SingleOwner violated (owner={owner!r}, epoch={epoch})")
    if (owner == "") != (epoch == 0):
        violations.append(f"{where}: OwnerEpochConsistent violated")

    # 2/7. Epoch fence: a live lease is newer than every closed epoch.
    if epoch != 0 and epoch <= closed:
        violations.append(f"{where}: EpochFence violated (lease={epoch}, closed={closed})")

    # 3. Held sets are well formed.
    if not all(isinstance(k, str) and k for k in mods + buttons):
        violations.append(f"{where}: HeldWellFormed violated")

    # 4. No Agent-held input while idle or stopped.
    if (owner == "" or stopped) and (mods or buttons):
        violations.append(
            f"{where}: SafeRelease violated (mods={mods}, buttons={buttons}, owner={owner!r}, stopped={stopped})"
        )

    # 5. Approval revision.
    if owner != "" and approval <= 0:
        violations.append(f"{where}: ApprovalConsistency violated (revision={approval})")

    # 6. Protected app never owns a lease.
    if protected and owner != "":
        violations.append(f"{where}: ProtectedNoLease violated (owner={owner!r})")

    # 8. Bounded queue and cancel/replay fence.
    if depth > GO_QUEUE_CAPACITY:
        violations.append(f"{where}: QueueBounded violated (depth={depth})")
    if canceled and depth != 0:
        violations.append(f"{where}: CancelNoReplay violated (canceled with depth={depth})")

    # Monotonic human epoch within a stream is checked by the caller across rows.
    _ = human


def transition_violation(action: str, prev: dict, cur: dict, requester: str = "") -> str | None:
    """Replay one recorded transition and check its observable effect.

    The TLA+ model and Go arbiter share these action semantics; this turns the corpus from a state/name
    alignment check into a transition refinement check. `prev` is the state before the row's action.
    """
    def num(s, k):
        return int(s.get(k, 0) or 0)

    def keys(s, k):
        return set(_as_list(s.get(k, [])))

    owner = lambda s: s.get("owner", "") or ""
    epoch = lambda s: num(s, "leaseEpoch")
    depth = lambda s: num(s, "queueDepth")
    canceled = lambda s: bool(s.get("queueCanceled", False))
    protected = lambda s: bool(s.get("protected", False))

    a = action.split("(", 1)[0]
    if a == "Acquire":
        if not owner(cur) or epoch(cur) <= 0 or num(cur, "approvalRevision") <= 0:
            return "Acquire did not open a lease"
    elif a == "AcquireReapproval":
        if owner(cur) != owner(prev) or epoch(cur) <= epoch(prev):
            return "AcquireReapproval did not advance the epoch"
    elif a == "AcquireRenew":
        if owner(cur) != owner(prev) or epoch(cur) != epoch(prev):
            return "AcquireRenew changed owner/epoch"
    elif a.startswith("AcquireDenied"):
        if owner(cur) != owner(prev) or epoch(cur) != epoch(prev):
            return f"{a} must leave the lease unchanged"
    elif a in ("KeyUp", "ButtonUp"):
        if len(keys(cur, "heldModifiers" if a == "KeyUp" else "heldButtons")) > \
           len(keys(prev, "heldModifiers" if a == "KeyUp" else "heldButtons")):
            return f"{a} increased the held set"
    elif a.endswith("Denied") or a in ("ActionEndStale", "DequeueEmpty"):
        if owner(cur) != owner(prev) or epoch(cur) != epoch(prev) or depth(cur) != depth(prev):
            return f"{a} must be a no-op transition"
    elif a == "HumanPreempt":
        if owner(cur) != "" or epoch(cur) != 0:
            return "HumanPreempt did not close the lease"
        if num(cur, "humanEpoch") != num(prev, "humanEpoch") + 1:
            return "HumanPreempt did not advance humanEpoch"
        if keys(cur, "heldModifiers") or keys(cur, "heldButtons"):
            return "HumanPreempt left held input"
        if not canceled(cur):
            return "HumanPreempt did not cancel the queue"
    elif a in ("Release", "Close"):
        if owner(cur) != "" or epoch(cur) != 0 or keys(cur, "heldModifiers") or keys(cur, "heldButtons"):
            return f"{a} did not release the lease/input"
        if not canceled(cur):
            return f"{a} did not cancel the queue"
    elif a == "Crash":
        if not bool(cur.get("stopped", False)) or owner(cur) != "":
            return "Crash did not stop and close the lease"
    elif a == "Reconnect":
        if owner(cur) != "" or epoch(cur) != 0 or not canceled(cur):
            return "Reconnect did not fence the old lease/queue"
    elif a == "Enqueue":
        if depth(cur) != depth(prev) + 1:
            return "Enqueue did not grow the bounded queue by one"
    elif a == "EnqueueDeniedFull":
        if depth(cur) != depth(prev) or canceled(cur) != canceled(prev):
            return "EnqueueDeniedFull must leave state unchanged"
    elif a == "CancelQueue":
        if depth(cur) != 0 or not canceled(cur):
            return "CancelQueue did not clear and cancel the queue"
    elif a == "Dequeue":
        if depth(cur) != max(0, depth(prev) - 1):
            return "Dequeue did not remove one item"
    elif a in ("RefuseNotFoundSameOwner", "RefuseAmbiguousSameOwner"):
        if owner(prev) == "" or epoch(prev) <= 0:
            return f"{a} requires the requester's live lease to revoke"
        if requester and owner(prev) != requester:
            return f"{a} revoked owner {owner(prev)!r} instead of requester {requester!r}"
        if owner(cur) != "" or epoch(cur) != 0:
            return f"{a} did not revoke the lease"
        if num(cur, "closedEpoch") != epoch(prev):
            return f"{a} did not close the refused epoch"
        if keys(cur, "heldModifiers") or keys(cur, "heldButtons"):
            return f"{a} did not safe-release held input"
        if not canceled(cur) or depth(cur) != 0:
            return f"{a} did not clear and cancel the queue"
        if protected(cur):
            return f"{a} did not clear the protected flag"
    elif a in ("RefuseNotFoundOtherOwner", "RefuseAmbiguousOtherOwner"):
        if owner(prev) == "" or epoch(prev) <= 0:
            return f"{a} requires another owner's live lease to preserve"
        if requester and owner(prev) == requester:
            return f"{a} must not treat the live owner as a different owner"
        unchanged = (
            owner(cur) == owner(prev)
            and epoch(cur) == epoch(prev)
            and num(cur, "closedEpoch") == num(prev, "closedEpoch")
            and num(cur, "humanEpoch") == num(prev, "humanEpoch")
            and num(cur, "approvalRevision") == num(prev, "approvalRevision")
            and num(cur, "treeRevision") == num(prev, "treeRevision")
            and keys(cur, "heldModifiers") == keys(prev, "heldModifiers")
            and keys(cur, "heldButtons") == keys(prev, "heldButtons")
            and depth(cur) == depth(prev)
            and canceled(cur) == canceled(prev)
            and protected(cur) == protected(prev)
        )
        if not unchanged:
            return f"{a} must preserve the live owner's lease, held input and queue"
    elif a in ("RefuseNotFoundNoLease", "RefuseAmbiguousNoLease"):
        if owner(prev) != "" or epoch(prev) != 0:
            return f"{a} requires no live lease"
        if owner(cur) != "" or epoch(cur) != 0:
            return f"{a} must leave the arbiter idle"
        if protected(cur):
            return f"{a} did not clear the protected flag"
        unchanged = (
            num(cur, "closedEpoch") == num(prev, "closedEpoch")
            and num(cur, "humanEpoch") == num(prev, "humanEpoch")
            and num(cur, "approvalRevision") == num(prev, "approvalRevision")
            and keys(cur, "heldModifiers") == keys(prev, "heldModifiers")
            and keys(cur, "heldButtons") == keys(prev, "heldButtons")
            and depth(cur) == depth(prev)
            and canceled(cur) == canceled(prev)
        )
        if not unchanged:
            return f"{a} must not release or change active state"
    elif a == "MarkProtected":
        if owner(prev) == "" or epoch(prev) <= 0:
            return "MarkProtected requires a live lease to revoke"
        if not protected(cur):
            return "MarkProtected did not mark the target protected"
        if owner(cur) != "" or epoch(cur) != 0:
            return "MarkProtected did not revoke the live lease"
        if num(cur, "closedEpoch") != epoch(prev):
            return "MarkProtected did not close the revoked epoch"
        if keys(cur, "heldModifiers") or keys(cur, "heldButtons"):
            return "MarkProtected did not safe-release held input"
        if not canceled(cur) or depth(cur) != 0:
            return "MarkProtected did not clear and cancel the queue"
    return None


def check_file(path: Path, actions: set[str]) -> tuple[bool, int, list[str]]:
    rows: list[dict] = []
    with path.open(encoding="utf-8") as handle:
        for lineno, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                row = json.loads(line)
            except json.JSONDecodeError as exc:
                return False, 0, [f"{path.name}:{lineno}: invalid JSON: {exc}"]
            if not isinstance(row, dict):
                return False, 0, [f"{path.name}:{lineno}: row is not an object"]
            rows.append(row)

    if not rows:
        return False, 0, [f"{path.name}: empty trace"]

    violations: list[str] = []
    scenario = None
    expected_seq = 0
    prev_human = 0
    prev_state: dict = {}
    streams = 0
    for index, row in enumerate(rows):
        seq = row.get("seq")
        name = row.get("scenario")
        if name != scenario or seq == 0:
            if scenario is not None:
                streams += 1
            scenario = name
            expected_seq = 0
            prev_human = 0
            prev_state = {}
        if seq != expected_seq:
            violations.append(f"{path.name}: seq {seq} != {expected_seq} at row {index}")
        expected_seq += 1

        state = row.get("state", {})
        if not isinstance(state, dict):
            violations.append(f"{path.name}:{index}: state is not an object")
            continue

        for action in _as_list(row.get("actions", [])):
            raw = str(action)
            base = raw.split("(", 1)[0]
            if base not in actions:
                violations.append(f"{path.name}: action {base!r} is not declared in the TLA+ spec")
            requester = ""
            if raw.startswith(base + "(") and raw.endswith(")"):
                requester = raw[len(base) + 1:-1]
            replay = transition_violation(base, prev_state, state, requester)
            if replay:
                violations.append(f"{path.name} seq={seq} {base}: {replay}")

        where = f"{path.name} seq={seq} action={row.get('actions')}"
        check_state(state, violations, where)
        human = int(state.get("humanEpoch", 0) or 0)
        if human < prev_human:
            violations.append(f"{where}: humanEpoch regressed {prev_human} -> {human}")
        prev_human = human
        prev_state = state

    streams += 1
    return (not violations), streams, violations


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--spec", type=Path, required=True)
    parser.add_argument("--trace-dir", type=Path, required=True)
    parser.add_argument("--json", type=Path)
    args = parser.parse_args()

    actions = declared_actions(args.spec.read_text(encoding="utf-8"))
    files = sorted(args.trace_dir.glob("*.jsonl"))
    if not files:
        print(f"no JSONL traces in {args.trace_dir}", file=sys.stderr)
        return 1

    all_violations: list[str] = []
    total_streams = 0
    for path in files:
        ok, streams, violations = check_file(path, actions)
        total_streams += streams
        status = "OK " if ok else "FAIL"
        print(f"  {status} {path.name} ({streams} stream(s))")
        all_violations.extend(violations)

    report = {
        "files": len(files),
        "streams": total_streams,
        "actions_declared": len(actions),
        "violations": all_violations,
    }
    if args.json:
        args.json.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")

    if all_violations:
        for v in all_violations:
            print(f"  VIOLATION {v}", file=sys.stderr)
        print(f"trace check FAILED: {len(all_violations)} violation(s)", file=sys.stderr)
        return 1

    print(f"trace check passed: {len(files)} file(s), {total_streams} stream(s), "
          f"{len(actions)} declared actions")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
