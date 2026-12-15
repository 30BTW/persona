# Core UI governance

This guide serves contributors and reviewers working on the shared interface across Persona clients
([#28869](https://github.com/nwverse/persona/issues/28869)). Name the people each change serves. Keep
Assistant approachable for everyday users and specialist workflows in Agents or advanced settings.
The [super rules](../SUPER_RULES.md) apply on every path, including older-hub fallbacks.

**A normal upgrade must preserve what people see and can reach with their existing choices.** Compare the
same person, data and layout before and after the change. Moving Share from More to the toolbar increases
exposure even when the action ID stays the same.

## What to register

Review the shared shell and its public action slots. A slot has three places to check together.

1. **Outer container.** Include the entire conversation header, from the leading controls through the title
   to the trailing actions and menu triggers. On Android include the caller supplying the top bar.
2. **Action builder.** Follow the named sources that supply the slot, including arrays, appended menu
   entries, caller-supplied actions and delegated factories.
3. **Final display or binding.** Check what reaches the toolbar, More, a secondary menu or an older-client
   fallback. Registering one filtered action gives no permission to render an extra copy elsewhere.

[The slot catalog](../../spec/ui-governance/slots.json) is the only static directory of these boundaries.
It holds source locations and relationships. Runtime owners keep the action IDs, recommendations and user
choices. The catalog has no page list, user preferences or copy of the nine device policies.

Page content, dialogs, forms, contextual links and the internal views of all 11 optional modules, plugins
and extensions need **zero exemptions**. Adding a page-local button needs no marker or inventory update.
A launcher supplied to a shared slot by one of those pages still follows the slot rules. A capability
condition alone does not turn an independent shortcut into a contextual link.

Labs has no special static review. Its top-level Settings category follows the same registration rule as
every other category. This gate does not inspect experiments, their defaults or individual settings rows.

## Upgrade decisions

- **New optional actions start hidden in every supported scope.** More is visible. Check fresh installs,
  upgrades, unadopted layouts and older hubs. Only an explicit choice can expose a new action.
- **Keep existing choices.** Preserve stable IDs, overrides and fallback behavior. Keep Send, Stop,
  approvals, Back, recovery, the two primary destinations and Settings reachable. Test protected paths
  directly. Preserve a lossless way back from major interaction changes.
- Navigation preferences own sidebar pages and Overview sections. Keep these choices with their runtime
  owner. A shortcut to a setting has a separate placement from the setting's value.

## Incremental enforcement

The pull request workflow runs the first merge parent's trusted code on the proposed merge tree.
The merge hook and the reviewer's lightweight checks use the same
[incremental checker](../../scripts/ci/changed_ratchets.py). It compares the base and merged sources.
A proposal cannot remove a managed declaration to turn off its own guard.

- Web uses TypeScript syntax trees for the header, supplied actions and named renderers. Stable action IDs
  take precedence over test selectors, labels and callback spelling. Occurrences count separately so a
  duplicate action still fails. Native checks use named Swift, Kotlin and HarmonyOS declarations and call
  slots, including macOS menu builders. Each platform has its own boundaries.
- The Go recommendation and tested projections must agree. Placement parity covers compact and regular
  Web, iOS, Android and HarmonyOS plus regular macOS. Newly supported actions must be hidden, existing
  defaults cannot gain exposure, and protected entries must retain protection and their defaults.
- The [legacy exposure baseline](../../scripts/ci/ui_placement_baseline.json) limits older sidebar,
  Overview and manifest feeds. Its allowances can only decrease.
- Settings categories must agree with their routing groups and fallback. The Web registry keeps navigation
  ownership of pages and Overview. Web runtime code must not import build-time governance data.
  [Router compatibility tests](../../web/src/lib/router.test.ts) exercise existing deep links.

## Maintaining a change

1. For a new optional action, use one stable ID in the
   [Go catalog](../../server/internal/assistant/uiplacements/uiplacementshttp/) and client bindings.
   Use the existing slot and projection, including on fallback paths. Add a slot declaration only when
   introducing a shared boundary or a new supplier or renderer.
2. When extracting a component, keep the container, action builder and final binding covered together.
   Test a new action at each relevant location and a harmless edit in the same source. Copy, test selector
   changes and equivalent refactors should pass. Review any change in actual reachability.
3. Run the affected host tests and the [incremental check](../operations/testing.md#hosted-ci).
   Use `python3 scripts/ci/ui_placement_ratchet.py --update` only to retire legacy exposure.
   Replay the [behavior fixtures](../../spec/fixtures/ui-placements/README.md) for cross-version changes.

Keep the [wire schema](../../schema/wire/ui-placements.schema.json) unchanged by governance metadata.
The Web first screen and early client bundle must load zero bytes of governance data.
