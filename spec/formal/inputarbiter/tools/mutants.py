#!/usr/bin/env python3
"""Mutation-probe matrix for InputArbiterU1.

Each probe weakens one safety guard/update in a temporary copy of the spec. A
probe is "killed" when TLC reports an invariant violation (non-zero exit). A
probe that TLC still accepts means the corresponding safety property is not
actually checked and the spec must be strengthened. Each anchor must match the
spec exactly once; a missing or duplicate anchor fails the probe.

Standard library only. Invoked by scripts/ci/verify_formal_inputarbiter.sh with
the pinned tla2tools.jar resolved by spec/formal/harness/common.sh.
"""
from __future__ import annotations

import argparse
import json
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

SPEC_NAME = "InputArbiterU1.tla"
CFG_NAME = "normal.cfg"

# id, requirement, exact old text, replacement, expected observed invariant hint.
MUTANTS = [
    (
        "M1_owner_epoch_consistency",
        "1 SingleOwner",
        "        /\\ app = \"ok\"\n"
        "        /\\ nextEpoch < MaxEpoch\n"
        "        /\\ owner' = o\n"
        "        /\\ nextEpoch' = nextEpoch + 1",
        "        /\\ app = \"ok\"\n"
        "        /\\ nextEpoch < MaxEpoch\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ nextEpoch' = nextEpoch + 1",
        "OwnerEpochConsistent",
    ),
    (
        "M2_stale_epoch_revive",
        "2 StaleEpochRejected / 7 ReconnectFence",
        "        /\\ app = \"ok\"\n"
        "        /\\ nextEpoch < MaxEpoch\n"
        "        /\\ owner' = o\n"
        "        /\\ nextEpoch' = nextEpoch + 1\n"
        "        /\\ leaseEpoch' = nextEpoch + 1",
        "        /\\ app = \"ok\"\n"
        "        /\\ nextEpoch < MaxEpoch\n"
        "        /\\ owner' = o\n"
        "        /\\ nextEpoch' = nextEpoch + 1\n"
        "        /\\ leaseEpoch' = closedEpoch",
        "EpochFence",
    ),
    (
        "M3_protected_lease",
        "6 ProtectedNoLease",
        "        /\\ ~stopped\n        /\\ ~protected\n        /\\ app = \"ok\"",
        "        /\\ ~stopped\n        /\\ TRUE\n        /\\ app = \"ok\"",
        "ProtectedNoLease",
    ),
    (
        "M4_preempt_keeps_held_keys",
        "3 KeyUpPairing / 4 SafeReleaseOnStop",
        "    /\\ humanEpoch' = humanEpoch + 1\n"
        "    /\\ closedEpoch' = leaseEpoch\n"
        "    /\\ owner' = \"\"\n"
        "    /\\ leaseEpoch' = 0\n"
        "    /\\ queueDepth' = 0\n"
        "    /\\ queueCanceled' = TRUE\n"
        "    /\\ heldMods' = {}\n"
        "    /\\ heldButtons' = {}",
        "    /\\ humanEpoch' = humanEpoch + 1\n"
        "    /\\ closedEpoch' = leaseEpoch\n"
        "    /\\ owner' = \"\"\n"
        "    /\\ leaseEpoch' = 0\n"
        "    /\\ queueDepth' = 0\n"
        "    /\\ queueCanceled' = TRUE\n"
        "    /\\ heldMods' = heldMods\n"
        "    /\\ heldButtons' = heldButtons",
        "SafeRelease",
    ),
    (
        "M5_approval_revision_zero",
        "5 ApprovalConsistency",
        "        /\\ app = \"ok\"\n"
        "        /\\ nextEpoch < MaxEpoch\n"
        "        /\\ owner' = o\n"
        "        /\\ nextEpoch' = nextEpoch + 1\n"
        "        /\\ leaseEpoch' = nextEpoch + 1\n"
        "        /\\ leaseApproval' = approv\n"
        "        /\\ approvalRevision' = approv",
        "        /\\ app = \"ok\"\n"
        "        /\\ nextEpoch < MaxEpoch\n"
        "        /\\ owner' = o\n"
        "        /\\ nextEpoch' = nextEpoch + 1\n"
        "        /\\ leaseEpoch' = nextEpoch + 1\n"
        "        /\\ leaseApproval' = 0\n"
        "        /\\ approvalRevision' = approv",
        "ApprovalConsistency",
    ),
    (
        "M6_queue_bound_guard",
        "8 BoundedQueue",
        "    /\\ queueDepth < Capacity",
        "    /\\ TRUE",
        "QueueBounded",
    ),
    (
        "M7_cancel_keeps_depth",
        "8 CancelNoReplay",
        "CancelQueue ==\n    /\\ queueDepth' = 0\n    /\\ queueCanceled' = TRUE",
        "CancelQueue ==\n    /\\ queueDepth' = queueDepth\n    /\\ queueCanceled' = TRUE",
        "CancelNoReplay",
    ),
    (
        "M8_reconnect_keeps_owner",
        "7 ReconnectFence",
        "Reconnect ==\n    \\E oldEpoch \\in 1..MaxEpoch :\n        /\\ (leaseEpoch > 0 /\\ oldEpoch = leaseEpoch)\n           \\/ (leaseEpoch = 0 /\\ oldEpoch = closedEpoch)\n        /\\ owner' = \"\"",
        "Reconnect ==\n    \\E oldEpoch \\in 1..MaxEpoch :\n        /\\ (leaseEpoch > 0 /\\ oldEpoch = leaseEpoch)\n           \\/ (leaseEpoch = 0 /\\ oldEpoch = closedEpoch)\n        /\\ owner' = owner",
        "OwnerEpochConsistent",
    ),
    (
        "M9_same_owner_refusal_no_revoke",
        "refusal same-owner revoke",
        "RefuseNotFoundSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = 0\n"
        "        /\\ queueCanceled' = TRUE\n"
        "        /\\ heldMods' = {}\n"
        "        /\\ heldButtons' = {}\n"
        "        /\\ refusal' = [kind |-> \"same\", keptOwner |-> \"\", keptEpoch |-> 0, keptMods |-> {}, keptButtons |-> {}, keptDepth |-> 0, keptCanceled |-> FALSE]\n"
        "        /\\ UNCHANGED <<nextEpoch, humanEpoch, approvalRevision, leaseApproval, treeRevision, stopped, physicalMods, physicalButtons>>",
        "RefuseNotFoundSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = owner\n"
        "        /\\ refusal' = [kind |-> \"same\", keptOwner |-> \"\", keptEpoch |-> 0, keptMods |-> {}, keptButtons |-> {}, keptDepth |-> 0, keptCanceled |-> FALSE]\n"
        "        /\\ UNCHANGED <<leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>",
        "RefusalContract",
    ),
    (
        "M10_same_owner_refusal_keeps_held",
        "refusal same-owner safe HID release (notFound)",
        "RefuseNotFoundSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = 0\n"
        "        /\\ queueCanceled' = TRUE\n"
        "        /\\ heldMods' = {}\n"
        "        /\\ heldButtons' = {}\n"
        "        /\\ refusal' = [kind |-> \"same\", keptOwner |-> \"\", keptEpoch |-> 0, keptMods |-> {}, keptButtons |-> {}, keptDepth |-> 0, keptCanceled |-> FALSE]",
        "RefuseNotFoundSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = 0\n"
        "        /\\ queueCanceled' = TRUE\n"
        "        /\\ heldMods' = heldMods\n"
        "        /\\ heldButtons' = heldButtons\n"
        "        /\\ refusal' = [kind |-> \"same\", keptOwner |-> \"\", keptEpoch |-> 0, keptMods |-> {}, keptButtons |-> {}, keptDepth |-> 0, keptCanceled |-> FALSE]",
        "SafeRelease",
    ),
    (
        "M11_same_owner_refusal_keeps_queue",
        "refusal same-owner queue cancel",
        "RefuseNotFoundSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = 0\n"
        "        /\\ queueCanceled' = TRUE",
        "RefuseNotFoundSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = queueDepth\n"
        "        /\\ queueCanceled' = TRUE",
        "CancelNoReplay",
    ),
    (
        "M12_other_owner_refusal_revokes",
        "refusal different-owner preserve lease",
        "RefuseNotFoundOtherOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner /= \"\"\n"
        "        /\\ owner /= r\n"
        "        /\\ refusal' = [kind |-> \"otherLive\", keptOwner |-> owner, keptEpoch |-> leaseEpoch, keptMods |-> heldMods, keptButtons |-> heldButtons, keptDepth |-> queueDepth, keptCanceled |-> queueCanceled]\n"
        "        /\\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>",
        "RefuseNotFoundOtherOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner /= \"\"\n"
        "        /\\ owner /= r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = 0\n"
        "        /\\ queueCanceled' = TRUE\n"
        "        /\\ heldMods' = {}\n"
        "        /\\ heldButtons' = {}\n"
        "        /\\ refusal' = [kind |-> \"otherLive\", keptOwner |-> owner, keptEpoch |-> leaseEpoch, keptMods |-> heldMods, keptButtons |-> heldButtons, keptDepth |-> queueDepth, keptCanceled |-> queueCanceled]\n"
        "        /\\ UNCHANGED <<nextEpoch, humanEpoch, approvalRevision, leaseApproval, treeRevision, stopped, physicalMods, physicalButtons>>",
        "RefusalContract",
    ),
    (
        "M13_other_owner_refusal_clears_held",
        "refusal different-owner preserve held input",
        "RefuseNotFoundOtherOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner /= \"\"\n"
        "        /\\ owner /= r\n"
        "        /\\ refusal' = [kind |-> \"otherLive\", keptOwner |-> owner, keptEpoch |-> leaseEpoch, keptMods |-> heldMods, keptButtons |-> heldButtons, keptDepth |-> queueDepth, keptCanceled |-> queueCanceled]\n"
        "        /\\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>",
        "RefuseNotFoundOtherOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner /= \"\"\n"
        "        /\\ owner /= r\n"
        "        /\\ heldMods' = {}\n"
        "        /\\ heldButtons' = {}\n"
        "        /\\ refusal' = [kind |-> \"otherLive\", keptOwner |-> owner, keptEpoch |-> leaseEpoch, keptMods |-> heldMods, keptButtons |-> heldButtons, keptDepth |-> queueDepth, keptCanceled |-> queueCanceled]\n"
        "        /\\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, physicalMods, physicalButtons>>",
        "RefusalContract",
    ),
    (
        "M14_protected_refusal_keeps_owner",
        "refusal protected fail-closed revoke",
        "MarkProtected ==\n"
        "    /\\ owner /= \"\"\n"
        "    /\\ protected' = TRUE\n"
        "    /\\ owner' = \"\"",
        "MarkProtected ==\n"
        "    /\\ owner /= \"\"\n"
        "    /\\ protected' = TRUE\n"
        "    /\\ owner' = owner",
        "ProtectedNoLease",
    ),
    (
        "M15_protected_refusal_not_marked",
        "refusal protected flag",
        "MarkProtected ==\n"
        "    /\\ owner /= \"\"\n"
        "    /\\ protected' = TRUE",
        "MarkProtected ==\n"
        "    /\\ owner /= \"\"\n"
        "    /\\ protected' = FALSE",
        "RefusalContract",
    ),
    (
        "M16_protected_refusal_keeps_held",
        "refusal protected safe HID release",
        "    /\\ closedEpoch' = leaseEpoch\n"
        "    /\\ leaseEpoch' = 0\n"
        "    /\\ queueDepth' = 0\n"
        "    /\\ queueCanceled' = TRUE\n"
        "    /\\ heldMods' = {}\n"
        "    /\\ heldButtons' = {}\n"
        "    /\\ refusal' = [kind |-> \"protected\"",
        "    /\\ closedEpoch' = leaseEpoch\n"
        "    /\\ leaseEpoch' = 0\n"
        "    /\\ queueDepth' = 0\n"
        "    /\\ queueCanceled' = TRUE\n"
        "    /\\ heldMods' = heldMods\n"
        "    /\\ heldButtons' = heldButtons\n"
        "    /\\ refusal' = [kind |-> \"protected\"",
        "SafeRelease",
    ),
    (
        "M17_ambiguous_same_owner_refusal_keeps_held",
        "refusal same-owner safe HID release (ambiguous)",
        "RefuseAmbiguousSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = 0\n"
        "        /\\ queueCanceled' = TRUE\n"
        "        /\\ heldMods' = {}\n"
        "        /\\ heldButtons' = {}\n"
        "        /\\ refusal' = [kind |-> \"same\", keptOwner |-> \"\", keptEpoch |-> 0, keptMods |-> {}, keptButtons |-> {}, keptDepth |-> 0, keptCanceled |-> FALSE]",
        "RefuseAmbiguousSameOwner ==\n"
        "    \\E r \\in Owners :\n"
        "        /\\ owner = r\n"
        "        /\\ owner' = \"\"\n"
        "        /\\ closedEpoch' = leaseEpoch\n"
        "        /\\ leaseEpoch' = 0\n"
        "        /\\ protected' = FALSE\n"
        "        /\\ queueDepth' = 0\n"
        "        /\\ queueCanceled' = TRUE\n"
        "        /\\ heldMods' = heldMods\n"
        "        /\\ heldButtons' = heldButtons\n"
        "        /\\ refusal' = [kind |-> \"same\", keptOwner |-> \"\", keptEpoch |-> 0, keptMods |-> {}, keptButtons |-> {}, keptDepth |-> 0, keptCanceled |-> FALSE]",
        "SafeRelease",
    ),
]

VIOLATION_RE = re.compile(r"Invariant\s+([A-Za-z0-9_]+)\s+is violated")


def run_tlc(jar: Path, work: Path, java: str, config: str = CFG_NAME) -> tuple[int, str]:
    proc = subprocess.run(
        [java, "-XX:+UseParallelGC", "-XX:TieredStopAtLevel=1", "-jar", str(jar),
         "-config", config, SPEC_NAME],
        cwd=work, capture_output=True, text=True, timeout=180,
    )
    out = (proc.stdout or "") + (proc.stderr or "")
    return proc.returncode, out


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--spec-dir", type=Path, required=True)
    parser.add_argument("--jar", type=Path, required=True)
    parser.add_argument("--java", default="java")
    parser.add_argument("--json", type=Path)
    args = parser.parse_args()

    base_spec = (args.spec_dir / SPEC_NAME).read_text(encoding="utf-8")
    cfg = args.spec_dir / "cfg" / CFG_NAME
    if not cfg.exists():
        print(f"missing {cfg}", file=sys.stderr)
        return 2

    if not args.jar.exists():
        print(f"tla2tools jar not found: {args.jar}", file=sys.stderr)
        return 2

    results = []
    failures = 0
    cfg_text = cfg.read_text(encoding="utf-8")
    with tempfile.TemporaryDirectory(prefix="inputarbiter-mutants-") as tmp:
        root = Path(tmp)
        for mid, requirement, old, new, expected in MUTANTS:
            count = base_spec.count(old)
            if count != 1:
                reason = ("mutation anchor not found" if count == 0
                          else f"mutation anchor is not unique ({count} matches)")
                results.append({"id": mid, "requirement": requirement,
                                "killed": False, "reason": reason})
                print(f"  SURVIVED {mid}: {reason}")
                failures += 1
                continue
            spec_text = base_spec.replace(old, new, 1)
            work = root / mid
            work.mkdir()
            (work / SPEC_NAME).write_text(spec_text, encoding="utf-8")
            # Check the specific invariant this mutant is supposed to break, so the matrix proves
            # the named property is strong enough (not just that some unrelated invariant fires).
            mutant_cfg = cfg_text.replace("INVARIANT AllSafe", f"INVARIANT {expected}")
            (work / "mutant.cfg").write_text(mutant_cfg, encoding="utf-8")
            try:
                rc, output = run_tlc(args.jar, work, args.java, config="mutant.cfg")
            except subprocess.TimeoutExpired:
                results.append({"id": mid, "requirement": requirement, "killed": False,
                                "reason": "timeout"})
                print(f"  SURVIVED {mid}: TLC timeout")
                failures += 1
                continue
            m = VIOLATION_RE.search(output)
            observed = m.group(1) if m else ""
            killed = rc != 0 and observed == expected
            results.append({"id": mid, "requirement": requirement, "killed": killed,
                            "expected": expected, "observed": observed, "rc": rc})
            tag = "KILLED " if killed else "SURVIVED"
            extra = f" ({observed or 'no invariant violation'})"
            print(f"  {tag} {mid} [{requirement}] expects {expected}{extra}")
            if not killed:
                failures += 1

    if args.json:
        args.json.write_text(json.dumps(results, indent=2) + "\n", encoding="utf-8")

    killed = sum(1 for r in results if r["killed"])
    print(f"mutant matrix: {killed}/{len(MUTANTS)} probes killed")
    return 1 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
