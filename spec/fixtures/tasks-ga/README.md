# Tasks GA regression baseline

These samples serve maintainers preparing the Server and Web cutover. They cover settings writes, a Manager database with
pending inheritance, and the route a person reaches from an old To-dos link. [GA tracker](https://github.com/nwverse/persona/issues/27236) · [Tasks architecture](https://github.com/nwverse/persona/issues/19908)

## Settings conflict and inheritance samples

Use an explicitly addressed `PUT /api/v1/assistant` with an ordinary preference such as `timezone` alongside the Labs
field. Each `409` has a machine-readable `code` and a nonempty `error` message. The shipped Integrations handler rejects
`integrations_v2: false` as `integrations_v2_graduated`, even when `expected_integrations_v2: false` is also stale.
Writing `integrations_v2: true` with that stale expectation returns `configuration_conflict`. The current `todos_v2` CAS
returns the same conflict code when `expected_todos_v2` differs from the effective value. The tested patches leave the
store and settings event stream untouched. [Integrations handler](../../../server/internal/assistant/integrations_compat.go) · [HTTP fixture](../../../server/internal/hub/tasks_ga_baseline_test.go)

At cutover, apply the graduation sample to an explicit `false` for either field. Expect `todos_v2_graduated` or
`tasks_kernel_graduated` and reject the entire patch before model saves, conversation-origin changes, settings writes, or
broadcasts. Apply the stale-expectation sample to `true` with the corresponding `expected_todos_v2: false` or
`expected_tasks_kernel: false` and expect `configuration_conflict`. Check that GET reports both flags as `true` while
stored `false` values survive for binary rollback. [GA tracker](https://github.com/nwverse/persona/issues/27236)

The PostgreSQL sample starts with both Labs flags explicitly `false`, an untyped dated reminder, saved direction usage,
and an explicit Task Workspace opt-out. Today, boot leaves both modules off, keeps the preferences, and leaves the seed
marker absent. Enabling Task Kernel then inherits Personal To-dos once and honors the Task Workspace opt-out. Use the same
pre-upgrade state at cutover. Clean installs keep both modules off, and explicit choices take precedence over inherited
usage. PR 2 covers undated plain-text items and saved directions without notes. The GA release notes need to mention that
previously opted-out, unseeded databases can inherit a module for the first time when eligible usage exists. [PostgreSQL fixture](../../../server/internal/assistant/task/taskapp/tasks_ga_inheritance_baseline_test.go) · [GA tracker](https://github.com/nwverse/persona/issues/27236)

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

The issue is open. Its original rollout acceptance promised an identical To-dos experience with the switch off. Batch A
and later changes already route to Tasks on a capable Manager even with Personal To-dos off. Resolve the following Web
promises with the #24893 owner before cutting over. [Original promise and progress](https://github.com/nwverse/persona/issues/24893) · [Batch A](https://github.com/nwverse/persona/pull/24913) · [Module-off correction](https://github.com/nwverse/persona/pull/24980)

| Area | Current Web or Server boundary | Handoff for GA |
| --- | --- | --- |
| Labs rollback and navigation | Task Kernel is on by default for supporting Managers. The Labs copy promises that Off immediately restores standard To-dos in the sidebar and at `/todos`, and Reset restores Tasks with the saved optional module choices. `todos_v2` still switches the legacy layout. [Labs copy](../../../web/src/i18n/locales/en/settings-labs.json) · [Default-on rollout](https://github.com/nwverse/persona/pull/25291) | Remove both rollback promises when the Manager starts rejecting `false`. Keep the Tasks page key and needs-you badge and show Personal To-dos when served and visible. Retain stored Labs values for binary rollback. |
| One switch and restart | Turning on Task Kernel can save and load Personal To-dos and restart the selected Manager, while respecting a saved opt-out. The Web module-visibility preference only affects the browser. [One-switch rollout](https://github.com/nwverse/persona/pull/25297) · [Manager save and restart](../../../web/src/views/settings/TasksKernelModules.tsx) · [Browser visibility](../../../web/src/core/module-features.ts) | Move the real Manager-backed save, pending restart, reload and recovery flow to Settings › Modules before removing the Labs entry. Keep progress and retry available. Keep both modules independently opt-in and move the six attention controls out of Labs before retiring them. [Attention settings source](../../../web/src/lib/labs-todos-v2.ts) |
| Old links and page selection | The split gate uses the displayed Manager's roster entry or the Hub/profile fallback, and leaves conversation links in the old shell. The old parser drops Manager scope on bare list or calendar addresses, and the split redirect drops direction and calendar mode/date. The current ordinary item fallback already lands in Tasks when the personal module is off. [Split gate](../../../web/src/views/TodosSplitGate.tsx) · [Parser](../../../web/src/lib/router.ts) · [Route selection](../../../web/src/lib/todos-split.ts) | Route by the link's target Manager, preserve the conversation, direction, calendar mode/date and Manager scope, and cold-read by `(manager, id)`. Continue to replace the old address and land the saved To-dos start page and ordinary module-off links in Tasks. Only an explicit calendar request offers Personal To-dos setup for its target while the module is off. |
| Writable legacy fallback | The old shell still offers writes. Current Core list and detail affordances also permit writes while capability is unknown. Hub negotiation is per Manager, and `tasks_contracts_unavailable` alone is also possible before a snapshot arrives. [Core Web affordances](../../../web/src/views/tasks/TasksBasicPage.tsx) · [Hub negotiation](../../../server/internal/hub/task_reads.go) | Offer the thin read-only adapter only to confirmed legacy targets. Keep capability pending, offline, and forbidden distinct, and hold writes until the selected Manager advertises support. Keep the target scope during failures. |
| Compatibility and shared Web flows | The Core and legacy APIs still read one ledger. Core detail uses a legacy defer-write path, and shared features such as progress and the calendar still depend on the old feature tree. [Core detail](../../../web/src/views/tasks/TaskDetailView.tsx) · [GA tracker](https://github.com/nwverse/persona/issues/27236) | Move the shared flows before removing the writable Web shell. Keep `/api/v1/todos*` and its existing compatibility for older clients, and verify rollback artifacts before cutover. Hold the iPhone rollout changes with their own release gates. |
