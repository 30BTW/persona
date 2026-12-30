// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { extensionConversationPlacement, setDiscussionEnabled } from "../../lib/extension-conversation-placement";
import { extensionConversationSource } from "../../lib/labs-extension-conversation";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { closePanel, getPanel, useSidePanelHost } from "../../lib/panel";
import { getState } from "../../lib/store";
import { SidePanel } from "../shell/overlays/SidePanel";
import { ExtensionNavPage } from "./ExtensionSlots";

const place = { id: "library", placement: "nav_page", extension: "example", title: "Library" };
const features = getState().features;
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });

afterEach(() => {
  act(() => closePanel());
  getState().features = features;
  setDiscussionEnabled(false);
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
      await extensionConversationSource.update({
        id: "extension-conversation", revision: "false", schema_version: 1, changes: { extension_conversation: true },
      });
    });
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
