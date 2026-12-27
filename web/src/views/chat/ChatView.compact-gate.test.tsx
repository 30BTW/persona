// @vitest-environment jsdom
// Regression test for PR #12547 review comment 4654593168:
// One-click /compact from ChatView's Session Insights popover must align with composer preconditions
// (kept visible as disabled with a clear reason when task route is active or setup gate is blocked) and keep the
// popover open + toast when send fails.
import { FULL_STATUS_BAR, placeEntries } from "../../test/placed-entries";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner } from "../../lib/api";
import { COMPACT_FEATURE } from "../../lib/compaction";
import { setRoute } from "../../lib/feed";
import { t } from "../../i18n";
import type { Item, Session } from "../../lib/types";
import { ChatView } from "../shell/chat/ChatView";

const mocks = vi.hoisted(() => ({
  session: {
    machine_id: "hub",
    session_id: "c1",
    title: "Agent",
    cwd: "/code",
    status: "idle",
    agent: "claude",
    context_tokens: 80_000,
    context_window: 200_000,
  } as Session,
  transcript: {
    items: [] as Item[],
    loading: false,
    error: "",
    hasMore: false,
    streaming: "",
    loadEarlier: vi.fn().mockResolvedValue(undefined),
  },
  features: [] as string[],
  blocked: undefined as { label: string; onClick?: () => void } | undefined,
  api: vi.fn(),
  apiOp: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: () => <div data-testid="composer" />,
}));
vi.mock("./useTranscript", () => ({
  useTranscript: () => mocks.transcript,
}));
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    getSession: () => mocks.session,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) => select({ ...real.getState(), features: mocks.features, sessions: { hub: [mocks.session] } }),
  };
});
vi.mock("../../lib/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/api")>(),
  api: (...args: unknown[]) => mocks.api(...args),
}));
vi.mock("../../lib/panel", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/panel")>(),
  usePanel: () => null,
}));
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  useRoute: () => ({ name: "session", mid: "hub", id: "c1" }),
}));
vi.mock("../../lib/ops", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/ops")>(),
  apiOp: (...args: unknown[]) => mocks.apiOp(...args),
}));
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../ui/atoms")>(),
  toast: (...args: unknown[]) => mocks.toast(...args),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));
vi.mock("../assistant/Readiness", () => ({
  ChatOnlyNote: () => null,
  FailureCard: () => null,
  ReadinessCard: () => null,
  useReadinessGate: () => ({ blocked: mocks.blocked, dialog: null, help: () => {}, confirm: () => {} }),
}));

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  // A page reads its credential before it has any feed state; the first read counts as a credential change and
  // empties the feed (#32670), so read it before the test fills the feed.
  credentialOwner();
  (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
  (globalThis as Record<string, unknown>).matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    } as unknown as typeof ResizeObserver;
  }
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  // The composer is a stand-in here, so the context meter is read from the status bar.
  placeEntries(FULL_STATUS_BAR);
  mocks.blocked = undefined;
  mocks.features = [];
  mocks.transcript = {
    items: [],
    loading: false,
    error: "",
    hasMore: false,
    streaming: "",
    loadEarlier: vi.fn().mockResolvedValue(undefined),
  };
  mocks.session = {
    machine_id: "hub",
    session_id: "c1",
    title: "Agent",
    cwd: "/code",
    status: "idle",
    agent: "claude",
    context_tokens: 80_000,
    context_window: 200_000,
  };
  mocks.api.mockReset().mockResolvedValue({});
  mocks.apiOp.mockReset().mockResolvedValue({ delivered: true });
  mocks.toast.mockReset();
  setRoute("c1", null);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  host.remove();
  setRoute("c1", null);
});

async function waitForSelector<T extends Element>(selector: string, container: ParentNode = document): Promise<T> {
  for (let i = 0; i < 300; i++) {
    const el = container.querySelector<T>(selector);
    if (el) return el;
    await act(async () => {
      await new Promise((r) => setTimeout(r, 10));
    });
  }
  throw new Error(`Selector not found: ${selector}`);
}

describe("ChatView one-click /compact preconditions", () => {
  it("disables /compact with a clear reason while a task route is active or setup gate is blocked", async () => {
    setRoute("c1", "todo-1");
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    const meter = await waitForSelector<HTMLButtonElement>('[data-composer-usage] button[aria-haspopup="dialog"]', host);
    await act(async () => {
      meter.click();
    });
    const dialog = await waitForSelector<HTMLElement>("[data-session-insights]");
    const routedBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(routedBtn).not.toBeNull();
    expect(routedBtn.disabled).toBe(true);
    expect(routedBtn.getAttribute("data-insights-compact-disabled-reason")).toBe("routed");
    expect(dialog.querySelector("[data-insights-compact-reason]")?.textContent).toBeTruthy();
    await act(async () => {
      routedBtn.click();
    });
    expect(mocks.apiOp).not.toHaveBeenCalled();

    // Clear route, enable setup gate block -> stays visible and disabled with blocked reason
    setRoute("c1", null);
    mocks.blocked = { label: "Finish setup", onClick: vi.fn() };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    const blockedBtn = document.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(blockedBtn).not.toBeNull();
    expect(blockedBtn.disabled).toBe(true);
    expect(blockedBtn.getAttribute("data-insights-compact-disabled-reason")).toBe("blocked");
    await act(async () => {
      blockedBtn.click();
    });
    expect(mocks.apiOp).not.toHaveBeenCalled();
  });

  it("keeps popover open and surfaces failure toast when send resolves false at click time", async () => {
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    const meter = await waitForSelector<HTMLButtonElement>('[data-composer-usage] button[aria-haspopup="dialog"]', host);
    await act(async () => {
      meter.click();
    });
    const dialog = await waitForSelector<HTMLElement>("[data-session-insights]");
    const compactBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(compactBtn).not.toBeNull();

    // Simulate session becoming read-only right before click so deliver() resolves false
    mocks.session = { ...mocks.session, capabilities: { send: false } };
    await act(async () => {
      compactBtn.click();
    });

    expect(mocks.apiOp).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith(expect.any(String), "error");
    expect(document.querySelector("[data-session-insights]")).not.toBeNull();
  });

  it("keeps assistant one-click compact available even when offlineLine disables the composer, while still gating agents", async () => {
    mocks.features = [COMPACT_FEATURE];
    mocks.session = { ...mocks.session, assistant: true };

    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" assistant offline="Computer offline" />);
    });
    const meter = await waitForSelector<HTMLButtonElement>('[data-composer-usage] button[aria-haspopup="dialog"]', host);
    await act(async () => {
      meter.click();
    });
    const dialog = await waitForSelector<HTMLElement>("[data-session-insights]");
    const compactBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(compactBtn).not.toBeNull();

    await act(async () => {
      compactBtn.click();
    });
    expect(mocks.api).toHaveBeenCalledWith("/assistant/conversations/c1/compact", {
      method: "POST",
      json: { machine_id: "hub" },
    });

    // Agent chat with offlineLine keeps /compact visible in disabled state and does not send
    mocks.session = { ...mocks.session, assistant: false };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" offline="Computer offline" />);
    });
    const agentMeter = await waitForSelector<HTMLButtonElement>('[data-composer-usage] button[aria-haspopup="dialog"]', host);
    await act(async () => {
      agentMeter.click();
    });
    const agentDialog = await waitForSelector<HTMLElement>("[data-session-insights]");
    const offlineBtn = agentDialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(offlineBtn).not.toBeNull();
    expect(offlineBtn.disabled).toBe(true);
    expect(offlineBtn.getAttribute("data-insights-compact-disabled-reason")).toBe("blocked");
    await act(async () => {
      offlineBtn.click();
    });
    expect(mocks.apiOp).not.toHaveBeenCalled();
  });

  it("uses assistant_compact instead of agent /compact when session.assistant is true on a generic ChatView without the assistant prop", async () => {
    mocks.features = [COMPACT_FEATURE];
    mocks.session = { ...mocks.session, assistant: true };

    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" offline="Computer offline" />);
    });
    const meter = await waitForSelector<HTMLButtonElement>('[data-composer-usage] button[aria-haspopup="dialog"]', host);
    await act(async () => {
      meter.click();
    });
    const dialog = await waitForSelector<HTMLElement>("[data-session-insights]");
    const compactBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(compactBtn).not.toBeNull();
    expect(compactBtn.textContent).not.toContain("/compact");

    await act(async () => {
      compactBtn.click();
    });
    expect(mocks.apiOp).not.toHaveBeenCalled();
    expect(mocks.api).toHaveBeenCalledWith("/assistant/conversations/c1/compact", {
      method: "POST",
      json: { machine_id: "hub" },
    });
  });

  it("gates /compact with the busy wait reason during ChatView's local streaming/awaiting handoff window while hub state is still idle", async () => {
    // 1. Streaming preview active while hub session.status is still idle
    mocks.transcript = {
      ...mocks.transcript,
      items: [],
      hasMore: false,
      streaming: "Drafting reply…",
    };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    const meter = await waitForSelector<HTMLButtonElement>('[data-composer-usage] button[aria-haspopup="dialog"]', host);
    await act(async () => {
      meter.click();
    });
    const dialog = await waitForSelector<HTMLElement>("[data-session-insights]");
    const streamingBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(streamingBtn).not.toBeNull();
    expect(streamingBtn.disabled).toBe(true);
    expect(streamingBtn.getAttribute("data-insights-compact-disabled-reason")).toBe("busy");
    expect(dialog.querySelector("[data-insights-compact-reason]")?.textContent).toBe(
      t("chat-sessioninsights.compact_disabled_busy"),
    );
    await act(async () => {
      streamingBtn.click();
    });
    expect(mocks.apiOp).not.toHaveBeenCalled();

    // 2. Just-sent user message awaiting reply while hub session.status is still idle
    mocks.transcript = {
      ...mocks.transcript,
      items: [
        {
          id: "u-fresh",
          seq: 1,
          role: "user",
          kind: "text",
          ts: new Date().toISOString(),
          text: "Summarize the diff",
        },
      ],
      hasMore: false,
      streaming: "",
    };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    const awaitingBtn = document.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(awaitingBtn).not.toBeNull();
    expect(awaitingBtn.disabled).toBe(true);
    expect(awaitingBtn.getAttribute("data-insights-compact-disabled-reason")).toBe("busy");
    expect(document.querySelector("[data-insights-compact-reason]")?.textContent).toBe(
      t("chat-sessioninsights.compact_disabled_busy"),
    );

    // 3. Once a reply arrives and streaming ends, /compact becomes enabled again
    mocks.transcript = {
      ...mocks.transcript,
      items: [
        ...mocks.transcript.items,
        {
          id: "a-done",
          seq: 2,
          role: "assistant",
          kind: "text",
          ts: new Date().toISOString(),
          text: "Here is the summary.",
          usage: [{ model: "claude-sonnet-4-5", in: 1200, out: 300 }],
        },
      ],
      hasMore: true,
      streaming: "",
    };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    const readyBtn = document.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(readyBtn.disabled).toBe(false);
    expect(readyBtn.getAttribute("data-insights-compact-disabled-reason")).toBeNull();
    // With hasMore=true, cumulative usage scope explicitly qualifies that earlier history is excluded
    expect(document.querySelector("[data-insights-tokens-scope]")?.textContent).toBe(
      t("chat-sessioninsights.tokens_scope_hint_partial"),
    );
  });
});
