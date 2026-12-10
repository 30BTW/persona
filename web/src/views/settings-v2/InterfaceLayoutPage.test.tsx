// @vitest-environment jsdom
// Official Settings v2 › Interface Layout Workbench tests (#28869 Phase 2-a2):
// - Composition-root reconciliation against WEB_UI_PLACEMENT_REGISTRY and canonical Settings v2 categories
// - Pure model helpers (Option A scopes, anchored reorder ops, reset ops, adopt ops, copy-to-scope batch)
// - Zero side effects on preview mount across Chat / Files / Inbox and Desktop / Phone
// - Pre-scale logical width folding parity (54% zoom vs 100% zoom) using real ChatHeaderActions
// - Option A per-client default scopes (web:regular / web:compact), explicit scope switching, and Copy to scope
// - Legacy Hub (!ui_placements_v1), offline carrier (503), and 409 Conflict handling
// - Adoptable recommendation ("New" badge), keyboard ArrowUp/ArrowDown reorder, and real sidebar-pages.ts grouped nav (zero double write)
// - Non-fullscreen Feed, fullscreen Figma portal + 340px inspector toggle + Escape exit, Notion 36px FloatBar + named management return banner
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../lib/early-contract";
import { loadPages } from "../../lib/lazy-page";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetRoster, setRoster, type Manager } from "../../lib/managers";
import { resetSavedPrompts } from "../../lib/saved-prompts";
import { SETTINGS_CATEGORY_GROUPS } from "../../lib/settings/compat-routes";
import { getSidebarPrefs, resetSidebarPrefs } from "../../lib/sidebar-pages";
import { connect, reset as resetStore } from "../../lib/store";
import {
  publicPlacementsSnapshot,
  type PublicPlacements,
} from "../../lib/ui-placements-client";
import { scopePlacementEdit } from "../../lib/ui-placements-edits";
import {
  WEB_UI_PLACEMENT_REGISTRY,
  type WebUIPlacementRegion,
} from "../../lib/ui-placements-registry";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementVariantID,
  type UIPlacementOp,
  type UIPlacementOwnerRef,
  type UIPlacementPatch,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptPlacementID,
} from "../chat/composer-saved-prompt-placements";
import { CONVERSATION_TASKS } from "../chat/conversation-header-placements";
import {
  SIDEBAR_PAGE_MANAGEMENT,
  WORKBENCH_REGIONS,
} from "./interface-layout-catalog";
import {
  buildAdoptEntryOps,
  buildCopyScopeBatch,
  buildReorderOps,
  buildResetRegionOps,
  buildSetVariantOp,
  resolveEffectiveScope,
  resolveWorkbenchRegion,
} from "./interface-layout-model";
import { InterfaceLayoutPage } from "./InterfaceLayoutPage";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = FakeSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() {
    FakeSocket.last = this;
  }
  send(message: string) {
    this.sent.push(message);
  }
  close() {
    this.readyState = 3;
  }
  push(message: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(message) });
  }
}

const OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

const PLACEMENTS_PATH = "/api/v1/navigation/placements";

const TASKS_ID = uIPlacementID(CONVERSATION_TASKS);

function makeSnapshot(opts?: {
  revision?: string;
  headerRegularOverrides?: PublicPlacements["layout"]["overrides"];
  withSecondEntry?: boolean;
  withAdoptableShare?: boolean;
  withVariants?: boolean;
}): PublicPlacements {
  const rev = opts?.revision ?? "rev-1";
  const headerRegularEntries = [
    { id: TASKS_ID, visibility: "pinned" as const, binding: { hosts: ["web"] as ("web")[] } },
    ...(opts?.withSecondEntry
      ? [{ id: uIPlacementID("core/conversation.files"), visibility: "pinned" as const, binding: { hosts: ["web"] as ("web")[] } }]
      : []),
  ];
  const headerCompactEntries = [
    { id: TASKS_ID, visibility: "more" as const, binding: { hosts: ["web"] as ("web")[] } },
    ...(opts?.withSecondEntry
      ? [{ id: uIPlacementID("core/conversation.files"), visibility: "more" as const, binding: { hosts: ["web"] as ("web")[] } }]
      : []),
  ];
  const recRegularEntries = [
    ...headerRegularEntries,
    ...(opts?.withAdoptableShare
      ? [{ id: uIPlacementID("core/conversation.share"), visibility: "more" as const, binding: { hosts: ["web"] as ("web")[] } }]
      : []),
  ];

  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision(rev),
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          entries: headerRegularEntries,
          limit: 4,
          ...(opts?.withVariants ? { variant: uIPlacementVariantID("default") } : {}),
        },
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("compact"),
          entries: headerCompactEntries,
          limit: 4,
        },
      ],
      overrides: opts?.headerRegularOverrides ?? [],
    },
    recommendation: {
      digest: "digest-1",
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          entries: recRegularEntries,
          limit: 4,
          ...(opts?.withVariants ? { variant: uIPlacementVariantID("default") } : {}),
        },
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("compact"),
          entries: headerCompactEntries,
          limit: 4,
        },
      ],
      ...(opts?.withVariants
        ? {
            variant_choices: [
              {
                region_id: uIPlacementRegionID("core/conversation.header"),
                scope: uIPlacementScope("global"),
                variants: [
                  uIPlacementVariantID("default"),
                  uIPlacementVariantID("compact"),
                  uIPlacementVariantID("status"),
                ],
              },
            ],
          }
        : {}),
    },
  };
}

function installObservers(width = 1080, height = 760) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: width });
      Object.defineProperty(target, "clientHeight", { configurable: true, value: height });
      this.cb(
        [{ contentRect: { width, height } } as ResizeObserverEntry],
        {} as ResizeObserver,
      );
    }
    unobserve() {}
    disconnect() {}
  }
  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;

beforeAll(async () => {
  await loadPages();
}, 60_000);

beforeEach(async () => {
  localStorage.clear();
  resetSidebarPrefs();
  resetRoster();
  resetManagerChoice();
  resetSavedPrompts();
  resetStore();
  await initI18n("en");
  installObservers(1080, 760);
  vi.stubGlobal("WebSocket", FakeSocket);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetSidebarPrefs();
  resetRoster();
  resetManagerChoice();
  resetSavedPrompts();
  resetStore();
  localStorage.clear();
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function seedLivePlacements(
  initial: PublicPlacements,
  onPatch?: (patch: UIPlacementPatch) => Response | Promise<Response>,
) {
  const patches: UIPlacementPatch[] = [];
  let current = initial;
  setPairedToken("test-token");
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const pathname = new URL(String(input), window.location.origin).pathname;
    if (pathname !== PLACEMENTS_PATH) return Response.json({});
    if (init?.method === "PATCH") {
      const body = JSON.parse(String(init.body)) as UIPlacementPatch;
      patches.push(body);
      if (onPatch) {
        const res = await onPatch(body);
        return res;
      }
      current = {
        ...current,
        layout: {
          ...current.layout,
          revision: uIPlacementRevision(`rev-${patches.length + 1}`),
        },
      };
      return Response.json(current);
    }
    return Response.json(current);
  });
  vi.stubGlobal("fetch", fetcher);
  connect();
  const socket = FakeSocket.last;
  socket.onopen!();
  socket.push({
    type: "hello",
    features: [UI_PLACEMENTS_FEATURE],
    ui_placements_owner: OWNER,
  });
  await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.revision).toBe(initial.layout.revision));
  return { fetcher, patches, socket, setCurrent: (next: PublicPlacements) => { current = next; } };
}

/** Validate a wire op against schema/wire/ui-placements.schema.json and server/internal/assistant/uiplacements/edit.go. */
function assertValidWireOp(op: UIPlacementOp) {
  if (op.op === "adopt_recommendation") {
    expect(op.confirmed.length).toBeGreaterThan(0);
    for (const c of op.confirmed) {
      expect(c.target.scope.length).toBeGreaterThan(0);
      expect(c.target.region_id.length).toBeGreaterThan(0);
      if (c.leaf === "binding" || c.leaf === "visibility" || c.leaf === "order") {
        expect(c.target.id).toBeTruthy();
      } else {
        expect(c.target.id).toBeUndefined();
      }
    }
    return;
  }
  expect(op.target.scope.length).toBeGreaterThan(0);
  expect(op.target.region_id.length).toBeGreaterThan(0);
  switch (op.op) {
    case "set_visibility":
      expect(op.target.id).toBeTruthy();
      break;
    case "move_before":
      expect(op.target.id).toBeTruthy();
      expect(op.before_id).toBeTruthy();
      expect(op.before_id).not.toBe(op.target.id);
      break;
    case "set_limit":
    case "set_variant":
      expect(op.target.id).toBeUndefined();
      break;
    case "clear_override":
      expect(op.leaf).not.toBe("binding");
      if (op.leaf === "visibility" || op.leaf === "order") {
        expect(op.target.id).toBeTruthy();
      } else {
        expect(op.target.id).toBeUndefined();
      }
      break;
  }
}

describe("InterfaceLayout composition-root reconciliation & pure model", () => {
  it("keeps every workbench region, editable entry ID, and named management route reconciled with WEB_UI_PLACEMENT_REGISTRY", () => {
    const allRegistryRegions = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
    const registryRegions = new Map<string, WebUIPlacementRegion>(
      allRegistryRegions.map((r) => [r.id, r]),
    );
    const allRegistryEntryIds = new Set<string>(
      allRegistryRegions.flatMap((reg) =>
        "entries" in reg
          ? reg.entries.map((entry) => (typeof entry === "string" ? entry : entry.id))
          : [],
      ),
    );
    const validCategories = new Set(Object.values(SETTINGS_CATEGORY_GROUPS).flat());

    expect(WORKBENCH_REGIONS.length).toBe(13);
    for (const region of WORKBENCH_REGIONS) {
      const reg = registryRegions.get(region.id);
      expect(reg, `region ${region.id} must exist in WEB_UI_PLACEMENT_REGISTRY`).toBeDefined();

      for (const item of region.items) {
        if (!item.hostProtected) {
          expect(
            allRegistryEntryIds.has(item.id),
            `editable item ${item.id} must be registered in WEB_UI_PLACEMENT_REGISTRY`,
          ).toBe(true);
        }
        if (item.management) {
          expect(validCategories.has(item.management.route.category)).toBe(true);
        }
      }
    }

    for (const link of Object.values(SIDEBAR_PAGE_MANAGEMENT)) {
      expect(validCategories.has(link.route.category)).toBe(true);
    }
  });

  it("resolves Option A scopes, anchored reorder ops, recognized reset ops, adoption ops, and copy batches", () => {
    expect(resolveEffectiveScope("regular", "client")).toBe("web:regular");
    expect(resolveEffectiveScope("compact", "client")).toBe("web:compact");
    expect(resolveEffectiveScope("regular", "regular")).toBe("regular");
    expect(resolveEffectiveScope("regular", "compact")).toBe("compact");
    expect(resolveEffectiveScope("compact", "global")).toBe("global");

    const regionId = uIPlacementRegionID("core/conversation.header");
    const a = uIPlacementID("core/conversation.tasks");
    const b = uIPlacementID("core/conversation.files");
    const c = uIPlacementID("core/conversation.share");
    const ops = buildReorderOps(regionId, [a, b, c], c, a, "before");
    expect(ops).toEqual([
      { op: "move_before", target: { region_id: regionId, id: c }, before_id: a },
    ]);

    const snapshot = makeSnapshot({
      withSecondEntry: true,
      withAdoptableShare: true,
      withVariants: true,
      headerRegularOverrides: [
        {
          region_id: regionId,
          scope: uIPlacementScope("web:regular"),
          entries: [
            { id: TASKS_ID, visibility: "hidden" },
            { id: b, visibility: "glance" as UIPlacementVisibility },
            { id: uIPlacementID("module/unknown/extra"), visibility: "pinned" },
          ],
          order: [
            b,
            TASKS_ID,
            b,
            uIPlacementID("module/unknown/extra"),
            uIPlacementID("core/conversation.retired"),
          ],
          limit: 3,
          variant: uIPlacementVariantID("compact"),
        },
      ],
    });
    const resetOps = buildResetRegionOps(
      regionId,
      snapshot,
      uIPlacementScope("web:regular"),
      new Set([CONVERSATION_TASKS, "core/conversation.files", "core/conversation.retired"]),
    );
    expect(resetOps).toEqual([
      { op: "clear_override", target: { region_id: regionId, id: CONVERSATION_TASKS }, leaf: "visibility" },
      { op: "clear_override", target: { region_id: regionId, id: b }, leaf: "order" },
      { op: "clear_override", target: { region_id: regionId, id: TASKS_ID }, leaf: "order" },
      { op: "clear_override", target: { region_id: regionId }, leaf: "limit" },
      { op: "clear_override", target: { region_id: regionId }, leaf: "variant" },
    ]);
    for (const op of resetOps) {
      assertValidWireOp(scopePlacementEdit(op, uIPlacementScope("web:regular")));
    }

    // An unknown/unregistered variant override is skipped rather than failing clearLeaf on the server.
    const unknownVariantSnap = makeSnapshot({
      withSecondEntry: true,
      withVariants: true,
      headerRegularOverrides: [
        {
          region_id: regionId,
          scope: uIPlacementScope("web:regular"),
          order: [b, TASKS_ID],
          variant: uIPlacementVariantID("future-variant"),
        },
      ],
    });
    expect(
      buildResetRegionOps(
        regionId,
        unknownVariantSnap,
        uIPlacementScope("web:regular"),
        new Set([CONVERSATION_TASKS, "core/conversation.files"]),
      ),
    ).toEqual([
      { op: "clear_override", target: { region_id: regionId, id: b }, leaf: "order" },
      { op: "clear_override", target: { region_id: regionId, id: TASKS_ID }, leaf: "order" },
    ]);

    const adoptOps = buildAdoptEntryOps(snapshot, regionId, c, "pinned");
    expect(adoptOps).toEqual([
      {
        op: "adopt_recommendation",
        revision: snapshot.layout.revision,
        recommendation_digest: "digest-1",
        confirmed: [{ target: { region_id: regionId, id: c }, leaf: "binding" }],
      },
      { op: "set_visibility", target: { region_id: regionId, id: c }, visibility: "pinned" },
    ]);
    for (const op of [...ops, ...adoptOps, buildSetVariantOp(regionId, "compact")]) {
      assertValidWireOp(scopePlacementEdit(op, uIPlacementScope("web:regular")));
    }

    const headerDef = WORKBENCH_REGIONS.find((r) => r.id === "core/conversation.header")!;
    const resolved = resolveWorkbenchRegion(headerDef, snapshot, uIPlacementScope("web:regular"), "regular");
    const copyBatch = buildCopyScopeBatch(
      snapshot,
      [resolved],
      uIPlacementScope("web:regular"),
      uIPlacementScope("web:compact"),
    );
    expect(copyBatch.scope).toBe("web:compact");
    expect(copyBatch.operations.length).toBeGreaterThan(0);
    for (const op of copyBatch.operations) {
      assertValidWireOp(scopePlacementEdit(op, copyBatch.scope));
    }
  });
});

describe("InterfaceLayoutPage runtime behavior", () => {
  it("mounts the 1:1 preview across all scenes & form factors with zero network, storage, or pseudo-switch side effects", async () => {
    const fetchSpy = vi.fn(() => Promise.resolve(Response.json({})));
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");
    vi.stubGlobal("fetch", fetchSpy);

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    // Switch through every scene and form factor + Ghost X-Ray + in-canvas menus
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scene-btn="files"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="uil-real-file-sidepanel"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-sidebar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-chat-header"]')).not.toBeNull();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scene-btn="inbox"]')!.click();
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-form-btn="compact"]')!.click();
      host.querySelector<HTMLButtonElement>('[data-scene-btn="chat"]')!.click();
      host.querySelector<HTMLButtonElement>('[data-testid="uil-show-hidden-toggle"]')!.click();
    });
    await flush();

    // Zero network requests, zero localStorage writes, zero pseudo module power switches!
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(setItemSpy).not.toHaveBeenCalled();
    expect(host.querySelectorAll('[role="switch"]')).toHaveLength(0);
  });

  it("keeps identical header folding (ChatHeaderActions + overflow) at 54% zoom and 100% zoom via pre-scale logical width", async () => {
    await seedLivePlacements(makeSnapshot({ withSecondEntry: true }));
    installObservers(730, 760);

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const headerBefore = host.querySelector<HTMLElement>('[data-testid="uil-preview-chat-header"]')!;
    const canvas = host.querySelector<HTMLElement>('[data-testid="uil-canvas"]')!;
    expect(Number(canvas.dataset.zoom)).toBeLessThanOrEqual(64);
    const logicalBefore = headerBefore.dataset.logicalWidth;
    const exposedBefore = headerBefore.dataset.headerExposedIds;
    const overflowBefore = headerBefore.dataset.headerOverflowIds;
    expect(exposedBefore).toContain(CONVERSATION_TASKS);
    expect(host.querySelector(`[data-ui-placement="${CONVERSATION_TASKS}"]`)).not.toBeNull();

    // Zoom all the way up to 100%
    const zoomIn = host.querySelector<HTMLButtonElement>('[data-testid="uil-zoom-in"]')!;
    for (let i = 0; i < 12 && !zoomIn.disabled; i++) {
      await act(async () => zoomIn.click());
    }
    await flush();
    expect(canvas.dataset.zoom).toBe("100");

    const headerAfter = host.querySelector<HTMLElement>('[data-testid="uil-preview-chat-header"]')!;
    expect(headerAfter.dataset.logicalWidth).toBe(logicalBefore);
    expect(headerAfter.dataset.headerExposedIds).toBe(exposedBefore);
    expect(headerAfter.dataset.headerOverflowIds).toBe(overflowBefore);
  });

  it("writes Option A per-client default scopes (web:regular / web:compact), supports explicit scope switch and Copy to scope", async () => {
    const { patches } = await seedLivePlacements(makeSnapshot({ withSecondEntry: true, withVariants: true }));

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const scopeBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!;
    expect(scopeBtn.dataset.activeScope).toBe("web:regular");

    // 1. Default edit on Desktop writes to web:regular
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:more"]`)!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "set_visibility",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
        visibility: "more",
      },
    ]);

    // 2. Switch perspective to Phone -> default writes to web:compact
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-form-btn="compact"]')!.click();
    });
    await flush();
    expect(scopeBtn.dataset.activeScope).toBe("web:compact");

    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:hidden"]`)!.click();
    });
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations[0]).toMatchObject({
      op: "set_visibility",
      target: { region_id: "core/conversation.header", scope: "web:compact", id: CONVERSATION_TASKS },
      visibility: "hidden",
    });

    // 3. Explicit scope switch to "global" writes scope: "global"
    await act(async () => scopeBtn.click());
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scope-option="global"]')!.click();
    });
    await flush();
    expect(scopeBtn.dataset.activeScope).toBe("global");

    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:pinned"]`)!.click();
    });
    await flush();
    expect(patches).toHaveLength(3);
    expect(patches[2].operations[0]).toMatchObject({
      op: "set_visibility",
      target: { region_id: "core/conversation.header", scope: "global", id: CONVERSATION_TASKS },
      visibility: "pinned",
    });

    // 4. One-click Copy to another scope ("web:compact", which differs from "global")
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-copy-scope-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-copy-target="web:compact"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(4);
    expect(patches[3].operations.length).toBeGreaterThan(0);
    for (const op of patches[3].operations) {
      if ("target" in op) expect(op.target.scope).toBe("web:compact");
    }
  });

  it("handles legacy Hub (!ui_placements_v1), offline carrier (503), and 409 conflict without fake writes", async () => {
    // Legacy Hub without ui_placements_v1
    const legacyFetch = vi.fn((_input: RequestInfo | URL, _init?: RequestInit) => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", legacyFetch);
    setPairedToken("legacy-token");
    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [] });
    await flush();

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const unsupportedBanner = host.querySelector<HTMLElement>('[data-testid="uil-readonly-banner"]');
    expect(unsupportedBanner?.dataset.reason).toBe("unsupported");
    expect(host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:more"]`)?.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('[data-testid="uil-copy-scope-trigger"]')?.disabled).toBe(true);
    expect(
      legacyFetch.mock.calls.filter(([u, init]) => String(u).includes(PLACEMENTS_PATH) || (init?.method && init.method !== "GET")),
    ).toHaveLength(0);

    // Carrier offline (503)
    act(() => root.unmount());
    root = createRoot(host);
    resetStore();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        if (String(input).includes(PLACEMENTS_PATH)) {
          return Response.json({ code: "assistant_offline" }, { status: 503 });
        }
        return Response.json({});
      }),
    );
    setPairedToken("offline-token");
    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await flush();

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();
    expect(host.querySelector<HTMLElement>('[data-testid="uil-readonly-banner"]')?.dataset.reason).toBe("owner_unavailable");

    // 409 Conflict refreshes latest state and displays conflict notice
    act(() => root.unmount());
    root = createRoot(host);
    resetStore();
    const initial = makeSnapshot({ revision: "rev-1" });
    const latest = makeSnapshot({
      revision: "rev-9",
      headerRegularOverrides: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("web:regular"),
          entries: [{ id: TASKS_ID, visibility: "hidden" }],
        },
      ],
    });
    const seeded = await seedLivePlacements(initial, () => {
      seeded.setCurrent(latest);
      return Response.json({ code: "revision_conflict" }, { status: 409 });
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:more"]`)!.click();
    });
    await flush();

    expect(host.querySelector('[data-testid="uil-conflict-banner"]')).not.toBeNull();
    expect(publicPlacementsSnapshot()?.layout.revision).toBe("rev-9");
  });

  it("supports adoptable recommendations, keyboard ArrowDown reorder, and real sidebar-pages.ts grouped nav with zero double write", async () => {
    const { patches } = await seedLivePlacements(makeSnapshot({ withSecondEntry: true, withAdoptableShare: true }));

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    // Adoptable entry shows New badge and emits adopt_recommendation + set_visibility
    expect(host.querySelector('[data-default-hidden-badge="core/conversation.share"]')).not.toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-vis-btn="core/conversation.share:pinned"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations[0]).toMatchObject({
      op: "adopt_recommendation",
      recommendation_digest: "digest-1",
    });
    expect(patches[0].operations[1]).toEqual({
      op: "set_visibility",
      target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.share" },
      visibility: "pinned",
    });

    // Keyboard ArrowDown on drag handle emits anchored move_before
    const tasksRow = host.querySelector<HTMLElement>(`[data-deck-row="${CONVERSATION_TASKS}"]`)!;
    const dragHandle = tasksRow.querySelector<HTMLButtonElement>(".uil-drag-handle")!;
    expect(dragHandle.disabled).toBe(false);
    await act(async () => {
      dragHandle.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations).toEqual([
      {
        op: "move_before",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.files" },
        before_id: CONVERSATION_TASKS,
      },
    ]);

    // Real sidebar-pages.ts grouped navigation: create group, move page, delete group -> zero PATCHes to /navigation/placements
    const patchCountBeforeNav = patches.length;
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-new-group-btn"]')!.click();
    });
    await flush();
    const input = host.querySelector<HTMLInputElement>('[data-testid="uil-new-group-input"]')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(input, "Reading");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      host.querySelector<HTMLFormElement>('[data-testid="uil-new-group-form"]')!.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
    });
    await flush();

    const createdGroups = getSidebarPrefs().groups ?? [];
    expect(createdGroups.some((g) => g.title === "Reading")).toBe(true);
    const createdId = createdGroups.find((g) => g.title === "Reading")!.id;

    // Move "kb" page into newly created group via dropdown
    const kbSelect = host.querySelector<HTMLSelectElement>('[data-group-select="kb"]')!;
    await act(async () => {
      kbSelect.value = createdId;
      kbSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(getSidebarPrefs().assign?.kb).toBe(createdId);

    // Delete custom group -> returns "kb" to default
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-delete-group="${createdId}"]`)!.click();
    });
    await flush();
    expect(getSidebarPrefs().groups?.some((g) => g.id === createdId)).toBeFalsy();
    expect(getSidebarPrefs().assign?.kb).toBeUndefined();
    expect(patches).toHaveLength(patchCountBeforeNav);
  });

  it("supports non-fullscreen Feed filters, fullscreen Figma portal + 340px inspector + Escape, FloatBar portal, and SettingsV2Shell return banner", async () => {
    setRoster({
      default: "m-owner",
      managers: [{ id: "m-owner", name: "Nova", online: true, builtin: true } as Manager],
    });
    setRosterDefault("m-owner");
    chooseManager(null);

    await seedLivePlacements(makeSnapshot({ withSecondEntry: true }));
    const navigated: Array<{ category: string; sourceLabel?: string }> = [];

    await act(async () => {
      root.render(
        <InterfaceLayoutPage
          onNavigate={(route, opts) => {
            navigated.push({ category: route.category, sourceLabel: opts?.returnToLayout?.sourceLabel });
          }}
        />,
      );
    });
    await flush();

    // Non-fullscreen Feed shows all 13 public regions + 1 assistant-private Saved Prompts region;
    // filter to "workspace" narrows to 3 regions
    expect(host.querySelectorAll("[data-feed-slot]")).toHaveLength(14);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-feed-filter="workspace"]')!.click();
    });
    await flush();
    expect(host.querySelectorAll("[data-feed-slot]")).toHaveLength(3);

    // Click an item in preview -> opens Notion 36px FloatBar portaled to document.body
    const kbNavBtn = host.querySelector<HTMLButtonElement>('[data-ui-placement="nav:kb"]')!;
    await act(async () => kbNavBtn.click());
    await flush();
    const floatBar = document.body.querySelector<HTMLElement>('[data-uil-float-bar="true"]');
    expect(floatBar).not.toBeNull();
    const jumpBtn = floatBar!.querySelector<HTMLButtonElement>('[data-testid="uil-popover-jump"]')!;
    expect(jumpBtn.textContent).toContain("Nova");
    await act(async () => jumpBtn.click());
    await flush();
    expect(navigated).toEqual([
      expect.objectContaining({ category: "knowledge" }),
    ]);

    // Enter Fullscreen Figma workbench -> portaled to document.body with 340px inspector, toggle inspector, Escape exits
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-fullscreen-toggle"]')!.click();
    });
    await flush();
    expect(document.body.querySelector('[data-uil-fullscreen="true"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="uil-control-deck"]')).not.toBeNull();

    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="uil-inspector-toggle"]')!.click();
    });
    await flush();
    expect(document.body.querySelector('[data-testid="uil-control-deck"]')).toBeNull();

    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(document.body.querySelector('[data-uil-fullscreen="true"]')).toBeNull();

    // Verify SettingsV2Shell renders return-to-layout banner when jumping to a named management setting
    act(() => root.unmount());
    root = createRoot(host);
    history.replaceState(null, "", "/settings?tab=interface-layout");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    const knowledgeJump = host.querySelector<HTMLButtonElement>('[data-jump-setting="knowledge"]')!;
    await act(async () => knowledgeJump.click());
    await flush();
    const returnBanner = host.querySelector<HTMLElement>("[data-layout-return-banner]");
    expect(returnBanner).not.toBeNull();
    await act(async () => {
      returnBanner!.querySelector("button")!.click();
    });
    await flush();
    expect(location.search).toBe("?tab=interface-layout");
  });

  it("emits valid per-entry order clear_override ops when resetting a reordered region from the UI", async () => {
    const regionId = uIPlacementRegionID("core/conversation.header");
    const filesId = uIPlacementID("core/conversation.files");
    const { patches } = await seedLivePlacements(
      makeSnapshot({
        withSecondEntry: true,
        withVariants: true,
        headerRegularOverrides: [
          {
            region_id: regionId,
            scope: uIPlacementScope("web:regular"),
            entries: [{ id: TASKS_ID, visibility: "more" }],
            order: [filesId, TASKS_ID],
            limit: 2,
            variant: uIPlacementVariantID("compact"),
          },
        ],
      }),
    );

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const resetBtn = host.querySelector<HTMLButtonElement>('[data-feed-reset="core/conversation.header"]')!;
    expect(resetBtn.disabled).toBe(false);
    await act(async () => resetBtn.click());
    await flush();

    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
        leaf: "visibility",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.files" },
        leaf: "order",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
        leaf: "order",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular" },
        leaf: "limit",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular" },
        leaf: "variant",
      },
    ]);
    for (const op of patches[0].operations) {
      assertValidWireOp(op);
    }
  });

  it("manages assistant-private Saved Prompt placements with clear private ownership, same-transaction adoption, per-entry order reset, assistant isolation, and named Saved Prompts jump", async () => {
    setRosterDefault("m-alpha");
    setRoster({
      default: "m-alpha",
      managers: [
        { id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true } as Manager,
        { id: "m-beta", name: "Atlas", online: true, ui_placements_v1: true } as Manager,
      ],
    });
    setPairedToken("private-workbench-token");

    const sp1 = savedPromptPlacementID("sp1");
    const sp2 = savedPromptPlacementID("sp2");
    const spB = savedPromptPlacementID("spb");

    let alphaState: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-alpha") },
        revision: uIPlacementRevision("priv-rev-1"),
        baseline: [],
        overrides: [],
      },
      recommendation: {
        digest: "priv-digest-alpha",
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [
              { id: sp1, binding: { hosts: ["web"] }, visibility: "more" },
              { id: sp2, binding: { hosts: ["web"] }, visibility: "more" },
            ],
          },
        ],
      },
    };
    const betaState: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-beta") },
        revision: uIPlacementRevision("priv-beta-1"),
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [{ id: spB, binding: { hosts: ["web"] }, visibility: "more" }],
          },
        ],
        overrides: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("web:regular"),
            entries: [{ id: spB, visibility: "pinned" }],
          },
        ],
      },
      recommendation: {
        digest: "priv-digest-beta",
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [{ id: spB, binding: { hosts: ["web"] }, visibility: "more" }],
          },
        ],
      },
    };

    const publicPatches: UIPlacementPatch[] = [];
    const privatePatches: { path: string; body: UIPlacementPatch }[] = [];
    const publicSnap = makeSnapshot();

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const pathname = new URL(String(input), window.location.origin).pathname;
        if (pathname === "/api/v1/managers") {
          return Response.json({
            default: "m-alpha",
            managers: [
              { id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true },
              { id: "m-beta", name: "Atlas", online: true, ui_placements_v1: true },
            ],
          });
        }
        if (pathname === PLACEMENTS_PATH) {
          if (init?.method === "PATCH") {
            publicPatches.push(JSON.parse(String(init.body)) as UIPlacementPatch);
          }
          return Response.json(publicSnap);
        }
        if (pathname === "/api/v1/managers/m-alpha/navigation/placements") {
          if (init?.method === "PATCH") {
            const body = JSON.parse(String(init.body)) as UIPlacementPatch;
            privatePatches.push({ path: pathname, body });
            alphaState = {
              ...alphaState,
              layout: {
                ...alphaState.layout,
                revision: uIPlacementRevision(`priv-rev-${privatePatches.length + 1}`),
                baseline: alphaState.recommendation.baseline,
                overrides: body.operations.some((o) => o.op === "clear_override")
                  ? []
                  : [
                      {
                        region_id: COMPOSER_SAVED_PROMPTS_REGION,
                        scope: uIPlacementScope("web:regular"),
                        entries: [{ id: sp1, visibility: "pinned" }],
                        order: [sp2, sp1],
                      },
                    ],
              },
            };
            return Response.json({ layout: alphaState.layout });
          }
          return Response.json(alphaState);
        }
        if (pathname === "/api/v1/managers/m-beta/navigation/placements") {
          return Response.json(betaState);
        }
        if (pathname === "/api/v1/assistant/saved-prompts") {
          const mgr = new Headers(init?.headers).get("X-Persona-Manager") || "m-alpha";
          return Response.json({
            prompts:
              mgr === "m-beta"
                ? [{ id: "spb", name: "atlas-notes", text: "Summarize Atlas notes." }]
                : [
                    { id: "sp1", name: "review", text: "Review diff carefully." },
                    { id: "sp2", name: "standup", text: "Draft daily standup." },
                  ],
          });
        }
        return Response.json({});
      }),
    );

    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await flush(10);

    const navigated: { category: string; anchor?: string; sourceLabel?: string }[] = [];
    await act(async () => {
      root.render(
        <InterfaceLayoutPage
          onNavigate={(route, opts) => {
            navigated.push({ category: route.category, anchor: route.anchor, sourceLabel: opts?.returnToLayout?.sourceLabel });
          }}
        />,
      );
    });
    await flush(14);

    // Clearly labeled as Nova's private layout with zero pseudo switches
    const section = host.querySelector<HTMLElement>('[data-testid="uil-private-saved-prompts-section"]');
    expect(section).not.toBeNull();
    expect(section!.querySelector('[data-owner-kind="assistant_private"]')).not.toBeNull();
    expect(section!.querySelector('[data-testid="uil-private-owner-badge"]')?.textContent).toContain("Nova");
    expect(section!.querySelectorAll('[role="switch"]')).toHaveLength(0);
    expect(section!.textContent).toContain("/review");
    expect(section!.textContent).toContain("/standup");

    // Named management link navigates to Skills -> saved-prompts
    const manageBtn = section!.querySelector<HTMLButtonElement>('[data-testid="uil-manage-saved-prompts"]')!;
    expect(manageBtn.textContent).toContain("Nova");
    await act(async () => manageBtn.click());
    await flush();
    expect(navigated).toEqual([
      expect.objectContaining({ category: "skills", anchor: "saved-prompts" }),
    ]);

    // First edit on unadopted prompt sends adopt_recommendation + set_visibility in ONE private PATCH (Option A web:regular)
    const pinBtn = section!.querySelector<HTMLButtonElement>(`[data-vis-btn="${sp1}:pinned"]`)!;
    await act(async () => pinBtn.click());
    await flush(10);
    expect(publicPatches).toHaveLength(0);
    expect(privatePatches).toHaveLength(1);
    expect(privatePatches[0].path).toBe("/api/v1/managers/m-alpha/navigation/placements");
    expect(privatePatches[0].body.owner.kind).toBe("assistant_private");
    expect(privatePatches[0].body.operations).toEqual([
      {
        op: "adopt_recommendation",
        revision: "priv-rev-1",
        recommendation_digest: "priv-digest-alpha",
        confirmed: [{ target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, leaf: "binding" }],
      },
      { op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, visibility: "pinned" },
    ]);
    for (const op of privatePatches[0].body.operations) assertValidWireOp(op);

    // Preview reflects pinned Saved Prompt chip
    expect(host.querySelector('[data-testid="uil-preview-saved-prompts"]')?.textContent).toContain("review");

    // Reset clears both visibility and per-entry order overrides
    const resetPrivateBtn = section!.querySelector<HTMLButtonElement>('[data-testid="uil-private-reset"]')!;
    expect(resetPrivateBtn.disabled).toBe(false);
    await act(async () => resetPrivateBtn.click());
    await flush(10);
    expect(privatePatches).toHaveLength(2);
    expect(privatePatches[1].body.operations).toEqual([
      { op: "clear_override", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, leaf: "visibility" },
      { op: "clear_override", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp2 }, leaf: "order" },
      { op: "clear_override", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, leaf: "order" },
    ]);
    for (const op of privatePatches[1].body.operations) assertValidWireOp(op);

    // Switching active assistant to Atlas updates the private section cleanly with zero Nova bleed
    await act(async () => { chooseManager("m-beta"); });
    await flush(14);
    expect(section!.querySelector('[data-testid="uil-private-owner-badge"]')?.textContent).toContain("Atlas");
    expect(section!.textContent).toContain("/atlas-notes");
    expect(section!.textContent).not.toContain("/review");
  });

  it("handles private 503 offline, 409 conflict banner, and skips lazy saved-prompts fetch when assistant has zero prompts", async () => {
    setRosterDefault("m-alpha");
    setPairedToken("private-degrade-token");
    const requested: string[] = [];
    const sp1 = savedPromptPlacementID("sp1");
    const emptyPrivate: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-alpha") },
        revision: uIPlacementRevision("priv-empty-1"),
        baseline: [],
        overrides: [],
      },
      recommendation: {
        digest: "priv-empty-digest",
        baseline: [{ region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: uIPlacementScope("global"), entries: [] }],
      },
    };
    let mode: "empty" | "offline" | "conflict" = "empty";
    const populatedPrivate: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-alpha") },
        revision: uIPlacementRevision("priv-pop-1"),
        baseline: [{
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [{ id: sp1, binding: { hosts: ["web"] }, visibility: "more" }],
        }],
        overrides: [],
      },
      recommendation: {
        digest: "priv-pop-digest",
        baseline: [{
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [{ id: sp1, binding: { hosts: ["web"] }, visibility: "more" }],
        }],
      },
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const pathname = new URL(String(input), window.location.origin).pathname;
      requested.push(`${init?.method ?? "GET"} ${pathname}`);
      if (pathname === "/api/v1/managers") {
        return Response.json({ default: "m-alpha", managers: [{ id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true }] });
      }
      if (pathname === PLACEMENTS_PATH) return Response.json(makeSnapshot());
      if (pathname === "/api/v1/managers/m-alpha/navigation/placements") {
        if (mode === "offline") return Response.json({ code: "assistant_offline" }, { status: 503 });
        if (mode === "conflict") {
          if (init?.method === "PATCH") return Response.json({ code: "revision_conflict", reread: true }, { status: 409 });
          return Response.json({
            ...populatedPrivate,
            layout: {
              ...populatedPrivate.layout,
              revision: uIPlacementRevision("priv-pop-2"),
              overrides: [{ region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: uIPlacementScope("web:regular"), entries: [{ id: sp1, visibility: "hidden" }] }],
            },
          });
        }
        return Response.json(emptyPrivate);
      }
      if (pathname === "/api/v1/assistant/saved-prompts") {
        return Response.json({ prompts: [{ id: "sp1", name: "review", text: "Review diff." }] });
      }
      return Response.json({});
    }));

    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await act(async () => { root.render(<InterfaceLayoutPage />); });
    await flush(12);

    // 0 saved prompts -> empty state rendered and `/assistant/saved-prompts` never fetched
    expect(host.querySelector('[data-testid="uil-private-saved-prompts-empty"]')).not.toBeNull();
    expect(requested.some((r) => r.includes("/assistant/saved-prompts"))).toBe(false);

    // 503 offline -> private read-only banner shown
    mode = "offline";
    await act(async () => {
      FakeSocket.last.push({
        type: "ui_placements_changed",
        manager: "m-alpha",
        owner: emptyPrivate.layout.owner,
        revision: "priv-offline",
        scopes: ["web:regular"],
      });
    });
    await flush(12);
    expect(host.querySelector<HTMLElement>('[data-testid="uil-private-readonly-banner"]')?.dataset.reason).toBe("owner_unavailable");

    // Reconnect with populated state, trigger 409 conflict on visibility edit -> conflict banner shown
    mode = "conflict";
    act(() => root.unmount());
    root = createRoot(host);
    resetStore();
    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await act(async () => { root.render(<InterfaceLayoutPage />); });
    await flush(14);
    const pinBtn = host.querySelector<HTMLButtonElement>(`[data-vis-btn="${sp1}:pinned"]`)!;
    expect(pinBtn).not.toBeNull();
    await act(async () => pinBtn.click());
    await flush(12);
    expect(host.querySelector('[data-testid="uil-private-conflict-banner"]')).not.toBeNull();
  });
});
