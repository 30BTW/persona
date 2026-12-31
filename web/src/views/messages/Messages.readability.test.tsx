// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MessagingSourceProvider } from "../../lib/messaging-sources";
import { initI18n } from "../../i18n";
import { Chip } from "../inbox/InboxParts";
import { CollabGroupModal } from "./CollabGroupModal";
import { COLLAB_QUARANTINE_BTN_CLASS, CollabBubbleAtom, collabMentionChipClass } from "./MessagesAtoms";
import { MessagingThread } from "./MessagingThread";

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

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: () => Promise.resolve({}),
}));

vi.mock("../../lib/agents", async (original) => ({
  ...(await original<typeof import("../../lib/agents")>()),
  useAgentList: () => ({ sessions: [], loaded: true, error: "" }),
  refreshAgentSessions: () => Promise.resolve(),
}));

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const state = {
    ...real.getState(),
    loaded: true,
    assistant: {
      machine_id: "m1",
      main: "s1",
      conversations: [{ machine_id: "m1", session_id: "s1", title: "Assistant", cwd: "", status: "idle" }],
    },
    sessions: {},
    sessionSummaries: [],
  };
  return {
    ...real,
    onHubEvent: () => () => {},
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      sel(state as unknown as ReturnType<typeof real.getState>),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeProvider(canSend: boolean): MessagingSourceProvider {
  return {
    source: {
      id: "demo",
      name: "Demo",
      extension: "demo",
      capabilities: canSend ? ["send"] : [],
    },
    capabilities: {
      canSend,
      canRead: false,
      isReadOnly: !canSend,
      hasAccounts: false,
      hasPinned: false,
      hasMentions: false,
      hasAttachments: false,
      hasAttachmentReplies: false,
      hasThreads: false,
      hasTopics: false,
      hasReactions: false,
      hasReadReceipts: false,
      hasChatPins: false,
      hasProfiles: false,
      hasURLPreviews: false,
    },
    status: vi.fn().mockResolvedValue({ state: "connected" }),
    conversations: vi.fn().mockResolvedValue({ conversations: [] }),
    messages: vi.fn().mockResolvedValue({
      messages: [
        {
          id: "m1",
          mine: false,
          text: "First line of a multi-line message\nSecond line for readability check",
          created_at: "2026-12-10T10:00:00Z",
          sender: { id: "u1", name: "Alex", kind: "user" },
        },
      ],
      has_older: false,
    }),
    send: canSend ? vi.fn().mockResolvedValue({}) : undefined,
    mediaUrl: (path: string) => path,
  };
}

describe("Messages readability (14px/22px prose and 12px elastic controls)", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    await initI18n("en");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    await initI18n("zh-Hans");
  });

  it("renders MessagingThread bubbles and composer with 14px / 1.57 scalable line-height", async () => {
    await act(async () => {
      root.render(<MessagingThread provider={makeProvider(true)} conversationId="c1" />);
    });
    await flush();

    const bubble = [...host.querySelectorAll<HTMLElement>("div")].find((el) =>
      el.textContent?.includes("First line of a multi-line message") && el.className.includes("rounded-[14px]"),
    )!;
    expect(bubble).toBeDefined();
    expect(bubble.className).toContain("text-sm");
    expect(bubble.className).toContain("leading-[1.57]");
    expect(bubble.className).not.toContain("text-tree-row");

    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(textarea).not.toBeNull();
    expect(textarea.className).toContain("text-sm");
    expect(textarea.className).toContain("leading-[1.57]");
    expect(textarea.className).not.toContain("text-tree-row");
  });

  it("renders read-only send-bar notice with text-label and elastic min-height", async () => {
    await act(async () => {
      root.render(<MessagingThread provider={makeProvider(false)} conversationId="c1" />);
    });
    await flush();

    const notice = host.querySelector<HTMLElement>('[data-testid="messaging-readonly-notice"]')!;
    expect(notice).not.toBeNull();
    expect(notice.className).toContain("text-label");
    expect(notice.className).toContain("min-h-7");
    expect(notice.className).not.toContain("text-submeta");
  });

  it("uses 14px/1.57 on CollabBubbleAtom and text-label + elastic min-height on interactive chips and controls", () => {
    const bubbleHtml = renderToStaticMarkup(<CollabBubbleAtom text="Multi-line reply" />);
    expect(bubbleHtml).toContain("text-sm");
    expect(bubbleHtml).toContain("leading-[1.57]");
    expect(bubbleHtml).not.toContain("text-tree-row");

    expect(COLLAB_QUARANTINE_BTN_CLASS).toContain("text-label");
    expect(COLLAB_QUARANTINE_BTN_CLASS).toContain("min-h-7");
    expect(COLLAB_QUARANTINE_BTN_CLASS).not.toContain("text-submeta");

    const mentionClass = collabMentionChipClass(false);
    expect(mentionClass).toContain("text-label");
    expect(mentionClass).toContain("min-h-[26px]");
    expect(mentionClass).not.toContain("text-submeta");

    const chipHtml = renderToStaticMarkup(<Chip on={false} onClick={() => {}}>Account A</Chip>);
    const chipClasses = (chipHtml.match(/class="([^"]+)"/)?.[1] ?? "").split(/\s+/);
    expect(chipClasses).toContain("text-label");
    expect(chipClasses).toContain("min-h-7");
    expect(chipClasses).not.toContain("h-7");
  });

  it("upgrades CollabGroupModal form labels and role selector to text-label with elastic min-height", async () => {
    await act(async () => {
      root.render(
        <CollabGroupModal
          open
          initialMemberKey="persona:m1/s1"
          onClose={() => {}}
          onCreated={() => {}}
        />,
      );
    });
    await flush();

    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
    expect(dialog).not.toBeNull();
    const roleSelect = dialog.querySelector<HTMLSelectElement>("select")!;
    expect(roleSelect).not.toBeNull();
    expect(roleSelect.className).toContain("text-label");
    expect(roleSelect.className).toContain("min-h-7");
    expect(roleSelect.className).not.toContain("text-submeta");

    const labels = [...dialog.querySelectorAll<HTMLElement>("label.flex-col > span")];
    expect(labels.length).toBeGreaterThanOrEqual(2);
    for (const label of labels) {
      expect(label.className).toContain("text-label");
      expect(label.className).not.toContain("text-submeta");
    }
    const textInputs = [...dialog.querySelectorAll<HTMLInputElement>("label.flex-col > input")];
    expect(textInputs.length).toBeGreaterThanOrEqual(2);
    for (const input of textInputs) {
      expect(input.className).toContain("min-h-8");
      expect(input.className).toContain("text-sm");
      expect(input.className).toContain("leading-[1.57]");
    }
  });
});
