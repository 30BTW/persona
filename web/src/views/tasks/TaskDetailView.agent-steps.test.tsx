// @vitest-environment jsdom
// The optional Steps section of task detail (#49376): hidden until Interface layout shows it, it draws the lead Agent's
// checklist with the rows of an opened In progress row (#24551), in both layouts of the page.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
});

const placements = vi.hoisted(() => ({ value: undefined as PublicPlacements | undefined }));
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placements.value,
}));

import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { initI18n } from "../../i18n";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { PlanStep, Session } from "../../lib/types";
import { uIPlacementID, uIPlacementRegionID, uIPlacementScope, type UIPlacementVisibility } from "../../lib/ui-placements-wire";
import { RowStepsBody } from "../assistant/RowSteps";
import { TaskDetailView } from "./TaskDetailView";
import { TASKS_AGENT_STEPS, TASKS_DETAIL_TOOLBAR_REGION } from "./tasks-detail-toolbar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-05T00:00:00Z";
const STEPS: PlanStep[] = [
  { text: "Read the brief", status: "done" },
  { text: "Draft the notes", status: "in_progress" },
  { text: "Ask for a review", status: "pending" },
  { text: "Translate the notes", status: "skipped" },
  { text: "Run the link check", status: "failed" },
];
const plan = (items: PlanStep[] | undefined) => ({ done: 1, total: 5, current: "Drafting the notes", ...(items ? { items } : {}) });
const session = (over: Partial<Session> = {}): Session => ({
  machine_id: "m1", session_id: "s1", title: "Release notes", cwd: "/code", status: "working", state: "working", updated_at: AT, plan: plan(STEPS), ...over,
});
const show = (visibility: UIPlacementVisibility) => {
  placements.value = {
    effective: [{
      region_id: uIPlacementRegionID(TASKS_DETAIL_TOOLBAR_REGION), scope: uIPlacementScope("web:regular"),
      entries: [{ id: uIPlacementID(TASKS_AGENT_STEPS), visibility, binding: { hosts: ["web"] } }],
    }],
  } as unknown as PublicPlacements;
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  reset();
  clearTaskCache();
  settleRosterDefault();
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true }] });
  placements.value = undefined;
  host = document.createElement("div");
  document.body.append(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  clearTaskCache();
  reset();
  vi.unstubAllGlobals();
});

async function render(tabbed: boolean, live: Session | Session[] | undefined, over: Partial<TaskDetailsResponse["task"]> = {}) {
  applyCompleteSessions(live ? [live].flat() : [], [], {
    assistant: { manager: "assistant", machine_id: "m1", conversations: [], task_detail_tabs: tabbed },
  });
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, location.origin);
    if (url.pathname === "/api/v1/tasks/todo_s") {
      const detail: TaskDetailsResponse = {
        task: {
          id: taskID("todo_s"), manager: taskManagerID("assistant"), title: "Prepare the release notes", notes: "", phase: "working",
          created_at: AT, updated_at: AT, done_at: null, quiet: false, agents: [{ machine_id: "m1", session_id: "s1", linked_at: AT }], ...over,
        },
        criteria: [{ id: "c1", todo_id: "todo_s", text: "The notes name every change", state: "pending" } as never],
        rounds: [], decisions: [], links: [], gates: [], handoffs: [],
      };
      return Response.json(detail);
    }
    if (url.pathname === "/api/v1/tasks/todo_s/timeline") return Response.json({ id: "todo_s", manager: "assistant", events: [] });
    return Response.json({});
  }));
  root = createRoot(host);
  await act(async () => root.render(<TaskDetailView taskId="todo_s" manager="assistant" canWrite />));
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
  expect(host.textContent).toContain("Prepare the release notes");
}

const section = () => host.querySelector<HTMLElement>('[data-testid="task-agent-steps"]');
const rows = (from: ParentNode) => [...from.querySelectorAll("[data-overview-plan-step]")];

/** What a row says: its state, mark, words for a screen reader, text and badge. The two places differ only in how a long step wraps. */
const saying = (row: Element) => {
  const [mark, label, text, badge] = [...row.children];
  return [row.getAttribute("data-overview-plan-step-status"), mark!.innerHTML, label!.textContent, text!.textContent, badge?.textContent ?? "",
    row.querySelector("[data-overview-plan-step-badge]")?.className ?? "", [...text!.classList].filter((name) => name !== "truncate" && !name.includes("overflow-wrap"))];
};

/** The In progress row's own drawing of a checklist. */
async function inProgressRow(planItems: PlanStep[], stopped?: "interrupted" | "failed") {
  const other = document.createElement("div");
  const tray = createRoot(other);
  await act(async () => tray.render(<RowStepsBody todoId="todo_s" steps={{ steps: [], planItems, stopped }} />));
  const drawn = other.cloneNode(true) as HTMLElement;
  act(() => tray.unmount());
  return drawn;
}

describe.each([false, true])("the Steps section (task_detail_tabs=%s)", (tabbed) => {
  it("is off by default, and showing it adds the section and changes nothing else", async () => {
    await render(tabbed, session());
    expect(section()).toBeNull();
    const byDefault = host.innerHTML;
    act(() => root.unmount());

    show("hidden");
    await render(tabbed, session());
    const hidden = host.innerHTML;
    act(() => root.unmount());

    show("pinned");
    await render(tabbed, session());
    section()!.remove();
    const rest = host.innerHTML;
    // useId numbers its values per root in a page, so only those differ between the three.
    const plain = (html: string) => html.replace(/_r_[0-9a-z]+_/g, "_r_");
    expect(plain(hidden)).toBe(plain(byDefault));
    expect(plain(rest)).toBe(plain(byDefault));
  });

  it("draws each step as the In progress row does, once, between the glance card and the brief", async () => {
    show("pinned");
    await render(tabbed, session());
    expect(host.querySelectorAll('[data-testid="task-agent-steps"]')).toHaveLength(1);
    expect(section()!.dataset.uiPlacement).toBe(TASKS_AGENT_STEPS);
    expect(section()!.querySelector(".tasks-core-section-heading")!.textContent).toBe("Steps · 1/5");
    expect(rows(section()!).map((row) => row.getAttribute("data-overview-plan-step-status")))
      .toEqual(["done", "in_progress", "pending", "skipped", "failed"]);
    expect(rows(section()!).map(saying)).toEqual(rows(await inProgressRow(STEPS)).map(saying));
    // The page is the task already: no button of the tray's row comes with the list.
    expect(section()!.querySelector("button, a")).toBeNull();
    const follows = (a: Element, b: Element) => Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
    expect(follows(host.querySelector('[data-testid="task-glance"]')!, section()!)).toBe(true);
    expect(follows(section()!, host.querySelector("[data-task-story-scene]")!)).toBe(true);
    if (tabbed) expect(follows(section()!, host.querySelector('[role="tablist"]')!)).toBe(true);
  });

  it("stops the step under way once the Agent was interrupted", async () => {
    show("pinned");
    await render(tabbed, session({ status: "idle", state: "idle", turn_error: "The model service stopped answering" }));
    expect(rows(section()!)[1]!.getAttribute("data-overview-plan-step-status")).toBe("interrupted");
    expect(rows(section()!).map(saying)).toEqual(rows(await inProgressRow(STEPS, "interrupted")).map(saying));
  });

  const stoppedOne = { status: "idle", state: "idle", turn_error: "The model service stopped answering" } as const;
  const links = (...ids: string[]) => ({ agents: ids.map((session_id) => ({ machine_id: "m1", session_id, linked_at: AT })) });
  const underWay = () => rows(section()!)[1]!.getAttribute("data-overview-plan-step-status");

  it.each([[["s1", "s2"]], [["s2", "s1"]]])("reads only the lead session: another Agent's interruption is not its own (linked %s)", async (order) => {
    show("pinned");
    // An unread session goes before an idle one, so s1 leads in either order.
    await render(tabbed, [session({ status: "unread", state: "unread" }), session({ session_id: "s2", plan: undefined, ...stoppedOne })], links(...order));
    expect(rows(section()!)).toHaveLength(STEPS.length);
    expect(underWay()).toBe("in_progress");
  });

  it.each([[["s1", "s2"], "interrupted"], [["s2", "s1"], "in_progress"]] as const)("reads only the lead session: of two seen ones the first linked (%s) is %s", async (order, expected) => {
    show("pinned");
    // Both have a checklist; s1 was cut off and s2 was not.
    await render(tabbed, [session(stoppedOne), session({ session_id: "s2", status: "idle", state: "idle" })], links(...order));
    expect(underWay()).toBe(expected);
  });

  it("marks the step under way failed when the task could not start, whatever its session says", async () => {
    show("pinned");
    await render(tabbed, session({ status: "idle", state: "idle" }), { phase: "idle", idle: { reason: "start_failed" }, start_error: "No computer available" } as never);
    expect(underWay()).toBe("failed");
  });

  it("wraps a long step whole, where the In progress row keeps it on one cut line", async () => {
    const long: PlanStep[] = [{ text: "Draft the notes for the mobile apps and the web, with one example for each and a link to every change", status: "failed" }];
    show("pinned");
    await render(tabbed, session({ plan: plan(long) }));
    const words = (row: Element) => row.children[2] as HTMLElement;
    const [here, there] = [words(rows(section()!)[0]!), words(rows(await inProgressRow(long))[0]!)];
    expect([here.classList.contains("truncate"), here.classList.contains("[overflow-wrap:anywhere]"), here.title]).toEqual([false, true, ""]);
    expect([there.classList.contains("truncate"), there.classList.contains("[overflow-wrap:anywhere]"), there.title]).toEqual([true, false, long[0]!.text]);
  });

  it.each<[string, Session | undefined, Partial<TaskDetailsResponse["task"]>]>([
    ["no Agent is linked", undefined, { agents: [] }],
    ["the linked session is gone", undefined, {}],
    ["the session was released", session(), { agents: [{ machine_id: "m1", session_id: "s1", linked_at: AT, released_at: AT }] }],
    ["the Agent reports no plan", session({ plan: undefined }), {}],
    ["an older node sends only the counts", session({ plan: plan(undefined) }), {}],
    ["the checklist is empty", session({ plan: plan([]) }), {}],
  ])("draws nothing when %s", async (_, live, over) => {
    show("pinned");
    await render(tabbed, live, over);
    expect(section()).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${TASKS_AGENT_STEPS}"]`)).toBeNull();
  });
});

describe("a checklist longer than the node sends (12 steps at most)", () => {
  const sent: PlanStep[] = Array.from({ length: 12 }, (_, index) => ({ text: `Step ${index + 9}`, status: index < 11 ? "done" : "in_progress" }));
  const partial = () => section()!.querySelector<HTMLElement>('[data-testid="task-agent-steps-partial"]');

  it.each([
    ["en", "Steps · 19/20", "Showing 12 of 20 steps"],
    ["zh-Hans", "执行步骤 · 19/20", "仅显示 20 步中的 12 步"],
    ["ja", "実行ステップ · 19/20", "全20ステップ中12件を表示"],
  ])("counts the whole of it and says that a part is shown (%s)", async (lang, heading, note) => {
    await initI18n(lang);
    show("pinned");
    await render(false, session({ plan: { done: 19, total: 20, items: sent } }));
    expect(section()!.querySelector(".tasks-core-section-heading")!.firstElementChild!.textContent).toBe(heading);
    expect(partial()!.textContent).toBe(note);
    expect(rows(section()!)).toHaveLength(12);
  });

  it("says nothing more when every step is there, and leaves the In progress row's heading as it was", async () => {
    show("pinned");
    await render(false, session({ plan: { done: 11, total: 12, items: sent } }));
    expect(section()!.querySelector(".tasks-core-section-heading")!.textContent).toBe("Steps · 11/12");
    expect(partial()).toBeNull();
    expect((await inProgressRow(sent)).querySelector("[data-row-steps-heading]")!.textContent).toBe("Steps · 11/12");
  });
});
