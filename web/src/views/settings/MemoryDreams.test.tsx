// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { memoryDreamOperationID, type MemoryDreamRun, type MemoryDreamStatus } from "../../lib/memory-dream-wire";
import { MemoryDreams } from "./MemoryDreams";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const PATH = "/api/v1/assistant/memory/dreams";
const changeID = memoryDreamOperationID("preference-example");
const source = "/persona/chat?machine=computer&manager=personal&at=message";
const started = "2026-01-02T12:00:00Z";
const updated: MemoryDreamRun = {
  id: changeID, kind: "preferences", state: "changed", started_at: started,
  change: {
    summary: "Keep project updates brief.",
    before: "Use detailed project updates.", after: "Keep project updates brief.",
    sources: [
      { href: source, kind: "message", label: "Project update preference" },
      { href: "//example.com/rejected", kind: "message", label: "External message" },
    ],
    undo: "available",
  },
};
const noChange: MemoryDreamRun = { id: memoryDreamOperationID("empty"), kind: "preferences", state: "no_change", started_at: started };
const failed: MemoryDreamRun = { id: memoryDreamOperationID("failed"), kind: "communication_style", state: "failed", reason: "memory", started_at: started };
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLElement;
let root: Root;
let status: MemoryDreamStatus;
let statusCode: number;
let undoResponse: (() => Promise<Response>) | undefined;
let writes: number;
let memoryChanged: ReturnType<typeof vi.fn<() => void>>;

beforeEach(async () => {
  await initI18n("en");
  setToken("synthetic-memory-user");
  window.history.replaceState(null, "", "/settings?tab=persona");
  status = { current: { state: "off", reason: "disabled" }, history: [] };
  statusCode = 200;
  undoResponse = undefined;
  writes = 0;
  memoryChanged = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, request?: RequestInit) => {
    expect(new Headers(request?.headers).get("X-Persona-Manager")).toBe("personal");
    expect(new Headers(request?.headers).get("Authorization")).toBe("Bearer synthetic-memory-user");
    if (String(input).endsWith(PATH)) return json(statusCode === 200 ? status : { code: "not_found" }, statusCode);
    if (String(input).endsWith(`${PATH}/${changeID}/undo`) && request?.method === "POST") {
      writes++;
      if (undoResponse) return undoResponse();
    }
    throw new Error(`Unexpected request: ${input}`);
  }));
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
  vi.unstubAllGlobals();
});

async function render() {
  await act(async () => root.render(<MemoryDreams manager="personal" owner={credentialOwner()}
    saving={false} readOnly={false} onMemoryChanged={memoryChanged} />));
}

async function refresh() {
  await act(async () => window.dispatchEvent(new Event("focus")));
}

function button(scope: ParentNode, name: string): HTMLButtonElement {
  const result = [...scope.querySelectorAll("button")].find((candidate) => candidate.textContent?.includes(name));
  if (!result) throw new Error(`Missing button ${name}`);
  return result;
}

it("shows current and last outcomes, and keeps earlier runs behind a disclosure", async () => {
  await render();
  expect(host.textContent).toContain("Off");
  expect(host.textContent).toContain("Persona hasn’t organized memory yet.");
  status = { current: { state: "waiting", reason: "conversation_busy" }, last: noChange, history: [noChange] };
  await refresh();
  expect(host.textContent).toContain("Waiting");
  expect(host.textContent).toContain("Persona will check again when your main chat is idle.");
  expect(host.textContent).toContain("No changes");
  status = { current: { state: "running", reason: "checking" }, last: updated, history: [updated, failed, noChange] };
  await refresh();
  expect(host.textContent).toContain("Organizing");
  expect(host.textContent).toContain("Updated");
  expect(host.textContent).not.toContain("Failed");
  await act(async () => button(host, "Earlier runs").click());
  expect(host.textContent).toContain("Failed");
  expect(host.textContent).toContain("Persona couldn’t read or save the memory.");
});

it.each([403, 404])("keeps the history absent if this hub or login cannot read it (HTTP %s)", async (code) => {
  statusCode = code;
  await render();
  expect(host.textContent).toBe("");
});

it.each(["undone", "conflict"] as const)("reviews the diff and a source, then shows the hub's %s result", async (undo) => {
  status = { current: { state: "waiting" }, last: updated, history: [updated] };
  let respond!: (response: Response) => void;
  undoResponse = () => new Promise((resolve) => { respond = resolve; });
  await render();
  await act(async () => button(host, "Last run").click());
  const dialog = document.querySelector('[role="dialog"]')!;
  expect(dialog.textContent).toContain("Use detailed project updates.");
  expect(dialog.textContent).toContain("Keep project updates brief.");
  const sourceLink = [...dialog.querySelectorAll("a")].find((link) => link.textContent === "Project update preference");
  expect(sourceLink?.getAttribute("href")).toEqual(expect.stringContaining(source));
  expect(dialog.textContent).not.toContain("External message");
  const undoButton = button(dialog, "Undo change");
  await act(async () => { undoButton.click(); undoButton.click(); });
  expect(writes).toBe(1);
  expect(dialog.textContent).toContain("Undoing…");
  const settled = { ...updated, change: { ...updated.change!, undo } };
  status = { ...status, last: settled, history: [settled] };
  await act(async () => respond(json(status, undo === "conflict" ? 409 : 200)));
  expect(dialog.textContent).toContain(undo === "conflict" ? "Persona kept the newer version." : "Change undone.");
  expect(dialog.textContent).not.toContain("Undo change");
  expect(memoryChanged).toHaveBeenCalledTimes(undo === "conflict" ? 0 : 1);
});

it("marks a deleted source in both run rows and hides stale private text in the review", async () => {
  await initI18n("zh-Hans");
  const deleted: MemoryDreamRun = {
    ...updated,
    change: {
      ...updated.change!, before: "Old private text", after: "New private text", summary: "Private summary",
      source_deleted: true, sources: [],
    },
  };
  status = { current: { state: "waiting" }, last: deleted, history: [{ ...deleted, id: memoryDreamOperationID("earlier-example") }] };
  await render();
  await act(async () => button(host, "更早的整理").click());
  const explanations = [...host.querySelectorAll("[data-row-hint]")].map((node) => node.textContent);
  expect(explanations.filter((text) => text?.includes("原对话已删除"))).toHaveLength(2);
  expect(host.textContent).not.toContain("Private summary");

  await act(async () => button(host, "上一次整理").click());
  const dialog = document.querySelector('[role="dialog"]')!;
  expect(dialog.textContent).toContain("原对话已删除");
  for (const text of ["Old private text", "New private text", "Private summary", "整理前", "整理后"]) {
    expect(dialog.textContent).not.toContain(text);
  }
  expect(dialog.querySelector("a")).toBeNull();
  expect(button(dialog, "撤销更改").disabled).toBe(false);
});

it("keeps other sources and an undo receipt when one source was deleted", async () => {
  const deleted: MemoryDreamRun = { ...updated, change: { ...updated.change!, source_deleted: true, undo: "undone" } };
  status = { current: { state: "waiting" }, last: deleted, history: [] };
  await render();
  await act(async () => button(host, "Last run").click());
  const dialog = document.querySelector('[role="dialog"]')!;
  expect(dialog.textContent).toContain("Original conversation deleted");
  expect(dialog.textContent).toContain("Change undone.");
  expect(dialog.textContent).not.toContain("Keep project updates brief.");
  expect([...dialog.querySelectorAll("a")].map((link) => link.textContent)).toEqual(["Project update preference"]);
});

it("does not call an unavailable source deleted without the hub's confirmation", async () => {
  const unavailable: MemoryDreamRun = { ...updated, change: { ...updated.change!, sources: [] } };
  status = { current: { state: "waiting" }, last: unavailable, history: [] };
  await render();
  await act(async () => button(host, "Last run").click());
  const dialog = document.querySelector('[role="dialog"]')!;
  expect(dialog.querySelector("a")).toBeNull();
  expect(dialog.textContent).not.toContain("Original conversation deleted");
  expect(dialog.textContent).toContain("Keep project updates brief.");
});
