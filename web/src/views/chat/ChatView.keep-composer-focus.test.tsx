// @vitest-environment jsdom
// Regression tests for #36245: keep the focused composer mounted and editable across transient
// read-only / capability refreshes in the same chat while blocking every send path.
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setAgentDefaultView } from "../../lib/agent-default-view-write";
import { clearResume } from "../../lib/agent-resume";
import { COMPOSER_INPUT } from "../../lib/dock-focus";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { ChatView } from "../shell/chat/ChatView";

const media = vi.hoisted(() => {
  const state = { fine: true, compact: false };
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (state.compact) {
        return query.includes("max-width: 639px") || query.includes("max-width: 1023px") || query.includes("coarse");
      }
      return state.fine && query.includes("fine");
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  return state;
});
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../session/TerminalPanel", () => ({ TerminalPanel: () => <div data-test-terminal><textarea /></div> }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-30T10:00:00Z";
const machine = { id: "workstation", name: "Workstation", online: true, engine_hosts: ["orca"] };
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const writableSession = (patch: Partial<Session> = {}): Session => ({
  machine_id: machine.id,
  session_id: "s1",
  title: "Fix checkout",
  cwd: "/projects/shop",
  host: "orca",
  launcher: "claude",
  agent: "claude",
  status: "idle",
  state: "idle",
  capabilities: { read: true, send: true, terminal: true },
  ...patch,
});

const valueSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;

let host: HTMLDivElement;
let root: Root;
let fetcher: ReturnType<typeof vi.fn<(url: string, options?: RequestInit) => Promise<Response>>>;

const settle = async () => {
  await act(async () => {
    await vi.dynamicImportSettled();
    await Promise.resolve();
  });
};

const textarea = () => host.querySelector<HTMLTextAreaElement>(`textarea${COMPOSER_INPUT}`);
const sendButton = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]');
const sendCalls = () =>
  fetcher.mock.calls.filter(([url, opts]) =>
    opts?.method === "POST" && (String(url).includes("/messages") || String(url).endsWith("/sessions")));

const open = async (
  session: Session,
  props: Partial<ComponentProps<typeof ChatView>> = {},
  machineOnline = true,
) => {
  await act(async () => {
    applyCompleteSessions([session], [], { machines: [{ ...machine, online: machineOnline }] });
    root.render(<ChatView mid={session.machine_id} sid={session.session_id} inPage {...props} />);
  });
  await settle();
};

const refreshSession = async (session: Session, machineOnline = true) => {
  await act(async () => {
    applyCompleteSessions([session], [], { machines: [{ ...machine, online: machineOnline }] });
  });
  await settle();
};

const focusAndType = async (text: string, selection?: [number, number]) => {
  const box = textarea();
  expect(box).not.toBeNull();
  await act(async () => {
    box!.focus();
    valueSetter.call(box!, text);
    const [start, end] = selection ?? [text.length, text.length];
    box!.setSelectionRange(start, end);
    box!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(document.activeElement).toBe(box);
  return box!;
};

const pressKey = async (el: HTMLElement, init: KeyboardEventInit) => {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  await act(async () => {
    el.dispatchEvent(event);
    await Promise.resolve();
  });
  return event;
};

const assertAllSendPathsBlocked = async (box: HTMLTextAreaElement) => {
  const before = sendCalls().length;
  const btn = sendButton();
  expect(btn).not.toBeNull();
  expect(btn!.disabled).toBe(true);
  await act(async () => { btn!.click(); });

  const enterEv = await pressKey(box, { key: "Enter", keyCode: 13 });
  expect(enterEv.defaultPrevented).toBe(true);

  const ctrlEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, ctrlKey: true });
  expect(ctrlEnterEv.defaultPrevented).toBe(true);

  const metaEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, metaKey: true });
  expect(metaEnterEv.defaultPrevented).toBe(true);

  const altEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, altKey: true });
  expect(altEnterEv.defaultPrevented).toBe(true);

  // Shift+Enter remains a local newline while read-only and never sends.
  const shiftEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, shiftKey: true });
  expect(shiftEnterEv.defaultPrevented).toBe(false);

  expect(sendCalls()).toHaveLength(before);
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setAgentDefaultView("chat");
  // Desktop fine pointer by default so Enter sends when enabled and must be blocked when read-only.
  media.fine = true;
  media.compact = false;
  fetcher = vi.fn(async (url: string, options?: RequestInit) => {
    if (url.includes("/items")) {
      return json({ items: [{ id: "m1", seq: 1, role: "assistant", kind: "text", text: "Ready.", ts: at }] });
    }
    if (options?.method === "POST") return json({ delivered: true, session: writableSession() });
    return json({});
  });
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearResume(machine.id, "s1");
  setAgentDefaultView("chat");
  vi.unstubAllGlobals();
});

describe("ChatView composer focus preservation on transient read-only refreshes (#36245)", () => {
  it("preserves textarea, focus, selection, IME, and draft across readOnlyContinue refresh and recovery without auto-sending", async () => {
    const base = writableSession();
    await open(base);
    const initialBox = await focusAndType("Draft before refresh", [6, 12]);

    await act(async () => {
      initialBox.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "中" }));
    });

    const reason = "The terminal is no longer available.";
    await refreshSession({
      ...base,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: reason,
    });

    // Exact same textarea stays mounted, focused, editable, with selection and draft intact.
    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(6);
    expect(initialBox.selectionEnd).toBe(12);
    expect(initialBox.value).toBe("Draft before refresh");
    // Read-only reason is visible in the composer area.
    expect(host.textContent).toContain(reason);

    // Finish IME composition and continue editing while temporarily read-only.
    await act(async () => {
      valueSetter.call(initialBox, "Draft 中文 refresh");
      initialBox.setSelectionRange(8, 8);
      initialBox.dispatchEvent(new Event("input", { bubbles: true }));
      initialBox.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "中文" }));
    });
    expect(initialBox.value).toBe("Draft 中文 refresh");
    expect(document.activeElement).toBe(initialBox);

    // Wait past Safari post-composition tail window before testing send blocking.
    const realNow = performance.now();
    vi.spyOn(performance, "now").mockReturnValue(realNow + 500);
    try {
      await assertAllSendPathsBlocked(initialBox);

      // Session recovers: same textarea, focus and draft preserved, and NEVER auto-sends.
      await refreshSession(base);
      expect(textarea()).toBe(initialBox);
      expect(initialBox.disabled).toBe(false);
      expect(document.activeElement).toBe(initialBox);
      expect(initialBox.value).toBe("Draft 中文 refresh");
      expect(sendCalls()).toHaveLength(0);
      expect(sendButton()?.disabled).toBe(false);

      // Explicit user send works normally after recovery.
      await act(async () => { sendButton()!.click(); });
      await settle();
      expect(sendCalls()).toHaveLength(1);
    } finally {
      vi.restoreAllMocks();
    }
  });

  it("preserves focus across childReadOnly refresh and exits cleanly on deliberate blur", async () => {
    const child = writableSession({
      session_id: "sub-1",
      is_subagent: true,
      parent_session_id: "parent-1",
      capabilities: { read: true, send: true },
    });
    await open(child);
    const initialBox = await focusAndType("Subagent note", [2, 8]);

    const reason = "Subagent finished.";
    await refreshSession({
      ...child,
      capabilities: { read: true, send: false },
      read_only_reason: reason,
    });

    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(2);
    expect(initialBox.selectionEnd).toBe(8);
    expect(host.textContent).toContain(reason);
    await assertAllSendPathsBlocked(initialBox);

    // Recovering restores sending without auto-sending.
    await refreshSession(child);
    expect(textarea()).toBe(initialBox);
    expect(document.activeElement).toBe(initialBox);
    expect(sendCalls()).toHaveLength(0);
    expect(sendButton()?.disabled).toBe(false);

    // Refresh to read-only again, then deliberately blur -> shows subagent read-only line.
    await refreshSession({ ...child, capabilities: { read: true, send: false }, read_only_reason: reason });
    expect(textarea()).toBe(initialBox);
    await act(async () => { initialBox.blur(); });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-subagent-readonly-line]")?.textContent).toContain(reason);
  });

  it("preserves focus across Codex and Claude readOnlyTakeover refreshes while keeping takeover controls reachable", async () => {
    const codex = writableSession({
      session_id: "codex-1",
      agent: "codex",
      capabilities: { read: true, send: true, terminal: true },
    });
    await open(codex);
    const initialBox = await focusAndType("Codex draft", [0, 5]);

    await refreshSession({
      ...codex,
      source_kind: "codex_history",
      capabilities: { read: true, send: false, terminal: false, takeover: { running: false, can_resume: true } },
    });

    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(0);
    expect(initialBox.selectionEnd).toBe(5);
    // Takeover bar stays visible within reach above the composer.
    expect(host.querySelector("[data-codex-readonly-line]")).not.toBeNull();
    await assertAllSendPathsBlocked(initialBox);

    // Recovery does not auto-send.
    await refreshSession(codex);
    expect(textarea()).toBe(initialBox);
    expect(document.activeElement).toBe(initialBox);
    expect(sendCalls()).toHaveLength(0);

    // Claude takeover transition while typing also keeps focus and exposes takeover bar.
    const claude = writableSession({
      session_id: "claude-1",
      agent: "claude",
      source_kind: "claude_cli",
      can_fork: true,
      capabilities: { read: true, send: true },
    });
    await open(claude);
    const claudeBox = await focusAndType("Claude draft", [1, 6]);
    await refreshSession({
      ...claude,
      capabilities: { read: true, send: false, claude_takeover: { running: false, can_resume: true } },
    });
    expect(textarea()).toBe(claudeBox);
    expect(claudeBox.disabled).toBe(false);
    expect(document.activeElement).toBe(claudeBox);
    expect(host.querySelector("[data-claude-takeover-line]")).not.toBeNull();
    await assertAllSendPathsBlocked(claudeBox);

    // Deliberate blur exits focus-preservation and leaves only the takeover bar.
    await act(async () => { claudeBox.blur(); });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-claude-takeover-line]")).not.toBeNull();
  });

  it("preserves focus when send becomes false without offlineLine (e.g. unknown capabilities)", async () => {
    const base = writableSession();
    await open(base);
    const initialBox = await focusAndType("Unknown refresh draft", [4, 11]);

    await refreshSession({
      ...base,
      status: "unknown",
      state: "offline",
      capabilities: { read: false, send: false, terminal: false },
    });

    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(4);
    expect(initialBox.selectionEnd).toBe(11);
    await assertAllSendPathsBlocked(initialBox);

    await refreshSession(base);
    expect(textarea()).toBe(initialBox);
    expect(document.activeElement).toBe(initialBox);
    expect(sendCalls()).toHaveLength(0);
  });

  it("preserves focus across terminal availability changes (stopped-agent terminal drop and defaultView=term flip)", async () => {
    // 1. Stopped resumable Agent temporarily loses terminal capability while typing.
    const resumable = writableSession({
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: true },
    });
    await open(resumable);
    const box1 = await focusAndType("Resume prompt", [0, 6]);

    await refreshSession({ ...resumable, capabilities: { read: true, send: false, terminal: false } });
    expect(textarea()).toBe(box1);
    expect(box1.disabled).toBe(false);
    expect(document.activeElement).toBe(box1);
    expect(box1.selectionStart).toBe(0);
    expect(box1.selectionEnd).toBe(6);
    await assertAllSendPathsBlocked(box1);

    await refreshSession(resumable);
    expect(textarea()).toBe(box1);
    expect(document.activeElement).toBe(box1);
    expect(sendCalls()).toHaveLength(0);

    // 2. User has defaultView="term" and starts typing while terminal is unavailable;
    //    when terminal becomes available, ChatView must not yank view to Terminal or steal focus.
    act(() => setAgentDefaultView("term"));
    const noTerm = writableSession({
      session_id: "s-term-flip",
      capabilities: { read: true, send: true, terminal: false },
    });
    await open(noTerm);
    const box2 = await focusAndType("Keep me in chat", [5, 10]);

    await refreshSession({ ...noTerm, capabilities: { read: true, send: true, terminal: true } });
    expect(textarea()).toBe(box2);
    expect(document.activeElement).toBe(box2);
    expect(box2.closest("[inert]")).toBeNull();
    expect(box2.value).toBe("Keep me in chat");
  });

  it("keeps genuinely read-only chats unchanged on open, and exits focus-hold on blur or chat switch", async () => {
    const readOnly: Session = writableSession({
      session_id: "ro-open",
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "External read-only session.",
    });

    // Opening a genuinely read-only chat renders ReadOnlyAgentLine with no textarea.
    await open(readOnly);
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("External read-only session.");

    // Switching from an actively focused writable chat to a read-only chat exits focus-hold.
    const writable = writableSession({ session_id: "w-1" });
    await open(writable);
    const box = await focusAndType("Typing in w-1");

    await refreshSession({
      ...writable,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "Temporarily read-only.",
    });
    expect(textarea()).toBe(box);

    // Switching to another read-only session shows its normal read-only line.
    await open(readOnly);
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("External read-only session.");

    // Returning to writable, holding focus across read-only refresh, then blurring shows ReadOnlyAgentLine.
    await open(writable);
    const boxAgain = await focusAndType("Hold then blur");
    await refreshSession({
      ...writable,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "Temporarily read-only.",
    });
    expect(textarea()).toBe(boxAgain);
    await act(async () => { boxAgain.blur(); });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("Temporarily read-only.");
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain(t("chat-readonly-agent.start_new"));
  });

  it("keeps mobile full-screen expanded draft mounted across read-only and offline refreshes during IME composition (P1-1)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    media.fine = false;
    media.compact = true;
    try {
      const base = writableSession({ session_id: "mobile-expanded" });
      await open(base);
      const sevenLines = Array.from({ length: 7 }, (_, i) => `Line ${i + 1}`).join("\n");
      const inlineBox = await focusAndType(sevenLines);
      await settle();

      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      await act(async () => {
        expandBtn!.focus();
        expandBtn!.click();
      });
      await settle();

      const expandedDialog = () => document.querySelector<HTMLElement>('[data-testid="composer-expanded"]');
      const expandedBox = () => expandedDialog()?.querySelector<HTMLTextAreaElement>("textarea") ?? null;
      const expandedSend = () => expandedDialog()?.querySelector<HTMLButtonElement>('[data-testid="composer-expanded-send"]') ?? null;

      await vi.waitFor(() => expect(expandedBox()).not.toBeNull());
      const fullBox = expandedBox()!;
      expect(document.activeElement).toBe(fullBox);
      await act(async () => {
        fullBox.setSelectionRange(5, 11);
        fullBox.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "汉" }));
      });

      // 1. Transient read-only refresh (send=false) during IME composition must keep full-screen editor alive.
      const reason = "Temporarily read-only on mobile.";
      await refreshSession({
        ...base,
        status: "offline",
        state: "offline",
        capabilities: { read: true, send: false, terminal: false },
        read_only_reason: reason,
      });
      expect(expandedBox()).toBe(fullBox);
      expect(fullBox.disabled).toBe(false);
      expect(document.activeElement).toBe(fullBox);
      expect(fullBox.selectionStart).toBe(5);
      expect(fullBox.selectionEnd).toBe(11);
      expect(expandedDialog()?.textContent).toContain(reason);
      expect(expandedSend()?.disabled).toBe(true);

      // Mod+Enter and send button click must be blocked while read-only.
      await act(async () => { expandedSend()!.click(); });
      const modEnter = await pressKey(fullBox, { key: "Enter", keyCode: 13, ctrlKey: true });
      expect(modEnter.defaultPrevented).toBe(false); // IME still active
      await act(async () => {
        fullBox.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "汉字" }));
      });
      const realNow = performance.now();
      vi.spyOn(performance, "now").mockReturnValue(realNow + 500);
      const blockedMod = await pressKey(fullBox, { key: "Enter", keyCode: 13, metaKey: true });
      expect(blockedMod.defaultPrevented).toBe(true);
      expect(sendCalls()).toHaveLength(0);

      // 2. Offline refresh while full-screen editor is still open & composing also keeps it mounted.
      await act(async () => {
        fullBox.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "测" }));
        applyCompleteSessions([base], [], { machines: [{ ...machine, online: true }] });
        root.render(<ChatView mid={base.machine_id} sid={base.session_id} inPage offline="Hub offline" />);
      });
      await settle();
      expect(expandedBox()).toBe(fullBox);
      expect(document.activeElement).toBe(fullBox);
      expect(expandedDialog()?.textContent).toContain("Hub offline");
      expect(expandedSend()?.disabled).toBe(true);
      expect(sendCalls()).toHaveLength(0);

      // 3. Recovery restores sendability in the same full-screen textarea without auto-sending.
      await act(async () => {
        fullBox.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "测试" }));
        root.render(<ChatView mid={base.machine_id} sid={base.session_id} inPage />);
      });
      await settle();
      expect(expandedBox()).toBe(fullBox);
      expect(document.activeElement).toBe(fullBox);
      expect(expandedSend()?.disabled).toBe(false);
      expect(sendCalls()).toHaveLength(0);
      expect(inlineBox).not.toBeNull();
    } finally {
      vi.restoreAllMocks();
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });

  it("keeps chat view active after terminal recovers when moving focus to Send button and sending (P1-2)", async () => {
    act(() => setAgentDefaultView("term"));
    const noTerm = writableSession({
      session_id: "s-term-send-btn",
      capabilities: { read: true, send: true, terminal: false },
    });
    await open(noTerm);
    const box = await focusAndType("Send after terminal recovers");

    // Terminal becomes available mid-visit: stay on Chat.
    await refreshSession({ ...noTerm, capabilities: { read: true, send: true, terminal: true } });
    expect(textarea()).toBe(box);
    expect(box.closest("[inert]")).toBeNull();

    // Moving focus from textarea to Send button (mousedown + blur + focus + click) must NOT flip to Terminal.
    const btn = sendButton()!;
    expect(btn).not.toBeNull();
    await act(async () => {
      btn.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }));
      box.blur();
      btn.focus();
    });
    await settle();
    expect(box.closest("[inert]")).toBeNull();
    expect(host.querySelector("[data-test-terminal]")?.closest("[inert]")).not.toBeNull();

    await act(async () => { btn.click(); });
    await settle();
    expect(sendCalls()).toHaveLength(1);
    expect(box.closest("[inert]")).toBeNull();

    // Explicit header Terminal switch still works on demand.
    const termBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("lib-terminals.terminal")}"]`);
    expect(termBtn).not.toBeNull();
    await act(async () => { termBtn!.click(); });
    await settle();
    expect(box.closest("[inert]")).not.toBeNull();
    expect(host.querySelector("[data-test-terminal]")?.closest("[inert]")).toBeNull();
  });

  it("invalidates focus-hold across unkeyed ChatView round-trip A (holding) -> B (read-only) -> A (read-only) (P2-1)", async () => {
    const sessionA = writableSession({ session_id: "chat-a" });
    const sessionAReadOnly: Session = {
      ...sessionA,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "Chat A became read-only.",
    };
    const sessionBReadOnly: Session = writableSession({
      session_id: "chat-b",
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "Chat B is read-only.",
    });

    await open(sessionA);
    const boxA = await focusAndType("Draft in A");
    await act(async () => {
      applyCompleteSessions([sessionAReadOnly, sessionBReadOnly], [], { machines: [machine] });
    });
    await settle();
    expect(textarea()).toBe(boxA);

    // Switch unkeyed ChatView to read-only B (unmounts composer without blur).
    await act(async () => {
      root.render(<ChatView mid={machine.id} sid={sessionBReadOnly.session_id} inPage />);
    });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("Chat B is read-only.");

    // Switch back to read-only A: stale typingKey must NOT resurrect the editable composer.
    await act(async () => {
      root.render(<ChatView mid={machine.id} sid={sessionAReadOnly.session_id} inPage />);
    });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("Chat A became read-only.");
  });

  it("shows offlineLine visibly in composer footer even when a non-empty draft hides the placeholder (P2-2)", async () => {
    const base = writableSession({ session_id: "offline-draft" });
    await open(base);
    const box = await focusAndType("Non-empty draft hides placeholder", [0, 9]);

    await act(async () => {
      root.render(<ChatView mid={base.machine_id} sid={base.session_id} inPage offline="Computer offline" />);
    });
    await settle();

    expect(textarea()).toBe(box);
    expect(box.disabled).toBe(false);
    expect(document.activeElement).toBe(box);
    expect(box.selectionStart).toBe(0);
    expect(box.selectionEnd).toBe(9);
    expect(box.value).toBe("Non-empty draft hides placeholder");
    // Visible text in the composer area (not merely the hidden placeholder attribute) shows offlineLine.
    expect(host.textContent).toContain("Computer offline");
    await assertAllSendPathsBlocked(box);
  });

  it("clears inline IME state on expand handoff so explicit send works after read-only/offline recovery (R2-IME-HANDOFF)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    media.fine = false;
    media.compact = true;
    try {
      const base = writableSession({ session_id: "r2-ime-handoff" });
      await open(base);
      const sevenLines = Array.from({ length: 7 }, (_, i) => `Line ${i + 1}`).join("\n");
      const inlineBox = await focusAndType(sevenLines);
      await settle();

      // Start inline IME composition and expand to full-screen WITHOUT receiving inline compositionend.
      await act(async () => {
        inlineBox.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "中" }));
      });
      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      await act(async () => {
        expandBtn!.focus();
        expandBtn!.click();
      });
      await settle();

      const expandedDialog = () => document.querySelector<HTMLElement>('[data-testid="composer-expanded"]');
      const expandedBox = () => expandedDialog()?.querySelector<HTMLTextAreaElement>("textarea") ?? null;
      const expandedSend = () => expandedDialog()?.querySelector<HTMLButtonElement>('[data-testid="composer-expanded-send"]') ?? null;

      await vi.waitFor(() => expect(expandedBox()).not.toBeNull());
      const fullBox = expandedBox()!;
      expect(document.activeElement).toBe(fullBox);

      // Transient read-only -> offline -> recovery while full-screen editor stays open.
      await refreshSession({
        ...base,
        status: "offline",
        state: "offline",
        capabilities: { read: true, send: false, terminal: false },
        read_only_reason: "Temporarily read-only.",
      });
      expect(expandedBox()).toBe(fullBox);
      expect(expandedSend()?.disabled).toBe(true);

      await act(async () => {
        applyCompleteSessions([base], [], { machines: [{ ...machine, online: true }] });
        root.render(<ChatView mid={base.machine_id} sid={base.session_id} inPage offline="Hub offline" />);
      });
      await settle();
      expect(expandedBox()).toBe(fullBox);
      expect(expandedSend()?.disabled).toBe(true);

      await act(async () => {
        root.render(<ChatView mid={base.machine_id} sid={base.session_id} inPage />);
      });
      await settle();
      expect(expandedBox()).toBe(fullBox);
      expect(expandedSend()?.disabled).toBe(false);
      expect(sendCalls()).toHaveLength(0);

      // Explicit click on full-screen Send MUST send exactly once (no stale inline ime.tracker.active blocking submit).
      await act(async () => { expandedSend()!.click(); });
      await settle();
      expect(sendCalls()).toHaveLength(1);
    } finally {
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });

  it("releases focus-hold when unkeyed ChatView switches from expanded A to untouched writable B with draft before B turns read-only (R2-EXPANDED-DRAFT-KEY)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    media.fine = false;
    media.compact = true;
    try {
      const sessionA = writableSession({ session_id: "exp-a" });
      const sessionB = writableSession({ session_id: "exp-b" });
      localStorage.setItem(`draft:${machine.id}/${sessionB.session_id}`, "Untouched draft in B");

      await act(async () => {
        applyCompleteSessions([sessionA, sessionB], [], { machines: [machine] });
        root.render(<ChatView mid={machine.id} sid={sessionA.session_id} inPage />);
      });
      await settle();

      const sevenLines = Array.from({ length: 7 }, (_, i) => `A line ${i + 1}`).join("\n");
      await focusAndType(sevenLines);
      await settle();

      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      await act(async () => {
        expandBtn!.focus();
        expandBtn!.click();
      });
      await settle();
      await vi.waitFor(() => expect(document.querySelector('[data-testid="composer-expanded"] textarea')).not.toBeNull());

      // Switch unkeyed ChatView from expanded A to writable B (which has a stored draft, untouched by the user).
      await act(async () => {
        root.render(<ChatView mid={machine.id} sid={sessionB.session_id} inPage />);
      });
      await settle();
      expect(document.querySelector('[data-testid="composer-expanded"]')).toBeNull();
      expect(textarea()?.value).toBe("Untouched draft in B");

      // B becomes read-only while untouched: must render ReadOnlyAgentLine, not hold focus from A's closed overlay.
      await act(async () => {
        applyCompleteSessions([
          sessionA,
          {
            ...sessionB,
            status: "offline",
            state: "offline",
            capabilities: { read: true, send: false, terminal: false },
            read_only_reason: "B became read-only.",
          },
        ], [], { machines: [machine] });
      });
      await settle();
      expect(textarea()).toBeNull();
      expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("B became read-only.");
    } finally {
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });

  it("clears focus-hold when keyboard focus leaves the expand button to an external control before a read-only refresh (R2-EXPAND-BLUR)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    media.fine = false;
    media.compact = true;
    const externalBtn = document.createElement("button");
    externalBtn.textContent = "External";
    document.body.append(externalBtn);
    try {
      const base = writableSession({ session_id: "r2-expand-blur" });
      await open(base);
      const sevenLines = Array.from({ length: 7 }, (_, i) => `Line ${i + 1}`).join("\n");
      const inlineBox = await focusAndType(sevenLines);
      await settle();

      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      // Keyboard focus moves from inline textarea -> expand button -> external button (without opening full-screen).
      await act(async () => {
        expandBtn!.focus();
      });
      expect(document.activeElement).toBe(expandBtn);
      expect(inlineBox).not.toBeNull();

      await act(async () => {
        externalBtn.focus();
      });
      expect(document.activeElement).toBe(externalBtn);
      await settle();

      // Now session turns read-only: focus already left the composer, so ReadOnlyAgentLine must show.
      await refreshSession({
        ...base,
        status: "offline",
        state: "offline",
        capabilities: { read: true, send: false, terminal: false },
        read_only_reason: "Read-only after tabbing out.",
      });
      expect(textarea()).toBeNull();
      expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("Read-only after tabbing out.");
    } finally {
      externalBtn.remove();
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });

  it("rejects repeated keydown submits after read-only or IME recovery until a fresh non-repeat press (P1-RECOVERY-KEY-REPEAT)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    const base = writableSession({ session_id: "p1-repeat" });
    const readOnly: Session = {
      ...base,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "Temporarily read-only.",
    };
    let nowMs = performance.now();
    const nowSpy = vi.spyOn(performance, "now").mockImplementation(() => nowMs);
    try {
      // 1. Inline composer: held Enter across read-only recovery and past-80ms IME compositionend must not submit.
      await open(base);
      const inlineBox = await focusAndType("Keep this inline draft");

      await refreshSession(readOnly);
      const blockedDown = await pressKey(inlineBox, { key: "Enter", keyCode: 13, repeat: false });
      expect(blockedDown.defaultPrevented).toBe(true);
      expect(sendCalls()).toHaveLength(0);

      await refreshSession(base);
      const repeatAfterReadOnly = await pressKey(inlineBox, { key: "Enter", keyCode: 13, repeat: true });
      expect(repeatAfterReadOnly.defaultPrevented).toBe(true);
      expect(sendCalls()).toHaveLength(0);
      expect(inlineBox.value).toBe("Keep this inline draft");

      // IME compositionend past the 80ms Safari tail window followed by held repeat Enter must not submit.
      await act(async () => {
        inlineBox.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "测" }));
        inlineBox.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "测" }));
      });
      nowMs += 500;
      const repeatAfterIme = await pressKey(inlineBox, { key: "Enter", keyCode: 13, repeat: true });
      expect(repeatAfterIme.defaultPrevented).toBe(true);
      expect(sendCalls()).toHaveLength(0);
      expect(inlineBox.value).toBe("Keep this inline draft");

      // Releasing and pressing a fresh non-repeat Enter submits normally.
      const freshInline = await pressKey(inlineBox, { key: "Enter", keyCode: 13, repeat: false });
      expect(freshInline.defaultPrevented).toBe(true);
      await settle();
      expect(sendCalls()).toHaveLength(1);

      // 2. Expanded full-screen composer: held Ctrl/Cmd+Enter across read-only or IME recovery must not submit.
      media.fine = false;
      media.compact = true;
      const expBase = writableSession({ session_id: "p1-repeat-expanded" });
      await open(expBase);
      const sevenLines = Array.from({ length: 7 }, (_, i) => `Expanded line ${i + 1}`).join("\n");
      await focusAndType(sevenLines);
      await settle();

      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      await act(async () => {
        expandBtn!.click();
      });
      await settle();

      const expandedBox = () => document.querySelector<HTMLTextAreaElement>('[data-testid="composer-expanded"] textarea');
      await vi.waitFor(() => expect(expandedBox()).not.toBeNull());
      const fullBox = expandedBox()!;

      await refreshSession({
        ...expBase,
        status: "offline",
        state: "offline",
        capabilities: { read: true, send: false, terminal: false },
        read_only_reason: "Temporarily read-only.",
      });
      const blockedMod = await pressKey(fullBox, { key: "Enter", keyCode: 13, ctrlKey: true, repeat: false });
      expect(blockedMod.defaultPrevented).toBe(true);
      expect(sendCalls()).toHaveLength(1);

      await refreshSession(expBase);
      const repeatCtrl = await pressKey(fullBox, { key: "Enter", keyCode: 13, ctrlKey: true, repeat: true });
      const repeatMeta = await pressKey(fullBox, { key: "Enter", keyCode: 13, metaKey: true, repeat: true });
      expect(repeatCtrl.defaultPrevented).toBe(true);
      expect(repeatMeta.defaultPrevented).toBe(true);
      expect(sendCalls()).toHaveLength(1);
      expect(expandedBox()).toBe(fullBox);
      expect(fullBox.value).toBe(sevenLines);

      await act(async () => {
        fullBox.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "汉" }));
        fullBox.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "汉" }));
      });
      nowMs += 500;
      const repeatModAfterIme = await pressKey(fullBox, { key: "Enter", keyCode: 13, ctrlKey: true, repeat: true });
      expect(repeatModAfterIme.defaultPrevented).toBe(true);
      expect(sendCalls()).toHaveLength(1);
      expect(expandedBox()).toBe(fullBox);
      expect(fullBox.value).toBe(sevenLines);

      const freshMod = await pressKey(fullBox, { key: "Enter", keyCode: 13, ctrlKey: true, repeat: false });
      expect(freshMod.defaultPrevented).toBe(true);
      await settle();
      expect(sendCalls()).toHaveLength(2);
    } finally {
      nowSpy.mockRestore();
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });

  it("does not return expanded overlay focus to the reused inline textarea when switching chats after a direct expand click (R2-EXPANDED-DRAFT-KEY)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    media.fine = false;
    media.compact = true;
    try {
      const sessionA = writableSession({ session_id: "direct-exp-a" });
      const sessionB = writableSession({ session_id: "direct-exp-b" });
      localStorage.setItem(`draft:${machine.id}/${sessionB.session_id}`, "Existing draft in B");

      await act(async () => {
        applyCompleteSessions([sessionA, sessionB], [], { machines: [machine] });
        root.render(<ChatView mid={machine.id} sid={sessionA.session_id} inPage />);
      });
      await settle();

      const sevenLines = Array.from({ length: 7 }, (_, i) => `Direct A line ${i + 1}`).join("\n");
      const inlineBox = await focusAndType(sevenLines);
      await settle();

      // Click expand directly WITHOUT focusing the expand button first (overlay records inlineBox as opener).
      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      expect(document.activeElement).toBe(inlineBox);
      await act(async () => {
        expandBtn!.click();
      });
      await settle();
      await vi.waitFor(() => expect(document.querySelector('[data-testid="composer-expanded"] textarea')).not.toBeNull());

      // Switch unkeyed ChatView to untouched writable session B with a stored draft.
      await act(async () => {
        root.render(<ChatView mid={machine.id} sid={sessionB.session_id} inPage />);
      });
      await settle();
      expect(document.querySelector('[data-testid="composer-expanded"]')).toBeNull();
      expect(textarea()?.value).toBe("Existing draft in B");
      expect(document.activeElement).not.toBe(textarea());

      // Session B turns read-only: must show ReadOnlyAgentLine instead of leaking focus-hold from session A.
      await act(async () => {
        applyCompleteSessions([
          sessionA,
          {
            ...sessionB,
            status: "offline",
            state: "offline",
            capabilities: { read: true, send: false, terminal: false },
            read_only_reason: "B became read-only after direct expand switch.",
          },
        ], [], { machines: [machine] });
      });
      await settle();
      expect(textarea()).toBeNull();
      expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("B became read-only after direct expand switch.");
    } finally {
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });

  it("releases focus-hold when the focused expand button unmounts on a read-only refresh before opening full-screen (R2-EXPAND-BLUR)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    media.fine = false;
    media.compact = true;
    const externalBtn = document.createElement("button");
    externalBtn.textContent = "External";
    document.body.append(externalBtn);
    try {
      const base = writableSession({ session_id: "r2-expand-unmount" });
      await open(base);
      const sevenLines = Array.from({ length: 7 }, (_, i) => `Line ${i + 1}`).join("\n");
      await focusAndType(sevenLines);
      await settle();

      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      // Move focus to expand button without opening full-screen.
      await act(async () => {
        expandBtn!.focus();
      });
      expect(document.activeElement).toBe(expandBtn);

      // Session refreshes to read-only first: expand button unmounts without firing blur.
      await refreshSession({
        ...base,
        status: "offline",
        state: "offline",
        capabilities: { read: true, send: false, terminal: false },
        read_only_reason: "Read-only while expand button focused.",
      });
      expect(host.querySelector('[data-testid="composer-expand"]')).toBeNull();

      // Move focus to an external control: focus-hold must be released and ReadOnlyAgentLine shown.
      await act(async () => {
        externalBtn.focus();
      });
      await settle();
      expect(textarea()).toBeNull();
      expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("Read-only while expand button focused.");
    } finally {
      externalBtn.remove();
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });

  it("shows the takeover read-only reason in the existing expanded composer footer when readOnlyTakeover begins mid-edit (P2-EXPANDED-TAKEOVER-REASON)", async () => {
    const scrollDesc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLTextAreaElement) { return this.value.split("\n").length * 24; },
    });
    media.fine = false;
    media.compact = true;
    try {
      // 1. Codex takeover while editing a non-empty long draft in the full-screen editor.
      const codex = writableSession({
        session_id: "exp-codex-takeover",
        agent: "codex",
        capabilities: { read: true, send: true, terminal: true },
      });
      await open(codex);
      const sevenLines = Array.from({ length: 7 }, (_, i) => `Codex long line ${i + 1}`).join("\n");
      await focusAndType(sevenLines);
      await settle();

      const expandBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(expandBtn).not.toBeNull();
      await act(async () => {
        expandBtn!.click();
      });
      await settle();

      const expandedDialog = () => document.querySelector<HTMLElement>('[data-testid="composer-expanded"]');
      const expandedBox = () => expandedDialog()?.querySelector<HTMLTextAreaElement>("textarea") ?? null;
      const expandedSend = () => expandedDialog()?.querySelector<HTMLButtonElement>('[data-testid="composer-expanded-send"]') ?? null;

      await vi.waitFor(() => expect(expandedBox()).not.toBeNull());
      const fullBox = expandedBox()!;

      await refreshSession({
        ...codex,
        source_kind: "codex_history",
        capabilities: { read: true, send: false, terminal: false, takeover: { running: false, can_resume: true } },
      });

      expect(expandedBox()).toBe(fullBox);
      expect(expandedSend()?.disabled).toBe(true);
      expect(expandedDialog()?.textContent).toContain(t("lib-format.source_codex_history"));
      expect(sendCalls()).toHaveLength(0);

      // 2. Claude non-resumable takeover reason also surfaces in the expanded footer.
      const claude = writableSession({
        session_id: "exp-claude-takeover",
        agent: "claude",
        source_kind: "claude_cli",
        can_fork: true,
        capabilities: { read: true, send: true },
      });
      await open(claude);
      await focusAndType(sevenLines);
      await settle();

      const claudeExpand = host.querySelector<HTMLButtonElement>('[data-testid="composer-expand"]');
      expect(claudeExpand).not.toBeNull();
      await act(async () => {
        claudeExpand!.click();
      });
      await settle();
      await vi.waitFor(() => expect(expandedBox()).not.toBeNull());

      await refreshSession({
        ...claude,
        capabilities: { read: true, send: false, claude_takeover: { running: false, can_resume: false, reason: "desktop" } },
      });

      expect(expandedSend()?.disabled).toBe(true);
      expect(expandedDialog()?.textContent).toContain(t("chat-claude-takeover.desktop"));
      expect(sendCalls()).toHaveLength(0);
    } finally {
      if (scrollDesc) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", scrollDesc);
      else delete (HTMLTextAreaElement.prototype as { scrollHeight?: number }).scrollHeight;
    }
  });
});
