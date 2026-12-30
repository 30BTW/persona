import { describe, expect, it } from "vitest";
import { projectAgentsDirectory } from "../views/agents/agents-directory-placements";
import { projectConversationTaskTray } from "../views/assistant/conversation-task-tray-placements";
import { resolveComposerLayout } from "../views/chat/composer-layout/resolve";
import { resolveMessageFooterPlacements } from "../views/chat/message-footer-placements";
import { projectMessageProcessBlocks } from "../views/chat/message-process-blocks-placements";
import { resolveSelectionToolbarPlacements } from "../views/chat/selection-toolbar-placements";
import { projectInboxDetailToolbar } from "../views/inbox/inbox-detail-toolbar-placements";
import { projectDevicesActions } from "../views/machines/devices-actions-placements";
import { projectMessagesWorkspaceToolbar } from "../views/messages/messages-workspace-placements";
import { applySidebarConversationMenuPlacements, resolveSidebarConversationMenuPlacements } from "../views/sidebar-conversation-menu-placements";
import { projectSidebarHoverCard } from "../views/sidebar-hover-card-placements";
import { projectSidebarAgents, projectSidebarConversations, projectSidebarHeader } from "../views/sidebar-placements";
import type { PublicPlacements } from "./ui-placements-client";
import { WEB_UI_PLACEMENTS_RELEASED } from "./ui-placements-released.gen";
import {
  uIPlacementEntryVariantID, uIPlacementID, uIPlacementManagerID, uIPlacementMountID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  uIPlacementSlotID, uIPlacementVariantID, type UIPlacementResolvedBucket, type UIPlacementResolvedSource,
} from "./ui-placements-wire";

/** What a hub with templates answers for Standard, with every entry from `source`. */
function standard(source: UIPlacementResolvedSource): PublicPlacements {
  const resolved = Object.entries(WEB_UI_PLACEMENTS_RELEASED).flatMap(([region, scopes]) =>
    (["web:regular", "web:compact"] as const).flatMap((scope): UIPlacementResolvedBucket[] => {
      const released = scopes[scope];
      if (!released) return [];
      const bucket = {
        scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(region), count_rule: released.count_rule,
        ...(released.limit !== undefined ? { limit: released.limit } : {}),
        ...(released.variant ? { variant: uIPlacementVariantID(released.variant) } : {}),
      };
      const entry = (item: (typeof released.entries)[number], visibility: typeof item.visibility, from: UIPlacementResolvedSource) => ({
        id: uIPlacementID(item.id), visibility, source: from,
        ...(item.slot ? { slot: uIPlacementSlotID(item.slot) } : {}),
        ...(item.variant ? { variant: uIPlacementEntryVariantID(item.variant) } : {}),
      });
      const mounts = new Set(released.entries.flatMap((item) => Object.keys(item.mounts ?? {})));
      return [
        { ...bucket, entries: released.entries.map((item) => entry(item, item.visibility, source)) },
        // A mount is what a surface offers by itself; nobody chose it here either way.
        ...[...mounts].map((mount) => ({
          ...bucket, mount: uIPlacementMountID(mount),
          entries: released.entries.map((item) => entry(item, item.mounts?.[mount]?.visibility ?? item.visibility, "released")),
        })),
      ];
    }));
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision(source), baseline: [], overrides: [],
    },
    recommendation: { digest: "test", baseline: [] },
    effective: [], resolved, web_template: { mode: "standard", has_custom: false },
  };
}

/** Everything but the record of who chose it. */
const drawn = (projected: object) => JSON.parse(JSON.stringify(projected, (key, value) =>
  ["live", "adopted", "source", "overflow", "explicitPinned"].includes(key) ? undefined
    : value instanceof Map ? [...value] : value instanceof Set ? [...value] : value));

/** Turn-memory's `source === "override"` distinguishes an explicit layout hide from the default-hidden baseline
 *  (so Settings › Memory's opt-in switch can reveal it when unset, #45637); compare what is actually drawn. */
const messageProcessBlocks: typeof projectMessageProcessBlocks = (placements, formFactor) => {
  const plan = projectMessageProcessBlocks(placements, formFactor);
  return {
    ...plan,
    renderOrder: plan.order,
    turnMemoryPlacement: plan.showTurnMemory ? "pinned" : "unset",
    isDefaultOrder: plan.order.length === 5 && plan.order[2] === "core/message.answer-body",
  };
};

/** The order of what the composer hides, and a hidden draft tool being named, show nowhere. */
const composer: typeof resolveComposerLayout = (placements, formFactor) => {
  const plan = resolveComposerLayout(placements, formFactor);
  return { ...plan, draftTools: new Map(), hidden: [...plan.hidden].sort((a, b) => a.id.localeCompare(b.id)) };
};

describe("an untouched layout draws what the hub declares", () => {
  // Otherwise a template that changes one entry of an area, or a first edit there, would move others with it.
  it.each(Object.entries({
    projectAgentsDirectory, projectConversationTaskTray, projectDevicesActions, projectInboxDetailToolbar, projectMessageProcessBlocks: messageProcessBlocks,
    projectMessagesWorkspaceToolbar, projectSidebarAgents, projectSidebarConversations, projectSidebarHoverCard,
    composer, resolveMessageFooterPlacements, resolveSelectionToolbarPlacements, resolveSidebarConversationMenuPlacements,
  }))("%s", (_, project) => {
    for (const formFactor of ["regular", "compact"] as const) {
      expect(drawn(project(standard("released"), formFactor)), formFactor).toEqual(drawn(project(standard("override"), formFactor)));
    }
  });

  it("keeps Full screen in the sidebar menu until somebody hides it", () => {
    const placed = (...ids: string[]) => {
      const placements = standard("released");
      for (const bucket of placements.resolved!) {
        bucket.entries = bucket.entries.map((entry) => ids.includes(entry.id) ? { ...entry, visibility: "hidden", source: "override" } : entry);
      }
      return projectSidebarHeader(placements, "regular");
    };
    expect(placed().showFullscreenInMenu).toBe(true);
    // What Compact does to this area.
    expect(placed("core/navigation.open-split")).toMatchObject({ showSplit: false, showFullscreenInMenu: true });
    expect(placed("core/navigation.fullscreen").showFullscreenInMenu).toBe(false);
  });

  it("orders an untouched conversation menu as declared, and Compact only leaves rows out", () => {
    const rows = ["mark-read", "rename", "group-new", "compact", "clear", "newmain", "archive", "copy", "delete"]
      .map((key) => ({ key, label: key, onSelect: () => {} }));
    const keys = (placements: PublicPlacements) =>
      applySidebarConversationMenuPlacements(rows, resolveSidebarConversationMenuPlacements(placements, "regular")).map(({ key }) => key);
    const untouched = keys(standard("released"));
    expect(untouched).toEqual(["mark-read", "rename", "group-new", "compact", "clear", "newmain", "copy", "archive", "delete"]);
    const compact = standard("released");
    const left = ["compact", "clear", "new-main"].map((name) => `core/navigation.conversation-${name}`);
    for (const bucket of compact.resolved!) {
      bucket.entries = bucket.entries.map((entry) => left.includes(entry.id) ? { ...entry, visibility: "hidden", source: "override" } : entry);
    }
    expect(keys(compact)).toEqual(untouched.filter((key) => !["compact", "clear", "newmain"].includes(key)));
  });
});
