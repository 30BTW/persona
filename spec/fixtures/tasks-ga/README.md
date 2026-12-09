# Tasks GA regression baseline

These samples serve maintainers verifying the Server and Web cutover. They cover settings writes, a Manager database with
pending inheritance, and the route a person reaches from an old To-dos link. [GA tracker](https://github.com/nwverse/persona/issues/27236) · [Tasks architecture](https://github.com/nwverse/persona/issues/19908)

## Settings conflict and inheritance samples

The GA Manager reports `todos_v2: true` and `tasks_kernel: true` on GET. The old preferences remain in storage for
binary rollback. An explicitly addressed `PUT /api/v1/assistant` with either flag set to `false` returns `409` with
`todos_v2_graduated` or `tasks_kernel_graduated`, even when an accompanying expectation is stale. A `true` write with
the corresponding `expected_todos_v2: false` or `expected_tasks_kernel: false` returns `409 configuration_conflict`.
Each conflict contains a nonempty `error` message. The fixture includes a launcher, a conversation opened by an
extension, and a time zone in the same patch. Rejection takes place before model saves, conversation-origin changes,
settings writes, broadcasts, or snapshot publication. [Integrations handler](../../../server/internal/assistant/integrations_compat.go) · [HTTP fixture](../../../server/internal/hub/tasks_ga_baseline_test.go)

An accepted `true` write or a `tasks_kernel: null` reset can accompany other settings and preserves the saved Labs
values. The six attention preferences are independently writable. [Profile lifecycle](../../../server/internal/assistant/profile_tasks_kernel_test.go) · [GA tracker](https://github.com/nwverse/persona/issues/27236)

The PostgreSQL fixture starts with both Labs flags stored as `false`, an untyped dated reminder, and saved direction
usage. The first GA boot inherits both optional modules when no choices are saved. An explicit Task Workspace opt-out
keeps that module off. A second boot retains the inherited choice after removal of the evidence. Both boots preserve
the Labs values for binary rollback. Fresh databases keep both modules off. PR 2 covers undated plain-text items and
saved directions without notes. The GA release notes should mention that previously opted-out, unseeded databases can
inherit a module for the first time when eligible usage exists. [PostgreSQL fixture](../../../server/internal/assistant/task/taskapp/tasks_ga_inheritance_baseline_test.go) · [GA tracker](https://github.com/nwverse/persona/issues/27236)

## Manager and address samples

Use the same `id` on a capable Manager A and legacy Manager B. A serves its Core detail, B serves its own legacy detail,
and a Core read directed to B returns `409 tasks_contracts_unavailable`. The 409 also occurs when a replacement
connection has advertised read routes and its first snapshot is pending. Once B advertises support, both explicit Core
reads return their own Manager's record. An offline B returns `503 assistant_offline`. An authenticated extension owned
by B that requests A receives `403 other_manager`. [Hub fixture](../../../server/internal/hub/tasks_ga_baseline_test.go)

The Web samples start from actual `/todos` URLs and preserve `conversation`, `direction`, calendar `mode` and `date`,
and `(manager, id)` where supported by today's parser. The same ID can open Personal To-dos on one Manager and Tasks on
another when the latter has only a task schedule. When the personal module is off, Tasks owns the ordinary list and
item links. An explicit calendar link still reaches the personal calendar address. [Web fixture](../../../web/src/lib/todos-ga-baseline.test.ts) · [Single-home rollout](https://github.com/nwverse/persona/pull/26822)

## Web rollback handoff with #24893

The original rollout acceptance promised an identical To-dos experience with the switch off. The Phase 2B handoff
records how GA changes that promise. Batch A and later changes already route to Tasks on a capable Manager even with
Personal To-dos off. [Phase 2B handoff](https://github.com/nwverse/persona/issues/24893#issuecomment-7553066182) · [Batch A](https://github.com/nwverse/persona/pull/24913) · [Module-off correction](https://github.com/nwverse/persona/pull/24980)

| Area | Current Web or Server boundary | Handoff for GA |
| --- | --- | --- |
| Labs rollback and navigation | Task Kernel is on by default for supporting Managers. The Labs copy promises that Off immediately restores standard To-dos in the sidebar and at `/todos`, and Reset restores Tasks with the saved optional module choices. `todos_v2` still switches the legacy layout. [Labs copy](../../../web/src/i18n/locales/en/settings-labs.json) · [Default-on rollout](https://github.com/nwverse/persona/pull/25291) | Remove both rollback promises when the Manager starts rejecting `false`. Keep the Tasks page key and needs-you badge and show Personal To-dos when served and visible. Retain stored Labs values for binary rollback. |
| One switch and restart | Turning on Task Kernel can save and load Personal To-dos and restart the selected Manager, while respecting a saved opt-out. The Web module-visibility preference only affects the browser. [One-switch rollout](https://github.com/nwverse/persona/pull/25297) · [Manager save and restart](../../../web/src/views/settings/ManagerModulesPanel.tsx) · [Browser visibility](../../../web/src/core/module-features.ts) | Move the real Manager-backed save, pending restart, reload and recovery flow to Settings › Modules before removing the Labs entry. Keep progress and retry available. Keep both modules independently opt-in and move the six attention controls out of Labs before retiring them. [Attention settings source](../../../web/src/lib/settings/task-attention.ts) |
| Old links and page selection | The split gate uses the displayed Manager's roster entry or the Hub/profile fallback, and leaves conversation links in the old shell. The old parser drops Manager scope on bare list or calendar addresses, and the split redirect drops direction and calendar mode/date. The current ordinary item fallback already lands in Tasks when the personal module is off. [Split gate](../../../web/src/views/TodosSplitGate.tsx) · [Parser](../../../web/src/lib/router.ts) · [Route selection](../../../web/src/lib/todos-split.ts) | Route by the link's target Manager, preserve the conversation, direction, calendar mode/date and Manager scope, and cold-read by `(manager, id)`. Continue to replace the old address and land the saved To-dos start page and ordinary module-off links in Tasks. Only an explicit calendar request offers Personal To-dos setup for its target while the module is off. |
| Writable legacy fallback | The old shell still offers writes. Current Core list and detail affordances also permit writes while capability is unknown. Hub negotiation is per Manager, and `tasks_contracts_unavailable` alone is also possible before a snapshot arrives. [Core Web affordances](../../../web/src/views/tasks/TasksBasicPage.tsx) · [Hub negotiation](../../../server/internal/hub/task_reads.go) | Offer the thin read-only adapter only to confirmed legacy targets. Keep capability pending, offline, and forbidden distinct, and hold writes until the selected Manager advertises support. Keep the target scope during failures. |
| Compatibility and shared Web flows | The Core and legacy APIs still read one ledger. Core detail uses a legacy defer-write path, and shared features such as progress and the calendar still depend on the old feature tree. [Core detail](../../../web/src/views/tasks/TaskDetailView.tsx) · [GA tracker](https://github.com/nwverse/persona/issues/27236) | Move the shared flows before removing the writable Web shell. Keep `/api/v1/todos*` and its existing compatibility for older clients, and verify rollback artifacts before cutover. Hold the iPhone rollout changes with their own release gates. |
