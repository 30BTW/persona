// @vitest-environment jsdom
// Side panels opened from a conversation: offered only where the hub says the extension may read that kind, from the
// list already loaded, in one place at a time; the open panel is always the shown conversation's.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { closePanel, getPanel, openPanel, popPanel, usePanel } from "../../lib/panel";
import type { UIPlace } from "../../lib/extension-ui-slots";
import { uIConversationID, uIConversationMachineID, type UIConversation } from "../../lib/extension-wire";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { applyMachine, getState, reset } from "../../lib/store";
import type { Machine } from "../../lib/types";

const state = vi.hoisted(() => ({ places: [] as UIPlace[] }));

vi.mock("../../lib/extension-slots", async (orig) => ({
  ...(await orig<typeof import("../../lib/extension-slots")>()),
  useExtensionPlaceLookup: () => (extension: string, id: string) => state.places.find((p) => p.extension === extension && p.id === id),
  useExtensionSlot: (slot: string) => state.places.filter((p) => p.placement === slot),
  useLoadedExtensionSlot: (slot: string) => state.places.filter((p) => p.placement === slot),
}));

import { ExtensionSidePanel } from "../extensions/ExtensionSidePanel";
import { ChatHeaderActions } from "../shell/chat/ChatHeaderActions";
import { CONVERSATION_EXTENSION_PANELS, resolveConversationHeaderPlacements, type ProjectedConversationHeader } from "./conversation-header-placements";
import { useConversationPanel } from "./conversation-panel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const files: UIPlace = { extension: "example-files", id: "panel", placement: "side_panel", title: "Files made", icon: "doc", conversations: ["assistant", "agent"] };
const A: UIConversation = { kind: "assistant", id: uIConversationID("a") };
const B: UIConversation = { kind: "agent", id: uIConversationID("b"), machine_id: uIConversationMachineID("m1") };

type Ask = { context: { conversation?: UIConversation }; answer: (title: string, open?: string, refresh_after?: number) => void; fail: (status: number, code: string) => void };
let asked: Ask[] = [];
let host: HTMLDivElement;
let root: Root;

/** The entry turned on in Interface layout: in the toolbar where the header is wide, in ⋯ where it is narrow. */
const turnedOn: ProjectedConversationHeader = {
  regular: { entries: [{ id: CONVERSATION_EXTENSION_PANELS, visibility: "pinned" }] },
  compact: { entries: [{ id: CONVERSATION_EXTENSION_PANELS, visibility: "more" }] },
};
/** The computer of B; without a manager it is the default's. */
const studio = (manager?: string) => ({ id: "m1", name: "Studio", online: true, ...(manager ? { manager } : {}) }) as Machine;
type HeadProps = { at: UIConversation | null; width?: number; shipped?: boolean; owner?: string };
function Page({ at, ...head }: Partial<HeadProps>) {
  return <>{at !== undefined && <Head at={at} {...head} />}<PanelHost /></>;
}
function Head({ at, width = 1000, shipped, owner }: HeadProps) {
  const panel = useConversationPanel(at && { kind: at.kind, sid: at.id, mid: at.machine_id }, owner);
  const offered = panel && { id: CONVERSATION_EXTENSION_PANELS, label: panel.title, icon: panel.glyph, pressed: panel.shown, onSelect: panel.toggle } as const;
  const { toolbar, overflow } = resolveConversationHeaderPlacements(width, offered ? [offered] : [], shipped ? undefined : turnedOn);
  return <header><ChatHeaderActions actions={toolbar} />{overflow.map((r) => <i key={r.key} data-row onClick={r.onSelect}>{r.label}</i>)}</header>;
}
function PanelHost() {
  const panel = usePanel();
  return panel?.kind === "extension" ? <aside data-side-panel><ExtensionSidePanel panel={panel} onClose={closePanel} /></aside> : null;
}

beforeAll(async () => {
  await initI18n("en");
  await loadPages();
}, 60_000);

beforeEach(() => {
  asked = [];
  state.places = [files];
  Object.assign(getState(), { machines: [studio()] });
  vi.stubGlobal("fetch", (url: string, init?: RequestInit) => {
    if (!String(url).includes("/example-files/-/ui/panel")) return Promise.resolve(new Response("{}"));
    return new Promise<Response>((resolve) => asked.push({
      ...JSON.parse(String(init?.body)),
      answer: (title, open, refresh_after) => resolve(new Response(JSON.stringify({ view: { refresh_after, sections: [{ items: [open ? { type: "row", title, action: { id: "open", open } } : { type: "text", text: title }] }] } }))),
      fail: (status, code) => resolve(new Response(JSON.stringify({ error: "away", code }), { status, headers: { "Content-Type": "application/json" } })),
    }));
  });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(() => {
  act(() => closePanel());
  act(() => root.unmount());
  host.remove();
  reset();
  resetManagerChoice();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const show = async (at?: UIConversation | null, head?: Omit<HeadProps, "at">) => {
  await act(async () => root.render(<Page at={at} {...head} />));
  await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const button = () => host.querySelector<HTMLButtonElement>('header button[aria-label="Files made"]');
const press = () => act(async () => { button()!.click(); await new Promise((r) => setTimeout(r, 0)); });
const answer = (i: number, text: string) => act(async () => { asked[i].answer(text); await new Promise((r) => setTimeout(r, 0)); });
const panelText = () => host.querySelector("aside")?.textContent ?? "";

it("offers the panel in both kinds of conversation without asking the extension", async () => {
  await show(A);
  expect(button()).not.toBeNull();
  await show(B);
  expect(button()).not.toBeNull();
  expect(asked).toHaveLength(0);
});

it("offers nothing where the hub does not say the extension may read that kind", async () => {
  state.places = [{ ...files, conversations: ["agent"] }];
  await show(A);
  expect(button()).toBeNull();
  state.places = [{ ...files, conversations: undefined }]; // an older hub, or a panel that did not ask
  await show(B);
  expect(button()).toBeNull();
  await show(null);
  expect(button()).toBeNull();
});

it("is a menu row instead of a button in a narrow header", async () => {
  await show(A, { width: 390 });
  expect(button()).toBeNull();
  const row = host.querySelector<HTMLElement>("[data-row]")!;
  expect(row.textContent).toBe("Files made");
  await act(async () => row.click());
  expect(getPanel()).toEqual({ kind: "extension", extension: "example-files", ui: "panel" });
  await show(A);
  expect(host.querySelector("[data-row]")).toBeNull();
});

it("draws the shown conversation, and a late answer for the one before never replaces it", async () => {
  await show(A);
  await press();
  expect(asked.map((a) => a.context.conversation)).toEqual([A]);
  await show(B);
  expect(asked.map((a) => a.context.conversation)).toEqual([A, B]);
  await answer(1, "made in B");
  await answer(0, "made in A");
  expect(panelText()).toContain("made in B");
  expect(panelText()).not.toContain("made in A");
  await show(A);
  expect(asked[2].context.conversation).toEqual(A);
  await answer(2, "made in A again");
  expect(panelText()).toContain("made in A again");
});

it("keeps the last conversation on a page without one, and forgets it for one that is not told", async () => {
  await show(A);
  await press();
  await answer(0, "made in A");
  await show(undefined);
  expect(panelText()).toContain("made in A");
  expect(asked).toHaveLength(1);
  await show(null);
  expect(asked[1].context.conversation).toBeUndefined();
});

it("stays hidden until the entry is turned on in Interface layout", async () => {
  await show(A, { shipped: true });
  expect(button()).toBeNull();
  expect(host.querySelector("[data-row]")).toBeNull();
});

it("stands for the open one of several panels, else the first", async () => {
  const notes = { ...files, extension: "example-notes", title: "Notes" };
  state.places = [files, notes];
  await show(A);
  expect(button()).not.toBeNull();
  await act(async () => openPanel({ kind: "extension", extension: "example-notes", ui: "panel" }));
  await show(A);
  expect(button()).toBeNull();
  expect(host.querySelector('header button[aria-label="Notes"]')?.getAttribute("aria-pressed")).toBe("true");
});

it("opens a row's file in the page's own viewer in the panel, and Back returns to the list", async () => {
  await show(A);
  await press();
  await act(async () => { asked[0].answer("route.html", "persona://file/m1/%2Fwork%2Ftrip%2Froute.html"); await new Promise((r) => setTimeout(r, 0)); });
  const row = [...host.querySelectorAll<HTMLElement>("aside button")].find((b) => b.textContent?.includes("route.html"))!;
  await act(async () => row.click());
  expect(getPanel()).toEqual({ kind: "file", mid: "m1", path: "/work/trip/route.html" });
  expect(asked).toHaveLength(1);
  await act(async () => { popPanel(); await new Promise((r) => setTimeout(r, 0)); });
  expect(getPanel()).toEqual({ kind: "extension", extension: "example-files", ui: "panel" });
  expect(asked[1].context.conversation).toEqual(A);
});

it("asks again by itself while the assistant is away, and keeps the list it has", async () => {
  const away = (i: number) => act(async () => { asked[i].fail(503, "assistant_offline"); await new Promise((r) => setTimeout(r, 0)); });
  const next = (n: number) => act(async () => { await vi.waitFor(() => expect(asked).toHaveLength(n), { timeout: 3000 }); });
  await show(A);
  await press();
  await away(0);
  expect(panelText()).not.toMatch(/away|Retry/);
  await next(2);
  await act(async () => { asked[1].answer("made in A", undefined, 30); await new Promise((r) => setTimeout(r, 0)); });
  const later = Date.now() + 120_000;
  vi.spyOn(Date, "now").mockReturnValue(later);
  await act(async () => document.dispatchEvent(new Event("visibilitychange"))); // back on the page after a while
  await next(3);
  await away(2);
  expect(panelText()).toContain("made in A");
  expect(panelText()).not.toMatch(/away|Retry/);
  await next(4);
  await answer(3, "made in A since");
  expect(panelText()).toContain("made in A since");
}, 15_000);

// Each manager is a whole assistant with its own conversations and extensions (docs/assistant/managers.md).
it("tells a panel only its own manager's conversations, and drops the answer it waited for", async () => {
  setRosterDefault("one");
  await show(A, { owner: "two" });
  await press();
  expect(getPanel()).toMatchObject({ manager: "two" });
  expect(asked.map((a) => a.context.conversation)).toEqual([A]);
  await show(B, { owner: "three" });
  await show({ ...A }, { owner: "three" }); // the same id in another manager is another conversation
  await show(B); // the default manager's
  expect(asked.slice(1).map((a) => a.context.conversation).filter(Boolean)).toEqual([]);
  await answer(0, "made in two");
  expect(panelText()).not.toContain("made in two");
  const before = asked.length;
  await show(A, { owner: "two" });
  expect(asked.slice(before).map((a) => a.context.conversation)).toEqual([A]);
});

it("takes the default manager named and left out for the same one", async () => {
  setRosterDefault("one");
  await show(A);
  await press();
  expect(getPanel()).not.toHaveProperty("manager");
  await answer(0, "made in A");
  await show(A, { owner: "one" });
  expect(asked).toHaveLength(1);
  expect(panelText()).toContain("made in A");
  await show(B, { owner: "one" });
  expect(asked[1].context.conversation).toEqual(B);
});

it("knows whose an Agent session is from its computer when the session does not say", async () => {
  setRosterDefault("one");
  Object.assign(getState(), { machines: [studio("two")] });
  await show(A);
  await press();
  await show(B);
  expect(asked.map((a) => a.context.conversation)).toEqual([A, undefined]);
});

// Until its computer is read, nobody knows whose an Agent session without a manager is: not the default's either.
const read = (machine: Machine) => act(async () => {
  Object.assign(getState(), { machines: [{ ...machine, name: "" }] });
  applyMachine(machine); // tells the page, as the hub's list does
  await new Promise((r) => setTimeout(r, 0));
});

it("offers nothing for an Agent session whose computer is not read yet, then what its manager has", async () => {
  setRosterDefault("one");
  Object.assign(getState(), { machines: [] });
  await show(B);
  expect(button()).toBeNull();
  await read(studio());
  expect(button()).not.toBeNull();
  await press();
  expect(getPanel()).not.toHaveProperty("manager");
  expect(asked.map((a) => a.context.conversation)).toEqual([B]);
});

it("keeps an open panel free of a session until it is known to be its manager's", async () => {
  setRosterDefault("one");
  Object.assign(getState(), { machines: [] });
  await show(A);
  await press();
  await show(B);
  expect(asked.map((a) => a.context.conversation)).toEqual([A, undefined]);
  await answer(0, "made in A");
  expect(panelText()).not.toMatch(/made in A|Retry/);
  await answer(1, "no conversation");
  expect(panelText()).toContain("no conversation");
  await read(studio("two"));
  expect(asked.slice(2).map((a) => a.context.conversation).filter(Boolean)).toEqual([]);
  await read(studio());
  expect(asked.at(-1)!.context.conversation).toEqual(B);
});

it("needs no computer where the session says whose it is, or for a Persona conversation", async () => {
  setRosterDefault("one");
  Object.assign(getState(), { machines: [] });
  await show(A);
  expect(button()).not.toBeNull();
  await show(B, { owner: "two" });
  await press();
  expect(getPanel()).toMatchObject({ manager: "two" });
  expect(asked.map((a) => a.context.conversation)).toEqual([B]);
});
