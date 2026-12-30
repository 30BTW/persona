# Cross-client UX review invariants

This is the single editable source of the shared cross-client UX review rules for issue #39657 step 2.
Human reviewers and the managed review skill apply it together with the root `REVIEW.md` and the
colocated `REVIEW.md` files in the changed surface's ancestor chain. Load it from the pull request's
trusted **base** commit, never from the candidate head.

The canonical block between the markers below is synced byte-for-byte into every client and UX-projection
`REVIEW.md` by `scripts/hooks/sync_review_ux.py`:

```sh
python3 scripts/hooks/sync_review_ux.py --check   # zero drift, exit 1 on any mismatch
python3 scripts/hooks/sync_review_ux.py --write   # propagate this block idempotently
```

Edit the invariants here only; never edit the synced block inside a surface `REVIEW.md`. Each surface
keeps its own platform-specific rules outside the block, and the block and those rules never overwrite
each other.

## Scope

The block applies to every real user-facing surface verified in this repository:

- product clients: `web/`, `apple/` (iOS, macOS, watchOS, visionOS, widgets, Persona Link),
  `android/` (including the PICO SpacePro spatial client), `harmony/`, `desktop/` (Electron),
  `browser-extension/` (Manifest V3);
- the public website and release/download surface `site/`;
- server-side UI projections that decide what every client renders:
  `server/internal/linktray/`, `server/internal/assistant/uiplacements/` and
  `server/internal/assistant/navprefs/` (other UI-facing projection packages add their own
  colocated guide as they are migrated).

A change can match more than one guide; apply every guide whose scope matches. A server change to
cards, projections, placements, navigation preferences or counted state applies both `server/REVIEW.md`
and this UX source. A surface without a particular interaction (for example a static marketing page
with no approval card) has no target for that invariant, but must not invent an analogous interaction
that bypasses it.

The design-level rules behind these invariants live in `docs/design/PRINCIPLES.md`,
`docs/design/AGENT_CHECKLIST.md` and `docs/design/DESIGN_SYSTEM.md`; the objective UI-governance rules
live in `docs/architecture/core-ui-governance.md` and `spec/ui-governance/`. This file states the
review invariants and points to those authorities instead of restating them.

<!-- BEGIN persona-ux-invariants -->
## Shared cross-client UX invariants

Synced from `docs/review/ux-invariants.md`; edit the source and run `python3 scripts/hooks/sync_review_ux.py --write`, never this copy.

Report only diff-introduced defects, anchored to a changed head line with `input/state -> failure`. P0 blocks merge; P1 blocks auto-merge and is fixed or stopped for maintainers, never waived. `docs/SUPER_RULES.md` still applies.

### Hard invariants

- **U1 [P0] What you see is what you approve.** Preview revision must equal applied revision; stale, missing, unknown or mismatched revisions fail closed and decisions never replay. Outbound preview (`spec/fixtures/outbound-preview/u1/README.md`): `U1-V1` every outward card (`outward_write=true`, `editable_text`, `message_preview`, or outward channels `message_send`, `larkx_send`, `larkx_send_dm`, `larkx_edit`, `mail_send`, `collab_send`, `mcp_outward`, `larkcli`) shows full outgoing body, target, mentions, attachments and quoted reply in-card or in one expand before Approve/Send/Confirm; `U1-V2` no entry surface (`notification`, `lockscreen`, `watch`, `siri`, `tray`, `inbox_draft`, `inbox_suggestion`, `feed_message`, `agents_list`, `glass_needs_you`, `overview`, `spacepro`, `xiaoyi_inline`, `feishu_card`) offers one-tap Allow/Send/Confirm while the body is truncated, folded or absent; `U1-V3` canonical `message_preview` (`proto.ApprovalMessagePreview`) is the sole body source (`summary` is title/context only; missing `message_preview` without `editable_text` requires `requires_review=true`); `U1-V4` displayed edit == `edited_text` == applied body, bound by `draft_sha256` and `approved_text_sha256`, stale/missing revision fails closed; `U1-V5` truncation sets `truncated=true`, `truncation_reason` (`transport_cap|preview_cap|summary_cap|card_cap`), `original_runes` and blocks no-card send, auto-approval, quick Allow and direct Send; `U1-V6` target, sender (`sender_options`/`default_sender`), mentions, attachment names and quoted reply stay visible, and `sender_options` forbids silent quick-allow; `U1-V7` additive `omitempty` fields preserve legacy clients under `requires_review=true`.
- **U2 [P0] Native approval cards and terminal screen cards are mutually exclusive.** Show a request on one surface only; settled cards (approved/denied/expired/superseded) never resurrect across surfaces or reconnects.
- **U3 [P0] Owner-visible text, refusals and supervision markers.** Never fold away the owner's reply round, render policy refusals as owner bubbles, misreport cross-locale `Interrupted` as `Handled`, or leak internal supervision markers.
- **U4 [P1] History scroll, send and undo.** Reading history never jumps or steals scroll; optimistic sends reconcile 1:1 with echoes without duplicates/flicker; reversible archives offer consistent Undo.
- **U5 [P1] Streaming Markdown and cards.** Single-tilde text stays literal (`spec/fixtures/markdown/README.md`); unclosed fences degrade safely (`spec/fixtures/stream-chunks/README.md`); card evaluation is bounded and falls back on error.
- **U6 [P1] Core UI governance.** Classify every new/changed optional Core entry with an owner in base and head, verify unified placement and default-hidden behavior, and never weaken slots, budgets, exemptions or guards (`docs/architecture/core-ui-governance.md`, `spec/ui-governance/`). Evasion via renamed callbacks, lazy mounts or unregistered controls is P1.
- **U7 [P1] Chat timeline causal ordering and convergence.** One inline timeline merges hub feed and node transcript (`spec/fixtures/chat-timeline/README.md`). `U7-CAUSAL-PRECEDENCE`: turn-`T` card renders at `pos(u_T) < pos(c) < pos(u_{T+1})`. `U7-UNANCHORED-HOLD`: unresolvable cards hold while unanchored or `after_item_id` is outside the loaded window. `U7-ANCHOR-RESOLUTION`: explicit `after_item_id` resolves only once visible. `U7-MONOTONIC-STABILITY`: placed cards never jump before a user message without authoritative rewrite. `U7-CONVERGENCE`: reconnect, catch-up, out-of-order WS and pagination converge with deduped IDs and clear floor. `U7-PRECISION`: one key per sort/clip — causal `(causal_seq, role_rank, time_bucket, time_value_ns, id)` (`user=0`, `assistant=1`, `card=2`); non-causal/legacy `(time_bucket, time_value_ns, id)` with `time_bucket` `0` if `at_ns>0 || at_ms>0` else `1` (`Unknown`, never `Epoch`), `time_value_ns = at_ns > 0 ? at_ns : at_ms*1e6` else `0` (no ns-ahead-of-ms banding). `U7-SETTLED-LIVENESS`: holds settle without deadlock or jumping before a known user item. `U7-BACKWARD-COMPAT`: older hubs degrade without fabricated anchors. `U7-OUT-OF-BAND-SEPARATION`: Dock/Tray/Decision/Plan do not prove inline order; each feed ID has <=1 inline slot.
- **U8 [P1] Needs-you / owner-attention conservation.** One server projection decides owner requests and counts (`spec/fixtures/needs-you/u8/README.md`, `spec/formal/ux/needs-you/NeedsYouU8.tla`). For canonical `R(t)`, 0/1 surface count `x[r,s]`, and disjoint scopes `main` (`main_tray`/`main_badge`) and `d1` (`d1_tree`): `U8-CONSERVATION` active `r in R(t)` has `exists s: x[r,s]==1`, unknown stays `unknown` (not `0`); `U8-EXCLUSIVITY` `sum_s x[r,s] <= 1` (`==1` when active, `==0` when suppressed); `U8-SUPPRESSED-ZERO` `deferred`, `dismissed`, `briefing_held`, `can_wait`, unescalated `parked`, `superseded`, `supervisor_held`, `resolved` count nowhere (`can_wait`/`briefing_held` keep their row); `U8-PARENT-CHILD-ONCE` visible waiting parent carries child and counts once, parked parent counts nowhere while child counts once; `U8-PIPELINE-ONCE` cardless `role_pipeline` `owner_action_required` counts once, dock never double-counts; `U8-SCOPE-DISJOINT` never count outside owner scope; `U8-SINGLE-SOURCE` derive from `P(t) = (R, owner, phase, suppression, request_id, revision/generation)`, Core task summary and direction-tree counts converge; `U8-CONVERGENCE` generation-fenced reconciliation never resurrects handled items; `U8-LISTED-NOT-COUNTED` muted/quiet/`can_wait`/`briefing_held` rows stay listed via `listed_not_counted` while counting nowhere, terminal/suppressed/archived/overflow-hidden rows are neither listed nor counted, bot Home Chat lists and counts once (`bot_homes`); `U8-UNKNOWN-NOT-ZERO` unknown stays `unknown`, absent optional fields never hide required counts.

### Performance budgets

- **R4 [P1] Main-thread work is bounded.** Never grow with chat, history or list size (`native/app-core/README.md`); move work to workers or bounded caches.
- **R5 [P1] Web CLS, INP and client budgets hold.** Attach before/after measurements for perf-sensitive UI changes (`docs/apple/performance.md`, `docs/operations/testing.md`) and keep `changed_ratchets.py --ui-only` and `ui_placement_ratchet.py` green.

### Review boundaries

- Keep shared product truth on the Go server (`docs/architecture/server-first-logic.md`); clients own presentation, transient UI state, native capabilities and offline/low-latency UX.
- Ship every new user-facing string in `en`, `zh-Hans` and `ja` together (`docs/protocol/i18n.md`); skip `zh-Hans`/`ja` prose unless placeholders, formatters or parity break.
- Put light/dark before/after screenshots in the PR body/comment, never in git (`scripts/test/test_no_committed_screenshots.py`). Missing required evidence on visible UI changes is P1.
- Standalone business pages inside an audited `page_roots` root (outside `exclude`) skip per-file audit; launchers, shells, navigation and conversation surfaces stay governed.
- P2/P3 notes never conceal a P1 finding; report at most two non-blocking P2 suggestions per PR.
<!-- END persona-ux-invariants -->

## Evidence mapping

Each invariant maps to at least one executable test or fixture, and visual changes additionally carry
light and dark evidence in the PR (never committed). The platform test bases and the dual-track
verification design are recorded in
`docs/design/proposals/ux-core-verification-dual-track.md`; keep that mapping truthful when an
invariant gains or loses coverage. For U7 the Wave 5 PR 1 evidence is the shared contract fixture
corpus `spec/fixtures/chat-timeline/` with `scripts/test/test_chat_timeline_fixtures.py` and the
bounded L1 model `spec/formal/ux/chat-timeline/ChatTimelineU7.tla` with its reference traces;
production Server and client adoption and production trace emitters follow in Wave 5 PR 2-6. For U8
the Wave U8 PR 1 evidence is the shared contract fixture corpus `spec/fixtures/needs-you/u8/` with
`scripts/test/test_needs_you_u8_fixtures.py` and the bounded L1 model
`spec/formal/ux/needs-you/NeedsYouU8.tla` with its configs and reachability probes; production
Server and client fixes follow in later U8 waves. For the U1 outbound preview clauses `U1-V1`-`U1-V7`
the Wave U1 PR 1 evidence is the shared cross-client contract fixture corpus
`spec/fixtures/outbound-preview/u1/` with `scripts/test/test_outbound_preview_u1_fixtures.py` and the
bounded L1 model `spec/formal/outboundpreview/OutboundPreviewU1.tla` with its configs, probes and
fixture-model reference traces; the unified server preview and client adoption follow in later U1
waves.
