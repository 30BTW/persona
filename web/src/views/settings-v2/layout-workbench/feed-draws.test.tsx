// @vitest-environment jsdom
// The feed shows some fifty regions. An edit draws again only the ones it changed (#44750), and a region that was not
// drawn again still saves on top of the layout on screen.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";

const drawn = vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  return [] as string[];
});
// RegionEditorBody asks this once for its own region each time it is drawn.
vi.mock("../interface-layout-model", async (original) => {
  const real = await original<typeof import("../interface-layout-model")>();
  return { ...real, supportsWorkbenchReorder: (id: string) => { drawn.push(id); return real.supportsWorkbenchReorder(id); } };
});

import { initI18n } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../../lib/early-contract";
import { loadPages } from "../../../lib/lazy-page";
import { connect, reset as resetStore } from "../../../lib/store";
import { publicPlacementsSnapshot, type PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementEntry, type UIPlacementPatch,
} from "../../../lib/ui-placements-wire";
import { applyOptimisticPlacementEdits } from "../interface-layout-model";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const OWNER = { kind: "hub_public" as const, hub_scope: "hub-test", manager_id: uIPlacementManagerID("m-owner") };
const HEADER = "core/conversation.header", TASKS = "core/conversation.tasks";
const FOOTER = "core/message.footer", COPY = "core/message.copy";

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor() { FakeSocket.last = this; }
  send() {}
  close() { this.readyState = 3; }
}

const flush = async () => { for (let i = 0; i < 14; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); }); };
const click = async (selector: string) => {
  const element = document.querySelector<HTMLElement>(selector);
  expect(element, selector).not.toBeNull();
  await act(async () => element!.click());
  await flush();
};
const visibility = (region: string, id: string, mode: string) =>
  `[data-feed-slot="${region}"] [data-vis-btn="${id}:${mode}"], [data-feed-slot="${region}"] [data-entry-vis-btn="${id}:${mode}"]`;

/** The regions drawn since `drawn` was emptied. The sidebar pages also follow the selected item and every new snapshot. */
const drawnAgain = () => [...new Set(drawn)].filter((id) => id !== "core/navigation.sidebar-pages").sort();

let host: HTMLDivElement;
let root: Root;
let patches: UIPlacementPatch[];

beforeAll(async () => { await loadPages(); }, 60_000);

beforeEach(async () => {
  localStorage.clear();
  resetStore();
  await initI18n("en");
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("IntersectionObserver", class { observe() {} unobserve() {} disconnect() {} });

  // Tasks is adopted, Copy is only recommended: hiding it adopts it on the revision the page holds.
  const bucket = (region: string, id: string) => ({
    region_id: uIPlacementRegionID(region), scope: uIPlacementScope("global"),
    entries: [{ id: uIPlacementID(id), visibility: "pinned", binding: { hosts: ["web"] } } satisfies UIPlacementEntry],
  });
  let state: PublicPlacements = {
    layout: { owner: OWNER, revision: uIPlacementRevision("r1"), baseline: [bucket(HEADER, TASKS)], overrides: [] },
    recommendation: { digest: "d1", baseline: [bucket(HEADER, TASKS), bucket(FOOTER, COPY)] },
  };
  patches = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (new URL(String(input), location.origin).pathname !== "/api/v1/navigation/placements") return Response.json({});
    if (init?.method === "PATCH") {
      const patch = JSON.parse(String(init.body)) as UIPlacementPatch;
      patches.push(patch);
      if (patch.revision !== state.layout.revision) return Response.json({ code: "revision_conflict", reread: true }, { status: 409 });
      const after = applyOptimisticPlacementEdits(state, uIPlacementScope("web:regular"), patch.operations);
      state = { ...after, layout: { ...after.layout, revision: uIPlacementRevision(`r${patches.length + 1}`) } };
      return Response.json({ layout: state.layout });
    }
    return Response.json(state);
  }));

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  setPairedToken("test-token");
  connect();
  FakeSocket.last.onopen!();
  FakeSocket.last.onmessage!({ data: JSON.stringify({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER }) });
  await vi.waitFor(() => expect(publicPlacementsSnapshot()).toBeDefined());
  await act(async () => root.render(<InterfaceLayoutPage />));
  await flush();
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetStore();
  localStorage.clear();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

it("draws only the edited region again, and saves the next edit elsewhere on the newest layout", async () => {
  expect(drawn).toContain(FOOTER);
  drawn.length = 0;
  await click(visibility(HEADER, TASKS, "hidden"));
  expect(patches).toHaveLength(1);
  expect(publicPlacementsSnapshot()?.layout.revision).toBe("r2");
  expect(document.querySelector(visibility(HEADER, TASKS, "hidden"))?.getAttribute("aria-pressed")).toBe("true");
  expect(drawnAgain()).toEqual([HEADER]);

  // The footer was last drawn with r1. Its button still builds and sends the edit on r2.
  await click(visibility(FOOTER, COPY, "hidden"));
  expect(patches).toHaveLength(2);
  expect(patches[1].revision).toBe("r2");
  expect(patches[1].operations[0]).toMatchObject({ op: "adopt_recommendation", revision: "r2" });
  expect(document.querySelector(visibility(FOOTER, COPY, "hidden"))?.getAttribute("aria-pressed")).toBe("true");
});

it("draws only the regions a selection leaves and enters again", async () => {
  await click(`[data-feed-slot="${HEADER}"] [data-deck-row="${TASKS}"]`);
  drawn.length = 0;
  await click(`[data-feed-slot="${FOOTER}"] [data-deck-row="${COPY}"]`);
  expect(document.querySelector(`[data-feed-slot="${FOOTER}"]`)?.getAttribute("data-selected-item")).toBe(COPY);
  expect(drawnAgain()).toEqual([HEADER, FOOTER].sort());
});
