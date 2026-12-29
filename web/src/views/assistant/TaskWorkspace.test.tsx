// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { PlanTask, TaskPlan, TaskWorkspace } from "../../lib/feed";
import { TaskWorkspaceLine, workspaceMode } from "./TaskWorkspace";
import { noteConversation, resetManagerChoice } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { loadPages } from "../../lib/lazy-page";

const startPlan = vi.fn(async (..._args: unknown[]) => {});
vi.mock("../../lib/feed-actions", async (orig) => ({
  ...(await orig<typeof import("../../lib/feed-actions")>()),
  startPlan: (...args: unknown[]) => startPlan(...args),
}));
const { PlanCard } = await import("./Tasks");
beforeAll(() => loadPages(), 60_000);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
let requests: { path: string; body: { tasks: Partial<PlanTask>[] }; manager: string | null }[];
const task: PlanTask = { title: "Fix login", prompt: "Fix login", machine: "box", cwd: "/code/app", workspace: "new",
  workspace_resolved: { machine: "box", path: "/wt/app/task-todo_example", branch: "task/todo_example" } };
const plan: TaskPlan = { id: "p-workspace", state: "open", conversation: "workspace-chat", tasks: [task] };
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const tick = async () => { await act(async () => vi.advanceTimersByTime(250)); await flush(); };
const choose = async (value: string) => {
  const select = host.querySelector<HTMLSelectElement>("[data-task-workspace-editor] select")!;
  await act(async () => { select.value = value; select.dispatchEvent(new Event("change", { bubbles: true })); });
  await tick();
};
const click = async (label: string) => {
  await act(async () => [...host.querySelectorAll("button")].find((b) => b.textContent === label)!.click());
  await flush();
};
const sent = () => startPlan.mock.calls.at(-1)?.[2] as Partial<PlanTask>[] | undefined;
beforeEach(() => {
  vi.useFakeTimers();
  startPlan.mockClear();
  requests = [];
  resetManagerChoice();
  noteConversation("workspace-chat", "work");
  Object.assign(getState(), { machines: [{ id: "box", name: "Box" }], features: [] });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    if (path.includes("/workspaces")) return new Response(JSON.stringify({ workspaces: [
      { id: "ws-one", machine_id: "box", title: "Login", cwd: "/code/other", branch: "fix/login", available: true },
      { id: "ws-deleted", machine_id: "box", title: "Removed project", cwd: "/code/removed", available: false },
      { id: "ws-other-machine", machine_id: "other", title: "Other machine", cwd: "/wrong", available: true },
    ] }));
    const body = JSON.parse(String(init?.body));
    requests.push({ path, body, manager: new Headers(init?.headers).get("X-Persona-Manager") });
    const edit = body.tasks[0];
    const selected = edit.workspace;
    const resolved = selected === "none" ? edit.cwd : selected === "new" ? "/wt/app/task-todo_example"
      : typeof selected === "object" && selected && "existing" in selected ? (selected.existing === "ws-one" ? "/code/other" : selected.existing)
      : selected === "scratch" ? "/tmp/scratch-example" : "/wt/app/custom-branch";
    return new Response(JSON.stringify({ plan: { ...plan, tasks: [{ ...task, ...edit, workspace_resolved: { machine: edit.machine, path: resolved } }] } }));
  }));
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove(); resetManagerChoice(); vi.useRealTimers(); vi.unstubAllGlobals();
});
async function render(value = plan) { await act(async () => root.render(<PlanCard plan={value} />)); await tick(); }

it("shows the engine preview and sends each new/existing/none choice on Start", async () => {
  await render();
  expect(host.querySelector("[data-workspace-path]")?.textContent).toBe("/wt/app/task-todo_example");
  await choose("existing");
  expect(host.querySelector("[data-workspace-path]")?.textContent).toBe("/code/app");
  expect(host.textContent).not.toContain("Other machine");
  expect(host.textContent).not.toContain("Removed project");
  await click(t("assistant-tasks.plan_start"));
  expect(sent()?.[0].workspace).toEqual({ existing: "/code/app" });
  await choose("none");
  await click(t("assistant-tasks.plan_start"));
  expect(sent()?.[0].workspace).toBe("none");
  await choose("new");
  await click(t("assistant-tasks.plan_start"));
  expect(sent()?.[0].workspace).toBe("new");
  expect(sent()?.[0]).not.toHaveProperty("workspace_resolved");
  expect(requests.every((r) => r.manager === "work")).toBe(true);
  expect(requests.every((r) => r.path.endsWith("/workspace-preview"))).toBe(true);
});

it("selects a machine-local existing workspace ID and shows its resolved absolute path", async () => {
  await render();
  await choose("existing");
  const select = host.querySelector<HTMLSelectElement>(`select[aria-label="${t("assistant-tasks.workspace_select")}"]`)!;
  await act(async () => { select.value = "ws-one"; select.dispatchEvent(new Event("change", { bubbles: true })); });
  await tick();
  expect(host.querySelector("[data-workspace-path]")?.textContent).toBe("/code/other");
  await click(t("assistant-tasks.plan_start"));
  expect(sent()?.[0].workspace).toEqual({ existing: "ws-one" });
});

it("keeps the card's policy when opening Edit and submits it with the other edits", async () => {
  await render();
  await choose("none");
  await click(t("assistant-tasks.plan_edit"));
  const select = document.querySelector<HTMLSelectElement>('[role="dialog"] [data-task-workspace-editor] select')!;
  expect(select.value).toBe("none");
  await act(async () => [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent === t("assistant-tasks.plan_start"))!.click());
  await flush();
  expect(sent()?.[0].workspace).toBe("none");
});

it("shows the actual path on a started plan without editable controls", async () => {
  await render({ ...plan, state: "started", tasks: [{ ...task, cwd: "/engine/actual", workspace_resolved: { machine: "box", path: "/engine/actual", created: true } }] });
  expect(host.querySelector("[data-task-workspace]")?.textContent).toContain("/engine/actual");
  expect(host.querySelector("select")).toBeNull();
});

it("classifies all server workspace policy modes and guards unknown values", () => {
  expect(workspaceMode(undefined)).toBe("none");
  expect(workspaceMode("new")).toBe("new");
  expect(workspaceMode({ new: { branch: "feat/example" } })).toBe("new");
  expect(workspaceMode({ existing: "/code/app" })).toBe("existing");
  expect(workspaceMode({ existing: "/code/app", queue: true })).toBe("existing");
  expect(workspaceMode("none")).toBe("none");
  expect(workspaceMode({ none: true })).toBe("none");
  expect(workspaceMode("scratch")).toBe("scratch");
  expect(workspaceMode({ scratch: true })).toBe("scratch");
  expect(workspaceMode({ backend: { operation_id: "op-example" } })).toBe("backend");
  expect(workspaceMode({ container: { selected_repo_ids: ["repo-a"] } })).toBe("container");
  expect(workspaceMode({ mode: "space", space: "demo" })).toBe("space");
  expect(workspaceMode("future_mode" as TaskWorkspace)).toBe("none");
  expect(workspaceMode("toString" as TaskWorkspace)).toBe("none");
});

it("renders localized labels for all workspace modes across en, zh-Hans, and ja without leaking raw i18n keys", async () => {
  const cases: { workspace: TaskWorkspace; key: string; path: string }[] = [
    { workspace: "new", key: "assistant-tasks.workspace_new", path: "/wt/app/task-1" },
    { workspace: { existing: "/code/app" }, key: "assistant-tasks.workspace_existing", path: "/code/app" },
    { workspace: "none", key: "assistant-tasks.workspace_none", path: "/code/app" },
    { workspace: "scratch", key: "assistant-tasks.workspace_scratch", path: "/tmp/scratch-example" },
    { workspace: { scratch: true }, key: "assistant-tasks.workspace_scratch", path: "/tmp/scratch-shorthand" },
    { workspace: { backend: { operation_id: "op-example" } }, key: "assistant-tasks.workspace_backend", path: "/managed/op-example" },
    { workspace: { container: { selected_repo_ids: ["repo-a"] } }, key: "assistant-tasks.workspace_container", path: "/managed/multi-repo" },
    { workspace: { mode: "space", space: "demo" }, key: "assistant-tasks.workspace_space", path: "/spaces/demo/work" },
  ];
  try {
    for (const lang of ["en", "zh-Hans", "ja"] as const) {
      await initI18n(lang);
      for (const { workspace, key, path } of cases) {
        const lineTask: PlanTask = { ...task, cwd: path, workspace, workspace_resolved: { machine: "box", path } };
        await act(async () => root.render(<TaskWorkspaceLine task={lineTask} />));
        const text = host.querySelector("[data-task-workspace]")?.textContent ?? "";
        const label = t(key);
        expect(label, `${lang} ${key}`).not.toBe(key);
        expect(text).toBe(`${t("assistant-tasks.workspace")} · ${label} · ${path}`);
        expect(text).not.toContain("assistant-tasks.");
      }

      // Unknown future workspace strings omit the mode segment rather than leaking a raw key or mislabeling as "none".
      const unknownTask: PlanTask = {
        ...task,
        cwd: "/tmp/future",
        workspace: "future_mode" as TaskWorkspace,
        workspace_resolved: { machine: "box", path: "/tmp/future" },
      };
      await act(async () => root.render(<TaskWorkspaceLine task={unknownTask} />));
      const unknownText = host.querySelector("[data-task-workspace]")?.textContent ?? "";
      expect(unknownText).toBe(`${t("assistant-tasks.workspace")} · /tmp/future`);
      expect(unknownText).not.toContain("assistant-tasks.");
      expect(unknownText).not.toContain(t("assistant-tasks.workspace_none"));

      // Empty path omits trailing separator.
      const emptyPathTask: PlanTask = { ...task, cwd: "", workspace: "scratch", workspace_resolved: undefined };
      await act(async () => root.render(<TaskWorkspaceLine task={emptyPathTask} />));
      expect(host.querySelector("[data-task-workspace]")?.textContent).toBe(
        `${t("assistant-tasks.workspace")} · ${t("assistant-tasks.workspace_scratch")}`,
      );
    }
  } finally {
    await initI18n("zh-Hans");
  }
});

it("renders localized read-only workspace summaries for scratch, backend, container, and space on open plans without editable controls", async () => {
  const modeCases: { workspace: TaskWorkspace; key: string; path: string }[] = [
    { workspace: "scratch", key: "assistant-tasks.workspace_scratch", path: "/tmp/scratch-example" },
    { workspace: { backend: { operation_id: "op-example" } }, key: "assistant-tasks.workspace_backend", path: "/managed/op-example" },
    { workspace: { container: { selected_repo_ids: ["repo-a"] } }, key: "assistant-tasks.workspace_container", path: "/managed/multi-repo" },
    { workspace: { mode: "space", space: "demo" }, key: "assistant-tasks.workspace_space", path: "/spaces/demo/work" },
  ];
  for (const { workspace, key, path } of modeCases) {
    await render({
      ...plan,
      tasks: [{ ...task, cwd: "", workspace, workspace_resolved: { machine: "box", path } }],
    });
    const text = host.querySelector("[data-task-workspace]")?.textContent ?? "";
    expect(text).toBe(`${t("assistant-tasks.workspace")} · ${t(key)} · ${path}`);
    expect(text).not.toContain("assistant-tasks.");
    expect(host.querySelector("[data-task-workspace-editor]")).toBeNull();
    expect(host.querySelector("select")).toBeNull();
  }
});
