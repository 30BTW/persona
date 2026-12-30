# FeishuMeetingU1 - bounded TLA+ model of the Feishu Bots meeting state machine

This directory is the bounded TLA+ module for the meeting end hardening in
`extensions/feishu-bots` (`extensions/feishu-bots/internal/meeting/manager.go`, `extensions/feishu-bots/internal/feishu/conn.go`)
under issue #40625. It models the stateful boundaries that previously caused a
live meeting to be ended and left on screen/document share switching, transient
signals or stale generations:

- **EndingConfirming and authoritative confirmation** (`manager.go`
  `OnMeetingEnded`, `OnMeetingEndedForBot`, `OnMeetingEndedLease`, `watchLoop`,
  `ingestActivity`, `finalizeWithReason`): a `vc.bot.meeting_ended_v1` push or
  `vc.bot.meeting_activity_v1` ended item enters `ending_confirming` and wakes an
  authoritative poll recheck; only consecutive authoritative poll observations
  (2 normal, 3 strict for 122001/20001/first recovered poll) advance to `ended`.
  Explicit manual leave, max duration and bounded empty-room grace are the only
  other authorized end causes. A clean live poll or live human activity clears
  the pending state. Leave and summary are single-owner, at most once.
- **Non-terminal sub-activity immunity** (`feishu/conn.go`
  `IsEndedMeetingStatus`, `IsSubActivityType`, `classifyIsEnded`,
  `PollMeetingActivities`, `MeetingEventToActivity`): screen/document sharing
  (`share_started`/`share_ended`), presenter switches, `magic_share_*`,
  recording/transcript/subtitle/caption lifecycle events, item-level bare
  `ended` flags and a bare `ended` activity type never end the meeting. A bare
  meeting-level `ended` boolean is honored only when no explicit status exists.
- **Single lease generation fence** (`manager.go` `LeaseToken`, `LeaseToken()`,
  `OnMeetingEndedLease`, `LeaveLease`, `OnMeetingActivityLease`, handover through
  `StopBot`/`RecoverActiveMeetings`): at most one physical bot holds a valid
  meeting lease (Feishu 121007 conflict creates none), generations are monotonic
  across rejoin and fresh Manager recovery, and stale generation push/activity/
  leave commands are rejected.
- **Bounded liveness** (`watchLoop` poll confirmation, empty-room grace using
  `GetMeetingRoster` explicit presence, `Detach`/`RecoverActiveMeetings`):
  true end converges within a bounded number of polls, an explicit only-bot
  roster converges within the bounded grace window (unknown rosters never arm
  it, human presence/live activity clears it), host detach recovers to takeover,
  and replayed historical push signals never instantly end the meeting.
- **No echo loop** (`ingestActivity` self-echo guard, `recordSentEcho`,
  `sendMeetingMessage`): bot-authored messages, greetings, replies, cards and
  receipts never re-enter transcript storage, wake detection, pending-end
  clearing or another reply, preserving a clean boundary for the future
  1 physical Bot x N logical Agent meeting bus.

The model selects one of four disjoint components (`end`, `lease`, `liveness`,
`echo`) in `Init` so the bounded state space is the sum of the component
machines (241 distinct states in the full graph). `Strict = TRUE` models the
current Go guards; `Strict = FALSE` is the Gate 3 ablation where a push end
finalizes directly without an authoritative poll and is rejected by TLC through
`AllSafe` (`SingleAuthoritativeFinalization`).

## Invariants

- `TypeOK`: closed domains for every variable.
- `NonTerminalImmunity`: after any sub-activity event the meeting never ends,
  never enters a sub-activity end cause and never increments leave/summary/end
  counts.
- `SingleAuthoritativeFinalization`: leave/summary/end counts are at most one;
  ended states always carry an authorized cause and exactly one finalization;
  ending confirmation requires signals below the strict/normal threshold; live
  poll/activity clears pending confirmation; active states have zero signals.
- `SingleLeaseGenerationFence`: at most one bot holds a lease; holder
  generation equals the current generation; conflicts require a holder;
  handover atomically replaces the holder with the next generation; stale
  lease commands are always rejected.
- `BoundedLiveness`: true-end signals converge to ended within two authoritative
  polls; empty-room ticks converge to ended within two ticks; human/unknown
  rosters keep empty ticks at zero; detached phases recover within two ticks;
  finalization counts stay at most one; stale replay never ends the meeting.
- `NoEchoLoop`: bot message/card receipts never set the echo-loop flag and
  outbound/trigger counts stay bounded and equal after receipts.

`AllSafe` is the conjunction of `TypeOK` and the five invariants.

## Files

- `FeishuMeetingU1.tla`: the bounded TLA+ specification.
- `module.json`: harness descriptor (base configs, 12 exact BFS-minimal
  reachability probes, Gate 3 ablation, 13 single-line directed mutants,
  trace list).
- `cfg/`: base configs (`normal`, `fault`, `deadlock`, `graph`, `ablate`) and
  one `probe_*.cfg` per reachability probe.
- `traces/`: 8 real Go JSONL trace files (45 checkpoints) exported by
  `TestFeishuMeetingTraceExport` in
  `extensions/feishu-bots/internal/meeting/meeting_formal_trace_test.go`.
- `scripts/ci/verify_formal_feishu_meeting.sh`: local opt-in lane running the
  shared L1 harness Gates 1-4, committed trace refinement with tamper self-test,
  fresh Go trace regeneration and byte-for-byte diff, the race-enabled Go
  property suite, and leftover-artifact checks.

## Running locally

```bash
TLA2TOOLS_JAR=/path/to/pinned/tla2tools.jar \
  /bin/bash scripts/ci/verify_formal_feishu_meeting.sh
```

The lane is deliberately not wired into any hosted GitHub Actions workflow, uses
Python 3 standard library only, installs no tool and fails closed on a missing
or unpinned `tla2tools.jar`.
