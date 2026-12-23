# Health

The standalone Health extension package: its declarative home page, the four
private feature slices, scoped quick actions, phone relay transport and the
record-backed business state.

## Current scope

- One `home` navigation page in `en`, `ja` and `zh-Hans`; intake, strength,
  archive and devices are bounded states inside that page.
- All 20 Health record collections, with feature registration and write access
  enabled only after the Manager supplies the trusted owner/installation
  binding and the corresponding grants.
- The seven existing water, Tell and reminder shortcut actions, including
  manager-verified installation generations and atomic quick receipts.
- Read-only phone discovery and the five approved HealthKit/Health Connect
  read operations over `device.relay:health-read`. Writes from the phone are
  denied.
- Water reminders through the owner's notification pipeline when the `notify`
  permission and a modern occurrence-capable hub are available. Reminder state,
  quiet window, snooze, timezone and occurrence consumption are durable.
- Strength drafts, plan-card settlement state, reports and direct training
  commands; archive batches, settings, change/sample queries, progress recovery,
  large-field parts and resumable reconcile sweeps; Tell inbox and workout
  receipt idempotency.
- Every rendered Health view is marked `no_cache`.

The package is not added to a default installation or an essentials collection.
Merging its source does not publish it, claim Health ownership or change the
legacy `LEGACY` writer. Publication and cutover remain separate explicit steps.

## Runtime lifecycle

The root starts resident work only after the required contributions and record
inventory are active and a host-guarded, check-only record commit proves that
this live runtime is admitted. Each assembly has at most one Intake reminder
loop and one Tell delivery loop. `drain` stops admitting new rounds and asks the
current generation to finish its in-flight durable operation; `status` reports
whether it has stopped, and `resume` starts a fresh Intake instance rather than
reusing an exhausted one-shot run guard. Replacing an assembly waits for the old
generation before starting its replacement.

## Trusted host boundaries

The extension never imports `server/internal`, opens the Manager database or
selects a conversation or machine from request fields.

A few legacy effects still require a trusted Manager adapter because the public
extension surface cannot provide them safely:

- reading and stopping the sibling legacy Water extension for live import;
- creating or continuing the verified Health-space Tell conversation and
  looking up its delivery receipt;
- creating the deterministic one-off workout report task and reporting its
  execution back;
- updating an existing Assistant strength card and routing legacy card actions
  to this extension;
- translating the exact legacy HTTP archive routes and preserving old sequence
  cursors across ordered migration.

Those ports are intentionally fail-closed or injectable. The extension does not
substitute an ordinary assistant event, personal to-do, guessed RPC or direct
file access, because none preserves the privacy boundary, idempotency or card
version semantics. The offline migration converter remains available for the
Manager-owned frozen import path.

## Private feature contract

`internal/healthapi` is private to this module. Feature slices register:

- a `Page` for their area, and optionally a `StatusProvider` for its home row;
- a `WriteCapability` method on pages with mutations.

The root forwards a write action only when the current assembly allows that
capability. Rendering and direct feature calls also check the same fail-closed
access set. `internal/healthtest` contains deterministic clocks, fakes and
shared route fixtures for parallel slice tests.

Feature state stays opaque to the root. The root only reads `page` to choose an
area, preserves the original state for the feature, and bounds it to 16 KiB.
