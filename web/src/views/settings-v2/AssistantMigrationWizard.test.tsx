// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import { ApiError, setToken, type api } from "../../lib/api";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";

const scope = vi.hoisted(() => ({
  machines: [] as { id: string; name: string; online: boolean; manager?: string }[],
  refreshAssistant: vi.fn(),
}));

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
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
vi.mock("../../lib/store", () => ({
  useStore: (select: (state: { machines: typeof scope.machines }) => unknown) => select({ machines: scope.machines }),
  refreshAssistant: scope.refreshAssistant,
  onUIPlacementMessage: vi.fn(),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/PersonaPicker", () => ({ PersonaPicker: () => null }));
vi.mock("../settings/ManagersSettings", () => ({ ManagersSettings: () => null }));
vi.mock("./QuickStartSetupSection", () => ({ QuickStartSetupSection: () => null }));
vi.mock("../../lib/ui-placements-client", () => ({ usePublicUIPlacements: () => undefined }));
vi.mock("./assistant-migration-placements", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./assistant-migration-placements")>()),
  projectAssistantMigration: () => ({ shown: true }),
}));

import { initI18n, t } from "../../i18n";
import { AssistantPage } from "./AssistantPage";
import { AssistantMigrationWizard } from "./AssistantMigrationWizard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface TestRequestBody {
  preview?: boolean;
  request_id?: string;
  plan_digest?: string;
  target_machine_id?: string;
  include_files?: boolean;
  include_other_conversations?: boolean;
  conversation_ids?: string[];
  move_inbox_twin?: boolean;
}

interface FetchRequest {
  path: string;
  manager: string;
}

const sourceMachine = { id: "office", name: "Office Mac", online: true };
const targetMachine = { id: "laptop", name: "Laptop", online: true };
const machines = [sourceMachine, targetMachine];

function item(id: string, kind: string, status = "ready", selected = true, title?: string) {
  return { id, kind, title: title ?? id, status, selected, required: kind === "default_machine" };
}

function makePlan(body: TestRequestBody) {
  const includeOther = Boolean(body.include_other_conversations);
  const moveTwin = body.move_inbox_twin !== false;
  return {
    plan_digest: "digest-1",
    source_machine_id: "office",
    target: { machine_id: body.target_machine_id ?? "laptop", online: true, launcher_state: "available", mapping_state: "exact" },
    default_machine: item("default", "default_machine", "ready"),
    conversations: [
      item("chat-main", "conversation", "ready", true, "Main chat"),
      item("chat-other", "conversation", includeOther ? "ready" : "skipped", includeOther, "Another chat"),
    ],
    tasks: [item("task-1", "task", "ready", true, "Daily review")],
    inbox_twin: item("inbox_twin", "inbox_twin", moveTwin ? "ready" : "skipped", moveTwin, "Inbox AI twin"),
    files: [],
    spaces: [item("space-1", "space", "unsupported", false, "Independent Space")],
    blockers: [] as string[],
    notices: ["independent_spaces_review", "copied_files_remain_on_undo"],
    counts: [
      { kind: "conversation", status: "ready", count: includeOther ? 2 : 1 },
      { kind: "conversation", status: "skipped", count: includeOther ? 0 : 1 },
      { kind: "space", status: "unsupported", count: 1 },
    ],
    can_execute: true,
    include_files: Boolean(body.include_files),
    include_other_conversations: includeOther,
    move_inbox_twin: moveTwin,
    files_preserved_on_undo: true,
  };
}

function makeBatch(state: string, overrides: Record<string, unknown> = {}) {
  const plan = makePlan({ include_files: true, include_other_conversations: true });
  return {
    id: "batch-1",
    request_id: "request-1",
    plan_digest: "digest-1",
    state,
    plan,
    steps: [
      item("chat-main", "conversation", state === "undone" ? "undone" : "succeeded", true, "Main chat"),
      item("default", "default_machine", state === "undone" ? "undone" : "succeeded", true, "Default computer"),
    ],
    can_retry: false,
    can_undo: state === "completed" || state === "partial",
    files_preserved: true,
    ...overrides,
  };
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), {
  status,
  headers: { "Content-Type": "application/json" },
});
const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;
let request: ReturnType<typeof vi.fn>;
let apiHandler: ReturnType<typeof vi.fn>;
let recentBatches: unknown[];
let onClose: Mock<() => void>;
let onChanged: Mock<() => void>;
let fetchRequests: FetchRequest[];

beforeEach(async () => {
  localStorage.clear();
  resetManagerChoice();
  setRosterDefault("assistant");
  setToken("test-token");
  await initI18n("en");
  scope.machines = machines.map((machine) => ({ ...machine }));
  scope.refreshAssistant.mockReset();
  apiHandler = vi.fn();
  recentBatches = [];
  request = vi.fn(async (path: string, init?: RequestInit) => {
    if (path === "/assistant/migration-batches" && (init?.method ?? "GET") === "GET") return { batches: recentBatches };
    return (apiHandler as unknown as (path: string, init?: RequestInit) => Promise<unknown>)(path, init);
  });
  onClose = vi.fn();
  onChanged = vi.fn();
  fetchRequests = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    const path = url.pathname.replace(/^\/api\/v1/, "") + url.search;
    const manager = new Headers(init?.headers).get(MANAGER_HEADER) ?? "assistant";
    fetchRequests.push({ path, manager });
    if (path === "/assistant/migration-batches" && (init?.method ?? "GET") === "GET") {
      return json({ batches: [] });
    }
    if (path === "/assistant" && (init?.method ?? "GET") === "GET") {
      return json({ manager, machine_id: "office", main: "main", main_machine_id: "office", cwd: "/workspace" });
    }
    if (path === "/assistant?view=main-runtime") {
      return json({ session_id: "main", machine_id: "office", state: "running", source: "native", harness: "claude" });
    }
    return json({ error: "not found" }, 404);
  }));
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  resetManagerChoice();
  setToken("");
  localStorage.clear();
  await initI18n("zh-Hans");
});

async function renderWizard(manager = "work") {
  await act(async () => root.render(
    <AssistantMigrationWizard
      manager={manager}
      scopedApi={request as unknown as typeof api}
      machines={machines}
      sourceMachineId="office"
      onClose={onClose}
      onDefaultMachineChanged={onChanged}
    />,
  ));
  await flush();
}

async function click(testId: string) {
  const control = document.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`);
  expect(control, testId).not.toBeNull();
  await act(async () => {
    control!.click();
    await Promise.resolve();
  });
  await flush();
}

function requestBody(call: unknown[]): TestRequestBody {
  return JSON.parse(String((call[1] && (call[1] as RequestInit).body) ?? "{}")) as TestRequestBody;
}

function bodies(path: string, method = "POST") {
  return request.mock.calls
    .filter((call) => call[0] === path && ((call[1] as RequestInit | undefined)?.method ?? "GET") === method)
    .map(requestBody);
}

describe("AssistantPage migration entry", () => {
  it("uses onDemand and makes no migration request until the opened wizard asks for a preview", async () => {
    const source = readFileSync("src/views/settings-v2/AssistantPage.tsx", "utf8");
    expect(source).toContain('onDemand(() => import("./AssistantMigrationWizard"))');

    await act(async () => root.render(<AssistantPage manager="assistant" onIntegrations={() => {}} />));
    await flush();
    expect(document.querySelector('[data-testid="assistant-migration-open"]')).not.toBeNull();
    expect(fetchRequests.some((entry) => entry.path.startsWith("/assistant/migration-batches"))).toBe(false);

    await click("assistant-migration-open");
    expect(document.querySelector('[data-testid="migration-target"]')).not.toBeNull();
    expect(fetchRequests.filter((entry) => entry.path.startsWith("/assistant/migration-batches"))).toHaveLength(1);
    expect(fetchRequests.filter((entry) => entry.path === "/assistant/migration-batches")[0]?.manager).toBe("assistant");

    await click("migration-preview");
    expect(fetchRequests.some((entry) => entry.path.startsWith("/assistant/migration-batches"))).toBe(true);
    expect(fetchRequests.find((entry) => entry.path === "/assistant/migration-batches")?.manager).toBe("assistant");
  });
});

describe("AssistantMigrationWizard", () => {
  it("normalizes a null Space list and still renders confirmation", async () => {
    apiHandler.mockImplementation(async (_path: string, init?: RequestInit) => {
      const body = JSON.parse(String(init?.body ?? "{}")) as TestRequestBody;
      return { plan: { ...makePlan(body), spaces: null } };
    });
    await renderWizard();
    await click("migration-preview");
    await flush();
    expect(document.querySelector('[data-testid="migration-confirm"]')).not.toBeNull();
  });

  it("keeps an unselectable other conversation in preview and confirms the same selected scope", async () => {
    apiHandler.mockImplementation(async (_path: string, init?: RequestInit) => {
      const body = JSON.parse(String(init?.body ?? "{}")) as TestRequestBody;
      if (body.preview) {
        const plan = makePlan(body);
        plan.conversations = [
          item("chat-main", "conversation", "ready", true, "Main chat"),
          item("chat-other", "conversation", "ready", true, "Other chat"),
          item("chat-blocked", "conversation", "blocked", false, "Busy chat"),
        ];
        return { plan };
      }
      return { batch: makeBatch("completed") };
    });
    await renderWizard();
    await click("migration-include-other");
    await click("migration-preview");
    await flush();
    await click("migration-confirm");
    await flush();
    const preview = bodies("/assistant/migration-batches").find((body) => body.preview);
    const confirm = bodies("/assistant/migration-batches").find((body) => !body.preview);
    expect(preview?.include_other_conversations).toBe(true);
    expect(confirm?.include_other_conversations).toBe(true);
    expect(confirm?.conversation_ids).toEqual(["chat-main", "chat-other"]);
    expect(confirm?.plan_digest).toBe("digest-1");
  });

  it("previews options, regenerates the request after a choice changes, and confirms exact plan scope", async () => {
    apiHandler.mockImplementation(async (_path: string, init?: RequestInit) => {
      const body = JSON.parse(String(init?.body ?? "{}")) as TestRequestBody;
      if (body.preview) return { plan: makePlan(body) };
      return { batch: makeBatch("completed") };
    });
    await renderWizard();

    const other = document.querySelector<HTMLButtonElement>('[data-testid="migration-include-other"]')!;
    const files = document.querySelector<HTMLButtonElement>('[data-testid="migration-include-files"]')!;
    const twin = document.querySelector<HTMLButtonElement>('[data-testid="migration-move-twin"]')!;
    expect(other.getAttribute("aria-checked")).toBe("false");
    expect(files.getAttribute("aria-checked")).toBe("false");
    expect(twin.getAttribute("aria-checked")).toBe("true");
    await click("migration-include-other");
    await click("migration-include-files");
    await click("migration-move-twin");
    await click("migration-preview");

    let previews = bodies("/assistant/migration-batches").filter((body) => body.preview);
    expect(previews).toHaveLength(1);
    expect(previews[0]).toMatchObject({
      target_machine_id: "laptop",
      include_files: true,
      include_other_conversations: true,
      move_inbox_twin: false,
      plan_digest: "",
    });
    const firstRequestId = previews[0].request_id;
    expect(firstRequestId).toBeTruthy();
    expect(document.body.textContent).toContain("Selected, skipped and conflicts");
    expect(document.body.textContent).toContain("Spaces stay independent");
    expect(document.body.textContent).toContain("Another chat");

    await click("migration-change-choices");
    await click("migration-include-files");
    await click("migration-preview");
    previews = bodies("/assistant/migration-batches").filter((body) => body.preview);
    expect(previews).toHaveLength(2);
    expect(previews[1].request_id).not.toBe(firstRequestId);
    expect(previews[1].include_files).toBe(false);

    await click("migration-confirm");
    const confirms = bodies("/assistant/migration-batches").filter((body) => body.preview === false);
    expect(confirms).toHaveLength(1);
    expect(confirms[0]).toEqual({
      preview: false,
      request_id: previews[1].request_id,
      plan_digest: "digest-1",
      target_machine_id: "laptop",
      include_files: false,
      include_other_conversations: true,
      conversation_ids: ["chat-main", "chat-other"],
      move_inbox_twin: false,
    });
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(document.body.textContent).toContain("Move completed");
  });

  it.each([404, 405, 501])("shows a plain unsupported message for an older hub HTTP %i", async (status) => {
    apiHandler.mockRejectedValue(new ApiError(status, "old route", {}, true));
    await renderWizard();
    await click("migration-preview");

    expect(document.body.textContent).toContain(t("settings-assistantsettings.migration_unsupported"));
    expect(document.querySelector('[data-testid="migration-confirm"]')).toBeNull();
    expect(document.body.textContent).not.toContain(`HTTP ${status}`);
  });

  it("polls progress, retries failures, undoes in one click, and refreshes the default computer at each terminal result", async () => {
    vi.useFakeTimers();
    apiHandler.mockImplementation(async (path: string, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const body = JSON.parse(String(init?.body ?? "{}")) as TestRequestBody;
      if (path === "/assistant/migration-batches" && body.preview) return { plan: makePlan(body) };
      if (path === "/assistant/migration-batches" && method === "POST") return { batch: makeBatch("executing", { can_undo: false }) };
      if (path.endsWith("/retry")) return { batch: makeBatch("completed") };
      if (path.endsWith("/undo")) return { batch: makeBatch("undone", { can_undo: false }) };
      if (path === "/assistant/migration-batches/batch-1" && method === "GET") {
        return {
          batch: makeBatch("partial", {
            can_retry: true,
            can_undo: true,
            steps: [
              { ...item("chat-main", "conversation", "failed", true, "Main chat"), error: "temporary node failure" },
              item("default", "default_machine", "succeeded", true, "Default computer"),
            ],
          }),
        };
      }
      throw new Error(`unexpected ${method} ${path}`);
    });
    await renderWizard();
    await click("migration-preview");
    await click("migration-confirm");
    expect(document.body.textContent).toContain("Moving…");

    await act(async () => { await vi.advanceTimersByTimeAsync(1100); });
    expect(request.mock.calls.some((call) => call[0] === "/assistant/migration-batches/batch-1")).toBe(true);
    expect(document.body.textContent).toContain("Move finished with some failures");
    expect(document.body.textContent).toContain("temporary node failure");
    expect(document.body.textContent).toContain("Copied personal files remain on the destination computer after undo.");
    expect(onChanged).toHaveBeenCalledTimes(1);

    await click("migration-retry");
    expect(request.mock.calls.some((call) => call[0] === "/assistant/migration-batches/batch-1/retry")).toBe(true);
    expect(onChanged).toHaveBeenCalledTimes(2);

    await click("migration-undo");
    const undo = request.mock.calls.find((call) => call[0] === "/assistant/migration-batches/batch-1/undo");
    expect(undo).toBeDefined();
    expect(requestBody(undo!).request_id).toBeTruthy();
    expect(onChanged).toHaveBeenCalledTimes(3);
    expect(document.body.textContent).toContain("Move undone");
  });

  it("stops polling when the dialog closes and unmounts", async () => {
    vi.useFakeTimers();
    apiHandler.mockImplementation(async (path: string, init?: RequestInit) => {
      const body = JSON.parse(String(init?.body ?? "{}")) as TestRequestBody;
      if (path === "/assistant/migration-batches" && body.preview) return { plan: makePlan(body) };
      if (path === "/assistant/migration-batches") return { batch: makeBatch("executing", { can_undo: false }) };
      if (path === "/assistant/migration-batches/batch-1") return { batch: makeBatch("executing", { can_undo: false }) };
      throw new Error(`unexpected ${path}`);
    });
    await renderWizard();
    await click("migration-preview");
    await click("migration-confirm");
    await act(async () => { await vi.advanceTimersByTimeAsync(1100); });
    const gets = () => request.mock.calls.filter((call) => call[0] === "/assistant/migration-batches/batch-1").length;
    expect(gets()).toBe(1);

    await act(async () => root.render(null));
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(gets()).toBe(1);
  });

  it("aborts the old scope and ignores its late preview after the manager changes", async () => {
    let resolveOld: ((value: unknown) => void) | undefined;
    apiHandler.mockImplementationOnce(() => new Promise((resolve) => { resolveOld = resolve; }));
    await renderWizard("one");
    await click("migration-preview");
    const previewCall = request.mock.calls.find((call) => call[0] === "/assistant/migration-batches" && (call[1] as RequestInit).method === "POST")!;
    const oldController = previewCall[1]?.signal as AbortSignal;
    expect(oldController.aborted).toBe(false);

    await act(async () => root.render(
      <AssistantMigrationWizard
        manager="two"
        scopedApi={request as unknown as typeof api}
        machines={machines}
        sourceMachineId="office"
        onClose={onClose}
        onDefaultMachineChanged={onChanged}
      />,
    ));
    await flush();
    expect(oldController.aborted).toBe(true);
    await act(async () => {
      resolveOld?.({ plan: makePlan({}) });
      await Promise.resolve();
    });
    await flush();
    expect(document.querySelector('[data-testid="migration-confirm"]')).toBeNull();
    expect(document.querySelector('[data-testid="migration-target"]')).not.toBeNull();
  });
});
