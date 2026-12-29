// @vitest-environment jsdom
// Credential-fencing regression tests for MeetingsExtensionSections.
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setPairedToken, setToken } from "../../../lib/api";
import type { UIView } from "../../../lib/extension-ui";
import type { UIPlace } from "../../../lib/extension-ui-slots";
import { runMbtAsync, type AsyncMbtModel } from "../../../test/mbt-engine";

interface MountedUIHandle {
  id: number;
  ownerAtMount: string;
  sectionKey: string;
  mounted: boolean;
  onView?: (view: UIView) => void;
  onUnsupported?: () => void;
  onFailed?: () => void;
  onMissing?: () => void;
}

const mockState = vi.hoisted(() => ({
  places: [] as UIPlace[],
  nextId: 0,
  handles: [] as MountedUIHandle[],
}));

vi.mock("../../../lib/extension-slots", () => ({
  useExtensionSlot: () => mockState.places,
}));

vi.mock("../../../views/extensions/ExtensionSlots", () => ({
  nameBesideTitle: (extName: string | undefined, heading: string) =>
    extName && extName !== heading ? extName : undefined,
  ExtensionUI: (props: {
    extension: string;
    ui: string;
    onView?: (view: UIView) => void;
    onUnsupported?: () => void;
    onFailed?: () => void;
    onMissing?: () => void;
  }) => {
    const sectionKey = `${props.extension}/${props.ui}`;
    useEffect(() => {
      const handle: MountedUIHandle = {
        id: ++mockState.nextId,
        ownerAtMount: credentialOwner(),
        sectionKey,
        mounted: true,
        onView: props.onView,
        onUnsupported: props.onUnsupported,
        onFailed: props.onFailed,
        onMissing: props.onMissing,
      };
      mockState.handles.push(handle);
      return () => {
        handle.mounted = false;
      };
      // Capture initial mount callbacks deliberately to test remounting & stale callback fencing.
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, []);
    return <div data-mock-extension-ui={sectionKey} />;
  },
}));

import { MeetingsExtensionSections } from "./MeetingsExtensionSections";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const PLACES: UIPlace[] = [
  { extension: "ext-a", extension_name: "Ext A", id: "ongoing", title: "Ongoing", placement: "meetings_section" },
  { extension: "ext-b", extension_name: "Ext B", id: "calls", title: "Calls", placement: "meetings_section" },
];

function visibleView(title: string): UIView {
  return {
    title,
    sections: [{ items: [{ type: "text", text: `Body ${title}` }] }],
  };
}

function emptyView(title = "Empty"): UIView {
  return { title, sections: [] };
}

function setTokenCrossTab(token: string) {
  localStorage.setItem("persona.token", token);
  window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: token, storageArea: localStorage }));
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  setToken("owner-a");
  mockState.places = [...PLACES];
  mockState.nextId = 0;
  mockState.handles = [];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

const region = () => host.querySelector<HTMLElement>('[data-testid="meetings-extension-sections"]');
const sectionEl = (key: string) => host.querySelector<HTMLElement>(`[data-extension-section="${key}"]`);
const liveHandle = (key: string) => mockState.handles.find((h) => h.mounted && h.sectionKey === key);

describe("MeetingsExtensionSections credential fencing", () => {
  it("resets visibility, drawnTitle, gone state, and remounts ExtensionUI across in-tab and cross-tab credential switches", () => {
    act(() => root.render(<MeetingsExtensionSections />));
    const aOngoing = liveHandle("ext-a/ongoing")!;
    const aCalls = liveHandle("ext-b/calls")!;
    expect(aOngoing).toBeDefined();
    expect(aCalls).toBeDefined();

    // Owner A receives a visible view for ext-a/ongoing and a 404/missing for ext-b/calls.
    act(() => {
      aOngoing.onView?.(visibleView("Owner A Board Meeting"));
      aCalls.onMissing?.();
    });
    expect(region()?.dataset.visible).toBe("true");
    expect(sectionEl("ext-a/ongoing")?.textContent).toContain("Owner A Board Meeting");
    expect(sectionEl("ext-b/calls")).toBeNull();

    // In-tab switch to Owner B: must hide immediately, clear drawnTitle, remount ExtensionUI, and clear `gone` on ext-b/calls!
    act(() => setToken("owner-b"));
    expect(region()?.dataset.visible).toBe("false");
    expect(host.textContent).not.toContain("Owner A Board Meeting");
    expect(aOngoing.mounted).toBe(false);
    const bOngoing = liveHandle("ext-a/ongoing")!;
    const bCalls = liveHandle("ext-b/calls")!;
    expect(bOngoing).toBeDefined();
    expect(bOngoing.id).not.toBe(aOngoing.id);
    expect(bCalls).toBeDefined();
    expect(sectionEl("ext-b/calls")).not.toBeNull();

    // Owner B receives a visible view on ext-b/calls (previously gone under Owner A!).
    act(() => bCalls.onView?.(visibleView("Owner B Live Call")));
    expect(region()?.dataset.visible).toBe("true");
    expect(sectionEl("ext-b/calls")?.textContent).toContain("Owner B Live Call");

    // Cross-tab switch to Owner C hides immediately and remounts.
    act(() => setTokenCrossTab("owner-c"));
    expect(region()?.dataset.visible).toBe("false");
    expect(host.textContent).not.toContain("Owner B Live Call");
    expect(bCalls.mounted).toBe(false);
    const cCalls = liveHandle("ext-b/calls")!;
    expect(cCalls).toBeDefined();
    expect(cCalls.id).not.toBe(bCalls.id);

    // Re-pairing the same token (new epoch) also hides and remounts.
    act(() => cCalls.onView?.(visibleView("Owner C Call")));
    expect(region()?.dataset.visible).toBe("true");
    act(() => setPairedToken("owner-c"));
    expect(region()?.dataset.visible).toBe("false");
    expect(cCalls.mounted).toBe(false);
  });

  it("drops stale callbacks from unmounted previous-owner instances and after an unrendered cross-tab token flip", () => {
    act(() => root.render(<MeetingsExtensionSections />));
    const aOngoing = liveHandle("ext-a/ongoing")!;
    const aCalls = liveHandle("ext-b/calls")!;

    // Switch to Owner B; Owner A's instances are now unmounted.
    act(() => setToken("owner-b"));
    expect(aOngoing.mounted).toBe(false);
    expect(aCalls.mounted).toBe(false);

    // Late callbacks from Owner A's unmounted ExtensionUI must not leak title, show section, or mark Owner B's section gone.
    act(() => {
      aOngoing.onView?.(visibleView("Leaked Owner A Title"));
      aCalls.onMissing?.();
    });
    expect(region()?.dataset.visible).toBe("false");
    expect(host.textContent).not.toContain("Leaked Owner A Title");
    expect(sectionEl("ext-b/calls")).not.toBeNull();

    // Simulate another tab overwriting persona.token BEFORE the storage event reaches this tab.
    const bOngoing = liveHandle("ext-a/ongoing")!;
    const bCalls = liveHandle("ext-b/calls")!;
    localStorage.setItem("persona.token", "owner-c");
    act(() => {
      bOngoing.onView?.(visibleView("Stale Owner B Title"));
      bCalls.onMissing?.();
    });
    expect(region()?.dataset.visible).toBe("false");
    expect(host.textContent).not.toContain("Stale Owner B Title");
    expect(sectionEl("ext-b/calls")).not.toBeNull();

    // Reconcile the storage event cleanly.
    act(() => {
      window.dispatchEvent(
        new StorageEvent("storage", { key: "persona.token", newValue: "owner-c", storageArea: localStorage }),
      );
    });
    expect(region()?.dataset.visible).toBe("false");
    expect(liveHandle("ext-a/ongoing")?.id).not.toBe(bOngoing.id);
    expect(liveHandle("ext-b/calls")?.id).not.toBe(bCalls.id);
  });

  it("preserves visibility, gone reset, and owner isolation across 30 seeded interleavings", async () => {
    const tokens = ["mbt-a", "mbt-b", "mbt-c"] as const;
    const keys = ["ext-a/ongoing", "ext-b/calls"] as const;
    const coverage = {
      liveViewVisible: 0,
      liveViewEmpty: 0,
      liveHidden: 0,
      liveMissing: 0,
      staleUnmountedCallback: 0,
      staleBeforeStorage: 0,
      switchInTab: 0,
      switchCrossTab: 0,
    };

    type Action =
      | { type: "emit-live"; key: string; kind: "visible" | "empty" | "unsupported" | "failed" | "missing"; seq: number }
      | { type: "emit-stale"; handleIndex: number; kind: "visible" | "missing" }
      | { type: "switch-in-tab"; token: string; paired: boolean }
      | { type: "switch-cross-tab"; token: string }
      | { type: "stale-before-storage"; key: string; nextToken: string; kind: "visible" | "missing" };

    interface ModelState {
      token: string;
      owner: string;
      seq: number;
      visible: Record<string, boolean>;
      gone: Record<string, boolean>;
      titles: Record<string, string | undefined>;
    }

    interface Observed {
      regionVisible: boolean;
      expectedRegionVisible: boolean;
      sectionMismatch: string | null;
      leakedForeignTitle: boolean;
      foreignLiveHandles: number;
    }

    const model: AsyncMbtModel<ModelState, Action, Observed> = {
      name: "MeetingsExtensionSections-credential-fencing",
      async initial() {
        act(() => root.unmount());
        host.remove();
        localStorage.clear();
        setToken(tokens[0]);
        mockState.places = [...PLACES];
        mockState.nextId = 0;
        mockState.handles = [];
        host = document.createElement("div");
        document.body.appendChild(host);
        root = createRoot(host);
        act(() => root.render(<MeetingsExtensionSections />));
        return {
          token: tokens[0],
          owner: credentialOwner(),
          seq: 0,
          visible: { "ext-a/ongoing": false, "ext-b/calls": false },
          gone: { "ext-a/ongoing": false, "ext-b/calls": false },
          titles: {},
        };
      },
      actions(s, rng) {
        const list: Action[] = [];
        const others = tokens.filter((tk) => tk !== s.token);
        const activeKeys = keys.filter((k) => !s.gone[k]);
        if (activeKeys.length > 0) {
          const k = rng.pick(activeKeys);
          list.push(
            { type: "emit-live", key: k, kind: rng.pick(["visible", "empty", "unsupported", "failed", "missing"] as const), seq: s.seq + 1 },
            { type: "emit-live", key: k, kind: "visible", seq: s.seq + 1 },
            { type: "stale-before-storage", key: k, nextToken: rng.pick(others), kind: rng.pick(["visible", "missing"] as const) },
          );
        }
        const staleHandles = mockState.handles
          .map((h, i) => ({ h, i }))
          .filter(({ h }) => !h.mounted);
        if (staleHandles.length > 0) {
          const picked = rng.pick(staleHandles);
          list.push({ type: "emit-stale", handleIndex: picked.i, kind: rng.pick(["visible", "missing"] as const) });
        }
        list.push({ type: "switch-in-tab", token: rng.pick(others), paired: rng.bool(0.35) });
        list.push({ type: "switch-cross-tab", token: rng.pick(others) });
        return list;
      },
      async step(prev, action) {
        const next: ModelState = {
          ...prev,
          visible: { ...prev.visible },
          gone: { ...prev.gone },
          titles: { ...prev.titles },
        };

        if (action.type === "emit-live") {
          const h = liveHandle(action.key);
          if (h) {
            next.seq = action.seq;
            if (action.kind === "visible") {
              coverage.liveViewVisible++;
              const title = `Title-${next.owner}-${action.seq}`;
              act(() => h.onView?.(visibleView(title)));
              next.visible[action.key] = true;
              next.titles[action.key] = title;
            } else if (action.kind === "empty") {
              coverage.liveViewEmpty++;
              act(() => h.onView?.(emptyView(`Empty-${next.owner}`)));
              next.visible[action.key] = false;
              next.titles[action.key] = `Empty-${next.owner}`;
            } else if (action.kind === "unsupported") {
              coverage.liveHidden++;
              act(() => h.onUnsupported?.());
              next.visible[action.key] = false;
            } else if (action.kind === "failed") {
              coverage.liveHidden++;
              act(() => h.onFailed?.());
              next.visible[action.key] = false;
            } else if (action.kind === "missing") {
              coverage.liveMissing++;
              act(() => h.onMissing?.());
              next.visible[action.key] = false;
              next.gone[action.key] = true;
            }
          }
        } else if (action.type === "emit-stale") {
          const h = mockState.handles[action.handleIndex];
          if (h && !h.mounted) {
            coverage.staleUnmountedCallback++;
            act(() => {
              if (action.kind === "visible") h.onView?.(visibleView(`Title-${h.ownerAtMount}-stale`));
              else h.onMissing?.();
            });
          }
        } else if (action.type === "switch-in-tab") {
          coverage.switchInTab++;
          act(() => {
            if (action.paired) setPairedToken(action.token);
            else setToken(action.token);
          });
          next.token = action.token;
          next.owner = credentialOwner();
          next.visible = { "ext-a/ongoing": false, "ext-b/calls": false };
          next.gone = { "ext-a/ongoing": false, "ext-b/calls": false };
          next.titles = {};
        } else if (action.type === "switch-cross-tab") {
          coverage.switchCrossTab++;
          act(() => setTokenCrossTab(action.token));
          next.token = action.token;
          next.owner = credentialOwner();
          next.visible = { "ext-a/ongoing": false, "ext-b/calls": false };
          next.gone = { "ext-a/ongoing": false, "ext-b/calls": false };
          next.titles = {};
        } else if (action.type === "stale-before-storage") {
          const h = liveHandle(action.key);
          if (h) {
            coverage.staleBeforeStorage++;
            localStorage.setItem("persona.token", action.nextToken);
            act(() => {
              if (action.kind === "visible") h.onView?.(visibleView(`Title-${next.owner}-prestorage`));
              else h.onMissing?.();
            });
            act(() => {
              window.dispatchEvent(
                new StorageEvent("storage", {
                  key: "persona.token",
                  newValue: action.nextToken,
                  storageArea: localStorage,
                }),
              );
            });
            next.token = action.nextToken;
            next.owner = credentialOwner();
            next.visible = { "ext-a/ongoing": false, "ext-b/calls": false };
            next.gone = { "ext-a/ongoing": false, "ext-b/calls": false };
            next.titles = {};
          }
        }

        let sectionMismatch: string | null = null;
        for (const k of keys) {
          const el = sectionEl(k);
          if (next.gone[k]) {
            if (el !== null) sectionMismatch = `${k} expected gone but still in DOM`;
          } else {
            if (el === null) sectionMismatch = `${k} unexpectedly gone`;
            else if ((el.dataset.visible === "true") !== Boolean(next.visible[k])) {
              sectionMismatch = `${k} visible=${el.dataset.visible} expected=${Boolean(next.visible[k])}`;
            }
          }
        }

        const expectedRegionVisible = keys.some((k) => Boolean(next.visible[k]));
        const text = host.textContent ?? "";
        const titleOwners = [...text.matchAll(/Title-(credential-\d+)/g)].map((m) => m[1]);
        const leakedForeignTitle = titleOwners.some((tOwner) => tOwner !== next.owner);
        const foreignLiveHandles = mockState.handles.filter((h) => h.mounted && h.ownerAtMount !== next.owner).length;

        const observed: Observed = {
          regionVisible: region()?.dataset.visible === "true",
          expectedRegionVisible,
          sectionMismatch,
          leakedForeignTitle,
          foreignLiveHandles,
        };
        return { state: next, observed };
      },
      invariants({ observed }) {
        const errors: string[] = [];
        if (observed.regionVisible !== observed.expectedRegionVisible) {
          errors.push(`regionVisible=${observed.regionVisible} expected=${observed.expectedRegionVisible}`);
        }
        if (observed.sectionMismatch) errors.push(observed.sectionMismatch);
        if (observed.leakedForeignTitle) errors.push("DOM displayed dynamic title from previous credential owner");
        if (observed.foreignLiveHandles > 0) errors.push(`found ${observed.foreignLiveHandles} mounted ExtensionUI handle(s) from prior owner`);
        return errors;
      },
    };

    for (let seed = 1; seed <= 30; seed++) {
      const res = await runMbtAsync(model, seed, { steps: 25 });
      expect(res.ok, res.violation ? `seed ${seed}: ${res.violation.message}` : undefined).toBe(true);
    }

    // Anti-vacuity coverage assertions.
    expect(coverage.liveViewVisible).toBeGreaterThan(0);
    expect(coverage.liveViewEmpty).toBeGreaterThan(0);
    expect(coverage.liveHidden).toBeGreaterThan(0);
    expect(coverage.liveMissing).toBeGreaterThan(0);
    expect(coverage.staleUnmountedCallback).toBeGreaterThan(0);
    expect(coverage.staleBeforeStorage).toBeGreaterThan(0);
    expect(coverage.switchInTab).toBeGreaterThan(0);
    expect(coverage.switchCrossTab).toBeGreaterThan(0);
  });
});
