// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { moduleById, moduleFeature, registerModule } from "../../core/module-host";
import { resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { resetPersonalTodoSectionCacheForTests } from "../../lib/inbox-work";
import { chooseManager, settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { taskID, taskManagerID } from "../../lib/task-core-wire";
import { inboxWorkRoster, publishInboxWorkRoster } from "../../test/inbox-work-fixture";
import { Toasts } from "../../ui/atoms";
import { InboxCreateTaskDialog } from "./InboxCreateTaskDialog";
import { InboxDetail } from "./InboxDetail";
import { InboxLinkTaskDialog } from "./InboxLinkTaskDialog";
import { InboxList } from "./InboxList";
import { closeInboxTaskDialogs, InboxTaskDialogsHost } from "./InboxTaskDialogsHost";
import { dueMenu, TodoDialog } from "./InboxTodoDialog";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({ useTranslatePrefs: () => ({ enabled: false }), hubTranslation: () => undefined }));
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return {
    ...m,
    useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface RecordedCall {
  method: string;
  path: string;
  manager: string | null;
  body?: unknown;
}

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const desc = Object.getOwnPropertyDescriptor(proto, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

function setSelectValue(el: HTMLSelectElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const prItem: InboxItem = {
  id: "github:nwverse/persona#22810",
  manager: "assistant",
  source: "github",
  kind: "mention",
  account: "github",
  account_name: "GitHub",
  title: "Fix Inbox task linking UI",
  preview: "CI passed on PR #22810",
  summary: "PR #22810 ready for final UI review",
  count: 1,
  version: "v-pr-1",
  tier: "action",
  linked_tasks: [
    { id: taskID("task_existing_1"), title: "Existing linked task", phase: "working", via: "link" },
  ],
  external_entities: [
    {
      ref: {
        provider: "github",
        channel: "github.com",
        container: { kind: "repository", id: "nwverse/persona" },
        item: { kind: "pull_request", id: "22810" },
      },
      kind: "pull_request",
      label: "nwverse/persona#22810",
      default_bind: true,
      delivery_route: "agent_if_live",
    },
  ],
};

const chatItem: InboxItem = {
  id: "lark:oc_team:1001",
  manager: "assistant",
  source: "lark",
  kind: "group",
  account: "feishu",
  account_name: "Lark",
  title: "Release sync group",
  where: "Release sync",
  preview: "Can we push the release to Thursday?",
  summary: "Team asks whether to shift release date to Thursday.",
  count: 2,
  version: "v-chat-1",
  tier: "action",
  external_entities: [
    {
      ref: {
        provider: "lark",
        container: { kind: "chat", id: "oc_team" },
      },
      kind: "chat",
      label: "Release sync",
      default_bind: false,
      delivery_route: "supervisor_first",
    },
  ],
};

let host: HTMLDivElement;
let root: Root;

function publishWorkspaceRoster(workspaceOn = true) {
  publishInboxWorkRoster();
  if (!moduleById("task-workspace")) {
    registerModule({
      id: "task-workspace",
      feature: moduleFeature("task-workspace"),
      title: () => "Task Workspace",
      description: () => "",
      load: async () => ({}),
    });
  }
  setRoster({
    ...inboxWorkRoster,
    managers: inboxWorkRoster.managers.map((m) =>
      m.id === "assistant"
        ? {
            ...m,
            module_features: workspaceOn
              ? ["modules", "module.personal-todos", "module.task-workspace"]
              : ["modules", "module.personal-todos"],
          }
        : m,
    ),
  });
}

beforeEach(() => {
  localStorage.clear();
  resetPersonalTodoSectionCacheForTests();
  resetInboxForTests();
  closeInboxTaskDialogs();
  settleRosterDefault();
  history.replaceState(null, "", "/inbox");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closeInboxTaskDialogs();
  chooseManager(null);
  setRoster(null);
  resetInboxForTests();
  resetPersonalTodoSectionCacheForTests();
  localStorage.clear();
  vi.unstubAllGlobals();
});

describe("Inbox dual header actions, list entries, and personal to-do sections (#22810 P4-20d)", () => {
  it("shows parallel Link task and Add to to-dos buttons on InboxDetail and hides Add to to-dos when personal-todos is off", async () => {
    publishWorkspaceRoster(true);

    // Home assistant: both tasks_inbox_v1 and personal-todos enabled
    act(() => root.render(<InboxDetail item={prItem} loaded />));
    await flush();
    const linkBtn = host.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-trigger"]');
    const todoBtn = host.querySelector<HTMLButtonElement>('[data-testid="inbox-add-todo-trigger"]');
    expect(linkBtn).not.toBeNull();
    expect(todoBtn).not.toBeNull();

    // Open Link task dropdown -> shows both options
    act(() => linkBtn!.click());
    await flush();
    const menuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent?.trim());
    expect(menuItems).toContain("关联已有任务…");
    expect(menuItems).toContain("新建任务…");

    // Work assistant: tasks_inbox_v1 ON, personal-todos OFF -> keeps Link task, hides Add to to-dos
    act(() => root.render(<InboxDetail item={{ ...prItem, manager: "work" }} loaded />));
    await flush();
    expect(host.querySelector('[data-testid="inbox-link-task-trigger"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="inbox-add-todo-trigger"]')).toBeNull();

    // Older assistant: tasks_inbox_v1 OFF -> hides Link task
    act(() => root.render(<InboxDetail item={{ ...prItem, manager: "older" }} loaded />));
    await flush();
    expect(host.querySelector('[data-testid="inbox-link-task-trigger"]')).toBeNull();
  });

  it("exposes Link task in InboxList row hover actions, context menu, and bulk toolbar", async () => {
    publishWorkspaceRoster(true);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string) => {
        const path = new URL(input, location.origin).pathname;
        if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
        if (path === "/api/v1/mail/accounts") return Response.json({ accounts: [] });
        if (path.startsWith("/api/v1/inbox")) return Response.json({ items: [prItem, chatItem] });
        return Response.json({});
      }),
    );

    act(() => root.render(<InboxList />));
    await flush();
    const row = host.querySelector<HTMLElement>(`[data-item="${prItem.id}"]`);
    expect(row).not.toBeNull();
    expect(row?.querySelector('[data-row-action="task"]')).not.toBeNull();

    // Right-click context menu contains both task linking items
    act(() => {
      row!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 }));
    });
    await flush();
    const rowMenuText = document.querySelector('[role="menu"]')?.textContent ?? "";
    expect(rowMenuText).toContain("关联已有任务…");
    expect(rowMenuText).toContain("新建任务…");

    // Bulk selection toolbar shows Link task dropdown when selected items support tasks_inbox_v1
    act(() => root.render(<InboxList picked={new Set([`${prItem.manager}\u0000${prItem.id}`])} />));
    await flush();
    expect(host.querySelector('[data-testid="inbox-bulk-link-task"]')).not.toBeNull();
  });

  it("supports Personal To-dos section selection in TodoDialog and dueMenu while keeping Undo", async () => {
    publishWorkspaceRoster(true);
    localStorage.setItem("persona.personal-todos.sections.assistant", JSON.stringify(["Errands"]));
    const calls: RecordedCall[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const path = new URL(input, location.origin).pathname;
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ method: init?.method ?? "GET", path, manager: new Headers(init?.headers).get("X-Persona-Manager"), body });
        if (path === "/api/v1/modules/personal-todos/items") {
          return Response.json({ items: [{ id: "pt1", section: "Reading" }, { id: "pt2", section: "Errands" }] });
        }
        if (path === "/api/v1/inbox/todo") {
          return Response.json({
            changed: [{ ...chatItem, done_at: "2026-12-05T00:00:00Z", done_by: "todo" }],
            todos: [{ item: { id: chatItem.id }, todo: { id: "pt_new" } }],
            undo: { items: [{ id: chatItem.id, todo_id: "pt_new" }] },
          });
        }
        if (path === "/api/v1/inbox/todo/undo") {
          return Response.json({ changed: [chatItem] });
        }
        return Response.json({});
      }),
    );

    // dueMenu includes section submenu when personalTodos is on
    const menuWithSections = dueMenu([chatItem], { personalTodos: true });
    expect(menuWithSections.some((m) => m.key === "section" && Array.isArray(m.children) && m.children.some((c) => c.label === "Errands"))).toBe(true);

    const onClose = vi.fn();
    act(() => {
      root.render(
        <>
          <TodoDialog items={[chatItem]} onClose={onClose} />
          <Toasts />
        </>,
      );
    });
    await flush();

    const chips = [...document.querySelectorAll<HTMLButtonElement>('[data-testid="todo-section-chip"]')];
    expect(chips.map((c) => c.textContent?.trim())).toEqual(["Errands", "Reading"]);
    // Pick "Reading"
    act(() => chips[1]!.click());
    await flush();
    const addBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "添加")!;
    await act(async () => addBtn.click());
    await flush();

    const postCall = calls.find((c) => c.path === "/api/v1/inbox/todo");
    expect(postCall?.body).toMatchObject({ section: "Reading" });
    expect(onClose).toHaveBeenCalled();

    // Toast Undo button calls /inbox/todo/undo
    const undoBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "撤销");
    expect(undoBtn).toBeDefined();
    await act(async () => undoBtn!.click());
    await flush();
    expect(calls.some((c) => c.path === "/api/v1/inbox/todo/undo")).toBe(true);
  });
});

describe("InboxLinkTaskDialog (#22810 P4-20d)", () => {
  const activeTasks = [
    { id: taskID("task_existing_1"), manager: taskManagerID("assistant"), title: "Existing linked task", phase: "working", updated_at: "2026-12-05T00:00:00Z" },
    { id: taskID("task_target_2"), manager: taskManagerID("assistant"), title: "Ship release checklist", phase: "needs_you", updated_at: "2026-12-05T00:00:00Z" },
  ];

  it("defaults PR/Issue items to continuous entity follow-up with agent_if_live hint and supports Undo", async () => {
    publishWorkspaceRoster(true);
    const calls: RecordedCall[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const path = new URL(input, location.origin).pathname;
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ method: init?.method ?? "GET", path, manager: new Headers(init?.headers).get("X-Persona-Manager"), body });
        if (path === "/api/v1/tasks") return Response.json({ tasks: activeTasks, counts: { open: 2, closed: 0, needs_you: 1 } });
        if (path === "/api/v1/tasks/task_target_2/inbox-entity-binding") {
          return Response.json({ binding: { id: "bind_1" }, link: { id: "link_b1" } });
        }
        if (path === "/api/v1/tasks/task_target_2/inbox-items") {
          return Response.json({
            links: [{ id: "link_1" }],
            changed: [prItem.id],
            undo: { items: [{ id: prItem.id, version: "v-pr-1", archive_id: "arch_1" }] },
          });
        }
        if (path === "/api/v1/tasks/task_target_2/inbox-items/undo") {
          return Response.json({ changed: [prItem.id] });
        }
        if (path.startsWith("/api/v1/inbox/")) {
          return Response.json({ ...prItem, done_at: "2026-12-05T01:00:00Z" });
        }
        return Response.json({});
      }),
    );

    const onClose = vi.fn();
    act(() => {
      root.render(
        <>
          <InboxLinkTaskDialog open items={[prItem]} onClose={onClose} />
          <Toasts />
        </>,
      );
    });
    await flush();

    // Already linked badge shown on task_existing_1
    const options = [...document.querySelectorAll<HTMLButtonElement>('[data-testid="inbox-link-task-option"]')];
    expect(options).toHaveLength(2);
    expect(options[0]!.textContent).toContain("已关联");

    // Default mode for PR (default_bind === true) is entity follow-up
    expect(document.querySelector('[data-testid="inbox-link-mode-entity"]')?.getAttribute("aria-checked")).toBe("true");
    const routeHint = document.querySelector('[data-testid="inbox-link-route-hint"]');
    expect(routeHint?.getAttribute("data-delivery-route")).toBe("agent_if_live");
    expect(routeHint?.textContent).toContain("任务 Agent 在线时直接入队同步");
    // forward_once hidden in entity mode; mark_done checked by default
    expect(document.querySelector('[data-testid="inbox-link-forward-once"]')).toBeNull();
    expect(document.querySelector<HTMLInputElement>('[data-testid="inbox-link-mark-done"]')?.checked).toBe(true);

    // Search narrows task list, select task_target_2, submit
    const search = document.querySelector<HTMLInputElement>('[data-testid="inbox-link-task-search"]')!;
    act(() => setInputValue(search, "Ship"));
    await flush();
    const filtered = document.querySelectorAll<HTMLButtonElement>('[data-testid="inbox-link-task-option"]');
    expect(filtered).toHaveLength(1);
    act(() => filtered[0]!.click());
    await flush();

    const submitBtn = document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-submit"]')!;
    await act(async () => submitBtn.click());
    await flush();

    expect(calls.some((c) => c.method === "POST" && c.path === "/api/v1/tasks/task_target_2/inbox-entity-binding")).toBe(true);
    const linkCall = calls.find((c) => c.method === "POST" && c.path === "/api/v1/tasks/task_target_2/inbox-items");
    expect(linkCall?.body).toEqual({
      items: [{ id: prItem.id, version: prItem.version }],
      mark_done: true,
      forward_once: false,
    });
    expect(onClose).toHaveBeenCalled();

    // Undo button in toast triggers undoTaskInboxFiling
    const undoBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "撤销");
    expect(undoBtn).toBeDefined();
    await act(async () => undoBtn!.click());
    await flush();
    expect(calls.some((c) => c.method === "POST" && c.path === "/api/v1/tasks/task_target_2/inbox-items/undo")).toBe(true);
  });

  it("defaults Feishu group items to static snapshot and shows supervisor_first three-gate hint when switching to entity follow-up", async () => {
    publishWorkspaceRoster(true);
    const calls: RecordedCall[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const path = new URL(input, location.origin).pathname;
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ method: init?.method ?? "GET", path, manager: new Headers(init?.headers).get("X-Persona-Manager"), body });
        if (path === "/api/v1/tasks") return Response.json({ tasks: activeTasks, counts: { open: 2, closed: 0, needs_you: 1 } });
        if (path === "/api/v1/tasks/task_target_2/inbox-items") return Response.json({ links: [{ id: "link_2" }] });
        if (path.startsWith("/api/v1/inbox/")) return Response.json(chatItem);
        return Response.json({});
      }),
    );

    act(() => root.render(<InboxLinkTaskDialog open items={[chatItem]} onClose={() => {}} />));
    await flush();

    // Default mode is static snapshot for chat (default_bind === false)
    expect(document.querySelector('[data-testid="inbox-link-mode-static"]')?.getAttribute("aria-checked")).toBe("true");
    const forwardBox = document.querySelector<HTMLInputElement>('[data-testid="inbox-link-forward-once"]')!;
    expect(forwardBox).not.toBeNull();
    expect(forwardBox.checked).toBe(false);

    // Switch to entity follow-up -> shows supervisor_first three-gate explanation
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-mode-entity"]')!.click());
    await flush();
    const hint = document.querySelector('[data-testid="inbox-link-route-hint"]');
    expect(hint?.getAttribute("data-delivery-route")).toBe("supervisor_first");
    expect(hint?.textContent).toContain("先经收件箱分拣滤噪");
    expect(hint?.textContent).toContain("独立评估合理性与范围边界");
    expect(document.querySelector('[data-testid="inbox-link-forward-once"]')).toBeNull();

    // Switch back to static, check forward_once, submit
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-mode-static"]')!.click());
    await flush();
    act(() => document.querySelector<HTMLInputElement>('[data-testid="inbox-link-forward-once"]')!.click());
    act(() => document.querySelectorAll<HTMLButtonElement>('[data-testid="inbox-link-task-option"]')[1]!.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-submit"]')!.click());
    await flush();

    const linkCall = calls.find((c) => c.method === "POST" && c.path === "/api/v1/tasks/task_target_2/inbox-items");
    expect(linkCall?.body).toEqual({
      items: [{ id: chatItem.id, version: chatItem.version }],
      mark_done: true,
      forward_once: true,
    });
  });

  it("forces static snapshot mode for multi-select batch linking", async () => {
    publishWorkspaceRoster(true);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string) => {
        const path = new URL(input, location.origin).pathname;
        if (path === "/api/v1/tasks") return Response.json({ tasks: activeTasks, counts: { open: 2, closed: 0, needs_you: 1 } });
        return Response.json({});
      }),
    );

    act(() => root.render(<InboxLinkTaskDialog open items={[prItem, chatItem]} onClose={() => {}} />));
    await flush();
    expect(document.querySelector('[data-testid="inbox-link-batch-notice"]')?.textContent).toContain("2");
    expect(document.querySelector('[data-testid="inbox-link-mode-section"]')).toBeNull();
  });
});

describe("InboxCreateTaskDialog (#22810 P4-20d)", () => {
  it("prefills title/notes, exposes optional task-workspace placement and entity follow-up, and opens /tasks/:id from toast", async () => {
    publishWorkspaceRoster(true);
    const calls: RecordedCall[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const path = new URL(input, location.origin).pathname;
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ method: init?.method ?? "GET", path, manager: new Headers(init?.headers).get("X-Persona-Manager"), body });
        if (path === "/api/v1/modules/task-workspace/directions") {
          return Response.json({ directions: [{ id: "dir_release", name: "Release Train" }] });
        }
        if (path === "/api/v1/tasks") {
          return Response.json({
            tasks: [{ id: taskID("task_parent_1"), manager: taskManagerID("assistant"), title: "Epic: Inbox v2", phase: "working", updated_at: "" }],
            counts: { open: 1, closed: 0, needs_you: 0 },
          });
        }
        if (path === "/api/v1/tasks/from-inbox") {
          return Response.json({
            task: { id: "todo_created_99", manager: "assistant", title: "Fix Inbox task linking UI", notes: "PR #22810", created_at: "", updated_at: "", quiet: false },
            links: [{ id: "link_new" }],
            undo: { items: [{ id: prItem.id, version: prItem.version, archive_id: "arch_new" }] },
          });
        }
        if (path.startsWith("/api/v1/inbox/")) return Response.json(prItem);
        return Response.json({});
      }),
    );

    const onClose = vi.fn();
    act(() => {
      root.render(
        <>
          <InboxCreateTaskDialog open items={[prItem]} onClose={onClose} />
          <Toasts />
        </>,
      );
    });
    await flush();

    expect(document.querySelector<HTMLInputElement>('[data-testid="inbox-create-task-title"]')?.value).toBe("Fix Inbox task linking UI");
    expect(document.querySelector<HTMLTextAreaElement>('[data-testid="inbox-create-task-notes"]')?.value).toBe("PR #22810 ready for final UI review");
    expect(document.querySelector('[data-testid="inbox-create-task-placement"]')).not.toBeNull();
    expect(document.querySelector<HTMLInputElement>('[data-testid="inbox-create-bind-entity"]')?.checked).toBe(true);
    expect(document.querySelector('[data-testid="inbox-create-route-hint"]')?.getAttribute("data-delivery-route")).toBe("agent_if_live");

    // Pick optional direction & parent task
    act(() => setSelectValue(document.querySelector<HTMLSelectElement>('[data-testid="inbox-create-task-direction"]')!, "dir_release"));
    act(() => setSelectValue(document.querySelector<HTMLSelectElement>('[data-testid="inbox-create-task-parent"]')!, "task_parent_1"));
    await flush();

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="inbox-create-task-submit"]')!.click());
    await flush();

    const createCall = calls.find((c) => c.method === "POST" && c.path === "/api/v1/tasks/from-inbox");
    expect(createCall?.body).toEqual({
      items: [{ id: prItem.id, version: prItem.version }],
      title: "Fix Inbox task linking UI",
      notes: "PR #22810 ready for final UI review",
      direction_id: "dir_release",
      part_of: "task_parent_1",
      mark_done: true,
      bind_entity: prItem.external_entities![0]!.ref,
    });
    expect(onClose).toHaveBeenCalled();

    // Toast offers direct link to /tasks/todo_created_99
    const openBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "查看任务");
    expect(openBtn).toBeDefined();
    act(() => openBtn!.click());
    expect(location.pathname).toBe("/tasks/todo_created_99");
  });

  it("hides workspace placement when task-workspace is disabled", async () => {
    publishWorkspaceRoster(false);
    act(() => root.render(<InboxCreateTaskDialog open items={[chatItem]} onClose={() => {}} />));
    await flush();
    expect(document.querySelector('[data-testid="inbox-create-task-placement"]')).toBeNull();
    expect(document.querySelector<HTMLInputElement>('[data-testid="inbox-create-bind-entity"]')?.checked).toBe(false);
  });

  it("keeps InboxTaskDialogsHost lazy until opened", () => {
    act(() => root.render(<InboxTaskDialogsHost />));
    expect(document.querySelector('[data-testid="inbox-link-task-dialog"]')).toBeNull();
    expect(document.querySelector('[data-testid="inbox-create-task-dialog"]')).toBeNull();
  });
});
