// @vitest-environment jsdom
// The Story line under an unfinished task row: only what the task has, read from memory without a Journey request.
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { QueuedRunningTask } from "../../lib/assistant-overview";
import { loadPages } from "../../lib/lazy-page";
import { getState, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";

const fetchTodoJourney = vi.hoisted(() => vi.fn());
vi.mock("../../lib/task-story-journey", async (orig) => ({ ...(await orig<typeof import("../../lib/task-story-journey")>()), fetchTodoJourney }));

import { ProgressTaskRow } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = "2026-12-22T08:00:00Z";
let host: HTMLDivElement;
let root: Root;

async function renderRow(more: Partial<Todo>, waitingAfter?: string) {
  const todo = { id: "todo_notes", title: "Publish the release notes", created_at: now, updated_at: now, done_at: null, agents: [], ...more } as Todo;
  Object.assign(getState(), {
    assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
    todos: [todo], sessions: {}, interactions: [], answered: [], sessionSummaries: [],
  });
  const queued: QueuedRunningTask | undefined = waitingAfter === undefined ? undefined
    : { item: { kind: "task", todo } as QueuedRunningTask["item"], waitingOnTitles: ["Release verification"], waitingAfter };
  await act(async () => {
    root.render(
      <Suspense fallback={null}>
        <ProgressTaskRow card={{ id: "card_1", todo_id: todo.id, at: now, updated_at: now, state: "working" }} conversation="conv-main" countsOpen queued={queued} />
      </Suspense>,
    );
  });
  return host.querySelector<HTMLElement>("[data-task-slot='card_1']")!;
}
const line = () => host.querySelector<HTMLElement>("[data-task-story-row]");
const agents = (...ids: string[]) => ids.map((session_id) => ({ machine_id: "m1", session_id, linked_at: now }));

beforeAll(() => loadPages(), 60_000);

beforeEach(async () => {
  await initI18n("en");
  fetchTodoJourney.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { vi.useRealTimers(); });

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  expect(fetchTodoJourney).not.toHaveBeenCalled();
});

describe("the Story line of an unfinished task row", () => {
  it.each([
    ["not started", {}],
    ["waiting on a prerequisite", { phase: "waiting", wait: { kind: "todo_handoff", waiting_on: "Release verification" } }],
    ["just started", { phase: "working", agents: agents("s1") }],
  ] as [string, Partial<Todo>][])("is absent for a task that is %s", async (_what, more) => {
    expect(await renderRow(more)).not.toBeNull();
    expect(line()).toBeNull();
    expect(host.textContent).not.toContain("verified change");
  });

  it("is absent for a queued task, which says it is queued and after what", async () => {
    const after = t("assistant-tasks.overview_waiting_after", { title: "Release verification" });
    const row = await renderRow({}, after);
    expect(host.querySelector("[data-task-status]")?.textContent).toBe("Queued");
    expect(row.textContent).toContain(after);
    expect(line()).toBeNull();
    expect(host.textContent).not.toMatch(/verified change|unknown/i);
  });

  it("shows a new review in a row that has stayed open for more than a day", async () => {
    vi.useFakeTimers({ toFake: ["Date"], now: new Date(now) });
    await renderRow({ agents: agents("s1") });
    expect(line()).toBeNull();
    const later = new Date(Date.parse(now) + 26 * 3_600_000);
    vi.setSystemTime(later);
    await renderRow({ agents: agents("s1"), supervision: { supervisor: "conv-main", reviews: [{ at: later.toISOString(), verdict: "rework", note: "Fix" }] } });
    expect(line()?.textContent).toContain("Latest recorded change: Changes requested — Fix");
    expect(line()?.textContent).toContain("Just now");
  });

  describe("on times in one second or on no calendar", () => {
    const main = "conv-main";
    const rework = (at: string) => ({ at, verdict: "rework" as const, note: "Fix" });
    beforeEach(() => { vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-23T08:00:00Z") }); });

    it.each([
      ["summary", { supervision: { supervisor: main, reviews: [rework("2026-12-22T08:00:00.123100Z")] },
        story_progress: { at: "2026-12-22T08:00:00.123900Z", criterion: "New", verification: "verified" } }],
      ["ledger", { supervision: { supervisor: main, done_when: ["New"], reviews: [rework("2026-12-22T08:00:00.123100Z")],
        criteria: [{ criterion: "New", state: "met", by: "judge", at: "2026-12-22T08:00:00.123900Z" }] } }],
      ["summary without any review", { story_progress: { at: "2026-12-22T08:00:00.123900Z", criterion: "New", verification: "verified" } }],
    ] as [string, Partial<Todo>][])("shows the verification made after the reopening and the rework (%s)", async (_what, more) => {
      await renderRow({ agents: agents("s1"), reopened_at: "2026-12-22T08:00:00.123000Z", ...more });
      expect(line()?.textContent).toContain("Criterion verified: New");
      expect(line()?.textContent).not.toContain("Changes requested");
    });

    it.each([
      ["an acceptance on November 31", { supervision: { supervisor: main, reviews: [rework("2026-11-30T12:00:00Z"), { at: "2026-11-31T08:00:00Z", verdict: "accepted" }] } }],
      ["a park at 24:00", { supervision: { supervisor: main, reviews: [rework("2026-12-22T08:00:00Z"), { at: "2026-12-22T24:00:00Z", verdict: "parked" }] } }],
      ["a reopening at 24:00", { reopened_at: "2026-12-22T24:00:00Z", supervision: { supervisor: main, reviews: [rework("2026-12-22T08:00:00Z")] } }],
    ] as [string, Partial<Todo>][])("keeps the rework beside %s", async (_what, more) => {
      await renderRow({ agents: agents("s1"), ...more });
      expect(line()?.querySelector("[data-story-verification='recorded']")?.textContent).toBe("Latest recorded change: Changes requested — Fix");
      expect(line()?.textContent).not.toContain("Work accepted");
    });
  });

  it("names the rework as recorded", async () => {
    await renderRow({ agents: agents("s1"), supervision: { supervisor: "conv-main", reviews: [{ at: now, verdict: "rework", round: 1, note: "Cover the empty state" }] } });
    expect(line()?.textContent).toContain("Latest recorded change: Changes requested — Cover the empty state");
    expect(line()?.textContent).not.toMatch(/verified|: unknown/i);
  });

  it("says only the report when nothing is verified or recorded", async () => {
    await renderRow({ agents: agents("s1"), supervision: { supervisor: "conv-main", progress: { kind: "progress", text: "Checking the build", at: now } } });
    expect(line()?.querySelector("[data-task-story-reported]")?.textContent).toContain("Checking the build");
    expect(line()?.textContent).not.toMatch(/verified|unknown/i);
  });

  it("says only the worker count when two Agents work and nothing else is known", async () => {
    await renderRow({ agents: agents("s1", "s2") });
    expect(line()?.textContent).toBe("2 workers");
  });

  it("keeps the row's own element, and so its focus, when its first change arrives", async () => {
    const before = await renderRow({ agents: agents("s1") });
    before.focus();
    const after = await renderRow({ agents: agents("s1"), supervision: { supervisor: "conv-main", reviews: [{ at: now, verdict: "rework" }] } });
    expect(line()).not.toBeNull();
    expect(after).toBe(before);
    expect(document.activeElement).toBe(before);
  });
});
