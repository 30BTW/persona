import { describe, expect, it } from "vitest";
import { groupPreview } from "../lib/conversation-groups";
import type { AssistantInfo, Session } from "../lib/types";
import { personaChatOrder } from "./sidebar-persona-order";

const EMPTY_MUTES = { spaces: [], sessions: [] };

const at = (minutesAgo: number) => new Date(Date.UTC(2026, 11, 10, 12, 0) - minutesAgo * 60_000).toISOString();

const chat = (id: string, minutesAgo: number, extra: Partial<Session> = {}): Session =>
  ({
    machine_id: "hub",
    session_id: id,
    title: `Chat ${id}`,
    cwd: "/persona",
    status: "idle",
    state: "idle",
    assistant: true,
    origin: "user",
    updated_at: at(minutesAgo),
    ...extra,
  }) as Session;

describe("personaChatOrder with server-backed ordinary pins (#31269)", () => {
  it("resolves pinned conversations before Recent auto-task filters and caps, and renders each conversation at most once", () => {
    const conversations = [
      chat("main", 0),
      chat("dir-1", 40),
      chat("pin-old", 900, { tags: ["Work"] }),
      chat("pin-task", 800, { origin: "task" }),
      chat("pin-wait", 700, { status: "blocked", state: "needs_you" }),
      chat("tag-1", 10, { tags: ["Work"] }),
      chat("wait-1", 15, { status: "blocked", state: "needs_you" }),
      chat("r1", 1),
      chat("r2", 2),
      chat("r3", 3),
    ];
    const assistant: AssistantInfo = {
      machine_id: "hub",
      main: "main",
      leaders: ["dir-1"],
      conversation_groups: [{ tag: "Work", color: "blue" }],
      pinned_conversations: [
        { conversation_id: "pin-task", machine_id: "hub" },
        { conversation_id: "pin-old", machine_id: "hub" },
        { conversation_id: "pin-wait", machine_id: "hub" },
        { conversation_id: "dir-1", machine_id: "hub" },
      ],
      recent_task_chats: false,
      conversations,
    };

    const order = personaChatOrder({
      assistant,
      conversations,
      preview: groupPreview(assistant),
      recentCount: 2,
      mutes: EMPTY_MUTES,
      sections: { showPinnedSection: true, showTagGroups: true, showWaitingSection: true, showRecentSection: true },
    });

    expect(order.directions.map((d) => d.id)).toEqual(["dir-1"]);
    expect(order.pinned.map((s) => s.session_id)).toEqual(["pin-task", "pin-old", "pin-wait"]);
    expect(order.displayedPins.map((s) => s.session_id)).toEqual(["pin-task", "pin-old", "pin-wait"]);
    // Pinned chats never duplicate into tag groups, waiting, or recent when Pinned is shown.
    expect(order.tagGroups.flatMap((g) => g.items.map((s) => s.session_id))).toEqual(["tag-1"]);
    expect(order.plan.waiting.map((s) => s.session_id)).toEqual(["wait-1"]);
    expect(order.plan.recent.map((s) => s.session_id)).toEqual(["r1", "r2"]);
    // Group editor still sees pinned chats so custom tags remain editable.
    expect(order.groupableChats.map((s) => s.session_id)).toContain("pin-old");
  });

  it("falls pinned conversations back to tag groups / waiting / recent when Directions & Pinned section is hidden", () => {
    const conversations = [
      chat("main", 0),
      chat("pin-tagged", 20, { tags: ["Focus"] }),
      chat("pin-wait", 30, { status: "blocked", state: "needs_you" }),
      chat("pin-recent", 1),
      chat("r1", 2),
    ];
    const assistant: AssistantInfo = {
      machine_id: "hub",
      main: "main",
      leaders: [],
      conversation_groups: [{ tag: "Focus", color: "green" }],
      pinned_conversations: [
        { conversation_id: "pin-tagged", machine_id: "hub" },
        { conversation_id: "pin-wait", machine_id: "hub" },
        { conversation_id: "pin-recent", machine_id: "hub" },
      ],
      conversations,
    };

    const order = personaChatOrder({
      assistant,
      conversations,
      preview: groupPreview(assistant),
      recentCount: 5,
      mutes: EMPTY_MUTES,
      sections: { showPinnedSection: false, showTagGroups: true, showWaitingSection: true, showRecentSection: true },
    });

    expect(order.pinned.map((s) => s.session_id)).toEqual(["pin-tagged", "pin-wait", "pin-recent"]);
    expect(order.displayedPins).toEqual([]);
    expect(order.tagGroups.flatMap((g) => g.items.map((s) => s.session_id))).toEqual(["pin-tagged"]);
    expect(order.plan.waiting.map((s) => s.session_id)).toEqual(["pin-wait"]);
    expect(order.plan.recent.map((s) => s.session_id)).toEqual(["pin-recent", "r1"]);
  });
});
