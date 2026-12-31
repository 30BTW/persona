# Input arbiter formal model (InputArbiterU1)

PR1 of the unified first-party Computer Use / Skydive base. This directory
models the single-writer HID arbiter of the `persona_native` control backend and
aligns it with the real Go state machine. The same rules are implemented in
Swift (`apple/Packages/PersonaInputKit/Sources/PersonaInputKit/InputArbiter.swift`).

## Files

- `InputArbiterU1.tla` - bounded TLA+ model.
- `cfg/normal.cfg` - TLC constants and `AllSafe` invariant.
- `traces/*.jsonl` - deterministic traces exported by the Go arbiter tests.
- `tools/trace_check.py` - verifies trace sequence structure, action-name
  alignment with the spec, the eight invariants over the exported state and the
  transition refinement (including refusal-driven lease revocation).
- `tools/mutants.py` - mutation-probe matrix; every guard mutation must be killed.

## The eight invariants

1. **SingleOwner** - at most one lease owner; owner and epoch are consistent.
2. **StaleEpochRejected** - human preemption closes the epoch; old epochs act no more.
3. **KeyUpPairing** - every Agent key/button down has a matching up (the human's
   physically held keys are tracked separately and are never released by Agent).
4. **SafeReleaseOnStop** - preempt/release/close/crash/disconnect leave no
   Agent-held modifier or mouse button.
5. **ApprovalConsistency** - a batch runs only under the lease approval revision.
6. **ProtectedNoLease** - a protected app (System Settings, prompts, vaults)
   never receives a write lease; marking a live target protected revokes it.
7. **ReconnectFence** - reconnecting with an old epoch never restores ownership.
8. **BoundedCancelNoReplay** - the queue is bounded (32 in Go, 3 in the bounded
   TLC model) and cancel clears it so nothing replays.

`AllSafe` also checks `RefusalContract` for the `open_lease` refusal-driven
transitions: a same-owner `.notFound`/`.ambiguous` refusal revokes the live
lease, clears and cancels the queue and safe-releases Agent-held input
(`RefuseNotFoundSameOwner`, `RefuseAmbiguousSameOwner`); a different owner's
`.notFound`/`.ambiguous` refusal preserves the live owner's lease, held input
and queue (`RefuseNotFoundOtherOwner`, `RefuseAmbiguousOtherOwner`); a refusal
with no live lease changes nothing (`RefuseNotFoundNoLease`,
`RefuseAmbiguousNoLease`); and a `.protected` refusal revokes fail-closed
regardless of requester and releases held input (`MarkProtected`; the idle
`MarkProtectedIdle` keeps the protected flag sticky).

## Trace alignment

Each JSONL line is `{scenario, seq, actions, state}`. `actions` are TLA+ action
names from this module (a refusal action may carry the requester session in
parentheses, e.g. `RefuseNotFoundOtherOwner(session-b)`); `state` uses the Go
snapshot's field names. The Go test `TestPersonaControlTraceExport` writes the
corpus when `PERSONA_CONTROL_TRACE_DIR` is set. The verify script regenerates it
into a temporary directory and requires byte-for-byte equality with the
committed corpus.

## Run

```bash
/bin/bash scripts/ci/verify_formal_inputarbiter.sh
```

The lane is local opt-in only (never hosted CI). It needs Java 11+ and the
SHA-256-pinned `tla2tools.jar` (fetched via `spec/formal/harness/common.sh`, or
supplied with `TLA2TOOLS_JAR`). `--skip-mutants` and `--skip-tlc` are available;
`SKIP_TLC=1` runs only the Go/trace gates. TLC at the bounded constants explores
roughly 2.7M generated / 45k distinct states in about 10 seconds (the refusal
contract adds one state variant per active refusal outcome).

The Go queue capacity is 32; the TLC config uses `Capacity = 3` to keep the
finite model small, while `tools/trace_check.py` checks the real 32 bound.
