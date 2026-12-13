// @vitest-environment jsdom
// The chat's reading width (ui/look.ts, styles.css): the transcript and dock use the preset's max-width tokens, and the
// desktop header has a one-press toggle that says the current tier. A full-screen call still caps its dock at 680px.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    matches: /pointer: *fine|hover: *hover/.test(query),
    onchange: null,
    addListener() {},
    removeListener() {},
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent: () => false,
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session,
}));
// One transcript object for every render, as the hook keeps one.
const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, firstRead: true, error: "", hasMore: false, streaming: "", streamEnded: false, streamEndedThrough: undefined as number | undefined }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) => select({ ...store.getState(), sessions: { hub: [captured.session] } }),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/panel")>()),
  usePanel: () => null,
}));
vi.mock("../../lib/router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/router")>()),
  useRoute: () => ({ name: "session", mid: "hub", id: "c1" }),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView, Header } = await import("./ChatView");
const { initI18n } = await import("../../i18n");
const { CHAT_WIDTH_KEY } = await import("../../ui/look");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" };
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  vi.unstubAllGlobals();
});

it("reads the transcript and the dock through the preset's width tokens", async () => {
  await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
  await flush();
  const content = host.querySelector<HTMLElement>("[data-chat-content]")!;
  const dock = host.querySelector<HTMLElement>("[data-chat-dock]")!;
  for (const element of [content, dock]) {
    expect(element.className).toContain("w-full");
    expect(element.className).toContain("mx-auto");
  }
  expect(content.className).toContain("max-w-(--chat-stream-max)");
  expect(dock.className).toContain("max-w-(--chat-composer-max)");
  // A live call's cover keeps the dock narrower than any preset, at 680px.
  const css = readFileSync(resolve(import.meta.dirname, "../../styles.css"), "utf8");
  expect(css).toContain("[data-chat-call]:has(> [data-chat-stage-cover]:not(:empty)) [data-chat-dock] { position: relative; z-index: 21; max-width: 680px; }");
});

it("cycles the width from the desktop header, saying the current tier", async () => {
  await act(async () => root.render(<Header session={captured.session} title="Conversation" machineName="Hub" siblings={[]} onInterrupt={() => {}} />));
  await flush();
  const toggle = () => host.querySelector<HTMLButtonElement>('[data-testid="chat-width-toggle"]')!;
  const label = (width: string) => `Chat width: ${width}. Click to change.`;
  expect(toggle().className).toMatch(/(^|\s)hidden(\s|$)/);
  expect(toggle().className).toContain("lg:flex");
  expect(toggle().getAttribute("aria-label")).toBe(label("Comfort"));
  expect(toggle().title).toBe(label("Comfort"));
  expect(localStorage.getItem(CHAT_WIDTH_KEY)).toBeNull();

  act(() => toggle().click());
  expect(toggle().getAttribute("aria-label")).toBe(label("Wide"));
  expect(toggle().className.split(/\s+/)).toContain("bg-hover");
  expect(localStorage.getItem(CHAT_WIDTH_KEY)).toBe("wide");
  expect(document.documentElement.dataset.chatWidth).toBe("wide");

  act(() => toggle().click());
  expect(toggle().getAttribute("aria-label")).toBe(label("Focus"));
  expect(localStorage.getItem(CHAT_WIDTH_KEY)).toBe("focus");

  act(() => toggle().click());
  expect(toggle().getAttribute("aria-label")).toBe(label("Comfort"));
  expect(toggle().className.split(/\s+/)).not.toContain("bg-hover");
  expect(localStorage.getItem(CHAT_WIDTH_KEY)).toBeNull();
  expect(document.documentElement.dataset.chatWidth).toBeUndefined();
});
