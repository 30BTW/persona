// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { assistantEntries } from "../../lib/assistant-entries";
import { resetCardDraftsForTests } from "../../lib/card-drafts";
import { getState, refresh, refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import * as atoms from "../../ui/atoms";
import { QuestionCard } from "../chat/Interactions";
import { TaskDecision } from "./TaskDecision";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-11-17T06:00:00Z";
let todo: Todo;
let root: Root;
let host: HTMLDivElement;
let posts: { path: string; body: Record<string, unknown> }[];
let status: number;
let gate: Promise<void> | undefined;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const submitAnswer = (action: () => void) => act(async () => {
  action();
  await vi.dynamicImportSettled();
});
const choice = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")]
  .find((b) => b.textContent?.includes(label))!;
const mount = () => act(() => root.render(<TaskDecision todo={todo} rowKey={`task:${todo.id}`} />));

beforeEach(() => {
  localStorage.clear();
  reset();
  resetCardDraftsForTests();
  posts = [];
  status = 200;
  gate = undefined;
  todo = {
    id: "todo_ask_example", title: "Which follow-up should run next?", created_at: at, updated_at: at, agents: [],
    ask: {
      outcome: "decide", verdict: "Which follow-up should run next?", question: "Which follow-up should run next?",
      asked_at: at, options: [{ label: "Docs", leads_to: "Write the guide" }, { label: "Tests", leads_to: "Check the behavior" }],
      questions: [{ question: "Which follow-up should run next?", header: "Next", multi_select: false, recommend: "Tests",
        options: [{ label: "Docs", description: "Write the guide" }, { label: "Tests", description: "Check the behavior" }] }],
    },
  };
  Object.assign(getState(), { todos: [todo], sessions: {}, interactions: [], answered: {} });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    if (init?.method === "POST") {
      posts.push({ path, body: JSON.parse(String(init.body)) });
      await gate;
      return new Response(JSON.stringify(status === 200 ? { ok: true } : { error: "Synthetic write failure" }),
        { status, headers: { "Content-Type": "application/json" } });
    }
    return new Response(JSON.stringify(path.includes("/todos") ? { todos: [todo] } : {}),
      { headers: { "Content-Type": "application/json" } });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetCardDraftsForTests();
  reset();
  localStorage.clear();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("expired ask_user questions", () => {
  it("puts an origin-less question in Needs you once, not In progress", () => {
    const entries = assistantEntries({
      conversation: "main", main: "main", todos: [todo], sessions: [], interactions: [], plans: {}, feed: [],
      now: Date.parse(at) + 1000,
    });
    expect(entries.needsYou.map((item) => item.key)).toEqual([`task:${todo.id}`]);
    expect(entries.running).toEqual([]);
    expect(entries.needsYou[0].kind).toBe("task");
  });

  it("shows original choices and sends one tap through the to-do answer path, not the expired interaction", async () => {
    mount();
    expect(host.querySelector("[data-expired-question]")).not.toBeNull();
    expect(host.textContent).toContain("Write the guide");
    await submitAnswer(() => choice("Tests").click());
    expect(posts).toHaveLength(1);
    expect(posts[0].path).toContain(`/tasks/${todo.id}/accept`);
    expect(posts[0].body).toEqual({ asked_at: at, answers: { "Which follow-up should run next?": "Tests" } });
    expect(posts.some((p) => p.path.includes("/interactions/"))).toBe(false);
    expect(host.textContent).toContain(t("assistant-decisionrow.answer_recorded"));
  });

  it("admits only one answer while the first write is in flight", async () => {
    let release!: () => void;
    gate = new Promise<void>((resolve) => { release = resolve; });
    mount();
    await submitAnswer(() => {
      choice("Tests").click();
      choice("Docs").click();
    });
    expect(posts).toHaveLength(1);
    release();
    await flush();
  });

  it("keeps the original choices available after a failed write", async () => {
    status = 503;
    mount();
    await submitAnswer(() => choice("Tests").click());
    expect(host.querySelector("[data-expired-question]")).not.toBeNull();
    expect(choice("Docs")).toBeDefined();
    expect(host.textContent).not.toContain(t("assistant-decisionrow.answer_recorded"));
    status = 200;
    await submitAnswer(() => choice("Docs").click());
    expect(posts).toHaveLength(2);
    expect(posts[1].body).toEqual({ asked_at: at, answers: { "Which follow-up should run next?": "Docs" } });
  });

  it("does not record a 409 answer and keeps the refreshed open form retryable", async () => {
    const feedback = vi.spyOn(atoms, "toast");
    status = 409;
    mount();
    await submitAnswer(() => choice("Tests").click());
    expect(host.textContent).not.toContain(t("assistant-decisionrow.answer_recorded"));
    expect(feedback).toHaveBeenCalledWith(t("assistant-brief.handled"));
    expect(vi.mocked(fetch).mock.calls.some(([input, init]) => String(input).includes("/todos") && !init?.method)).toBe(true);
    expect(choice("Docs").disabled).toBe(false);
    status = 200;
    await submitAnswer(() => choice("Docs").click());
    expect(posts).toHaveLength(2);
    expect(posts[1].body).toEqual({ asked_at: at, answers: { "Which follow-up should run next?": "Docs" } });
    expect(host.textContent).toContain(t("assistant-decisionrow.answer_recorded"));
  });

  it("leaves completion to the caller and unlocks the same choice when onAnswer returns false", async () => {
    const onAnswer = vi.fn<(answers: Record<string, string>) => Promise<boolean>>()
      .mockResolvedValueOnce(false).mockResolvedValueOnce(true);
    act(() => root.render(<QuestionCard ix={{
      id: "expired-callback", machine_id: "", session_id: "", kind: "question", tool_name: "ask_user",
      questions: todo.ask!.questions, created_at: at,
    }} canApprove onAnswer={onAnswer} />));
    act(() => choice("Tests").click());
    await flush();
    expect(onAnswer).toHaveBeenCalledExactlyOnceWith({ "Which follow-up should run next?": "Tests" });
    expect(choice("Tests").getAttribute("aria-pressed")).toBe("true");
    expect(choice("Tests").disabled).toBe(false);
    expect(host.textContent).not.toContain(t("assistant-decisionrow.answer_recorded"));
    act(() => choice("Tests").click());
    await flush();
    expect(onAnswer).toHaveBeenCalledTimes(2);
    expect(onAnswer.mock.calls[1]).toEqual(onAnswer.mock.calls[0]);
    expect(posts).toEqual([]); // A callback rejection must not fall through to resolving the expired interaction.
  });

  it.each([409, 503])("retains multiple selections after HTTP %s returns false and retries the identical answer", async (failure) => {
    todo.ask!.questions![0].multi_select = true;
    status = failure;
    mount();
    act(() => {
      choice("Docs").click();
      choice("Tests").click();
    });
    const submit = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-interactions.send_answer")}"]`)!;
    await submitAnswer(() => submit().click());
    expect(posts).toHaveLength(1);
    expect(host.textContent).not.toContain(t("assistant-decisionrow.answer_recorded"));
    expect(choice("Docs").getAttribute("aria-pressed")).toBe("true");
    expect(choice("Tests").getAttribute("aria-pressed")).toBe("true");
    expect(submit().disabled).toBe(false);
    status = 200;
    await submitAnswer(() => submit().click());
    expect(posts).toHaveLength(2);
    expect(posts[1].body).toEqual(posts[0].body);
    expect(host.textContent).toContain(t("assistant-decisionrow.answer_recorded"));
  });

  it("retains pagination and multiple-selection until the complete answer is submitted", async () => {
    vi.useFakeTimers();
    todo.ask!.questions!.push({ question: "Which clients?", multi_select: true, options: [{ label: "Web" }, { label: "Phone" }] });
    mount();
    act(() => choice("Docs").click());
    act(() => vi.advanceTimersByTime(400));
    expect(posts).toEqual([]);
    act(() => {
      choice("Web").click();
      choice("Phone").click();
    });
    expect(posts).toEqual([]);
    const submit = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-interactions.send_answer")}"]`)!;
    await submitAnswer(() => submit.click());
    expect(posts[0].body).toEqual({
      asked_at: at, answers: { "Which follow-up should run next?": "Docs", "Which clients?": "Web, Phone" },
    });
  });

  it("keeps its persisted multiline draft across an authoritative /interactions sweep and clears it once the todo ask closes", async () => {
    let listedTodos: Todo[] = [todo];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://hub").pathname;
      if (path.endsWith("/interactions")) return Response.json({ interactions: [] });
      if (path.endsWith("/todos")) return Response.json({ todos: listedTodos });
      return Response.json({});
    }));

    mount();
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(field).not.toBeNull();
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setter.call(field, "Ship tests first\nthen write docs");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(field.value).toBe("Ship tests first\nthen write docs");

    // Authoritative refresh returns [] for live interactions while the todo ask is still open.
    await act(async () => { await refresh(); });
    await flush();
    act(() => root.unmount());
    root = createRoot(host);
    mount();
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Ship tests first\nthen write docs");

    // Once the todo's ask closes on the server, the persisted ExpiredQuestion draft is cleared automatically.
    listedTodos = [{ ...todo, ask: undefined }];
    await act(async () => { await refreshTodos({ invalidate: true }); });
    await flush();
    act(() => root.unmount());
    root = createRoot(host);
    mount();
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("");
  });

  it("stamps X-Persona-Manager on acceptBrief for a non-default manager todo", async () => {
    todo = { ...todo, manager: "mgr-remote" };
    const seenHeaders: Headers[] = [];
    vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "POST") {
        seenHeaders.push(new Headers(init.headers));
        return Response.json({ ok: true });
      }
      return Response.json({ todos: [todo] });
    }));
    mount();
    await submitAnswer(() => choice("Tests").click());
    await flush();
    expect(seenHeaders).toHaveLength(1);
    expect(seenHeaders[0].get("X-Persona-Manager")).toBe("mgr-remote");
  });

  it("does not re-persist a stale draft after 409 ask_stale, and resumes persisting on a subsequent round in the same instance", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://hub").pathname;
      if (init?.method === "POST") {
        return new Response(JSON.stringify({ code: "ask_stale", error: "Already handled" }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (path.endsWith("/todos")) {
        return new Response("down", { status: 503 });
      }
      return Response.json({});
    }));

    mount();
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    const field1 = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      setter.call(field1, "Stale custom draft");
      field1.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const submit = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-interactions.send_answer")}"]`)!;
    await submitAnswer(() => submit.click());
    await flush();

    // Without unmounting, advance the same todo to round 2 and type a new draft: persistence must re-enable for round 2.
    const round2At = "2026-11-17T07:00:00Z";
    const round1Todo = todo;
    todo = { ...todo, ask: { ...todo.ask!, asked_at: round2At } };
    mount();
    const field2 = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      setter.call(field2, "Round 2 fresh draft");
      field2.dispatchEvent(new Event("input", { bubbles: true }));
    });

    // Remount round 1: cleared stale draft must still be absent.
    todo = round1Todo;
    act(() => root.unmount());
    root = createRoot(host);
    mount();
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("");

    // Remount round 2: round 2 draft must have persisted cleanly.
    todo = { ...round1Todo, ask: { ...round1Todo.ask!, asked_at: round2At } };
    act(() => root.unmount());
    root = createRoot(host);
    mount();
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Round 2 fresh draft");
  });

  it("keeps QuestionCard state and persisted draft across equivalent RFC3339 timezone re-renders", () => {
    mount();
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    const field = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      setter.call(field, "Keep across timezone format");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    // Same instant as 2026-11-17T06:00:00Z, rendered with +08:00 offset without unmounting.
    todo = { ...todo, ask: { ...todo.ask!, asked_at: "2026-11-17T14:00:00.000+08:00" } };
    mount();
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Keep across timezone format");
  });
});

describe("persisted Later on expired questions (#27080 duplicate-button regression)", () => {
  const laterLabel = () => t("assistant-task-actions.later");
  const laterButtons = () => [...host.querySelectorAll<HTMLButtonElement>("button")]
    .filter((button) => button.textContent?.trim() === laterLabel());
  const stubDecisionLaterFetch = (gate?: Promise<void>) => {
    const puts: { path: string; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      if (init?.method === "PUT" && path.endsWith("/decision-later")) {
        puts.push({ path, body: JSON.parse(String(init.body)) });
        if (gate) await gate;
        return Response.json({ round_at: at, later_until: "2026-11-17T08:00:00Z", receipt: "later-regression" });
      }
      if (init?.method === "POST") return new Response(JSON.stringify({ ok: true }), { status: 200 });
      return Response.json(path.includes("/todos") ? { todos: [todo] } : {});
    }));
    return puts;
  };

  it("renders exactly one Later button and defers through the persisted decision-later route when offered", async () => {
    Object.assign(getState(), { features: ["todo_decision_later"] });
    const puts = stubDecisionLaterFetch();
    act(() => root.render(<TaskDecision todo={todo} rowKey={`task:${todo.id}`} aside />));
    await flush();
    const buttons = laterButtons();
    expect(buttons).toHaveLength(1);
    const button = host.querySelector<HTMLButtonElement>('[data-testid="decision-later"]');
    expect(button).toBe(buttons[0]);
    act(() => button!.click());
    await vi.waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0].path).toContain(`/todos/${todo.id}/decision-later`);
    expect(puts[0].body).toEqual({ round_at: at });
  });

  it("hides Later outside the Needs-you tray while keeping Other", () => {
    Object.assign(getState(), { features: ["todo_decision_later"] });
    act(() => root.render(<TaskDecision todo={todo} rowKey={`task:${todo.id}`} />));
    expect(laterButtons()).toHaveLength(0);
    expect(host.querySelector('[data-testid="decision-later"]')).toBeNull();
    expect([...host.querySelectorAll("button")].some((button) => button.textContent?.includes(t("assistant-decisionrow.another")))).toBe(true);
  });

  it("marks the persisted Later button busy and disabled while its write is pending", async () => {
    Object.assign(getState(), { features: ["todo_decision_later"] });
    let release!: () => void;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    stubDecisionLaterFetch(gate);
    act(() => root.render(<TaskDecision todo={todo} rowKey={`task:${todo.id}`} aside />));
    const button = host.querySelector<HTMLButtonElement>('[data-testid="decision-later"]')!;
    act(() => button.click());
    await vi.waitFor(() => expect(button.disabled).toBe(true));
    expect(button.getAttribute("aria-busy")).toBe("true");
    release();
    await flush();
  });

  it("gives Later and Other the same min-h-11 touch height in the shared row", () => {
    Object.assign(getState(), { features: ["todo_decision_later"] });
    act(() => root.render(<TaskDecision todo={todo} rowKey={`task:${todo.id}`} aside />));
    const later = host.querySelector<HTMLButtonElement>('[data-testid="decision-later"]')!;
    const other = [...host.querySelectorAll<HTMLButtonElement>("button")]
      .find((button) => button.textContent?.includes(t("assistant-decisionrow.another")))!;
    expect(later.className).toContain("min-h-11");
    expect(other.className).toContain("min-h-11");
    // Both controls live in one centered flex row so equal heights stay visually aligned.
    expect(later.parentElement).toBe(other.parentElement);
    expect(later.parentElement?.className).toContain("items-center");
  });

  it("keeps the Other button at min-h-11 even when Later is not offered", () => {
    act(() => root.render(<TaskDecision todo={todo} rowKey={`task:${todo.id}`} />));
    const other = [...host.querySelectorAll<HTMLButtonElement>("button")]
      .find((button) => button.textContent?.includes(t("assistant-decisionrow.another")))!;
    expect(other.className).toContain("min-h-11");
  });
});
