// @vitest-environment jsdom
// A request only another app takes the answer to (#41220) is a card to read: every choice, the plan and the command are
// text, nothing answers it, one line says where to, Stop still stops the turn, and Inbox lists it while waiting. A card
// of an app this page does not know stays locked with the line for the computer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { InteractionCard } from "./Interactions";
import { setToken } from "../../lib/api";
import { engineName } from "../../lib/engine-names";
import { waitingAgents } from "../../lib/inbox";
import { getState, reset, upsertSession } from "../../lib/store";
import { t } from "../../i18n";
import type { Interaction, Session } from "../../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const base = { id: "orca_1", machine_id: "m", session_id: "s", terminal_only: true, answer_in: "orca", card: { card_class: "answer" } };
const question = { ...base, kind: "question", questions: [{ question: "Which database?", options: [{ label: "Postgres", description: "the one we run" }, { label: "SQLite" }] }] } as Interaction;
const multiQuestion = { ...base, id: "orca_multi", kind: "question", questions: [{ question: "1. Which tests?\n• Unit\n• E2E — the slow ones\n\n2. Where?\n• staging", options: [] }] } as Interaction;
const permission = { ...base, kind: "permission", tool_name: "Bash", tool_input: { command: "rm -rf build" }, summary: "rm -rf build" } as unknown as Interaction;
const plan = { ...base, kind: "plan", plan: "1. Read the parser\n2. Fix it" } as Interaction;
const session = (interrupt = true) => ({ machine_id: "m", session_id: "s", title: "Demo", state: "needs_you", status: "blocked", source_kind: "runtime",
  capabilities: { read: true, send: true, interrupt, approve: false } }) as Session;

let host: HTMLDivElement;
let root: Root;
const card = () => host.querySelector<HTMLElement>("[data-pending-card]")!;
const line = () => host.querySelector<HTMLElement>("[data-card-to-read]");
const buttons = () => [...card().querySelectorAll<HTMLButtonElement>("button")];
const show = async (ix: Interaction, row = session()) => {
  Object.assign(getState(), { interactions: [ix], answered: {} });
  upsertSession(row);
  await act(async () => root.render(<InteractionCard ix={ix} />));
  await vi.waitFor(async () => {
    await act(async () => {});
    expect(line() ?? host.querySelector("[data-card-blocked]")).not.toBeNull();
    if (ix.kind === "permission" && line()) {
      expect(card().textContent).toContain(String((ix.tool_input as { command?: string } | undefined)?.command ?? ""));
    }
  });
};

beforeAll(async () => {
  await import("./PermissionCard");
  await import("./CardBlockedLine");
});
beforeEach(() => {
  setToken("tok");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

const orcaLine = () => t("chat-cardblocked.answer_in_app", { app: engineName("orca") });

it("shows every choice of a question as text and says where to answer", async () => {
  await show(question);
  expect(card().textContent).toContain("Which database?");
  expect([...card().querySelectorAll("li")].map((li) => li.textContent)).toEqual(["Postgres — the one we run", "SQLite"]);
  expect(line()?.textContent).toBe(orcaLine());
  expect(host.querySelector("[data-card-blocked]")).toBeNull();
  // Stop alone: no option, no box to write in, no hand back, and nothing greyed out
  expect(buttons().map((b) => b.textContent)).toEqual([t("chat-cardblocked.stop")]);
  expect(card().querySelector("input, textarea")).toBeNull();
  expect(host.querySelector("fieldset[disabled]")).toBeNull();
});

it("lays out several questions as distinct structured blocks with their choices", async () => {
  await show(multiQuestion);
  expect(card().textContent).toContain(t("chat-cardblocked.questions_title"));
  expect(card().textContent).toContain("1. Which tests?");
  expect(card().textContent).toContain("2. Where?");
  expect([...card().querySelectorAll("li")].map((li) => li.textContent)).toEqual(["Unit", "E2E — the slow ones", "staging"]);
  expect(line()?.textContent).toBe(orcaLine());
});

it("shows the command of a permission and the plan of an approval, with no way to answer them", async () => {
  await show(permission);
  expect(card().textContent).toContain("rm -rf build");
  expect(host.querySelector("[data-permission-action]")).toBeNull();
  await show({ ...plan, id: "orca_2" });
  expect(card().textContent).toContain("Read the parser");
  expect(host.querySelector("[data-plan-mode]")).toBeNull();
  expect(line()?.textContent).toBe(orcaLine());
});

it("stops the turn, where the chat can be stopped", async () => {
  const posts: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    if (init?.method === "POST") posts.push(new URL(url, "http://hub").pathname);
    return Response.json({ ok: true, settled: true });
  }));
  await show(question);
  await act(async () => {
    buttons()[0].click();
    await new Promise((r) => setTimeout(r, 0));
  });
  await vi.waitFor(() => expect(posts).toEqual(["/api/v1/sessions/m/s/interrupt"]));
  await show({ ...question, id: "orca_3" }, session(false));
  expect(buttons()).toHaveLength(0);
});

it("stays in Inbox waitingAgents while pending and clears once answered in Orca", () => {
  const mutes = { sessions: [], spaces: [], allowed: [] };
  const all = { source: "", kind: "", query: "" };
  expect(waitingAgents([question], { m: [session()] }, mutes, all).map((ix) => ix.id)).toEqual([question.id]);
  expect(waitingAgents([], { m: [session()] }, mutes, all)).toEqual([]);
});

it("keeps a card of an app it does not know locked, with the line for the computer", async () => {
  await show({ ...question, answer_in: "another" });
  expect(line()).toBeNull();
  expect(host.querySelector("[data-card-blocked]")?.textContent).toBe(t("chat-cardblocked.computer"));
  expect(host.querySelector("fieldset[disabled]")).not.toBeNull();
});

// #51013: the bot is its owner's to handle in Orca, the turn it is in too
it("says of a blocked bot's card only where it is handled, whatever it asks, and offers no Stop", async () => {
  for (const ix of [question, multiQuestion, permission, plan]) {
    await act(async () => root.render(<InteractionCard ix={{ ...ix, bot: { id: "b1", name: "Helper", home: false, blocked: true } }} />));
    await vi.waitFor(() => expect(card().textContent).toContain(t("bot-chats.blocked_title", { app: engineName("orca") })));
    expect(line()!.textContent).toBe(t("bot-chats.blocked_detail"));
    expect(host.innerHTML).not.toMatch(/database|Postgres|Which tests|Unit|rm -rf|parser/);
    expect(buttons()).toHaveLength(0);
  }
});
