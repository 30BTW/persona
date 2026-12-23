# Link tray projection review guide

Colocated review guide for `server/internal/linktray/**`, the platform tray projection for Persona Link
(Windows tray panel and the shared state/labels/actions). Apply it together with `server/REVIEW.md`, the
root `REVIEW.md` and the canonical UX block below. Load every guide from the pull request's trusted base
commit.

<!-- BEGIN persona-ux-invariants -->
## Shared cross-client UX invariants

Apply these invariants together with the root `REVIEW.md` and this surface's own guide. The block is
the synced copy of `docs/review/ux-invariants.md`; edit the source and run
`python3 scripts/hooks/sync_review_ux.py --write`, never this copy.

Report only defects introduced by this diff, anchored to a changed head line with a concrete
`input/state -> failure`. A P0 violation blocks merge; a P1 violation blocks automatic merge and is
fixed or stopped for maintainers, never waived. The super rules in `docs/SUPER_RULES.md` still apply.

### Hard invariants

- **U1 [P0] What you see is what you approve.** The permission preview revision must equal the
  permission revision actually applied. A stale, missing, unknown or mismatched revision refuses
  fail-closed and never approves silently; a single decision is recorded once and is never replayed.
- **U2 [P0] Native approval cards and terminal screen cards are mutually exclusive.** The same
  request is shown on exactly one surface. A settled card (approved, denied, expired or superseded)
  never resurrects on the other surface or after reconnect.
- **U3 [P0] Owner-visible text, refusals and supervision markers.** The owner's reply round stays
  visible and is not swallowed by folding. A policy refusal is never rendered as an owner bubble.
  Cross-locale `Interrupted` is never misreported as `Handled`. Internal supervision markers never
  leak into owner-visible text or cards.
- **U4 [P1] History scroll, send and undo.** Reading history never jumps the viewport; scrolling up
  never steals scroll control; optimistic sends reconcile 1:1 with the authoritative echo without
  duplicates or flicker; a reversible archive shows consistent Undo across clients.
- **U5 [P1] Streaming Markdown and cards.** Single-tilde text stays literal as specified by
  `spec/fixtures/markdown/README.md`; an unclosed code fence degrades safely without swallowing the
  reply (`spec/fixtures/stream-chunks/README.md`); card evaluation is bounded and always falls back
  when parsing or evaluation fails.
- **U6 [P1] Core UI governance.** Classify every new or changed optional Core entry with an owner in
  both base and head, verify unified placement and default-hidden behavior, and never weaken a slot,
  budget, exemption or guard. The authoritative objective rules and the only allowed exceptions live
  in `docs/architecture/core-ui-governance.md` and the manifests under `spec/ui-governance/`; this
  guide points there and does not restate them. Guard evasion through renamed callbacks, lazy mounts
  or unregistered controls is P1.

### Performance budgets

- **R4 [P1] Main-thread work is bounded.** It must not grow with chat size, history length or list
  size (`native/app-core/README.md`). New work belongs on a worker or behind a bounded cache.
- **R5 [P1] Web CLS, INP and client budgets hold.** Web CLS and INP plus client smoothness, memory
  and launch budgets must not regress. Attach before-and-after measurements for performance-sensitive
  UI changes, respect `docs/apple/performance.md` and `docs/operations/testing.md`, and keep the
  existing `scripts/ci/changed_ratchets.py --ui-only` and
  `scripts/ci/ui_placement_ratchet.py` results green.

### Review boundaries

- Keep shared product truth on the server: state transitions, validation, idempotency, counts,
  permissions and affordances belong in the Go server (`docs/architecture/server-first-logic.md`).
  Clients own presentation, local transient UI state, device-native capabilities and offline or
  low-latency UX; do not duplicate server truth in a client or let two clients derive different answers.
- A new user-facing string ships through the platform localization resources in `en`, `zh-Hans` and
  `ja` together (`docs/protocol/i18n.md`). A missing locale or broken placeholder is a P1 finding.
- Skip `zh-Hans` and `ja` localized copy values unless a placeholder, format specifier or missing or
  inconsistent locale entry is affected.
- Never ask for screenshots to be committed: light and dark before/after evidence belongs in the PR
  body or a comment, never in the repository
  (`scripts/test/test_no_committed_screenshots.py`). Missing required before/after evidence on a
  visible UI change is P1.
- Pure standalone business pages inside an audited `page_roots` root and outside its `exclude` list
  need no per-file audit; launchers, shells, navigation and conversation surfaces stay governed.
- A P2/P3 note cannot conceal a P1 admission or governance violation. At most two non-blocking P2
  suggestions are reported per PR.
<!-- END persona-ux-invariants -->

## Package-specific rules

- **Projection parity.** `Look` states (`connected`, `awaiting_confirm`, `node_missing`,
  `connecting`, `listening`, `down`, `unpaired`) and the panel line order mirror the Mac menu bar
  `LinkModel.look` / `StatusBlock` in `apple/PersonaLink/Sources/PersonaLink`; a state or label change
  must keep the two surfaces consistent and must not let one client derive a different link truth.
- **Fail-closed pairing and confirmation.** `awaiting_confirm` and unpaired states must remain explicit;
  tray actions that pair, confirm this computer or change the link require the owner decision and never
  silently succeed. A settled/previous state must not resurrect after reconnect (U2 analog).
- **Localized labels.** Tray lines and action labels go through `server/internal/i18n` with `en`,
  `zh-Hans` and `ja`; missing keys or broken placeholders are P1. Keep the Windows-only files
  (`*_windows.go`) behind build tags and the platform-independent `model.go`/`labels.go` testable on every
  platform.
- **Bounded and tested.** Changes to `action_catalog.go`, `model.go`, `page.go`, `pair.go` and
  `labels.go` need table/fail-closed tests (`model_test.go`, `page_test.go`, `pair_test.go`,
  `labels_test.go`, `action_catalog_test.go`); Windows-only shell behavior is reviewed by inspection and
  the documented acceptance path, never claimed as run by the reviewer.
