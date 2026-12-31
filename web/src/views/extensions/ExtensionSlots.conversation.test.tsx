// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { extensionConversationPlacement, useDiscussionPlacement } from "../../lib/extension-conversation-placement";
import { extensionConversationSource } from "../../lib/labs-extension-conversation";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { knownPlace, refreshExtensionPlaces } from "../../lib/extension-slots";
import { closePanel, getPanel, useSidePanelHost } from "../../lib/panel";
import { writeLocalUILab } from "../../lib/ui-lab-preferences";
import { getState, patchAssistant } from "../../lib/store";
import { SidePanel } from "../shell/overlays/SidePanel";
import { ExtensionNavPage } from "./ExtensionSlots";

const events = vi.hoisted(() => ({
  hub: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
  socket: new Set<(connected: boolean) => void>(),
}));
vi.mock("../../lib/store", async (original) => ({
  ...await original<typeof import("../../lib/store")>(), appSocketReady: () => true,
  onHubEvent(type: string, listener: (msg: Record<string, unknown>) => void) {
    const listeners = events.hub.get(type) ?? new Set();
    events.hub.set(type, listeners);
    listeners.add(listener);
    return () => listeners.delete(listener);
  },
  onAppSocket(listener: (connected: boolean) => void) {
    events.socket.add(listener);
    return () => events.socket.delete(listener);
  },
}));

const place = { id: "library", placement: "nav_page", extension: "example", title: "Library" };
const features = getState().features;
const assistant = getState().assistant;
const setDiscussionEnabled = (enabled: boolean | null) => writeLocalUILab("extension_conversation", enabled);
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });

afterEach(() => {
  act(() => closePanel());
  getState().features = features;
  getState().assistant = assistant;
  setDiscussionEnabled(null);
  resetManagerChoice();
  vi.unstubAllGlobals();
});

function Host({ narrow }: { narrow: boolean }) {
  useSidePanelHost();
  return <>
    <main><ExtensionNavPage extension="example" ui="library" onToggleSidebar={() => {}} /></main>
    <SidePanel deps={{ narrow, room: narrow ? 390 : 1440 }} />
  </>;
}

it("opts in from Labs, keeps the page across split and modal layouts, and releases the selection on opt-out", async () => {
  expect(extensionConversationPlacement).toEqual({
    id: "core/navigation.extension-conversation", defaults: { compact: "hidden", regular: "hidden" },
  });
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const draws: unknown[] = [];
  const intent = { scope: "list", object_ref: "obj_aaaa" };
  const resolved: unknown[] = [];
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("fetch", async (path: string, init: RequestInit) => {
    if (path.startsWith("/api/v1/extensions/-/ui?")) return Response.json({ ui: [place] });
    if (path.endsWith("/conversation/resolve")) {
      resolved.push(JSON.parse(String(init.body)));
      return Response.json({ status: "unbound", revision: 0, start_available: true });
    }
    if (!path.endsWith("/ui/library")) return Response.json({});
    const { context, action } = JSON.parse(String(init.body));
    if (action) return Response.json({ conversation: intent });
    draws.push(context.conversation_presentations);
    return Response.json({ view: { sections: [{ items: [
      { type: "button", title: "Discuss", action: { id: "discuss" } },
    ] }] } });
  });
  const discuss = () => [...host.querySelectorAll<HTMLButtonElement>("main button")].find((b) => b.textContent === "Discuss")!;
  const header = () => host.querySelector<HTMLButtonElement>("main header button[aria-pressed]");
  getState().features = ["extension_ui_slots", "extension_ui_conversation_v1"];
  history.replaceState({}, "", "/extension/example/library");
  setRosterDefault("work");
  try {
    await act(async () => { root.render(<Host narrow={false} />); });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(draws.at(-1)).toBeUndefined();
    await act(async () => discuss().click());
    expect(getPanel()).toBeNull();
    expect(header()).toBeNull();
    await act(async () => {
      await extensionConversationSource().update({
        id: "extension-conversation", revision: "null", schema_version: 1, changes: { extension_conversation: true },
      });
    });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(discuss()).toBeDefined();
    expect(draws.at(-1)).toEqual(["panel"]);
    expect(header()).toBeNull();
    await act(async () => discuss().click());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(resolved).toEqual([{ intent }]);
    expect(header()?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[role="separator"]')).not.toBeNull();
    const page = discuss();
    const draft = host.querySelector("textarea");
    expect(draft).not.toBeNull();
    await act(async () => root.render(<Host narrow />));
    expect(discuss()).toBe(page);
    expect(host.querySelector('[role="dialog"][aria-modal="true"] textarea')).toBe(draft);
    await act(async () => root.render(<Host narrow={false} />));
    await act(async () => header()!.click());
    expect(getPanel()).toBeNull();
    expect(header()).toBeNull();
    await act(async () => discuss().click());
    expect(resolved).toEqual([{ intent }, { intent }]);
    await act(async () => { setDiscussionEnabled(false); });
    expect(getPanel()).toBeNull();
    expect(header()).toBeNull();
    expect(draws.at(-1)).toBeUndefined();
  } finally {
    act(() => root.unmount());
    host.remove();
  }
}, 30_000);

function Placement() {
  return <output>{useDiscussionPlacement()}</output>;
}

it.each(["beta", "dev"] as const)("opens only on request on %s and retires the panel on opt-out or return to stable", async (channel) => {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const id = "extension_conversation";
  const decision = { id, stage: "beta", effective: true, source: "channel" } as const;
  setRosterDefault("work");
  Object.assign(getState(), {
    features: ["extension_ui_slots", "extension_ui_conversation_v1"],
    assistant: { manager: "work", machine_id: "m", conversations: [], [id]: null, feature_channel: channel, features: [decision] },
  });
  history.replaceState({}, "", "/extension/example/library");
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("fetch", async (path: string, init: RequestInit) => {
    if (path.startsWith("/api/v1/extensions/-/ui?")) return Response.json({ ui: [place] });
    if (path.endsWith("/conversation/resolve")) return Response.json({ status: "unbound", revision: 0, start_available: true });
    if (!path.endsWith("/ui/library")) return Response.json({});
    const { action, context } = JSON.parse(String(init.body));
    if (action) return Response.json({ conversation: { scope: "list", object_ref: "obj_aaaa" } });
    const items = context.conversation_presentations ? [{ type: "button", title: "Discuss", action: { id: "discuss" } }] : [];
    return Response.json({ view: { sections: [{ items }] } });
  });
  const entry = () => [...host.querySelectorAll("main button")].find((button) => button.textContent === "Discuss") as HTMLButtonElement;
  const placement = () => host.querySelector("output")?.textContent;
  try {
    await act(async () => {
      refreshExtensionPlaces();
      root.render(<><Placement /><Host narrow={channel === "dev"} /></>);
    });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(placement()).toBe("pinned");
    expect(getPanel()).toBeNull();
    expect(host.querySelector('[role="separator"],[role="dialog"]')).toBeNull();
    await act(async () => entry().click());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(getPanel()?.kind).toBe("extension-conversation");
    await act(async () => patchAssistant({ [id]: false }));
    expect(placement()).toBe("hidden");
    expect(entry()).toBeUndefined();
    expect(getPanel()).toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    await act(async () => patchAssistant({ [id]: null }));
    await act(async () => entry().click());
    expect(getPanel()?.kind).toBe("extension-conversation");
    await act(async () => patchAssistant({ feature_channel: "stable", features: [{ ...decision, effective: false }] }));
    expect(placement()).toBe("hidden");
    expect(entry()).toBeUndefined();
    expect(getPanel()).toBeNull();
    await act(async () => { setDiscussionEnabled(true); });
    expect(placement()).toBe("pinned");
    await act(async () => patchAssistant({ [id]: false }));
    expect(placement()).toBe("hidden");
  } finally {
    act(() => root.unmount());
    host.remove();
  }
}, 30_000);

it.each(["pagehide", "offline", "edge", "socket", "uninstall", "auth", "reinstall", "403", "404", "slot denial", "action denial"])(
  "retires the dashboard, panel and pending reads on %s", async (event) => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const intent = { scope: "list", object_ref: "obj_aaaa" };
    let finish!: (r: Response) => void;
    let deny = false;
    let removed = false;
    const stale = new Promise<Response>((resolve) => { finish = resolve; });
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
    vi.stubGlobal("fetch", async (path: string, init: RequestInit) => {
      if (path.startsWith("/api/v1/extensions/-/ui?")) {
        if (deny && event === "slot denial") return Response.json({}, { status: 403 });
        return Response.json({ ui: removed ? [] : [place] });
      }
      if (path.endsWith("/conversation/resolve")) return stale;
      if (!path.endsWith("/ui/library")) return Response.json({});
      if (JSON.parse(String(init.body)).action) {
        if (deny) return Response.json({}, { status: 404 });
        return Response.json({ conversation: intent });
      }
      return Response.json({ view: { sections: [{ items: [
        { type: "button", title: "Private selection", action: { id: "discuss" } },
      ] }] } });
    });
    const button = () => [...host.querySelectorAll("main button")].find((b) => b.textContent === "Private selection") as HTMLButtonElement;
    getState().features = ["extension_ui_slots", "extension_ui_conversation_v1"];
    setRosterDefault("work");
    setDiscussionEnabled(true);
    history.replaceState({}, "", "/extension/example/library");
    try {
      await act(async () => {
        refreshExtensionPlaces();
        root.render(<Host narrow={false} />);
      });
      await act(async () => { await vi.dynamicImportSettled(); });
      await act(async () => button().click());
      await act(async () => { await vi.dynamicImportSettled(); });
      const panel = getPanel();
      if (panel?.kind !== "extension-conversation") throw new Error("No workspace");
      const old = panel.conversation;
      act(() => old.setDraft("private-draft"));
      expect(host.querySelector("textarea")?.value).toBe("private-draft");
      const prior = button();
      deny = true;
      if (event === "403" || event === "404") {
        await act(async () => finish(Response.json({}, { status: Number(event) })));
      } else if (event === "action denial") {
        await act(async () => prior.click());
      } else {
        act(() => {
          if (event === "pagehide") window.dispatchEvent(new PageTransitionEvent("pagehide", { persisted: true }));
          else if (event === "offline") window.dispatchEvent(new Event("offline"));
          else if (event === "edge") window.dispatchEvent(new Event("persona:edge-auth-expired"));
          else if (event === "socket") events.socket.forEach((listener) => listener(false));
          else {
            removed = event === "uninstall";
            events.hub.get(event === "auth" ? "extension_auth" : "assistant_pages")!.forEach((listener) =>
              listener({ extension: "example", manager: "work" }));
          }
        });
      }
      expect(prior.isConnected).toBe(false);
      expect(host.querySelector("textarea,[data-extension-conversation-panel]")).toBeNull();
      expect(getPanel()).toBeNull();
      expect(old.signal.aborted).toBe(true);
      expect(old.getSnapshot()).toEqual({ draft: "", binding: { status: "revoked" } });
      await act(async () => finish(Response.json({ status: "active", revision: 1, conversation: { mid: "old", sid: "old" } })));
      expect(old.getSnapshot().binding.status).toBe("revoked");
      if (event === "reinstall" || event === "auth") expect(button()).toBeDefined();
      else expect(button()).toBeUndefined();
      if (event === "pagehide") {
        await act(async () => window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })));
        expect(button()).toBeDefined();
        expect(getPanel()).toBeNull();
      }
      expect(JSON.stringify(localStorage)).not.toContain("Private selection");
    } finally {
      act(() => root.unmount());
      host.remove();
      if (event === "socket") events.socket.forEach((listener) => listener(true));
      if (event === "edge") window.dispatchEvent(new Event("persona:edge-auth-recovered"));
      if (event === "pagehide") window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    }
  }, 20_000,
);

it("also retires a no-cache dashboard when the discussion placement is hidden", async () => {
  const host = document.createElement("div");
  const root = createRoot(host);
  getState().features = ["extension_ui_slots", "extension_ui_conversation_v1"];
  setRosterDefault("work");
  setDiscussionEnabled(false);
  vi.stubGlobal("fetch", async (path: string) => {
    if (path.startsWith("/api/v1/extensions/-/ui?")) return Response.json({ ui: [place] });
    return Response.json({ view: { no_cache: true, sections: [{ items: [{ type: "row", title: "Protected dashboard" }] }] } });
  });
  try {
    await act(async () => {
      refreshExtensionPlaces();
      root.render(<Host narrow={false} />);
    });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.textContent).toContain("Protected dashboard");
    act(() => { window.dispatchEvent(new Event("offline")); });
    expect(host.textContent).not.toContain("Protected dashboard");
    expect(JSON.stringify(localStorage)).not.toContain("Protected dashboard");
  } finally {
    act(() => root.unmount());
  }
});

it.each(["assistant_pages", "extension_auth", "placement removed"])(
  "discards a first protected render when %s arrives with discussions off", async (event) => {
    const host = document.createElement("div");
    const root = createRoot(host);
    let places = [place];
    let answer!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { answer = resolve; });
    const draw = vi.fn(() => pending);
    getState().features = ["extension_ui_slots", "extension_ui_conversation_v1"];
    setRosterDefault("work");
    setDiscussionEnabled(false);
    vi.stubGlobal("fetch", async (path: string) => {
      if (path.startsWith("/api/v1/extensions/-/ui?")) return Response.json({ ui: places });
      if (path.endsWith("/ui/library")) return draw();
      return Response.json({});
    });
    try {
      await act(async () => {
        refreshExtensionPlaces();
        root.render(<Host narrow={false} />);
      });
      await act(async () => { await vi.dynamicImportSettled(); });
      expect(draw).toHaveBeenCalled();
      const dispatched = draw.mock.calls.length;
      places = event === "placement removed" ? [{ ...place, placement: "extension_page" }] : [];
      await act(async () => {
        events.hub.get(event === "placement removed" ? "assistant_pages" : event)!.forEach((listener) =>
          listener({ extension: "example", manager: "work" }));
      });
      await act(async () => answer(Response.json({ view: { no_cache: true, sections: [{ items: [{ type: "row", title: "Late private page" }] }] } })));
      expect(host.textContent).not.toContain("Late private page");
      expect(draw).toHaveBeenCalledTimes(dispatched);
      expect(JSON.stringify(localStorage)).not.toContain("Late private page");
    } finally {
      act(() => root.unmount());
    }
  },
);

it("fences the first draw even if registry discovery was still in flight when access changed", async () => {
  const host = document.createElement("div");
  const root = createRoot(host);
  let finishPlaces!: (response: Response) => void;
  let finishView!: (response: Response) => void;
  const oldPlaces = new Promise<Response>((resolve) => { finishPlaces = resolve; });
  const oldView = new Promise<Response>((resolve) => { finishView = resolve; });
  const draw = vi.fn(() => oldView);
  let revoked = false;
  const manager = "fresh-manager";
  getState().features = ["extension_ui_slots", "extension_ui_conversation_v1"];
  setRosterDefault(manager);
  setDiscussionEnabled(false);
  vi.stubGlobal("fetch", async (path: string) => {
    if (path.startsWith("/api/v1/extensions/-/ui?")) return revoked ? Response.json({ ui: [] }) : oldPlaces;
    if (path.endsWith("/ui/library")) return revoked ? Response.json({}, { status: 404 }) : draw();
    return Response.json({});
  });
  try {
    await act(async () => {
      root.render(<Host narrow={false} />);
    });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(draw).toHaveBeenCalled();
    revoked = true;
    await act(async () => {
      events.hub.get("extension_auth")!.forEach((listener) => listener({ extension: "example", manager }));
    });
    await act(async () => {
      finishPlaces(Response.json({ ui: [place] }));
      finishView(Response.json({ view: { no_cache: true, sections: [{ items: [{ type: "row", title: "Stale first draw" }] }] } }));
    });
    expect(knownPlace("example", "library", manager)).toBeUndefined();
    expect(host.textContent).not.toContain("Stale first draw");
  } finally {
    act(() => root.unmount());
  }
});

it("reopens a no-cache dashboard empty after fresh discovery on reconnect with discussions off", async () => {
  const host = document.createElement("div");
  const root = createRoot(host);
  let online = true;
  let title = "Private before disconnect";
  let finish!: (response: Response) => void;
  const oldRead = new Promise<Response>((resolve) => { finish = resolve; });
  const pendingDraw = vi.fn(() => oldRead);
  let rediscovery: Promise<Response> | undefined;
  const page = (text: string) => Response.json({ view: { no_cache: true, sections: [{ items: [{ type: "row", title: text }] }] } });
  let hold = false;
  getState().features = ["extension_ui_slots", "extension_ui_conversation_v1"];
  setRosterDefault("work");
  setDiscussionEnabled(false);
  vi.stubGlobal("fetch", async (path: string) => {
    if (path.startsWith("/api/v1/extensions/-/ui?")) return rediscovery ?? Response.json({ ui: online ? [place] : [] });
    if (path.endsWith("/ui/library")) return hold ? pendingDraw() : page(title);
    return Response.json({});
  });
  try {
    await act(async () => {
      refreshExtensionPlaces();
      root.render(<Host narrow={false} />);
    });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.textContent).toContain(title);
    hold = true;
    await act(async () => {
      events.hub.get("extension_ui")?.forEach((listener) =>
        listener({ extension: "example", manager: "work", ui: "library", invalidate: true }));
    });
    expect(pendingDraw).toHaveBeenCalledOnce();
    online = false;
    act(() => events.socket.forEach((listener) => listener(false)));
    expect(host.textContent).not.toContain(title);
    online = true;
    title = "Private after reconnect";
    hold = false;
    let restored!: (response: Response) => void;
    rediscovery = new Promise<Response>((resolve) => { restored = resolve; });
    await act(async () => {
      events.socket.forEach((listener) => listener(true));
      events.hub.get("hello")?.forEach((listener) => listener({ resumed: true }));
    });
    expect(host.textContent).not.toContain(title);
    await act(async () => restored(Response.json({ ui: [place] })));
    expect(host.textContent).toContain(title);
    await act(async () => finish(page("Late private page")));
    expect(host.textContent).not.toContain("Late private page");
    expect(host.textContent).toContain(title);
    expect(getPanel()).toBeNull();
  } finally {
    act(() => root.unmount());
  }
});
