// @vitest-environment jsdom
import type { Interaction, Session } from "../../lib/types";
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { getState, reset } from "../../lib/store";
import { decisionLaterKey } from "../../lib/assistant-entries";
import { getFeedState, later } from "../../lib/feed";
import type { Todo } from "../../lib/todos";
import { ProgressTaskRow } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = "2026-12-22T08:00:00Z";
let host: HTMLDivElement;
let root: Root;

const agent = { machine_id: "box", session_id: "run", linked_at: now };
const question: Interaction = { machine_id: "box", session_id: "run", kind: "question", delegating: true, id: "ask" };
const session: Session = { ...agent, title: "Notes", cwd: "/", updated_at: now, state: "needs_you", status: "blocked" };

async function renderRow(interactions: Interaction[], patch: Partial<Todo> = {}, answered = {}) {
  const todo: Todo = { id: "notes", title: "Check notes", created_at: now, updated_at: now, agents: [agent], ...patch };
  Object.assign(getState(), {
    assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
    todos: [todo], sessions: { box: [session] }, interactions, answered, sessionSummaries: [],
  });
  await act(async () => {
    root.render(
      <Suspense fallback={null}>
        <ProgressTaskRow card={{ id: "card_1", todo_id: todo.id, at: now, updated_at: now, state: "working" }} conversation="conv-main" countsOpen />
      </Suspense>,
    );
  });
  return host.querySelector<HTMLElement>("[data-task-slot='card_1']")!;
}
const status = () => host.querySelector<HTMLElement>("[data-task-status]")!;

beforeAll(() => loadPages(), 60_000);

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

describe("who handles the pending task card", () => {
  it.each([
    ["question", "chat-delegate.looking"],
    ["permission", "lib-todos.supervisor_processing"],
    ["screen", "lib-todos.supervisor_processing"],
  ] as const)("shows a neutral %s status without a user mark", async (kind, key) => {
    const row = await renderRow([{ ...question, kind }]);
    expect(status().textContent).toBe(t(key));
    expect(status().className).not.toContain("text-status-needs-ink");
    expect(row.querySelector("[data-task-mark='working']")).not.toBeNull();
    expect(row.textContent).not.toContain(t("lib-state-labels.needs_you"));
  });

  it.each([
    [{ ...question, delegating: false }],
    [question, { ...question, id: "approval", kind: "permission", delegating: false }],
  ] satisfies Interaction[][])("shows the user mark on escalation or a separate request", async (...cards) => {
    const row = await renderRow(cards);
    expect(status().textContent).toBe(t("lib-state-labels.needs_you"));
    expect(row.querySelector("[data-task-mark='needs_you']")).not.toBeNull();
  });

  it("restores the handler immediately after local Later", async () => {
    const todo: Todo = { id: "notes", title: "Check notes", created_at: now, updated_at: now,
      ask: { outcome: "decide", verdict: "Choose", asked_at: now } };
    const key = decisionLaterKey(todo);
    await renderRow([question], todo);
    expect(status().textContent).toBe(t("lib-state-labels.needs_you"));
    try {
      await act(async () => later(key));
      expect(status().textContent).toBe(t("chat-delegate.looking"));
    } finally {
      delete getFeedState().later[key];
    }
  });

  it("drops the checking label after a local answer", async () => {
    await renderRow([], {}, { ask: { ix: question, resolution: {}, at: Date.parse(now) } });
    expect(status().textContent).toBe(t("lib-state-labels.working"));
  });

  it("keeps an explicit wait visible", async () => {
    await renderRow([question], { phase: "waiting", wait: { kind: "date", waiting_on: "2026-12-24" } });
    expect(status().textContent).toBe(t("task-wait.kind_date"));
  });
});
