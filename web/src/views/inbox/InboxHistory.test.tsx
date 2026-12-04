// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t, type Lang } from "../../i18n";
import type { AssistantNotification, InteractionHistoryRecord } from "../../lib/notifications-timeline";
import type { Todo } from "../../lib/todos";
import type { Interaction, Machine, Session } from "../../lib/types";

(globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;

const apiMock = vi.hoisted(() => vi.fn());
const fakeStore = vi.hoisted(() => ({
  interactions: [] as Interaction[],
  todos: [] as Todo[],
  machines: [{ id: "mac-1", name: "Studio Mac", online: true }] as Machine[],
  sessions: [] as Session[],
  assistant: {
    machine_id: "mac-1",
    main: "chat-main",
    conversations: [{ machine_id: "mac-1", session_id: "chat-main", title: "Main chat", cwd: "", status: "idle", assistant: true }] as Session[],
  },
}));

vi.mock("../../lib/api", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (...args: unknown[]) => apiMock(...args),
  };
});

vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    onHubEvent: () => () => {},
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({
        ...real.getState(),
        loaded: true,
        machines: fakeStore.machines,
        interactions: fakeStore.interactions,
        todos: fakeStore.todos,
        assistant: fakeStore.assistant as ReturnType<typeof real.getState>["assistant"],
      }),
  };
});

vi.mock("../../lib/sessions", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/sessions")>();
  return {
    ...real,
    useAgentSessions: () => fakeStore.sessions,
  };
});

const { ApiError } = await import("../../lib/api");
const { InboxHistory } = await import("./InboxHistory");

async function flush() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

describe("Inbox History tab", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    apiMock.mockReset();
    fakeStore.interactions = [];
    fakeStore.todos = [];
    fakeStore.sessions = [];
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
  });

  it("shows records and answered requests newest first, leaves waiting requests to Needs you, filters with no counts, and acks items", async () => {
    const notifications: AssistantNotification[] = [
      {
        id: "ntf_alert",
        kind: "notify_user",
        title: "Canary finished",
        body: "All regions healthy",
        at: "2026-12-01T12:00:00Z",
        machine_id: "mac-1",
        session_id: "sched-canary",
        task_title: "Canary Watch",
        ack: { state: "unhandled" },
      },
      {
        id: "run:r_done",
        kind: "routine_push",
        title: "Daily summary",
        at: "2026-12-01T08:00:00Z",
        machine_id: "mac-1",
        session_id: "sched-daily",
        run_status: "ok",
        ack: { state: "handled", at: "2026-12-01T08:10:00Z" },
      },
    ];
    const history: InteractionHistoryRecord[] = [
      {
        interaction: {
          id: "ix_replied",
          kind: "question",
          machine_id: "mac-1",
          session_id: "chat-main",
          questions: [{ header: "Target branch", question: "Merge to main?" }],
          created_at: "2026-12-01T09:00:00Z",
        },
        status: "resolved",
        resolved_at: "2026-12-01T09:05:00Z",
        resolution: { option: "Yes", answered_by: "user" },
        ended_by: "device",
        answered_via: { kind: "device", device_id: "dev_web", device: "Work browser", platform: "web", role: "full", owner: true },
      },
    ];
    fakeStore.interactions = [
      {
        id: "ix_live",
        kind: "permission",
        machine_id: "mac-1",
        session_id: "agent-1",
        tool_name: "Bash",
        tool_input: { command: "npm test" },
        created_at: "2026-12-01T13:00:00Z",
      },
    ];
    fakeStore.todos = [
      {
        id: "todo_need",
        title: "Approve schema rollout",
        effective_direction_name: "Storage",
        created_at: "2026-12-01T11:00:00Z",
        updated_at: "2026-12-01T11:30:00Z",
        supervision: { supervisor: "dir-storage", state: "needs_user", reviews: [{ at: "2026-12-01T11:30:00Z", verdict: "needs_user", reason: "Confirm window" }] },
        ask: { outcome: "decide", asked_at: "2026-12-01T11:30:00Z", verdict: "Confirm window", options: [{ label: "Now", leads_to: "" }, { label: "Tonight", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
    ];

    apiMock.mockImplementation(async (path: string, opts?: { method?: string; json?: { state?: "handled" | "unhandled" } }) => {
      if (path.startsWith("/assistant/notifications?") || path === "/assistant/notifications") {
        return { notifications };
      }
      if (path.startsWith("/interactions/history")) {
        return { interactions: history };
      }
      if (path === "/assistant/notifications/ntf_alert/ack" && opts?.method === "POST") {
        return {
          notification: {
            ...notifications[0],
            ack:
              opts.json?.state === "unhandled"
                ? { state: "unhandled" }
                : { state: "handled", at: "2026-12-01T13:05:00Z" },
          },
        };
      }
      throw new Error(`unexpected api call: ${path}`);
    });

    await act(async () => {
      root.render(<InboxHistory />);
    });
    await flush();

    // Default filter is All, newest first. The waiting card (ix_live) and the open decision (todo_need) are Needs
    // you's: not here (#22964).
    const rows = () => [...host.querySelectorAll<HTMLElement>("[data-notification-row]")].map((el) => el.dataset.notificationRow);
    expect(rows()).toEqual(["ntf:ntf_alert", "ix:ix_replied", "ntf:run:r_done"]);
    expect(host.querySelector('[data-filter-status="all"]')?.getAttribute("aria-pressed")).toBe("true");
    // No counts on the filters: each says only its name.
    for (const el of host.querySelectorAll<HTMLElement>("[data-filter-status], [data-filter-type]")) expect(el.textContent).not.toMatch(/\d/);

    // Verify direct link to scheduled-task conversation outside sidebar Recent.
    const alertRow = host.querySelector<HTMLElement>('[data-notification-row="ntf:ntf_alert"]')!;
    const alertLink = alertRow.querySelector<HTMLAnchorElement>("[data-notification-primary-link]")!;
    expect(alertLink.getAttribute("href")).toBe("/persona/sched-canary?machine=mac-1");
    // Where the card was answered (#22663).
    const repliedRow = host.querySelector<HTMLElement>('[data-notification-row="ix:ix_replied"]')!;
    expect(repliedRow.querySelector("[data-notification-answered-via]")?.textContent).toBe("在「Work browser」上");
    expect(host.querySelector('[data-notification-row="ntf:run:r_done"] [data-notification-answered-via]')).toBeNull();

    // Unhandled: only the alert.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-filter-status="unhandled"]')!.click();
    });
    expect(rows()).toEqual(["ntf:ntf_alert"]);

    // Mark ntf_alert handled -> it leaves Unhandled at once.
    const ackBtn = host.querySelector<HTMLElement>('[data-notification-row="ntf:ntf_alert"]')!.querySelector<HTMLButtonElement>("button")!;
    await act(async () => {
      ackBtn.click();
    });
    await flush();

    expect(apiMock).toHaveBeenCalledWith(
      "/assistant/notifications/ntf_alert/ack",
      expect.objectContaining({ method: "POST", json: { state: "handled" } }),
    );
    expect(rows()).toEqual([]);
    expect(host.querySelector("[data-notifications-empty]")).not.toBeNull();

    // Handled -> the alert, the answered card and the run.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-filter-status="handled"]')!.click();
    });
    expect(rows()).toEqual(["ntf:ntf_alert", "ix:ix_replied", "ntf:run:r_done"]);
  });

  it("lands on the record a link names: filters opened up, scrolled to and outlined", async () => {
    const notifications: AssistantNotification[] = [
      { id: "ntf_new", kind: "notify_user", title: "Newer", at: "2026-12-01T12:00:00Z", ack: { state: "unhandled" } },
      { id: "ntf_old", kind: "notify_user", title: "Older", at: "2026-12-01T08:00:00Z", ack: { state: "handled", at: "2026-12-01T08:05:00Z" } },
    ];
    apiMock.mockImplementation(async (path: string) => {
      if (path.startsWith("/assistant/notifications")) return { notifications };
      if (path.startsWith("/interactions/history")) return { interactions: [] };
      throw new Error(`unexpected api call: ${path}`);
    });
    const scrolled: string[] = [];
    // jsdom has no scrollIntoView
    const had = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollIntoView");
    HTMLElement.prototype.scrollIntoView = function (this: HTMLElement) {
      scrolled.push(this.dataset.notificationRow ?? "");
    };
    try {
      // a hub link names the record by its own id (`/notifications/<id>`)
      await act(async () => {
        root.render(<InboxHistory focus="ntf_old" />);
      });
      await flush();
      const row = host.querySelector<HTMLElement>('[data-notification-row="ntf:ntf_old"]')!;
      expect(row.dataset.notificationFocused).toBe("true");
      expect(document.activeElement).toBe(row);
      expect(scrolled).toEqual(["ntf:ntf_old"]);
      expect(host.querySelector('[data-notification-row="ntf:ntf_new"]')?.hasAttribute("data-notification-focused")).toBe(false);
    } finally {
      if (had) Object.defineProperty(HTMLElement.prototype, "scrollIntoView", had);
      else delete (HTMLElement.prototype as Partial<HTMLElement>).scrollIntoView;
    }
  });

  it("falls back to /assistant/runs when connected to an older hub returning 404", async () => {
    apiMock.mockImplementation(async (path: string) => {
      if (path.startsWith("/assistant/notifications")) {
        throw new ApiError(404, "not found", {});
      }
      if (path === "/assistant/runs") {
        return {
          runs: [
            {
              id: "r_legacy",
              kind: "routine",
              ref_id: "job-legacy",
              title: "Legacy digest",
              due: "2026-12-01T08:00:00Z",
              at: "2026-12-01T08:00:02Z",
              status: "ok",
              machine_id: "mac-1",
              session_id: "sched-legacy",
            },
          ],
        };
      }
      if (path.startsWith("/interactions/history")) {
        return { interactions: [] };
      }
      throw new Error(`unexpected api call: ${path}`);
    });

    await act(async () => {
      root.render(<InboxHistory />);
    });
    await flush();

    const rows = [...host.querySelectorAll<HTMLElement>("[data-notification-row]")];
    expect(rows.map((el) => el.dataset.notificationRow)).toEqual(["ntf:run:r_legacy"]);
    expect(rows[0].querySelector<HTMLAnchorElement>("[data-notification-primary-link]")?.getAttribute("href")).toBe("/persona/sched-legacy?machine=mac-1");
  });

  it("shows localized plain-language held reasons in en, zh-Hans, and ja, falls back on unknown reasons, and hides them when not held", async () => {
    const cases: { id: string; held: boolean; held_reason?: string; key?: string }[] = [
      { id: "ntf_not_owner", held: true, held_reason: "decision_gate_not_owner_action", key: "notifications.held_reason_not_owner_action" },
      { id: "ntf_quote_unverified", held: true, held_reason: "decision_gate_quote_unverified", key: "notifications.held_reason_quote_unverified" },
      { id: "ntf_quote_used", held: true, held_reason: "decision_gate_quote_used", key: "notifications.held_reason_quote_used" },
      { id: "ntf_ln_p1", held: true, held_reason: "ln_p1_held", key: "notifications.held_reason_briefing" },
      { id: "ntf_ln_p2", held: true, held_reason: "ln_p2_silent", key: "notifications.held_reason_silent" },
      { id: "ntf_ln_dedup", held: true, held_reason: "ln_dedup_12h", key: "notifications.held_reason_dedup_12h" },
      { id: "ntf_attn_fragment", held: true, held_reason: "attn_fragment_batch", key: "notifications.held_reason_fragment_batch" },
      { id: "ntf_attn_immersive", held: true, held_reason: "attn_immersive_held", key: "notifications.held_reason_immersive" },
      { id: "ntf_attn_quiet", held: true, held_reason: "attn_quiet_held", key: "notifications.held_reason_quiet" },
      { id: "ntf_attn_deep", held: true, held_reason: "attn_deep_deferred", key: "notifications.held_reason_deep_deferred" },
      { id: "ntf_unknown", held: true, held_reason: "future_unknown_gate", key: "notifications.held_reason_generic" },
      { id: "ntf_empty_reason", held: true, held_reason: "", key: "notifications.held_reason_generic" },
      { id: "ntf_not_held", held: false, held_reason: "decision_gate_not_owner_action" },
    ];
    const notifications: AssistantNotification[] = cases.map((c, index) => ({
      id: c.id,
      kind: "notify_user",
      title: `Notice ${index}`,
      at: `2026-12-01T12:${String(index).padStart(2, "0")}:00Z`,
      held: c.held,
      held_reason: c.held_reason,
      ack: { state: "unhandled" },
    }));

    const forbidden = /\b(decision[_ ]?gate|held_reason|owner_quote|ln_p[0-9]|attn_|P[012])\b/i;

    try {
      for (const lang of ["en", "zh-Hans", "ja"] as Lang[]) {
        await initI18n(lang);
        apiMock.mockImplementation(async (path: string) => {
          if (path.startsWith("/assistant/notifications")) return { notifications };
          if (path.startsWith("/interactions/history")) return { interactions: [] };
          throw new Error(`unexpected api call: ${path}`);
        });

        await act(async () => {
          root.render(<InboxHistory />);
        });
        await flush();

        for (const c of cases) {
          const row = host.querySelector<HTMLElement>(`[data-notification-row="ntf:${c.id}"]`)!;
          expect(row).not.toBeNull();
          const reasonEl = row.querySelector<HTMLElement>("[data-notification-held-reason]");
          if (!c.held) {
            expect(reasonEl).toBeNull();
          } else {
            expect(reasonEl).not.toBeNull();
            const expectedText = t(c.key!);
            expect(expectedText).not.toBe(c.key);
            expect(reasonEl!.textContent).toBe(expectedText);
            expect(reasonEl!.textContent).not.toMatch(forbidden);
          }
        }

        await act(async () => {
          root.unmount();
        });
        root = createRoot(host);
      }
    } finally {
      await initI18n("zh-Hans");
    }
  });
});
