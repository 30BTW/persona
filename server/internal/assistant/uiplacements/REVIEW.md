# UI placements projection review guide

Colocated review guide for `server/internal/assistant/uiplacements/**`, which evaluates and edits
optional UI placements for one owner (timeline and layout projections, values and visitors, plus the
`uiplacementshttp` and `uiplacementsadapt` adapters). Apply it together with `server/REVIEW.md`, the root
`REVIEW.md` and the canonical UX block below. Load every guide from the pull request's trusted base
commit. This package is the server-side source of placement truth for every client.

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

## Package-specific rules

- **Server-first placement truth.** Placement evaluation, validation and edits belong here; clients render
  the projection and must not derive their own slot/visibility answers. Keep the typed values
  (`values.go`), visitor (`visit.go`) and wire adapter (`uiplacementshttp`) aligned; never downgrade the
  typed contract to `map[string]any`.
- **Default-hidden and governance.** New optional placements start hidden in every scope and need a stable
  ID in the Go catalog and `spec/ui-governance/slots.json`; an edit that promotes a hidden entry by
  default, weakens a slot/budget/exemption, or allows renamed/lazy evasion is P1 (U6).
- **Owner scoping and fail-closed edits.** `edit.go`/`fail.go` changes must stay owner-scoped and reject
  unknown, stale or malformed placements rather than silently accepting them; concurrent edits stay
  idempotent. New state-machine or timeline invariants need negative boundary tests and the existing
  `rapid` property coverage (`timeline_rapid_test.go`, `uiplacements_rapid_test.go`), not only happy paths.
- **Layer discipline.** The package declares `//persona:layer core`; adapters are the only wire conversion
  layer and must not leak transport or primitives into the core. Keep `boundary_test.go`, `rules_test.go`
  and `scope_test.go` truthful and green.
- **Projection parity.** A placement change is visible on web, Apple, Android and Harmony; verify the
  projection shape against `docs/protocol/protocol.md` and the cross-client matrix, and keep additive wire
  changes compatible with older clients.
