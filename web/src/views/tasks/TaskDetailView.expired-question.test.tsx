// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { settleRosterDefault } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { setRoster } from "../../lib/managers";
import { TaskDetailView } from "./TaskDetailView";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

const asked = "2026-12-08T15:46:46.534880051Z";
let host: HTMLDivElement;
let root: Root;
let posts: { path: string; body: unknown }[];

beforeEach(() => {
  clearTaskCache();
  Object.assign(getState(), { features: ["todo_decision_later"] });
  settleRosterDefault();
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true }] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  posts = [];
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  Object.assign(getState(), { features: [] });
  clearTaskCache();
  vi.unstubAllGlobals();
});

async function renderExpiredAsk() {
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, location.origin);
    if (init?.method === "POST") {
      posts.push({ path: url.pathname, body: JSON.parse(String(init.body)) });
      return Response.json({ ask: `todo:decision@${asked}`, outcome: "answered" });
    }
    if (url.pathname === "/api/v1/tasks/todo_ask_q1") {
      const detail: TaskDetailsResponse = {
        task: {
          id: taskID("todo_ask_q1"), manager: taskManagerID("assistant"), title: "Need your answer", notes: "", phase: "needs_you",
          created_at: asked, updated_at: asked, done_at: null, quiet: false, agents: [],
          ask: {
            outcome: "decide",
            verdict: "How should we proceed?",
            question: "How should we proceed?",
            asked_at: asked,
            questions: [{
              question: "How should we proceed?",
              options: [{ label: "Ship now", description: "" }, { label: "Wait", description: "" }],
            }],
          },
        } as TaskDetailsResponse["task"],
        criteria: [], rounds: [], decisions: [], links: [], gates: [], handoffs: [],
      };
      return Response.json(detail);
    }
    if (url.pathname === "/api/v1/tasks/todo_ask_q1/timeline") return Response.json({ id: "todo_ask_q1", manager: "assistant", events: [] });
    return Response.json({});
  }));
  act(() => root.render(<TaskDetailView taskId="todo_ask_q1" manager="assistant" canWrite />));
  await flush();
}

const card = () => host.querySelector<HTMLElement>('[data-testid="task-ask-card"]')!;
const button = (label: string) => [...card().querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);

describe("an expired ask_user question on the task page", () => {
  it("shows single-question options and Later while omitting supervisor-only actions", async () => {
    await renderExpiredAsk();
    expect([...card().querySelectorAll("button")].map((b) => b.textContent)).toEqual([
      "Ship now", "Wait", t("tasks-core.ask_send"), t("assistant-task-actions.later"),
    ]);
    expect(button(t("tasks-core.ask_decide_yourself"))).toBeUndefined();
    expect(button(t("tasks-core.ask_dismiss"))).toBeUndefined();

    await act(async () => button("Wait")!.click());
    await flush();
    const askPath = `/api/v1/tasks/todo_ask_q1/asks/${encodeURIComponent(`todo:decision@${asked}`)}/answer`;
    expect(posts).toEqual([{ path: askPath, body: { option: "Wait" } }]);
  });

  it("submits custom text replies through the asks route", async () => {
    await renderExpiredAsk();
    const input = card().querySelector<HTMLInputElement>("input")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(input, "Custom note");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => button(t("tasks-core.ask_send"))!.click());
    await flush();
    const askPath = `/api/v1/tasks/todo_ask_q1/asks/${encodeURIComponent(`todo:decision@${asked}`)}/answer`;
    expect(posts).toEqual([{ path: askPath, body: { text: "Custom note" } }]);
  });
});
