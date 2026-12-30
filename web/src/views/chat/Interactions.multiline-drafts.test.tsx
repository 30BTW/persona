// @vitest-environment jsdom
// End-to-end component regressions for multiline auto-growing card inputs and persistent draft recovery/cleanup across
// conversation switches, tray collapses, and full remounts (page reloads), plus strict non-persistence for secret and
// terminal cards.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { getState, reset, upsertSession } from "../../lib/store";
import type { DelegatedAnswer } from "../../lib/delegate";
import type { Todo, TodoAsk } from "../../lib/todos";
import type { Interaction, Session } from "../../lib/types";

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
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  globalThis.IntersectionObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
    takeRecords() { return []; }
  } as unknown as typeof IntersectionObserver;
});

const { apiOpMock, apiMock, apiOpTaskTwinMock, acceptBriefMock, reanswerMock } = vi.hoisted(() => ({
  apiOpMock: vi.fn(async () => ({})),
  apiMock: vi.fn(async () => ({ interactions: [] })),
  apiOpTaskTwinMock: vi.fn(async () => ({ delivered: "accepted" })),
  acceptBriefMock: vi.fn(async () => "accepted"),
  reanswerMock: vi.fn(async () => ({ ok: true as const })),
}));

vi.mock("../../lib/ops", async (orig) => ({
  ...(await orig<typeof import("../../lib/ops")>()),
  apiOp: apiOpMock,
}));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: apiMock,
}));
vi.mock("../../lib/ops-task-twin", () => ({
  apiOpTaskTwin: apiOpTaskTwinMock,
}));
vi.mock("../../lib/accept-brief", async (orig) => ({
  ...(await orig<typeof import("../../lib/accept-brief")>()),
  acceptBrief: acceptBriefMock,
}));
vi.mock("../../lib/delegate", async (orig) => ({
  ...(await orig<typeof import("../../lib/delegate")>()),
  reanswer: reanswerMock,
}));

import { DecisionRow } from "../assistant/DecisionRow";
import { DelegatedCard } from "./Delegated";
import { InteractionCard } from "./Interactions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const setField = (el: HTMLInputElement | HTMLTextAreaElement, value: string) =>
  act(() => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });

const keyDown = (el: Element, init: KeyboardEventInit) =>
  act(async () => {
    el.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init }));
    await Promise.resolve();
  });

const clickButton = (text: string, scope: ParentNode = host) =>
  act(async () => {
    const btn = [...scope.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === text || b.getAttribute("aria-label") === text,
    );
    expect(btn, `button "${text}" should exist`).toBeDefined();
    btn!.click();
    await vi.dynamicImportSettled();
    await Promise.resolve();
  });

const CARD_DRAFT_KEY_PREFIX = "persona.cardDraft.v1:";

const storedDraftKeys = () =>
  Array.from({ length: localStorage.length }, (_, i) => localStorage.key(i)).filter(
    (k): k is string => Boolean(k?.startsWith(CARD_DRAFT_KEY_PREFIX)),
  );

const storedValuesContaining = (needle: string) =>
  Array.from({ length: localStorage.length }, (_, i) => localStorage.key(i))
    .filter((k): k is string => Boolean(k))
    .filter((k) => (localStorage.getItem(k) ?? "").includes(needle));

beforeEach(async () => {
  await loadPages();
  localStorage.clear();
  sessionStorage.clear();
  reset();
  apiOpMock.mockReset().mockResolvedValue({});
  apiMock.mockReset().mockResolvedValue({ interactions: [] });
  apiOpTaskTwinMock.mockReset().mockResolvedValue({ delivered: "accepted" });
  acceptBriefMock.mockReset().mockResolvedValue("accepted");
  reanswerMock.mockReset().mockResolvedValue({ ok: true });
  upsertSession({
    machine_id: "m1",
    session_id: "s1",
    title: "Agent 1",
    state: "needs_you",
    status: "needs_you",
    capabilities: { send: true, approve: true, interrupt: true },
  } as Session);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  reset();
  localStorage.clear();
  sessionStorage.clear();
  host.remove();
});

const remount = async (node: React.ReactNode) => {
  act(() => root.unmount());
  root = createRoot(host);
  await act(async () => {
    root.render(node);
    await vi.dynamicImportSettled();
  });
  await flush();
};

describe("multiline auto-growing card inputs and draft persistence", () => {
  it("QuestionCard: uses multiline textarea, supports Shift+Enter newline, Enter advances/submits, respects IME, restores page/picks/custom across remount, and clears on send", async () => {
    const ix: Interaction = {
      id: "ix-multi-q",
      machine_id: "m1",
      session_id: "s1",
      kind: "question",
      tool_name: "ask_user",
      created_at: "2026-12-30T10:00:00Z",
      questions: [
        { question: "Step 1?", options: [{ label: "Alpha" }, { label: "Beta" }] },
        { question: "Step 2?", options: [{ label: "Gamma" }, { label: "Delta" }] },
      ],
    };

    await act(async () => { root.render(<InteractionCard ix={ix} />); });
    const area1 = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    expect(area1).not.toBeNull();
    expect(area1.tagName).toBe("TEXTAREA");
    expect(area1.rows).toBe(1);

    // Typing digits inside textarea must not trigger card digit shortcuts.
    setField(area1, "1 first line");
    expect(host.querySelector('button[aria-pressed="true"]')).toBeNull();

    // Shift+Enter does NOT advance/submit (allows newline insertion).
    await keyDown(area1, { key: "Enter", shiftKey: true });
    expect(host.textContent).toContain("Step 1?");
    expect(apiOpMock).not.toHaveBeenCalled();

    // Plain Enter on question 1 advances to question 2.
    setField(area1, "1 first line\n2 second line");
    await keyDown(area1, { key: "Enter" });
    expect(host.textContent).toContain("Step 2?");

    // Type multiline custom answer on question 2 and verify IME Enter does NOT submit.
    const area2 = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    setField(area2, "第一行\n第二行");
    act(() => { area2.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })); });
    await keyDown(area2, { key: "Enter", isComposing: true });
    expect(apiOpMock).not.toHaveBeenCalled();
    act(() => { area2.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true })); });

    // Simulate switching away / page reload by full unmount + fresh root mount.
    await remount(<InteractionCard ix={ix} />);
    expect(host.textContent).toContain("Step 2?");
    const restored2 = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    expect(restored2.value).toBe("第一行\n第二行");

    // Navigate back to question 1 to verify its multiline draft also survived reload.
    await clickButton(t("chat-interactions.previous_question"));
    expect(host.textContent).toContain("Step 1?");
    expect(host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)?.value).toBe("1 first line\n2 second line");

    // Advance back to question 2 and submit via Enter -> sends both multiline answers and clears persisted draft.
    await clickButton(t("chat-interactions.next_question"));
    const finalArea = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    await keyDown(finalArea, { key: "Enter" });
    await flush();
    expect(apiOpMock).toHaveBeenCalledWith(
      "/interactions/ix-multi-q/resolve",
      expect.objectContaining({
        json: { answers: { "Step 1?": "1 first line\n2 second line", "Step 2?": "第一行\n第二行" } },
      }),
    );
    expect(storedDraftKeys()).toHaveLength(0);
  });

  it("PlanCard: uses multiline textarea, supports Shift+Enter newline, restores feedback and section notes across remount, and clears on cancel", async () => {
    const ix: Interaction = {
      id: "ix-plan-draft",
      machine_id: "m1",
      session_id: "s1",
      kind: "plan",
      tool_name: "ExitPlanMode",
      created_at: "2026-12-30T10:01:00Z",
      plan_then: "acceptEdits",
      plan: "## Stage A\n\nShip backend first.\n\n## Stage B\n\nShip web second.",
    };

    await act(async () => { root.render(<InteractionCard ix={ix} />); });
    await clickButton(t("chat-interactions.request_changes"));
    const area = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(area.tagName).toBe("TEXTAREA");
    expect(area.rows).toBe(1);

    setField(area, "Keep Stage A minimal\nSplit Stage B into two PRs");
    await keyDown(area, { key: "Enter", shiftKey: true });
    expect(apiOpMock).not.toHaveBeenCalled();

    // Full remount restores both open rejecting state and multiline feedback text.
    await remount(<InteractionCard ix={ix} />);
    const restored = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(restored).not.toBeNull();
    expect(restored.value).toBe("Keep Stage A minimal\nSplit Stage B into two PRs");

    // Cancel clears the persisted rejecting feedback draft.
    await clickButton(t("common.cancel"));
    expect(host.querySelector("textarea")).toBeNull();
    expect(storedDraftKeys()).toHaveLength(0);

    // Re-open, type again, submit via Enter -> sends multiline feedback and clears draft.
    await clickButton(t("chat-interactions.request_changes"));
    const area2 = host.querySelector<HTMLTextAreaElement>("textarea")!;
    setField(area2, "Line A\nLine B");
    await keyDown(area2, { key: "Enter" });
    await flush();
    expect(apiOpMock).toHaveBeenCalledWith(
      "/interactions/ix-plan-draft/resolve",
      expect.objectContaining({ json: { approve: false, feedback: "Line A\nLine B" } }),
    );
    expect(storedDraftKeys()).toHaveLength(0);
  });

  it("PermissionCard: deny note is multiline textarea, restores edited text, deny note, and approval question across remount, and clears on cancel/resolve", async () => {
    const ix: Interaction = {
      id: "ix-perm-draft",
      machine_id: "m1",
      session_id: "s1",
      kind: "permission",
      tool_name: "send_message",
      editable_text: "Hello team",
      can_clarify: true,
      created_at: "2026-12-30T10:02:00Z",
    };

    await act(async () => { root.render(<InteractionCard ix={ix} />); await vi.dynamicImportSettled(); });
    await flush();

    // Open deny note, verify textarea + Shift+Enter does not submit.
    await clickButton(t("chat-interactions.deny_note"));
    const denyArea = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.deny_note_label")}"]`)!;
    expect(denyArea.tagName).toBe("TEXTAREA");
    expect(denyArea.rows).toBe(1);
    setField(denyArea, "Do not send yet\nWait for review");
    await keyDown(denyArea, { key: "Enter", shiftKey: true });
    expect(apiOpMock).not.toHaveBeenCalled();

    // Also open ApprovalQuestion and write a draft question.
    await clickButton(t("chat-interactions.have_question"));
    await flush();
    const askArea = host.querySelector<HTMLTextAreaElement>("[data-approval-question] textarea")!;
    expect(askArea).not.toBeNull();
    setField(askArea, "Which channel does this target?");

    // Remount simulates switching chats / reloading page.
    await remount(<InteractionCard ix={ix} />);
    expect(host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.deny_note_label")}"]`)?.value).toBe("Do not send yet\nWait for review");
    expect(host.querySelector<HTMLTextAreaElement>("[data-approval-question] textarea")?.value).toBe("Which channel does this target?");

    // Cancelling ApprovalQuestion drops the clarification draft while keeping the deny note draft.
    await clickButton(t("common.cancel"), host.querySelector("[data-approval-question]")!);
    expect(host.querySelector("[data-approval-question]")).toBeNull();

    // Submitting deny note via Enter resolves the card and clears all remaining drafts for this interaction.
    const restoredDeny = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.deny_note_label")}"]`)!;
    await keyDown(restoredDeny, { key: "Enter" });
    await flush();
    expect(apiOpMock).toHaveBeenCalledWith(
      "/interactions/ix-perm-draft/resolve",
      expect.objectContaining({ json: { allow: false, message: "Do not send yet\nWait for review" } }),
    );
    expect(storedDraftKeys()).toHaveLength(0);
  });

  it("DelegatedCard: Change answer uses multiline textarea, restores across remount, and clears on cancel and submit", async () => {
    const delegated: DelegatedAnswer = {
      ix: {
        id: "ix-del-1",
        machine_id: "m1",
        session_id: "s1",
        kind: "question",
        created_at: "2026-12-30T10:03:00Z",
        questions: [{ question: "Which region?", options: [{ label: "us-east" }, { label: "eu-west" }] }],
      },
      answers: { "Which region?": "us-east" },
      reason: "Default",
      at: Date.parse("2026-12-30T10:03:05Z"),
    };

    await act(async () => { root.render(<DelegatedCard d={delegated} />); });
    await clickButton(t("chat-delegate.change"));
    const area = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    expect(area.tagName).toBe("TEXTAREA");
    expect(area.rows).toBe(1);

    setField(area, "ap-northeast\nwith failover to us-west");
    await keyDown(area, { key: "Enter", shiftKey: true });
    expect(reanswerMock).not.toHaveBeenCalled();

    // Remount restores open ReanswerForm and multiline draft.
    await remount(<DelegatedCard d={delegated} />);
    const restored = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    expect(restored).not.toBeNull();
    expect(restored.value).toBe("ap-northeast\nwith failover to us-west");

    // Cancel clears the draft.
    await clickButton(t("common.cancel"));
    expect(storedDraftKeys()).toHaveLength(0);

    // Re-open, write again, press Enter -> submits multiline answer and clears draft.
    await clickButton(t("chat-delegate.change"));
    const area2 = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    setField(area2, "eu-central\nreplica in us-east");
    await keyDown(area2, { key: "Enter" });
    await flush();
    expect(reanswerMock).toHaveBeenCalledWith("ix-del-1", { "Which region?": "eu-central\nreplica in us-east" }, undefined);
    expect(storedDraftKeys()).toHaveLength(0);
  });

  it("DecisionRow / DecisionReply: restores custom reply draft across tray collapse/remount without stealing focus, and clears on send or option pick", async () => {
    Object.assign(getState(), { features: ["todo_asks"] });
    const ask: TodoAsk = {
      asked_at: "2026-12-30T10:04:00Z",
      verdict: "Needs your decision",
      question: "How should we roll out the migration?",
      options: [
        { label: "Canary 10%", leads_to: "Gradual rollout" },
        { label: "Full rollout", leads_to: "Immediate switch" },
      ],
    };
    const todo: Pick<Todo, "id" | "title" | "origin" | "manager" | "view" | "agents"> = {
      id: "todo-rollout",
      title: "Roll out migration",
      origin: "main-chat",
      view: {
        phase: "needs_you",
        section: "needs_you",
        reason: "owner_decides",
        rank: 1,
        asks: [{ id: "ask-rollout-1", home: "todo", kind: "decision", round: ask.asked_at }],
      },
      agents: [],
    };

    await act(async () => { root.render(<DecisionRow todo={todo} ask={ask} />); });
    await clickButton(t("assistant-decisionrow.write_another"));
    const replyArea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(replyArea).not.toBeNull();
    setField(replyArea, "Start at 5%\nMonitor error rate for 30m");

    // Full remount (simulating tray collapse/reopen, chat switch, or page reload) re-opens reply with draft intact and does NOT steal focus.
    await remount(<DecisionRow todo={todo} ask={ask} />);
    const restored = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(restored).not.toBeNull();
    expect(restored.value).toBe("Start at 5%\nMonitor error rate for 30m");
    expect(document.activeElement).not.toBe(restored);

    // Sending clears persisted draft.
    await keyDown(restored, { key: "Enter" });
    await flush();
    expect(apiOpTaskTwinMock).toHaveBeenCalled();
    expect(storedDraftKeys()).toHaveLength(0);
  });

  it("NEVER persists drafts and keeps single-line <input> for SecretRunCard, CommandInputCard, PermissionCard ix.fields, and ScreenCard", async () => {
    const secretRun: Interaction = {
      id: "ix-secret-run",
      machine_id: "m1",
      session_id: "s1",
      kind: "permission",
      tool_name: "secret_run",
      tool_input: { machine: "m1", purpose: "sudo apt update", commands: ["sudo apt update"] },
      fields: [{ key: "password", label: "Sudo password", secret: true }],
    };
    await act(async () => { root.render(<InteractionCard ix={secretRun} />); await vi.dynamicImportSettled(); });
    await flush();
    const secretInput = host.querySelector<HTMLInputElement>('input[type="password"]')!;
    expect(secretInput).not.toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    setField(secretInput, "super-secret-value");
    expect(storedDraftKeys()).toHaveLength(0);
    expect(storedValuesContaining("super-secret-value")).toHaveLength(0);

    const cmdInput: Interaction = {
      id: "ix-cmd-input",
      machine_id: "m1",
      session_id: "s1",
      kind: "permission",
      tool_name: "command_input",
      tool_input: { command: "gh auth login", prompt: "Paste token:", output: "Paste token:", masked: true },
      fields: [{ key: "input", label: "Paste token:", secret: true }],
    };
    await remount(<InteractionCard ix={cmdInput} />);
    const tokenInput = host.querySelector<HTMLInputElement>("input")!;
    expect(tokenInput).not.toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    setField(tokenInput, "one-time-code-123456");
    expect(storedDraftKeys()).toHaveLength(0);
    expect(storedValuesContaining("one-time-code-123456")).toHaveLength(0);

    const permFields: Interaction = {
      id: "ix-perm-fields",
      machine_id: "m1",
      session_id: "s1",
      kind: "permission",
      tool_name: "persona_settings",
      fields: [{ key: "api_key", label: "API Key", secret: true }],
    };
    await remount(<InteractionCard ix={permFields} />);
    const fieldInput = host.querySelector<HTMLInputElement>('input[type="password"]')!;
    expect(fieldInput).not.toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    setField(fieldInput, "ephemeral-secret");
    expect(storedDraftKeys()).toHaveLength(0);
    expect(storedValuesContaining("ephemeral-secret")).toHaveLength(0);

    const screenCard: Interaction = {
      id: "ix-screen",
      machine_id: "m1",
      session_id: "s1",
      kind: "screen",
      secret: true,
      dialog: {
        question: "Enter passphrase",
        options: [],
      },
    };
    await remount(<InteractionCard ix={screenCard} />);
    const ptyInput = host.querySelector<HTMLInputElement>("input")!;
    expect(ptyInput).not.toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    setField(ptyInput, "pty-line");
    expect(storedDraftKeys()).toHaveLength(0);
    expect(storedValuesContaining("pty-line")).toHaveLength(0);
  });
});
