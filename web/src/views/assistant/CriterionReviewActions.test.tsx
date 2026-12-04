// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo } from "../../lib/todos";
import { CriterionReviewActions } from "./CriterionReviewActions";
import { CriterionSummary } from "./CriterionSummary";
import { TaskDecision } from "./TaskDecision";
import TaskDeliverables from "./TaskDeliverables";
import { ApiError } from "../../lib/api";
import { reset } from "../../lib/store";
const mocks = vi.hoisted(() => ({ send: vi.fn(), put: vi.fn(), refresh: vi.fn(), supported: true }));
vi.mock("../../lib/ops", async (original) => ({ ...(await original<typeof import("../../lib/ops")>()), apiOp: mocks.send }));
vi.mock("../../lib/store", async () => {
 const actual = await vi.importActual<typeof import("../../lib/store")>("../../lib/store");
 return { ...actual, putTodo: mocks.put, refreshTodos: mocks.refresh,
 useStore: <T,>(selector: (state: ReturnType<typeof actual.getState>) => T) => selector({ ...actual.getState(), features: mocks.supported ? ["todo_criterion_review"] : [] }) };
});
const todo: Todo = { id: "demo", title: "Preview export", created_at: "", updated_at: "", supervision: { supervisor: "main", done_when: ["HTML preview works", "Screenshot attached"], criteria: [
 { criterion: "HTML preview works", state: "met", evidence: "Checked", review: { revision: "revision-1", actions: ["pass", "return"] } },
 { criterion: "Screenshot attached", state: "pending", review: { revision: "image-1", actions: ["pass", "return"] } },
] } };
let root: Root, host: HTMLDivElement;
async function click(text: string) {
 const button = [...document.querySelectorAll("button")].filter((b) => b.textContent === text).at(-1);
 expect(button).toBeTruthy();
 await act(async () => button!.click());
}
async function reason() {
 const textarea = document.querySelector("textarea")!;
 await act(async () => {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "Please fix the screenshot");
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
 });
}
beforeEach(() => {
 reset();
 mocks.supported = true; mocks.send.mockReset(); mocks.put.mockReset(); mocks.refresh.mockReset();
 vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
 host = document.createElement("div"); document.body.append(host); root = createRoot(host);
 mocks.send.mockResolvedValue({ todo, delivery: "sent" });
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); });
describe("card return scope", () => {
 it("keeps criteria read-only and offers only one return control outside them", async () => {
  let respond!: (response: Response) => void;
  const pending = new Promise<Response>((resolve) => { respond = resolve; });
  vi.stubGlobal("fetch", vi.fn(async (url: string) => url.endsWith("/todos/demo") ? pending : Response.json({})));
  const row = { ...todo, notes: "" };
  await act(async () => root.render(<><CriterionSummary todo={row} /><CriterionReviewActions todo={row} /></>));
  expect(host.querySelector('[data-criterion-summary]')!.querySelectorAll("button, select")).toHaveLength(0);
  expect(host.querySelectorAll("button")).toHaveLength(1);
  expect(host.textContent).not.toContain("通过此条");
  await act(async () => respond(Response.json({ error: "Detail unavailable" }, { status: 503 })));
  expect(host.querySelector("[role=alert]")).toBeNull();
  expect(host.textContent).toContain("HTML preview works");
  expect(host.querySelectorAll("button")).toHaveLength(1);
 });
 it("hydrates projected criteria and uses the returned revision through the row's manager", async () => {
  const row = { ...todo, manager: "reviews", supervision: { supervisor: "main", state: "user_check", reviews: [] } } satisfies Todo;
  let deliver!: (response: Response) => void;
  const pending = new Promise<Response>((resolve) => { deliver = resolve; });
  const fetch = vi.fn(async (url: string, _init?: RequestInit) => url.endsWith("/todos/demo") ? pending : Response.json({}));
  vi.stubGlobal("fetch", fetch);
  await act(async () => root.render(<><CriterionSummary todo={row} /><CriterionReviewActions todo={row} /></>));
  expect(host.querySelector("[data-criterion-summary]")).toBeNull();
  expect([...host.querySelectorAll("button")].some((button) => button.textContent === "打回")).toBe(false);
  const reads = fetch.mock.calls.filter(([url]) => url.endsWith("/todos/demo"));
  expect(reads).toHaveLength(1);
  expect(new Headers(reads[0][1]?.headers).get("X-Persona-Manager")).toBe("reviews");
  await act(async () => deliver(Response.json({ todo })));
  expect(host.querySelector("[data-criterion-summary]")?.textContent).toContain("HTML preview works");
  await click("打回"); await reason(); await click("打回");
  expect(JSON.parse(mocks.send.mock.calls[0][1].body)).toEqual({
   criterion: "HTML preview works", revision: "revision-1", action: "return", reason: "Please fix the screenshot",
  });
 });
 it("shows the recommendation and options of a legacy decision after reading its full review", async () => {
  const latest: NonNullable<NonNullable<Todo["supervision"]>["reviews"]>[number] = { at: "2026-12-01T08:00:00Z", verdict: "needs_user", reason: "Choose an export" };
  const row: Todo = { ...todo, supervision: { supervisor: "main", state: "needs_user", reviews: [latest] } };
  const details: Todo = { ...row, supervision: { ...row.supervision!, reviews: [{
   ...latest, recommend: "Preview export", options: [{ label: "Preview export" }, { label: "Export everything" }],
  }] } };
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ todo: details })));
  await act(async () => root.render(<TaskDecision todo={row} />));
  expect(host.textContent).toContain("Choose an export");
  expect(host.querySelector("ul")?.textContent).toContain("Export everything");
 });
 it("hydrates registered deliverables when only a projected row is available", async () => {
  const row: Todo = { ...todo, supervision: { supervisor: "main", reviews: [] } };
  const url = "https://example.com/release-report";
  const details: Todo = { ...todo, supervision: { ...todo.supervision!, criteria: [
   { criterion: "Release report", state: "met", artifacts: [{ kind: "url", url }] },
  ] } };
  vi.stubGlobal("fetch", vi.fn(async (path: string) => Response.json(path.endsWith("/todos/demo") ? { todo: details } : {})));
  await act(async () => root.render(<TaskDeliverables todo={row} />));
  expect(host.querySelector(`[data-task-deliverables] a[href="${url}"]`)).not.toBeNull();
 });
 it("returns only the selected criterion using its captured revision", async () => {
  await act(async () => root.render(<CriterionReviewActions todo={todo} />));
  await click("打回");
  const select = document.querySelector("select")!;
  await act(async () => { select.value = "Screenshot attached"; select.dispatchEvent(new Event("change", { bubbles: true })); });
  await reason();
  const updated = { ...todo, supervision: { ...todo.supervision!, criteria: todo.supervision!.criteria!.map((c) => ({ ...c, review: { ...c.review!, revision: "new-revision" } })) } };
  await act(async () => root.render(<CriterionReviewActions todo={updated} />));
  await click("打回");
  expect(mocks.send).toHaveBeenCalledTimes(1);
  expect(JSON.parse(mocks.send.mock.calls[0][1].body)).toEqual({ criterion: "Screenshot attached", revision: "image-1", action: "return", reason: "Please fix the screenshot" });
  expect(mocks.put).toHaveBeenCalledWith({ ...todo, manager: undefined });
 });
 it("retains the reason and requires a fresh scope after a revision conflict", async () => {
  mocks.send.mockRejectedValue(new ApiError(409, "changed", {}));
  await act(async () => root.render(<CriterionReviewActions todo={todo} />));
  await click("打回"); await reason(); await click("打回");
  expect(mocks.refresh).toHaveBeenCalledTimes(1);
  expect(document.querySelector("textarea")!.value).toBe("Please fix the screenshot");
  expect([...document.querySelectorAll("button")].filter((b) => b.textContent === "打回").at(-1)!.disabled).toBe(true);
 });
 it("does not submit a scope captured for another manager", async () => {
  await act(async () => root.render(<CriterionReviewActions todo={todo} />));
  await click("打回"); await reason();
  await act(async () => root.render(<CriterionReviewActions todo={{ ...todo, manager: "another-owner" }} />));
  await click("打回");
  expect(mocks.send).not.toHaveBeenCalled();
 });
 it("offers no return control without a server return affordance", async () => {
  const legacy = { ...todo, supervision: { ...todo.supervision!, criteria: todo.supervision!.criteria!.map((c) => ({ ...c, review: undefined })) } };
  await act(async () => root.render(<CriterionReviewActions todo={legacy} />));
  expect(host.querySelectorAll("button")).toHaveLength(0);
 });
 it("honors the shared admission guard and server capability", async () => {
  await act(async () => root.render(<CriterionReviewActions todo={todo} admission={{ current: true }} />));
  await click("打回"); expect(document.querySelector("select")).toBeNull();
  mocks.supported = false;
  await act(async () => root.render(<CriterionReviewActions todo={todo} />));
  expect(host.querySelectorAll("button")).toHaveLength(0);
 });
});
