// @vitest-environment jsdom
// Deep-link focus and availability regression tests for Settings › Interface Layout search targets (#51196, #51265).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches } from "../../core/module-switch";
import { setModuleSwitchedOff } from "../../core/module-switch-write";
import { initI18n } from "../../i18n";
import * as client from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementEntry,
} from "../../lib/ui-placements-wire";
import { searchPaletteSettings } from "../palette/SettingsSectionBody";
import { InterfaceLayoutPage } from "./InterfaceLayoutPage";
import {
  interfaceLayoutItemAnchor,
  interfaceLayoutRegionAnchor,
  requiredFormFactorForTarget,
  resolveInterfaceLayoutAnchor,
} from "./interface-layout-search";
import { createWorkbenchProjection } from "./layout-workbench/projection";
import { searchV2Settings } from "./registry";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  if (typeof g.ResizeObserver === "undefined") {
    g.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  (g.Element as { prototype: { scrollIntoView?: () => void } }).prototype.scrollIntoView = () => {};
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const originalInnerWidth = window.innerWidth;

function makeUnifiedComposerSnapshot(): client.PublicPlacements {
  const owner = { kind: "hub_public" as const, hub_scope: "test", manager_id: uIPlacementManagerID("m1") };
  const globalScope = uIPlacementScope("global");
  const regularScope = uIPlacementScope("web:regular");
  const compactScope = uIPlacementScope("web:compact");
  const actionsRegion = uIPlacementRegionID("core/composer.actions");
  const ids = [
    "core/composer.open-attachments",
    "core/composer.model",
    "core/composer.permission-mode",
    "core/composer.status-source",
    "core/composer.status-workspace",
    "core/composer.status-quota",
  ];
  const entries: UIPlacementEntry[] = ids.map((id) => ({
    id: uIPlacementID(id),
    visibility: "pinned",
    binding: { hosts: ["web"] },
  }));
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline: [{ scope: globalScope, region_id: actionsRegion, entries }],
      overrides: [],
    },
    recommendation: {
      digest: "digest-unified-test",
      baseline: [
        { scope: globalScope, region_id: actionsRegion, entries },
        { scope: regularScope, region_id: actionsRegion, entries },
        { scope: compactScope, region_id: actionsRegion, entries },
      ],
    },
    effective: [
      { scope: regularScope, region_id: actionsRegion, entries },
      { scope: compactScope, region_id: actionsRegion, entries },
    ],
  };
}

beforeEach(async () => {
  localStorage.clear();
  Object.defineProperty(window, "innerWidth", { configurable: true, writable: true, value: 1280 });
  await initI18n("zh-Hans");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.defineProperty(window, "innerWidth", { configurable: true, writable: true, value: originalInnerWidth });
  localStorage.clear();
  forgetModuleSwitches();
  resetModulesForTest();
  vi.restoreAllMocks();
});

describe("InterfaceLayoutPage deep-link anchor focus", () => {
  it("focuses a hidden advanced control when opened via its search anchor", async () => {
    const anchor = interfaceLayoutItemAnchor("core/navigation.conversation-row-origin");
    await act(async () => {
      root.render(<InterfaceLayoutPage targetAnchor={anchor} />);
    });
    await vi.waitFor(async () => {
      await act(async () => {
        await Promise.resolve();
      });
      const focused = host.querySelector('[data-ui-placement="core/navigation.conversation-row-origin"][data-ui-focused="true"]');
      expect(focused).not.toBeNull();
    });
  });

  it("resolves unified composer status-bar anchors to core/composer.actions and opens ControlFloatBar", async () => {
    const snapshot = makeUnifiedComposerSnapshot();
    const projected = createWorkbenchProjection(snapshot)(uIPlacementScope("web:regular"), "regular");
    const regionsById = new Map(projected.map((r) => [r.region.id, r]));

    // Both item and region anchors from the emptied source regions resolve to core/composer.actions.
    expect(resolveInterfaceLayoutAnchor(interfaceLayoutItemAnchor("core/composer.status-quota"), regionsById)).toEqual({
      regionId: "core/composer.actions",
      itemId: "core/composer.status-quota",
    });
    expect(resolveInterfaceLayoutAnchor(interfaceLayoutRegionAnchor("core/composer.status-bar"), regionsById)).toEqual({
      regionId: "core/composer.actions",
    });
    expect(resolveInterfaceLayoutAnchor(interfaceLayoutRegionAnchor("core/composer.trailing-actions"), regionsById)).toEqual({
      regionId: "core/composer.actions",
    });

    vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(snapshot);
    vi.spyOn(client, "publicPlacementsSnapshot").mockReturnValue(snapshot);

    await act(async () => {
      root.render(<InterfaceLayoutPage targetAnchor={interfaceLayoutItemAnchor("core/composer.status-quota")} />);
    });
    await act(async () => {
      await vi.dynamicImportSettled();
    });
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await new Promise((resolve) => requestAnimationFrame(resolve));
      });
    }
    const focused = host.querySelector('[data-ui-placement="core/composer.status-quota"][data-ui-focused="true"]');
    expect(focused).not.toBeNull();
    const floatBar = document.body.querySelector<HTMLElement>('[data-uil-float-bar="true"]');
    expect(floatBar).not.toBeNull();
    expect(floatBar?.getAttribute("data-selected-item")).toBe("core/composer.status-quota");
  });

  it("switches form factor, reveals hidden control, and opens ControlFloatBar for a regular-only hidden item from compact preview", async () => {
    expect(requiredFormFactorForTarget("core/conversation.header", "core/conversation.chat-width")).toBe("regular");
    expect(requiredFormFactorForTarget("core/navigation.mobile-tab-bar")).toBe("compact");
    expect(requiredFormFactorForTarget("core/navigation.sidebar-conversation-menu")).toBeUndefined();
    expect(requiredFormFactorForTarget("core/navigation.sidebar-hover-card")).toBe("regular");

    // Start in compact preview with X-ray hidden off (the default).
    Object.defineProperty(window, "innerWidth", { configurable: true, writable: true, value: 390 });

    const anchor = interfaceLayoutItemAnchor("core/conversation.chat-width");
    await act(async () => {
      root.render(<InterfaceLayoutPage targetAnchor={anchor} />);
    });
    await act(async () => {
      await vi.dynamicImportSettled();
    });
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await new Promise((resolve) => requestAnimationFrame(resolve));
      });
    }
    const focused = host.querySelector('[data-ui-placement="core/conversation.chat-width"][data-ui-focused="true"]');
    expect(focused).not.toBeNull();
    const floatBar = document.body.querySelector<HTMLElement>('[data-uil-float-bar="true"]');
    expect(floatBar).not.toBeNull();
    expect(floatBar?.getAttribute("data-selected-item")).toBe("core/conversation.chat-width");
  });

  it("gates module controls via default module-host availability in both Settings v2 and Cmd+K search", () => {
    const voiceCallAnchor = interfaceLayoutItemAnchor("module/voice/call");
    const meetingsAnchor = interfaceLayoutItemAnchor("module/recording/online-meetings");

    // Unregistered modules are excluded by default in both searchV2Settings and searchPaletteSettings.
    expect(searchV2Settings("module/voice/call").items.map((item) => item.anchor)).not.toContain(voiceCallAnchor);
    expect(searchPaletteSettings("module/voice/call", { features: [], expandAll: true }).rows.map((r) => (r.kind === "setting" ? r.anchor : undefined))).not.toContain(voiceCallAnchor);
    expect(searchV2Settings("module/recording/online-meetings").items.map((item) => item.anchor)).not.toContain(meetingsAnchor);

    // Registering voice enables module/voice/call; switching it off hides it again.
    registerModule({
      id: "voice",
      api: 1,
      needs: [],
      feature: "module.voice",
      title: () => "Voice",
      description: () => "Voice module",
      load: async () => ({}),
    });
    expect(searchV2Settings("module/voice/call").items.map((item) => item.anchor)).toContain(voiceCallAnchor);
    expect(searchPaletteSettings("module/voice/call", { features: [], expandAll: true }).rows.map((r) => (r.kind === "setting" ? r.anchor : undefined))).toContain(voiceCallAnchor);

    setModuleSwitchedOff("voice", true);
    expect(searchV2Settings("module/voice/call").items.map((item) => item.anchor)).not.toContain(voiceCallAnchor);
    expect(searchPaletteSettings("module/voice/call", { features: [], expandAll: true }).rows.map((r) => (r.kind === "setting" ? r.anchor : undefined))).not.toContain(voiceCallAnchor);
  });
});
