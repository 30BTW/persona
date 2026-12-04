// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { loadRoutedItem, resetInboxForTests, useInbox, type InboxItem } from "../../lib/inbox";
import type { Todo } from "../../lib/todos";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { taskID } from "../../lib/task-core-wire";
import { inboxWorkRoster, publishInboxWorkRoster } from "../../test/inbox-work-fixture";
import { InboxDetail } from "./InboxDetail";
import { InboxTaskLinks } from "./InboxTaskLinks";

let todos: Todo[] = [];
vi.mock("../../lib/store", async (original) => {
  const m = await original<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(select: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => select({ ...s, todos })) };
});
vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({ useTranslatePrefs: () => ({ enabled: false }), hubTranslation: () => undefined }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const item: InboxItem = { id: "example:event", source: "example", kind: "dm", account: "example", account_name: "Example", title: "A question", preview: "Please investigate", count: 1,
  agent: { state: "drafted", todo_id: "todo_linked", machine_id: "draft-box", session_id: "draft-processing" } };
const todo: Todo = { id: "todo_linked", title: "Investigate the report", created_at: "", updated_at: "", agents: [
  { machine_id: "worker", session_id: "old", title: "Previous round", linked_at: "" },
  { machine_id: "worker", session_id: "current", title: "Current investigation", linked_at: "" },
], lineage: [{ todo_id: "todo_linked", machine: "worker", session_id: "current", current: true, started: "" }] };
let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  settleRosterDefault();
  todos = [todo];
  history.replaceState(null, "", "/inbox/example%3Aevent");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  resetInboxForTests();
  vi.unstubAllGlobals();
});
const draw = (value = item) => act(() => root.render(<InboxDetail item={value} loaded />));

it("shows the linked task and current business Agent, and both links actually navigate", () => {
  draw();
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links.map((x) => x.textContent)).toEqual(["关联待办Investigate the report", "关联 AgentCurrent investigation"]);
  expect(links[0].getAttribute("href")).toBe("/todos?id=todo_linked");
  expect(links[1].getAttribute("href")).toBe("/s/worker/current");
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).not.toContain("Previous round");
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).not.toContain("draft-processing");
  act(() => links[0].click()); expect(location.pathname + location.search).toBe("/todos?id=todo_linked");
  act(() => links[1].click()); expect(location.pathname).toBe("/s/worker/current");
});

it("keeps the task link while its Agent is starting and never substitutes an old worker", () => {
  todos = [{ ...todo, lineage: [{ todo_id: todo.id, current: true, started: "" }] }];
  draw();
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(1);
});

it("shows every explicitly sourced task and its current Agent after reload, without needing the legacy link", () => {
  todos = [
    { ...todo, inbox_item: item.id },
    { ...todo, id: "todo_second", title: "Check the fix", inbox_item: item.id,
      lineage: [{ todo_id: "todo_second", current: true, machine: "worker", session_id: "verify", agent: "Verification", started: "" }] },
    { ...todo, id: "unrelated", title: "Unrelated work" },
    { ...todo, id: "other_item", inbox_item: "other:event", title: "Another item" },
    { ...todo, id: "other_manager", manager: "other", inbox_item: item.id, title: "Another manager" },
  ];
  draw({ ...item, agent: undefined });
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links.map((x) => x.getAttribute("href"))).toEqual([
    "/todos?id=todo_linked", "/s/worker/current", "/todos?id=todo_second", "/s/worker/verify",
  ]);
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).not.toMatch(/Unrelated|Another|Previous|draft-processing/);
  act(() => root.unmount());
  root = createRoot(host);
  draw({ ...item, agent: undefined });
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(4);
  act(() => host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")[3].click());
  expect(location.pathname).toBe("/s/worker/verify");
});

it("deduplicates the legacy task link and follows its replacement worker", () => {
  todos = [{ ...todo, inbox_item: item.id, lineage: [
    { todo_id: todo.id, machine: "worker", session_id: "current", current: false, started: "" },
    { todo_id: todo.id, machine: "worker", session_id: "replacement", agent: "Replacement", current: true, started: "" },
  ] }];
  draw();
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links.map((x) => x.getAttribute("href"))).toEqual(["/todos?id=todo_linked", "/s/worker/replacement"]);
});

it("keeps source-only relationships scoped to the item's manager", () => {
  todos = [{ ...todo, inbox_item: item.id, manager: "other" }];
  draw({ ...item, agent: undefined });
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
  draw({ ...item, manager: "other", agent: undefined });
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(2);
});

it("uses active workers on an older hub without lineage, excluding released and failed Agents", () => {
  todos = [{ ...todo, lineage: undefined, agents: [todo.agents![1], { ...todo.agents![0], released_at: "2026-01-01" }, { ...todo.agents![0], session_id: "failed", start_error: "Unavailable" }] }];
  draw();
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(2);
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).toContain("Current investigation");
});

it("never borrows another manager's same-ID task, and updates when a link is cleared", () => {
  todos = [{ ...todo, manager: "other" }];
  draw();
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).toBe("关联待办todo_linked");
  draw({ ...item, agent: { state: "skipped" } });
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
});

it("also shows task links above the event body", () => {
  draw({ ...item, status: "action", recap: "Investigating" });
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(2);
});

it("renders compact auto-forward badge, linked to-do fallback title, and fallback reason", () => {
  todos = [];
  draw({
    ...item,
    agent: undefined,
    todo_forward: {
      todo_id: "todo_fwd_1",
      todo_title: "Fix PR #42",
      canonical_url: "https://github.com/example/repo/pull/42",
      match_kind: "pull_request",
      status: "fallback",
      reason: "machine box is offline",
      forwarded_at: "2026-11-21T12:00:00Z",
    },
  });
  const badge = host.querySelector("[data-inbox-todo-forward='fallback']");
  expect(badge).not.toBeNull();
  expect(badge?.textContent).toContain("machine box is offline");
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links).toHaveLength(1);
  expect(links[0].getAttribute("href")).toBe("/todos?id=todo_fwd_1");
  expect(links[0].textContent).toContain("Fix PR #42");
});

it("prefers the manager's projection and distinguishes task links, following and personal to-dos", () => {
  publishInboxWorkRoster();
  draw({
    ...item,
    linked_tasks: [
      { id: taskID("task-followed"), title: "Follow the release", phase: "working", via: "entity", binding_id: "binding", following: true },
      { id: taskID("task-reported"), title: "Review the report", phase: "idle", via: "forward" },
    ],
    linked_personal_todos: [{ id: "todo-personal", title: "Save the notes", done: false }],
  });

  const section = host.querySelector("[data-inbox-task-links]")!;
  expect([...section.querySelectorAll("a")].map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
    ["关联任务Follow the release", "/tasks/task-followed?manager=assistant"],
    ["关联任务Review the report", "/tasks/task-reported?manager=assistant"],
    ["已加入待办Save the notes", "/personal-todos/items/todo-personal?manager=assistant"],
  ]);
  expect(section.textContent).toContain("持续跟进中");
  expect([...section.querySelectorAll("button")].map((x) => x.textContent)).toEqual(["停止跟进"]);
  expect(section.textContent).not.toMatch(/Current investigation|Investigate the report/);
});

it("keeps an existing personal to-do readable when its assistant disables the module", () => {
  publishInboxWorkRoster();
  draw({ ...item, manager: "work", linked_personal_todos: [{ id: "todo-personal", title: "Save the notes", done: true }] });
  const section = host.querySelector("[data-inbox-task-links]")!;
  expect(section.textContent).toBe("已加入待办Save the notes");
  expect(section.querySelector("a")).toBeNull();
});

it("routes legacy agent and forwarding links to Tasks when the older manager advertises the Task Kernel", () => {
  publishInboxWorkRoster();
  draw({ ...item, manager: "older", todo_forward: { todo_id: "forwarded", todo_title: "A forwarded task", status: "forwarded" } });
  expect([...host.querySelectorAll("[data-inbox-task-links] a")].map((a) => a.getAttribute("href"))).toEqual([
    "/tasks/todo_linked?manager=older", "/tasks/forwarded?manager=older",
  ]);
  draw({ ...item, manager: "older", linked_tasks: [] });
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
});

it("unlinks static and entity associations on the owning assistant and refreshes a history item", async () => {
  const current: InboxItem = {
    ...item, manager: "work", agent: undefined, done_at: "2026-01-01T00:00:00Z",
    linked_tasks: [
      { id: taskID("static"), title: "Static association", phase: "idle", via: "link" },
      { id: taskID("entity"), title: "Entity association", phase: "working", via: "entity", binding_id: "binding/2", following: true },
    ],
  };
  const requests: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const path = new URL(input, location.origin).pathname;
    if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
    requests.push(`${init?.method ?? "GET"} ${path} ${new Headers(init?.headers).get("X-Persona-Manager")}`);
    if (init?.method === "DELETE") {
      if (path.includes("/tasks/")) current.linked_tasks = current.linked_tasks?.filter((link) => !path.includes(`/tasks/${link.id}/`));
      return new Response(null, { status: 204 });
    }
    return Response.json({ ...current, manager: undefined, linked_tasks: current.linked_tasks?.length ? current.linked_tasks : undefined });
  }));
  publishInboxWorkRoster();
  function HistoricalLinks() {
    const row = useInbox((s) => s.history[0]);
    return row ? <InboxTaskLinks item={row} /> : null;
  }
  await act(async () => loadRoutedItem(current.id, current.manager));
  await act(async () => root.render(<HistoricalLinks />));
  const press = async (label: string) => {
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent === label)!;
    await act(async () => button.click());
  };
  requests.length = 0;
  await press("解除关联");
  expect(host.textContent).not.toContain("Static association");
  expect(host.textContent).toContain("Entity association");
  await press("停止跟进");
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
  expect(requests).toEqual([
    "DELETE /api/v1/tasks/static/inbox-items/example%3Aevent work",
    "GET /api/v1/inbox/example:event work",
    "DELETE /api/v1/assistant/external-source-bindings/binding%2F2 work",
    "DELETE /api/v1/tasks/entity/inbox-items/example%3Aevent work",
    "GET /api/v1/inbox/example:event work",
  ]);
});
