import { describe, expect, it } from "vitest";
import { publishedPagesPlacementBinding } from "../views/artifacts/published-pages-placements";
import { attachmentActionsPlacementBinding, attachmentPreviewToolsPlacementBinding } from "../views/chat/attachment-tools-placements";
import { pinnedMessagePlacementBinding } from "../views/chat/pinned-message-placements";
import { sideChatActionsPlacementBinding } from "../views/chat/side-chat-placements";
import { knowledgeToolbarPlacementBinding } from "../views/knowledge/knowledge-toolbar-placements";
import { screenShareModeShown, screenSharingPlacementBinding } from "../views/machines/screen-sharing-placements";
import { poolStudioPlacementBinding } from "../views/settings/pool-studio-placements";
import { desktopChromePlacementBinding } from "../views/shell/overlays/desktop-chrome-placements";
import { projectTasksBoardToolbar } from "../views/tasks/tasks-board-toolbar-placements";
import type { PublicPlacements } from "./ui-placements-client";
import { projectFixedPlacements, type FixedPlacementBinding } from "./ui-placements-fixed";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, type UIPlacementVisibility,
} from "./ui-placements-wire";

type Choice = readonly [region: string, id: string, visibility: UIPlacementVisibility];

/** What a hub answers when only `choices` were made. `resolved`: a hub that also resolves the layout for Web. */
function chosen(choices: readonly Choice[], resolved = false): PublicPlacements {
  const scopes = ["web:regular", "web:compact"] as const;
  const buckets = scopes.flatMap((scope) => choices.map(([region, id, visibility]) => ({
    scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(region),
    entries: [{ id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } }],
  })));
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("one"), baseline: buckets, overrides: [],
    },
    recommendation: { digest: "test", baseline: [] },
    effective: buckets,
    ...(resolved ? {
      resolved: buckets.map((bucket) => ({
        scope: bucket.scope, region_id: bucket.region_id, count_rule: "none" as const,
        entries: bucket.entries.map(({ id, visibility }) => ({ id, visibility, source: "override" as const })),
      })),
    } : {}),
  };
}

const bindings: readonly FixedPlacementBinding[] = [
  attachmentPreviewToolsPlacementBinding, attachmentActionsPlacementBinding, sideChatActionsPlacementBinding,
  pinnedMessagePlacementBinding, publishedPagesPlacementBinding, knowledgeToolbarPlacementBinding,
  poolStudioPlacementBinding, screenSharingPlacementBinding, desktopChromePlacementBinding,
];
const SIZES = ["regular", "compact"] as const;

describe.each(bindings.map((binding) => [binding.region, binding] as const))("%s", (region, binding) => {
  const ids = Object.keys(binding.entries);
  const all = Object.fromEntries(ids.map((id) => [id, true]));

  it.each(SIZES)("draws everything, in the same order, until someone chooses (%s)", (size) => {
    const elsewhere: Choice = ["core/conversation.header", "core/conversation.tasks", "hidden"];
    for (const placements of [undefined, chosen([]), chosen([elsewhere]), chosen([elsewhere], true)]) {
      const shown = projectFixedPlacements(binding, placements, size);
      expect(shown).toEqual(all);
      expect(Object.keys(shown)).toEqual(ids);
    }
  });

  it.each(SIZES)("hides only the chosen control and brings it back (%s)", (size) => {
    for (const id of ids) {
      for (const resolved of [false, true]) {
        expect(projectFixedPlacements(binding, chosen([[region, id, "hidden"]], resolved), size)).toEqual({ ...all, [id]: false });
        expect(projectFixedPlacements(binding, chosen([[region, id, "pinned"]], resolved), size)).toEqual(all);
      }
    }
  });
});

it.each(SIZES)("the live screen reads the same choice from the plain answer (%s)", (size) => {
  const region = screenSharingPlacementBinding.region;
  const id = "core/devices.screen-share-mode";
  expect(screenShareModeShown(undefined, size)).toBe(true);
  expect(screenShareModeShown(chosen([]), size)).toBe(true);
  expect(screenShareModeShown(chosen([[region, id, "hidden"]]), size)).toBe(false);
  expect(screenShareModeShown(chosen([[region, id, "pinned"]]), size)).toBe(true);
});

it.each(SIZES)("shows the workspace panorama only when enabled in this scope (%s)", (size) => {
  const region = "core/tasks.board-toolbar";
  const id = "module/task-workspace/panorama";
  expect(projectTasksBoardToolbar(undefined, size).visible).not.toContain(id);
  for (const resolved of [false, true]) {
    const old = chosen([[region, "module/task-workspace/board-mode", "pinned"]], resolved);
    expect(projectTasksBoardToolbar(old, size).visible).not.toContain(id);
    const enabled = chosen([[region, id, "pinned"]], resolved);
    const selected = `web:${size}`;
    const snapshot = {
      ...enabled,
      effective: enabled.effective?.filter(bucket => bucket.scope === selected),
      resolved: enabled.resolved?.filter(bucket => bucket.scope === selected),
    };
    expect(projectTasksBoardToolbar(snapshot, size).visible).toContain(id);
    expect(projectTasksBoardToolbar(snapshot, size === "regular" ? "compact" : "regular").visible).not.toContain(id);
    expect(projectTasksBoardToolbar(chosen([[region, id, "hidden"]], resolved), size).visible).not.toContain(id);
  }
});

it.each(SIZES)("board mode stays when only its neighbours were chosen (%s)", (size) => {
  const region = "core/tasks.board-toolbar";
  const id = "module/task-workspace/board-mode";
  expect(projectTasksBoardToolbar(undefined, size).showBoardMode).toBe(true);
  expect(projectTasksBoardToolbar(chosen([[region, "core/tasks.board-find", "hidden"]]), size)).toMatchObject({ showBoardFind: false, showOpenDetail: true, showBoardMode: true });
  expect(projectTasksBoardToolbar(chosen([[region, id, "hidden"]]), size)).toMatchObject({ showBoardFind: true, showOpenDetail: true, showBoardMode: false });
  expect(projectTasksBoardToolbar(chosen([[region, id, "pinned"]]), size).showBoardMode).toBe(true);
});
