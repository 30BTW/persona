import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../lib/ui-placements-edits";
import { projectUIPlacements } from "../../lib/ui-placements-projection";
import { WEB_UI_PLACEMENTS_RELEASED } from "../../lib/ui-placements-released.gen";
import { releasedSpecFromDefaults, resolveRegionPlacements } from "../../lib/ui-placements-resolve";
import {
  uIPlacementEntryVariantID,
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket, type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_RECENT_SECTION, NAV_CONVERSATION_WAITING_SECTION, NAV_FULLSCREEN, NAV_OPEN_SPLIT,
  sidebarAgentsPlacementBinding, NAV_SEARCH_CHATS, NAV_THEME, SIDEBAR_CONVERSATIONS_REGION, SIDEBAR_HEADER_REGION,
} from "../sidebar-placements";
import { messageMorePlacementBinding } from "../chat/message-footer-placements";
import { projectMeetingAutoJoin } from "../settings/integrations/meeting-auto-join-placements";
import { tasksDetailToolbarPlacementBinding } from "../tasks/tasks-detail-toolbar-placements";
import { tasksDirectionOkrPlacementBinding } from "../tasks/tasks-direction-okr-placements";
import { agentsLaunchBarPlacementBinding } from "../agents/agents-launch-bar-placements";
import { WORKBENCH_REGIONS, isAdvancedItem, isAdvancedRegion } from "./interface-layout-catalog";
import {
  applyOptimisticPlacementEdits,
  buildResetRegionOps,
  buildEntryVariantOps,
  buildAdoptAndReorderOps,
  buildLimitOps,
  resolveWorkbenchRegion,
  supportsWorkbenchReorder,
} from "./interface-layout-model";
import { reorderableOrderOf, withNavigationPreferences } from "./layout-workbench/projection";
import { supportsIcon } from "../../ui/icons";
import { visibilityModesFor } from "./layout-workbench/workbenchFormatters";

function resolve(regionId: string, live: string[]) {
  const region = WORKBENCH_REGIONS.find(({ id }) => id === regionId)!;
  const region_id = uIPlacementRegionID(regionId);
  const scope = uIPlacementScope("web:regular");
  const bucket = (ids: string[]): UIPlacementBucket => ({
    region_id, scope, entries: ids.map((id) => ({ id: uIPlacementID(id), visibility: "pinned", binding: { hosts: ["web"] } })),
  });
  const releasedVis = new Map(
    (WEB_UI_PLACEMENTS_RELEASED[regionId]?.["web:regular"]?.entries ?? []).map((entry) => [entry.id, entry.visibility]),
  );
  const recBucket: UIPlacementBucket = {
    region_id,
    scope,
    entries: region.items
      .filter((item) => !item.hostProtected)
      .map((item) => ({
        id: uIPlacementID(item.id),
        visibility: releasedVis.get(item.id) ?? "pinned",
        binding: { hosts: ["web"] },
      })),
  };
  const snapshot: PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("first"), baseline: [bucket(live)], overrides: [],
    },
    recommendation: { digest: "catalog", baseline: [recBucket] },
    effective: [bucket(live)],
  };
  const resolved = resolveWorkbenchRegion(region, snapshot, scope, "regular");
  return { snapshot, resolved, ids: resolved.items.map(({ item }) => item.id) };
}

describe("limit writes", () => {
  it("always emits a single limit leaf write without pre-adopting untouched regions", () => {
    const regionId = "core/message.footer";
    const { snapshot, resolved } = resolve(regionId, []);
    const ops = buildLimitOps(resolved, 2);
    expect(ops).toEqual([
      { op: "set_limit", target: { region_id: uIPlacementRegionID(regionId) }, limit: 2 },
    ]);

    const live = resolveWorkbenchRegion(
      WORKBENCH_REGIONS.find(({ id }) => id === regionId)!,
      snapshot, uIPlacementScope("web:regular"), "regular",
    );
    const afterFirst = { ...live, limit: 2, items: live.items.map((row) => ({ ...row, source: "live" as const })) };
    expect(buildLimitOps(afterFirst, 3)).toEqual([
      { op: "set_limit", target: { region_id: uIPlacementRegionID(regionId) }, limit: 3 },
    ]);
    expect(buildLimitOps(afterFirst, "unlimited")).toEqual([
      { op: "clear_override", target: { region_id: uIPlacementRegionID(regionId) }, leaf: "limit" },
    ]);

    const existing = resolve(SIDEBAR_CONVERSATIONS_REGION, []);
    expect(buildLimitOps(existing.resolved, 3)).toEqual([
      { op: "set_limit", target: { region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION) }, limit: 3 },
    ]);
  });
});

describe("workbench catalog order", () => {
  it("anchors ordinary unadopted and protected entries through a local move", () => {
    for (const pair of [[NAV_THEME, NAV_FULLSCREEN], [NAV_FULLSCREEN, NAV_THEME]]) {
      const { ids, resolved } = resolve(SIDEBAR_HEADER_REGION, [NAV_SEARCH_CHATS, ...pair]);
      expect(ids).toEqual(["core/navigation.switch-assistant", NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, ...pair, "protected/sidebar.collapse"]);
      expect(resolved.items[2].source).toBe("adoptable");
    }
  });

  it("keeps the actual hub anchors and adopts only Pinned when dragging Recent before it", () => {
    const live = [NAV_CONVERSATION_RECENT_SECTION, NAV_CONVERSATION_WAITING_SECTION, NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY];
    const { snapshot, resolved } = resolve(SIDEBAR_CONVERSATIONS_REGION, live);
    expect(resolved.liveEntryIds).toEqual(live);
    const { order, adoptable } = reorderableOrderOf(resolved);
    expect(order.filter((id) => !adoptable.includes(id))).toEqual([
      NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_RECENT_SECTION, NAV_CONVERSATION_WAITING_SECTION,
    ]);
    const recent = uIPlacementID(NAV_CONVERSATION_RECENT_SECTION);
    const pinned = uIPlacementID(NAV_CONVERSATION_PINNED_SECTION);
    const edits = buildAdoptAndReorderOps(snapshot, uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION), order, adoptable, recent, pinned);
    expect(edits).toMatchObject([
      { op: "adopt_recommendation", confirmed: [{ target: { id: pinned } }] },
      { op: "move_before", target: { id: pinned }, before_id: NAV_CONVERSATION_WAITING_SECTION },
    ]);
  });

  it.each([
    ["core/navigation.sidebar-hover-card", "core/navigation.hover-preview", "core/navigation.hover-activity", "core/navigation.hover-todo"],
    ["core/usage.popover", "core/usage.pinned-bar", "core/usage.refresh", "core/usage.scale-toggle"],
    ["core/conversation.task-tray", "core/conversation.task-tray-bar", "core/conversation.task-tray-needs", "core/conversation.task-tray-review"],
    ["core/message.process-blocks", "core/message.background-activity", "core/message.thinking-block", "core/message.turn-changes"],
    ["core/tasks.detail-toolbar", "core/tasks.agent-steps", "core/tasks.done-check", "core/tasks.refresh"],
  ])("only permutes the independently ordered controls of %s", (region, fixed, first, last) => {
    const { ids, resolved } = resolve(region, [last, fixed, first]);
    expect(ids).toEqual(resolved.region.items.map(({ id }) => id === first ? last : id === last ? first : id));
    if (region === "core/message.process-blocks" || region === "core/tasks.detail-toolbar") {
      expect(reorderableOrderOf(resolved).order).not.toContain(fixed);
    }
  });
});

describe("released action bindings in Interface layout", () => {
  it.each([messageMorePlacementBinding, sidebarAgentsPlacementBinding, tasksDetailToolbarPlacementBinding])(
    "covers every runtime binding and keeps its recommended default in $region",
    ({ region, entries }) => {
      const { resolved, snapshot } = resolve(region, []);
      const items = resolved.region.items.filter(item => !item.hostProtected);
      expect(Object.fromEntries(items.map(item => [item.id, item.defaultVisibility]))).toEqual(
        Object.fromEntries(Object.entries(entries).map(([id, binding]) => [
          id, typeof binding === "string" ? binding : binding.defaultVisibility,
        ])),
      );
      const scope = uIPlacementScope("web:regular");
      const releasedEntries = WEB_UI_PLACEMENTS_RELEASED[region]?.["web:regular"]?.entries ?? [];
      const releasedById = new Map(releasedEntries.map((entry) => [entry.id, entry]));
      const released = items.flatMap((item) => {
        const gen = releasedById.get(item.id);
        const expected = gen && !gen.mounts ? gen.visibility : item.releasedVisibility;
        return expected && expected !== item.defaultVisibility ? [{ item, expected }] : [];
      });
      expect(released.length).toBeGreaterThan(0);
      const bucket: UIPlacementBucket = {
        region_id: uIPlacementRegionID(region), scope,
        entries: released.map(({ item }) => ({ id: uIPlacementID(item.id), visibility: "hidden", binding: { hosts: ["web"] } })),
      };
      snapshot.recommendation.baseline = [bucket];
      for (const state of [undefined, snapshot]) {
        const rows = resolveWorkbenchRegion(resolved.region, state, scope, "regular").items;
        for (const { item, expected } of released) {
          expect(rows.find(row => row.item.id === item.id)).toMatchObject({
            source: state ? "adoptable" : "bundled", visibility: expected,
          });
        }
      }
      snapshot.effective = [bucket];
      const rows = resolveWorkbenchRegion(resolved.region, snapshot, scope, "regular").items;
      for (const { item } of released) {
        expect(rows.find(row => row.item.id === item.id)).toMatchObject({ source: "live", visibility: "hidden" });
      }
    },
  );

  it("keeps a released tool in More when its first edit is a reorder", () => {
    const scope = uIPlacementScope("web:regular");
    const region = uIPlacementRegionID("core/tasks.detail-toolbar");
    const tool = uIPlacementID("core/tasks.split");
    const refresh = uIPlacementID("core/tasks.refresh");
    const { snapshot } = resolve(region, [refresh]);
    // Server recommendation for core/tasks.split is hidden while web:regular ships it in More.
    snapshot.recommendation.baseline[0]!.entries = snapshot.recommendation.baseline[0]!.entries!.map((entry) =>
      entry.id === tool ? { ...entry, visibility: "hidden" } : entry,
    );
    const regionDef = WORKBENCH_REGIONS.find((r) => r.id === region)!;
    const resolved = resolveWorkbenchRegion(regionDef, snapshot, scope, "regular");
    const { visibilityById } = reorderableOrderOf(resolved);
    expect(visibilityById.get(tool)).toBe("more");

    const ops = buildAdoptAndReorderOps(snapshot, region, [tool, refresh], [tool], tool, refresh, "after", scope, visibilityById);
    expect(ops.slice(0, 2)).toMatchObject([
      { op: "adopt_recommendation", confirmed: [{ target: { id: tool } }] },
      { op: "set_visibility", target: { id: tool }, visibility: "more" },
    ]);
  });

  it("shows an older hub's own defaults, and Standard only where a hub has templates", () => {
    const scope = uIPlacementScope("web:regular");
    const region_id = uIPlacementRegionID("core/navigation.sidebar-conversations");
    const id = uIPlacementID("core/navigation.conversation-row-origin");
    const region = WORKBENCH_REGIONS.find((r) => r.id === region_id)!;
    const snapshot: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"), baseline: [], overrides: [],
      },
      recommendation: { digest: "d", baseline: [] },
      effective: [],
      resolved: [{ scope, region_id, count_rule: "overflow", entries: [{ id, visibility: "pinned", source: "released" }] }],
    };
    const shown = (from: PublicPlacements) => resolveWorkbenchRegion(region, from, scope, "regular").items.find((row) => row.item.id === id)?.visibility;
    expect(shown(snapshot)).toBe("pinned");
    // An edit the hub has not answered yet drops `resolved`; the rest of the page must not jump to other defaults.
    const edited = applyOptimisticPlacementEdits(snapshot, scope, [
      { op: "set_visibility", target: { region_id, id: uIPlacementID("core/navigation.conversation-view-all") }, visibility: "hidden" },
    ]);
    expect(edited.resolved).toBeUndefined();
    expect(shown(edited)).toBe("pinned");
    expect(shown({ ...snapshot, web_template: { mode: "standard", has_custom: false } })).toBe("hidden");
  });

  it("counts changes from Standard on a hub with templates, and puts an area back to Standard", () => {
    const scope = uIPlacementScope("web:regular");
    const region_id = uIPlacementRegionID("core/conversation.header");
    const region = WORKBENCH_REGIONS.find((r) => r.id === region_id)!;
    const web = (name: string, visibility: "pinned" | "more" | "hidden") =>
      ({ id: uIPlacementID(`core/conversation.${name}`), visibility, binding: { hosts: ["web" as const] } });
    // Accepted once: New chat on the bar, which Standard hides, and Files, which it shows too.
    const entries = [web("files", "pinned"), web("new-chat", "pinned")];
    const snapshot: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"), overrides: [],
        baseline: [{ scope: uIPlacementScope("global"), region_id, entries }],
      },
      recommendation: { digest: "d", baseline: [{ scope: uIPlacementScope("global"), region_id, entries }] },
      effective: [{ scope, region_id, entries }],
    };
    const changed = (from: PublicPlacements) =>
      resolveWorkbenchRegion(region, from, scope, "regular").items.filter((row) => row.overridden).map((row) => row.item.id);
    const withTemplates: PublicPlacements = { ...snapshot, web_template: { mode: "custom", has_custom: true } };
    // Without templates only a stored change counts; with them, what differs from Standard.
    expect(changed(snapshot)).toEqual([]);
    expect(changed(withTemplates)).toEqual(["core/conversation.new-chat"]);
    // Compact as it is differs from Standard too, but nobody changed anything.
    const onCompact: PublicPlacements = { ...snapshot, web_template: { mode: "compact", has_custom: false } };
    expect(changed(onCompact)).toEqual([]);
    expect(resolveWorkbenchRegion(region, onCompact, scope, "regular").modified).toBe(false);
    const edited = applyOptimisticPlacementEdits(onCompact, scope, [{ op: "set_visibility", target: { region_id, id: entries[0]!.id }, visibility: "more" }]);
    expect(changed(edited).sort()).toEqual(["core/conversation.files", "core/conversation.new-chat"]);
    const reset = buildResetRegionOps(region_id, withTemplates, scope, new Set(entries.map(({ id }) => id as string)));
    expect(reset).toEqual([{ op: "set_visibility", target: { region_id, id: "core/conversation.new-chat" }, visibility: "hidden" }]);
    expect(changed(applyOptimisticPlacementEdits(withTemplates, scope, reset))).toEqual([]);
  });

  it("keeps where a control is when only its look is changed", () => {
    const scope = uIPlacementScope("web:regular");
    const region_id = uIPlacementRegionID("core/conversation.header");
    const region = WORKBENCH_REGIONS.find((r) => r.id === region_id)!;
    const id = uIPlacementID("core/conversation.share");
    const variants = [uIPlacementEntryVariantID("icon"), uIPlacementEntryVariantID("icon-label")];
    const snapshot: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"), baseline: [], overrides: [],
      },
      // Shown in More, recommended on the bar: accepting the recommendation alone would move it there.
      recommendation: {
        digest: "d", baseline: [{ scope: uIPlacementScope("global"), region_id, entries: [{ id, visibility: "pinned", binding: { hosts: ["web"] } }] }],
        entry_choices: [{ scope, region_id, id, variants, visibilities: ["pinned", "more", "hidden"] }],
      },
      effective: [],
    };
    const share = (from: PublicPlacements) => resolveWorkbenchRegion(region, from, scope, "regular").items.find((row) => row.item.id === id)!;
    expect(share(snapshot)).toMatchObject({ source: "adoptable", visibility: "more" });
    const ops = buildEntryVariantOps(snapshot, region_id, share(snapshot), "icon-label", scope);
    expect(ops.map(({ op }) => op)).toEqual(["adopt_recommendation", "set_visibility", "set_entry_variant"]);
    expect(share(applyOptimisticPlacementEdits(snapshot, scope, ops))).toMatchObject({ visibility: "more", variant: "icon-label" });
  });

  it("preserves the released web:compact visibility when reordering unadopted header controls whose recommendation differs", () => {
    const compactScope = uIPlacementScope("web:compact");
    const regionId = uIPlacementRegionID("core/conversation.header");
    const regionDef = WORKBENCH_REGIONS.find((r) => r.id === regionId)!;
    const tasksId = uIPlacementID("core/conversation.tasks");
    const shareId = uIPlacementID("core/conversation.share");
    const compactIds = [
      uIPlacementID("core/conversation.session-overview"),
      uIPlacementID("core/conversation.new-chat"),
      uIPlacementID("core/conversation.locate-in-sidebar"),
    ];

    const liveEntries = [{ id: tasksId, visibility: "pinned" as const, binding: { hosts: ["web"] } }];
    const recEntries = [
      ...liveEntries,
      ...compactIds.map((id, index) => ({
        id, visibility: index === 0 ? "more" as const : "pinned" as const, binding: { hosts: ["web"] },
      })),
      { id: shareId, visibility: "more" as const, binding: { hosts: ["web"] } },
    ];
    const snapshot: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"),
        baseline: [{ region_id: regionId, scope: compactScope, entries: liveEntries }],
        overrides: [],
      },
      recommendation: {
        digest: "compact-rec",
        baseline: [{ region_id: regionId, scope: compactScope, entries: recEntries }],
      },
      effective: [{ region_id: regionId, scope: compactScope, entries: liveEntries }],
    };

    const compactResolved = resolveWorkbenchRegion(regionDef, snapshot, compactScope, "compact");
    const compactOrder = reorderableOrderOf(compactResolved);
    // In compact viewport, session-overview is shown and new-chat is in More; locate-in-sidebar is regular-form-factor only,
    // so it appears when editing web:compact with a regular preview viewport.
    const regularPreviewResolved = resolveWorkbenchRegion(regionDef, snapshot, compactScope, "regular");
    const regularPreviewOrder = reorderableOrderOf(regularPreviewResolved);

    const cases = [
      { id: compactIds[0]!, released: "pinned" as const, resolved: compactOrder, formFactor: "compact" as const },
      { id: compactIds[1]!, released: "more" as const, resolved: compactOrder, formFactor: "compact" as const },
      { id: compactIds[2]!, released: "more" as const, resolved: regularPreviewOrder, formFactor: "regular" as const },
    ];

    // Reordering keeps what the page shows, whatever the recommendation offers.
    for (const { id, released, resolved: { order, adoptable, visibilityById }, formFactor } of cases) {
      expect(visibilityById.get(id)).toBe(released);
      const ops = buildAdoptAndReorderOps(snapshot, regionId, order, adoptable, id, tasksId, "before", compactScope, visibilityById);
      expect(ops).toEqual(
        expect.arrayContaining([
          expect.objectContaining({ op: "adopt_recommendation", confirmed: [{ target: { region_id: regionId, id }, leaf: "binding" }] }),
          { op: "set_visibility", target: { region_id: regionId, id }, visibility: released },
        ]),
      );
      const after = applyOptimisticPlacementEdits(snapshot, compactScope, ops);
      const afterResolved = resolveWorkbenchRegion(regionDef, after, compactScope, formFactor);
      expect(afterResolved.items.find((row) => row.item.id === id)?.visibility).toBe(released);
    }

    // When current displayed visibility already matches the recommendation (share: more -> more), omit redundant set_visibility.
    expect(compactOrder.visibilityById.get(shareId)).toBe("more");
    const shareOps = buildAdoptAndReorderOps(
      snapshot,
      regionId,
      compactOrder.order,
      compactOrder.adoptable,
      shareId,
      tasksId,
      "before",
      compactScope,
      compactOrder.visibilityById,
    );
    expect(shareOps.some((op) => op.op === "set_visibility")).toBe(false);
  });

  it("preserves displayed visibility when reordering controls with dormant stored visibility across baseline/overrides and current/ancestor scopes, while omitting set_visibility when none is stored", () => {
    const scope = uIPlacementScope("web:regular");
    const headerRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/conversation.header")!;
    const regionId = uIPlacementRegionID(headerRegion.id);
    const ids = headerRegion.items.filter((i) => !i.hostProtected).map((i) => uIPlacementID(i.id));
    const released = resolveWorkbenchRegion(headerRegion, undefined, scope, "regular");
    const recEntries = ids.map((id) => ({
      id,
      visibility: released.items.find((r) => r.item.id === id)?.visibility ?? ("pinned" as const),
      binding: { hosts: ["web"] },
    }));
    const recBucket: UIPlacementBucket = { region_id: regionId, scope, entries: recEntries };

    const makeSnapshot = (
      baseline: UIPlacementBucket[],
      overrides: UIPlacementBucket[],
    ): PublicPlacements => {
      const layout = {
        owner: { kind: "hub_public" as const, hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"),
        baseline,
        overrides,
      };
      const recommendation = { digest: "d-dormant", baseline: [recBucket] };
      return {
        layout,
        recommendation,
        effective: projectUIPlacements(layout, recommendation, scope),
      };
    };

    // Mirrors server `uiplacements/edit.go` binding adoption: preserves any already-stored baseline visibility
    // rather than overwriting it with recommendation visibility, then applies `set_visibility` to overrides at `scope`.
    const applyServerReorderBatch = (snap: PublicPlacements, ops: readonly UIPlacementEdit[]): PublicPlacements => {
      const nextLayout = structuredClone(snap.layout);
      const putEntry = (
        layer: "baseline" | "overrides",
        id: ReturnType<typeof uIPlacementID>,
        patch: { binding?: { hosts: string[] }; visibility?: "pinned" | "more" | "hidden" },
      ) => {
        let bucket = nextLayout[layer].find((b) => b.scope === scope && b.region_id === regionId);
        if (!bucket) {
          bucket = { region_id: regionId, scope, entries: [] };
          nextLayout[layer].push(bucket);
        }
        bucket.entries ??= [];
        let entry = bucket.entries.find((e) => e.id === id);
        if (!entry) {
          entry = { id };
          bucket.entries.push(entry);
        }
        Object.assign(entry, patch);
      };

      for (const op of ops) {
        if (op.op === "adopt_recommendation") {
          for (const confirmed of op.confirmed) {
            if (confirmed.leaf !== "binding" || !confirmed.target.id) continue;
            const rec = recEntries.find((e) => e.id === confirmed.target.id);
            const hasBaselineVis = nextLayout.baseline.some(
              (b) => b.region_id === regionId && b.entries?.some((e) => e.id === confirmed.target.id && e.visibility),
            );
            putEntry(
              "baseline",
              confirmed.target.id,
              hasBaselineVis ? { binding: rec?.binding } : { binding: rec?.binding, visibility: rec?.visibility },
            );
          }
        } else if (op.op === "set_visibility" && op.target.id) {
          putEntry("overrides", op.target.id, { visibility: op.visibility });
        }
      }
      return {
        ...snap,
        layout: nextLayout,
        effective: projectUIPlacements(nextLayout, snap.recommendation, scope),
      };
    };

    // 1. Dormant visibility stored in baseline or overrides at current scope (`web:regular`) or ancestor scopes
    // (`regular`, `global`) must NOT change what the user sees when reordering, even though recommendation === displayed.
    for (const layer of ["baseline", "overrides"] as const) {
      for (const storedScope of ["web:regular", "regular", "global"] as const) {
        for (const dormantVis of ["hidden", "more", "pinned"] as const) {
          const dormantBucket: UIPlacementBucket = {
            region_id: regionId,
            scope: uIPlacementScope(storedScope),
            entries: ids.map((id) => ({ id, visibility: dormantVis })),
          };
          const snap = makeSnapshot(
            layer === "baseline" ? [dormantBucket] : [],
            layer === "overrides" ? [dormantBucket] : [],
          );
          const before = resolveWorkbenchRegion(headerRegion, snap, scope, "regular");
          const { order, adoptable, visibilityById } = reorderableOrderOf(before);
          expect(order.length).toBeGreaterThanOrEqual(2);
          const ops = buildAdoptAndReorderOps(
            snap,
            regionId,
            order,
            adoptable,
            order[0]!,
            order[1]!,
            "after",
            scope,
            visibilityById,
          );
          const after = resolveWorkbenchRegion(headerRegion, applyServerReorderBatch(snap, ops), scope, "regular");
          for (const row of before.items) {
            const nextRow = after.items.find((r) => r.item.id === row.item.id);
            expect(
              nextRow?.visibility,
              `${layer}@${storedScope}=${dormantVis} changed ${row.item.id}: ${row.visibility} -> ${nextRow?.visibility}`,
            ).toBe(row.visibility);
          }
        }
      }
    }

    // 2. When NO applicable layer stores a visibility (including when only an unrelated sibling scope like `web:compact`
    // has a dormant visibility) and recommendation visibility matches displayed visibility, do NOT emit redundant set_visibility.
    const cleanSnap = makeSnapshot([], []);
    const cleanBefore = resolveWorkbenchRegion(headerRegion, cleanSnap, scope, "regular");
    const cleanOrder = reorderableOrderOf(cleanBefore);
    const cleanOps = buildAdoptAndReorderOps(
      cleanSnap,
      regionId,
      cleanOrder.order,
      cleanOrder.adoptable,
      cleanOrder.order[0]!,
      cleanOrder.order[1]!,
      "after",
      scope,
      cleanOrder.visibilityById,
    );
    expect(cleanOps.some((op) => op.op === "set_visibility")).toBe(false);

    const siblingSnap = makeSnapshot(
      [],
      [{ region_id: regionId, scope: uIPlacementScope("web:compact"), entries: ids.map((id) => ({ id, visibility: "hidden" })) }],
    );
    const siblingBefore = resolveWorkbenchRegion(headerRegion, siblingSnap, scope, "regular");
    const siblingOrder = reorderableOrderOf(siblingBefore);
    const siblingOps = buildAdoptAndReorderOps(
      siblingSnap,
      regionId,
      siblingOrder.order,
      siblingOrder.adoptable,
      siblingOrder.order[0]!,
      siblingOrder.order[1]!,
      "after",
      scope,
      siblingOrder.visibilityById,
    );
    expect(siblingOps.some((op) => op.op === "set_visibility")).toBe(false);
  });

  it("exposes core/agents.launch-bar in WORKBENCH_REGIONS aligned with agentsLaunchBarPlacementBinding", () => {
    const region = WORKBENCH_REGIONS.find((r) => r.id === agentsLaunchBarPlacementBinding.region);
    expect(region).toBeDefined();
    expect(region?.scene).toBe("new_agent");
    expect(region?.clients).toEqual(["web"]);
    const catalogDefaults = Object.fromEntries(region!.items.map((item) => [item.id, item.defaultVisibility]));
    expect(catalogDefaults).toEqual(agentsLaunchBarPlacementBinding.entries);
  });

  it("exposes core/tasks.direction-okr in WORKBENCH_REGIONS aligned with tasksDirectionOkrPlacementBinding", () => {
    const region = WORKBENCH_REGIONS.find((r) => r.id === tasksDirectionOkrPlacementBinding.region);
    expect(region).toBeDefined();
    expect(region?.scene).toBe("tasks");
    expect(region?.clients).toEqual(["web"]);
    const catalogDefaults = Object.fromEntries(region!.items.map((item) => [item.id, item.defaultVisibility]));
    expect(catalogDefaults).toEqual(
      Object.fromEntries(
        Object.entries(tasksDirectionOkrPlacementBinding.entries).map(([id, b]) => [id, b.defaultVisibility]),
      ),
    );
  });

  it("drops stale server resolved during optimistic preview so edits appear immediately, then switches back on reread", () => {
    const scope = uIPlacementScope("web:regular");
    const regionId = uIPlacementRegionID("core/conversation.header");
    const tasksId = uIPlacementID("core/conversation.tasks");
    const filesId = uIPlacementID("core/conversation.files");
    const baseEntries = [
      { id: tasksId, visibility: "pinned" as const, binding: { hosts: ["web"] } },
      { id: filesId, visibility: "more" as const, binding: { hosts: ["web"] } },
    ];
    const spec = releasedSpecFromDefaults(regionId, "overflow", [tasksId, filesId], {
      [tasksId]: "pinned",
      [filesId]: "more",
    });

    const beforeWrite: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"),
        baseline: [{ scope: uIPlacementScope("global"), region_id: regionId, entries: baseEntries }],
        overrides: [],
      },
      recommendation: {
        digest: "d1",
        baseline: [{ scope: uIPlacementScope("global"), region_id: regionId, entries: baseEntries }],
      },
      effective: [{ scope, region_id: regionId, entries: baseEntries }],
      resolved: [
        {
          scope,
          region_id: regionId,
          count_rule: "overflow",
          entries: [
            { id: tasksId, visibility: "pinned", source: "adopted" },
            { id: filesId, visibility: "more", source: "adopted" },
          ],
        },
      ],
    };

    // Before write: resolveRegionPlacements consumes the authoritative server resolved bucket.
    expect(resolveRegionPlacements(beforeWrite, "regular", spec)).toMatchObject({
      fromServerResolved: true,
      visibility: { [tasksId]: "pinned", [filesId]: "more" },
    });

    // Optimistic preview strips stale `resolved` so the user's hide edit is visible immediately via local merge.
    const preview = applyOptimisticPlacementEdits(beforeWrite, scope, [
      { op: "set_visibility", target: { region_id: regionId, id: tasksId }, visibility: "hidden" },
    ]);
    expect(preview.resolved).toBeUndefined();
    expect(resolveRegionPlacements(preview, "regular", spec)).toMatchObject({
      fromServerResolved: false,
      visibility: { [tasksId]: "hidden", [filesId]: "more" },
    });

    // After canonical GET reread returns fresh server `resolved`, resolveRegionPlacements switches back to the server result.
    const afterReread: PublicPlacements = {
      ...preview,
      layout: { ...preview.layout, revision: uIPlacementRevision("r2") },
      resolved: [
        {
          scope,
          region_id: regionId,
          count_rule: "overflow",
          entries: [
            { id: tasksId, visibility: "hidden", source: "override" },
            { id: filesId, visibility: "more", source: "adopted" },
          ],
        },
      ],
    };
    expect(resolveRegionPlacements(afterReread, "regular", spec)).toMatchObject({
      fromServerResolved: true,
      visibility: { [tasksId]: "hidden", [filesId]: "more" },
    });
  });
});

describe("unadopted Web workbench visibility matches WEB_UI_PLACEMENTS_RELEASED", () => {
  // Explicit allowlists — every newly added Web region/control is checked against
  // WEB_UI_PLACEMENTS_RELEASED by default unless explicitly justified here.
  const NON_UI_PLACEMENTS_WEB_REGIONS = new Set<string>([
    "core/navigation.sidebar-pages",
    "core/overview.cards-and-sections",
  ]);
  // core/message.more declares top-level visibility "hidden" with per-mount defaults in
  // WEB_UI_PLACEMENTS_RELEASED (`mounts.desktop` / `mounts.context` / `mounts.side`);
  // the workbench shows the in-mount shipped defaults.
  const MOUNT_SCOPED_EXCEPTIONS: Readonly<Record<string, Readonly<Record<"regular" | "compact", "pinned" | "more" | "hidden">>>> = {
    "core/message.read-side-threads": { regular: "more", compact: "more" },
    "core/message.send-to-parent": { regular: "pinned", compact: "more" },
    "core/message.promote-side-question": { regular: "pinned", compact: "hidden" },
    "core/message.publish-review": { regular: "more", compact: "more" },
    "core/message.pick-for-forward": { regular: "more", compact: "more" },
  };

  it("matches WEB_UI_PLACEMENTS_RELEASED across every Web region and form factor (empty layout, with and without recommendation)", () => {
    const webRegions = WORKBENCH_REGIONS.filter((region) => region.clients.includes("web"));
    const nonPlacementIds = webRegions.filter((region) => region.owner !== "ui_placements").map((r) => r.id).sort();
    expect(nonPlacementIds).toEqual([...NON_UI_PLACEMENTS_WEB_REGIONS].sort());

    const placementRegions = webRegions.filter((region) => region.owner === "ui_placements");
    const observedMountExceptions = new Set<string>();

    for (const formFactor of ["regular", "compact"] as const) {
      const scopeKey = formFactor === "compact" ? "web:compact" : "web:regular";
      const scope = uIPlacementScope(scopeKey);
      const recBuckets = new Map<string, UIPlacementBucket>();
      for (const region of placementRegions) {
        for (const item of region.items) {
          if (item.hostProtected) continue;
          if (item.formFactors && !item.formFactors.includes(formFactor)) continue;
          const targetRid = item.targetRegionId ?? region.id;
          let bucket = recBuckets.get(targetRid);
          if (!bucket) {
            bucket = { region_id: uIPlacementRegionID(targetRid), scope, entries: [] };
            recBuckets.set(targetRid, bucket);
          }
          // Mirror real server recommendations (where compact header session-overview/new-chat and
          // file preview publish-review/reload/history recommend "more" while shipped released differs).
          const recVis = (formFactor === "compact" && item.compactVisibility)
            ? item.compactVisibility
            : item.defaultVisibility;
          bucket.entries!.push({
            id: uIPlacementID(item.id),
            visibility: recVis,
            binding: { hosts: ["web"] },
          });
        }
      }
      const emptyLayoutWithRec: PublicPlacements = {
        layout: {
          owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
          revision: uIPlacementRevision("empty"),
          baseline: [],
          overrides: [],
        },
        recommendation: { digest: "real-rec", baseline: [...recBuckets.values()] },
        effective: [],
      };

      for (const snapshot of [undefined, emptyLayoutWithRec]) {
        const mode = snapshot ? "adoptable-with-rec" : "bundled-no-snapshot";
        for (const region of placementRegions) {
          const resolved = resolveWorkbenchRegion(region, snapshot, scope, formFactor);
          for (const row of resolved.items) {
            if (row.item.hostProtected) continue;
            const targetRid = row.item.targetRegionId ?? region.id;
            const genEntry =
              WEB_UI_PLACEMENTS_RELEASED[targetRid]?.[scopeKey]?.entries.find(
                (entry) => entry.id === row.item.id,
              ) ??
              (targetRid === "core/composer.actions"
                ? WEB_UI_PLACEMENTS_RELEASED["core/composer.status-bar"]?.[scopeKey]?.entries.find(
                    (entry) => entry.id === row.item.id,
                  )
                : undefined);
            expect(genEntry, `missing WEB_UI_PLACEMENTS_RELEASED entry for ${targetRid}/${row.item.id}@${scopeKey}`).toBeDefined();
            if (genEntry!.mounts) {
              expect(
                row.item.id in MOUNT_SCOPED_EXCEPTIONS,
                `unlisted mount-scoped entry ${targetRid}/${row.item.id}`,
              ).toBe(true);
              observedMountExceptions.add(row.item.id);
              expect(row.visibility, `${mode} ${region.id}/${row.item.id}@${scopeKey}`).toBe(
                MOUNT_SCOPED_EXCEPTIONS[row.item.id]![formFactor],
              );
              continue;
            }
            expect(row.visibility, `${mode} ${region.id}/${row.item.id}@${scopeKey}`).toBe(genEntry!.visibility);
          }
        }
      }
    }

    expect([...observedMountExceptions].sort()).toEqual(Object.keys(MOUNT_SCOPED_EXCEPTIONS).sort());
  });

  it("keeps native scope display defaults unchanged for multi-client regions", () => {
    const header = WORKBENCH_REGIONS.find((r) => r.id === "core/conversation.header")!;
    const iosCompact = resolveWorkbenchRegion(header, undefined, uIPlacementScope("ios:compact"), "compact");
    expect(iosCompact.items.find((r) => r.item.id === "core/conversation.session-overview")?.visibility).toBe("more");
    expect(iosCompact.items.find((r) => r.item.id === "core/conversation.new-chat")?.visibility).toBe("more");
    const webCompact = resolveWorkbenchRegion(header, undefined, uIPlacementScope("web:compact"), "compact");
    expect(webCompact.items.find((r) => r.item.id === "core/conversation.session-overview")?.visibility).toBe("pinned");
    expect(webCompact.items.find((r) => r.item.id === "core/conversation.new-chat")?.visibility).toBe("more");
  });
});

describe("fixed conversation header regions and meeting auto-join workbench entries", () => {
  const ACTIONS_REGION = "core/conversation.header-actions";
  const OVERFLOW_REGION = "core/conversation.header-overflow";
  const MEETING_REGION = "core/settings.meeting-auto-join";
  const MEETING_ID = "module/lark/meeting-auto-join";
  const scope = uIPlacementScope("web:regular");

  it("lists the fixed header actions and overflow items at their shipped visibility", () => {
    const actions = WORKBENCH_REGIONS.find((r) => r.id === ACTIONS_REGION)!;
    const overflow = WORKBENCH_REGIONS.find((r) => r.id === OVERFLOW_REGION)!;
    expect(actions.items).toHaveLength(9);
    expect(overflow.items).toHaveLength(31);
    // module-actions has no real producer on Web; its registration is retained but it is not exposed.
    expect(actions.items.some((item) => item.id === "core/conversation.module-actions")).toBe(false);
    // Fixed-position overflow entries offer only More/Hidden (no meaningless pinned choice).
    for (const item of overflow.items) expect(item.menuOnly, item.id).toBe(true);

    const resolvedActions = resolveWorkbenchRegion(actions, undefined, scope, "regular");
    expect(resolvedActions.items.map((entry) => entry.visibility)).toEqual(Array(9).fill("pinned"));
    const resolvedOverflow = resolveWorkbenchRegion(overflow, undefined, scope, "regular");
    expect(resolvedOverflow.items.map((entry) => entry.visibility)).toEqual(Array(31).fill("more"));
  });

  function meetingSnapshot(visibility: UIPlacementVisibility): PublicPlacements {
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("first"),
        baseline: [],
        overrides: [],
      },
      recommendation: { digest: "catalog", baseline: [] },
      effective: [
        {
          region_id: uIPlacementRegionID(MEETING_REGION),
          scope,
          entries: [{ id: uIPlacementID(MEETING_ID), visibility, binding: { hosts: ["web"] } }],
        },
      ],
    };
  }

  it("reads and writes the same meeting auto-join placement as the integrations switch", () => {
    const region = WORKBENCH_REGIONS.find((r) => r.id === MEETING_REGION)!;
    expect(region.items).toHaveLength(1);
    expect(region.items[0]!.id).toBe(MEETING_ID);
    expect(region.items[0]!.management?.route.integrationSub).toBe("builtin_module:lark");

    const empty = resolveWorkbenchRegion(region, undefined, scope, "regular");
    expect(empty.items.find((entry) => entry.item.id === MEETING_ID)?.visibility).toBe("hidden");

    for (const visibility of ["hidden", "pinned"] as const) {
      const snapshot = meetingSnapshot(visibility);
      const resolved = resolveWorkbenchRegion(region, snapshot, scope, "regular");
      const row = resolved.items.find((entry) => entry.item.id === MEETING_ID)!;
      expect(row.visibility).toBe(visibility);
      // The Settings › Integrations reader projects the identical canonical placement.
      expect(projectMeetingAutoJoin(snapshot, "regular").shown).toBe(visibility !== "hidden");
    }
  });
});

describe("new fixed-header and meeting regions stay behind Advanced options", () => {
  const NEW_REGIONS = [
    "core/conversation.header-actions",
    "core/conversation.header-overflow",
    "core/settings.meeting-auto-join",
  ];

  it("marks every added row advanced so the simplified list is unchanged", () => {
    for (const id of NEW_REGIONS) {
      const region = WORKBENCH_REGIONS.find((r) => r.id === id)!;
      expect(isAdvancedRegion(region), id).toBe(true);
      for (const item of region.items) {
        expect(item.common, `${id}/${item.id} must not be common`).toBeUndefined();
        expect(isAdvancedItem(item), `${id}/${item.id}`).toBe(true);
      }
    }
  });

  it("hides the regions until Advanced options are enabled", () => {
    const scope = uIPlacementScope("web:regular");
    const regions = NEW_REGIONS.map((id) =>
      resolveWorkbenchRegion(WORKBENCH_REGIONS.find((r) => r.id === id)!, undefined, scope, "regular"),
    );
    const off = withNavigationPreferences(regions, [], false, undefined, false);
    const on = withNavigationPreferences(regions, [], false, undefined, true);
    expect(off.visibleRegions.map((r) => r.region.id)).toEqual([]);
    expect(on.visibleRegions.map((r) => r.region.id).sort()).toEqual([...NEW_REGIONS].sort());
  });
});

describe("Web controls that keep their place", () => {
  const FIXED = [
    "core/composer.attachment-preview-tools", "core/message.attachment-actions", "core/conversation.side-chat-actions",
    "core/conversation.search-topics-and-pins", "core/extensions.published-pages-toolbar", "core/knowledge.toolbar",
    "core/execution.pool-studio-actions", "core/devices.screen-sharing-toolbar", "core/shell.desktop-and-spatial-chrome",
  ];
  const scope = uIPlacementScope("web:regular");
  const region = (id: string) => WORKBENCH_REGIONS.find((r) => r.id === id)!;

  it("are advanced, shown as they are drawn today, and offer only show or hide", () => {
    for (const id of FIXED) {
      expect(isAdvancedRegion(region(id)), id).toBe(true);
      expect(supportsWorkbenchReorder(id), id).toBe(false);
      expect(supportsIcon(region(id).icon), `${id} ${region(id).icon}`).toBe(true);
      for (const { item, visibility } of resolveWorkbenchRegion(region(id), undefined, scope, "regular").items) {
        expect(visibility, item.id).toBe("pinned");
        expect(visibilityModesFor(region(id), item), item.id).toEqual(["pinned", "hidden"]);
        expect(supportsIcon(item.icon), `${item.id} ${item.icon}`).toBe(true);
      }
    }
  });

  it("offers the document reader's buttons only where the reader draws them", () => {
    const preview = region("core/web-and-document-preview.toolbar");
    const modes = Object.fromEntries(preview.items.map((item) => [item.id.split(".").at(-1), visibilityModesFor(preview, item)]));
    expect(modes).toMatchObject({ reload: ["more", "hidden"], outline: ["pinned", "hidden"], comments: ["pinned", "hidden"] });
    const board = region("core/tasks.board-toolbar").items.find((item) => item.id === "module/task-workspace/board-mode")!;
    expect(isAdvancedItem(board)).toBe(true);
    expect(board.management?.route.integrationSub).toBe("builtin_module:task-workspace");
  });
});
