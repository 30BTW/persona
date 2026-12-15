# Core UI governance

**A normal upgrade must not silently change an existing user's experience without their explicit choice.**
This applies to additions, modifications, moves and removals. Compare what the same person sees and can do
before and after upgrading, with the same data and preferences. An unchanged list of IDs is not proof:
moving Share from More to the toolbar changes the experience too.

This is the policy for contributors and reviewers of Core UI on every client ([#28869](https://github.com/nwverse/persona/issues/28869)).
Name the people a change serves. Keep Assistant approachable for everyday users and specialist workflows in
Agents or advanced settings. [Super rules](../SUPER_RULES.md) take precedence, including on rollback paths.

## What to register

Govern the entry a person can independently use, not every widget that draws it. Cover all Core-owned surfaces,
including routes outside the main shell and native system integrations. **Pages maintained by plugins or
extensions are out of scope.** A shortcut Core adds to its own toolbar is still in scope, even if it opens one.

`classification` describes the purpose of an entry. `owner` names the one runtime authority for the decision,
not the team or the wire's `UIPlacementOwnerRef`. Registration does not imply a layout switch. For example,
hiding a shortcut to a setting must not reset the setting.

| Core surface or action | `classification` | `owner` and what it controls |
| --- | --- | --- |
| Send, Stop, approval, Back, recovery, Assistant and Agents home destinations, Settings access | `required` | `page`: the host keeps the path reachable; test reachability, not a visibility preference |
| Shell, top bar, sidebar, bottom bar, Composer, message or card shortcuts | `optional` | `ui_placements`: where and whether the action appears |
| Independent route, standalone window or Core-owned external page | `page` | `page`: destination and access rules; classify each independent launcher separately |
| Configurable top-level navigation, start page, tabs and Overview cards | `optional` | `navprefs`: existing navigation and Overview choices, not a second layout record |
| Ordinary Settings or SettingsV2 row | `preference` | `settings`: the value, independent of any shortcut to it |
| Labs trial of a different workflow or presentation | `experiment` | `labs`: participation and rollback, not menu placement |
| Native system entry such as a widget, app shortcut or share action | `optional` | `page`: native host activation; use `ui_placements` for a separate in-app shortcut |
| Jump to a related record that exists only for specific business data | `contextual` | `page`: the local relationship, not a general command |

**No separate registration** for dialog confirm, cancel or close buttons, form controls, in-card expand, copy
or source inspection, or genuine contextual links. For example, `TaskCoveredByBanner` opens the covering task
only when that relationship exists. A general command behind a capability check is still an independent entry.
Layout-only, copy and accessibility fixes need no entry. Mandatory safety and permission fixes must apply on
every path; do not put them behind an opt-in.

## Upgrade decisions

1. **New optional Core entries start `hidden`, never in More.** More is visible. This holds on fresh installs,
   before adoption and on older-hub fallback. Do not inject new entries through legacy feeds, overflow or host
   defaults. Only a user choice can surface them. Preserve the accepted layout and explicit overrides across
   upgrades; a new recommendation is not consent. Keep stable IDs across moves and never reuse retired IDs.
2. **Ordinary settings are discoverable in their existing category.** People can find a row by opening that
   category. Leave behavior unchanged by default, with no automatic badge, red dot or home recommendation.
   A new top-level category or a default-on setting needs separate approval.
3. **Labs graduation is not consent.** Neither an upgrade nor rollout eligibility switches existing users.
   An approved new default can apply to new users. Keep existing users on their current experience until they
   accept the change or a separate product decision explicitly approves migration. If a default can flip, store
   `unset`, `explicit_on` and `explicit_off` separately. Resolve `unset` against the user's applicable baseline,
   not the latest release default. Preserve explicit choices and a lossless way back. Follow the
   [reversible rollout rules](../design/PRINCIPLES.md#reversible-rollout-for-existing-ui-interaction-changes)
   for significant changes to familiar interactions.

## Adding to a `pending` region

`pending` describes legacy coverage, not a freeze or a waiver. Pick the existing authority first:

1. **Placement region exists** (for example `core/conversation.header`): add one stable entry with default
   `hidden` and bind it on the clients that implement it. Leave the region and its neighbors alone.
2. **Another owner exists**: register a navigation item with `navprefs`, a setting in its category, or a trial
   in Labs. Use that owner's native representation and the defaults above. Do not mirror it into placements.
3. **Legacy host with no placement region**: declare the region ID and just the new `hidden` entry. Bind that
   entry only. Do not migrate the other actions in the file or mark the whole region migrated.

## Incremental enforcement

**Core UI Governance compares the base with the proposed merge, not changed lines or a global button count.**
The PR workflow, the merge hook and the PR watcher's `semantic_only` profile share
[`changed_ratchets.py`](../../scripts/ci/changed_ratchets.py). Each change selects the relevant checks:

1. **Exemption fingerprints.** Across Web Core production sources, a `ui-placement-ok:` comment is bound to its
   enclosing code and target control, not a line number. Moving lines is safe. Adding or retargeting an exemption
   fails, even if another disappears. Migrated hosts also cannot gain raw actions.
2. **Placement parity and defaults.** Compare the public Go recommendation with client declarations and fallbacks
   across nine scopes: compact and regular Web, iOS, Android and HarmonyOS, plus regular macOS. After overrides,
   new optional support starts hidden. Existing defaults cannot gain exposure or weaken a protected entry.
3. **Core ledger.** The [build-time registry](../../spec/ui-governance/) has 495 distinct top-level IDs, separate
   from Settings item anchors. This is an inventory, not a ceiling. The guard checks the schema, owners, placement
   policies and host files. It rejects new gaps in Core Web pages, Settings categories and Labs, lost page addresses
   without compatibility aliases, default-on trials and imports of governance data into Web.
4. **Web conversation header.** A TypeScript syntax tree identifies toolbar mounts, overflow entries and actions
   supplied by callers. The guard follows local components, lazy imports and re-exports. Wrapping an unregistered
   sibling of `ChatHeaderActions` in `Suspense` does not make it a registered placement.
5. **Native hosts.** A lightweight reader compares controls in named Apple, Android and HarmonyOS header, menu,
   navigation, message bar and task toolbar builders. The inventory lists registered files under `hosts`.
   A region marked `migrated` activates its Web checks. For message bars and task toolbars, `nativeActionBuilders`
   selects the native builders or slots to check in those files. A placement definition change rechecks its consumers.
   A hidden binding covers its intended action, not an extra copy or an unrelated button.

## Maintaining a change

- **Add an optional action:** use one stable ID in the [Go catalog](../../server/internal/assistant/uiplacements/uiplacementshttp/),
  the matching client bindings and the domain record in `spec/ui-governance/core/`. Set every new scope to `hidden`.
  Render through the registered slot. Update the [host inventory](../../scripts/ci/ui_placement_regions.json) and
  `spec/ui-governance/hosts/` together if the host boundary changes.
- **Add a destination, category or trial:** update the runtime declaration and its `pages`, `settings` or `experiments`
  record together. Preserve old addresses as aliases. A row in an existing category needs no new category ID.
- **Edit an existing entry:** keep its ID, exposure and binding stable. Copy, layout, callback bodies and genuine
  data-dependent jumps outside the guarded slots do not require a new registration. Remove obsolete exemptions and
  run `python3 scripts/ci/ui_placement_ratchet.py --update` to retire allowances, never to create room.
- **Extract a host component:** keep `CALLERS` and `CHILDREN` in `web_host_guard.py` aligned with the reachable header
  sources. Update `SHELL_BUILDERS` in `native_host_guard.py` for a new native shell factory or `nativeActionBuilders`
  in the inventory for a message or task action (for example, `JListPage.actions`). Run the corresponding host tests
  and the [incremental check](../operations/testing.md#hosted-ci). Check the effective output, not just ID parity.

Runtime owners remain authoritative for user state. Keep `UIPlacementEntry` in the [wire schema](../../schema/wire/ui-placements.schema.json)
at five fields: `id`, `binding`, `visibility`, `slot`, `variant`. No governance metadata belongs on the wire.
Replay the [behavior fixtures](../../spec/fixtures/ui-placements/README.md) across versions and clients.

**Web budget: 0 additional bytes of governance metadata on the first screen or in `client-early`.** Validate and
generate at build time. Load Studio-only descriptions, previews and translations lazily when Studio opens;
startup must neither import the ledger nor fetch it.

Static checks do not prove upgrade behavior. Review changes to visibility, order, reachability and behavior, including moves
and deletions. For example, extracting an unchanged menu is safe; pinning one of its actions is not equivalent.
Check an existing profile before and after upgrade, an unadopted recommendation, an older hub and explicit
opt-in and rollback. Report a concrete difference, not the presence of legacy code.
