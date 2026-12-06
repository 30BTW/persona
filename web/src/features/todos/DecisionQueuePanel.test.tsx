// @vitest-environment jsdom
import { todoID } from "../../lib/ids-wire";
import { todoAskID, type TodoDecisionGroupsResponse } from "../../lib/todo-board-wire";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TodoDecisionBatchItem, TodoDecisionBatchResponse } from "../../lib/todos";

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

const apiMock = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: unknown) => apiMock(path, init),
}));

const { initI18n } = await import("../../i18n");
const { submitTodoDecisionsBatch } = await import("./dialogs/decision-queue-api");
import type { DecisionQueueItem } from "./DecisionQueuePanel";
const { DecisionQueuePanel } = await import("./DecisionQueuePanel");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const NOW = "2026-11-26T00:00:00Z";

function makeDecisionTodo(id: string, title: string, opts: { recommend?: string; options?: string[]; verdict?: string; question?: string } = {}): DecisionQueueItem {
  return {
    todo_id: todoID(id),
    title,
    ask_id: todoAskID("ask-" + id),
    asked_at: NOW,
    ask: {
      outcome: "decide",
      verdict: opts.verdict ?? `Decide on ${title}`,
      question: opts.question ?? `Which approach for ${title}?`,
      recommend: opts.recommend,
      asked_at: NOW,
      options: (opts.options ?? ["Approve", "Reject"]).map((label) => ({ label, leads_to: "" })),
    },
  };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(async () => {
  await initI18n("en");
  apiMock.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("DecisionQueuePanel (#15757)", () => {
  it("keeps both selection modes bound to the ask shown before a refresh", async () => {
    const original = [makeDecisionTodo("t1", "Pick a date"), makeDecisionTodo("t2", "Start the rollout")];
    const newRound = "2026-11-26T00:01:00Z";
    const updated = original.map((td) => ({
      ...td,
      asked_at: newRound,
      ask_id: todoAskID("next-" + td.todo_id),
      ask: { ...td.ask, asked_at: newRound, question: "What about the next window?" },
    }));
    const submit = vi.fn(async (): Promise<TodoDecisionBatchResponse> => ({ results: [], succeeded: 0, failed: 0 }));
    const render = (items: DecisionQueueItem[]) => <DecisionQueuePanel open items={items} onClose={() => {}} onSubmitBatch={submit} />;
    const option = () => document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t1"][data-option="Approve"]')!;
    const checkbox = () => document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t2"]')!;
    const button = () => document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!;

    await act(async () => root.render(render(original)));
    await act(async () => option().click());
    await act(async () => checkbox().click());
    const input = document.querySelector<HTMLInputElement>('[data-testid="decision-queue-shared-reply"]')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Use the first window");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(document.querySelector('[data-testid="decision-queue-ready-count"]')?.textContent).toContain("2 / 2");

    await act(async () => root.render(render(updated)));
    expect(option().getAttribute("aria-pressed")).toBe("false");
    expect(checkbox().checked).toBe(false);
    expect(button().disabled).toBe(true);
    expect(input.value).toBe("Use the first window");
    await act(async () => option().click());
    await act(async () => button().click());
    expect(submit).toHaveBeenCalledExactlyOnceWith([{ todo_id: "t1", option: "Approve", expected_asked_at: newRound, expected_ask_id: "next-t1" }]);
  });

  it("never pre-selects or auto-picks recommended options on open", async () => {
    const items = [
      makeDecisionTodo("t1", "Release PR", { recommend: "Ship now", options: ["Ship now", "Hold"] }),
      makeDecisionTodo("t2", "Database migration", { recommend: "Run online", options: ["Run online", "Schedule window"] }),
    ];
    const onSubmitBatch = vi.fn(async (): Promise<TodoDecisionBatchResponse> => ({
      results: [],
      succeeded: 0,
      failed: 0,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel open items={items} onClose={() => {}} onSubmitBatch={onSubmitBatch} />,
      );
    });
    await flush();

    // Recommended badges are shown as visual cues only; every option starts aria-pressed="false".
    const optionButtons = [...document.querySelectorAll<HTMLButtonElement>('[data-testid="decision-queue-option"]')];
    expect(optionButtons.length).toBe(4);
    for (const btn of optionButtons) {
      expect(btn.getAttribute("aria-pressed")).toBe("false");
    }
    expect(document.querySelectorAll('[data-testid="decision-queue-recommended-badge"]').length).toBe(2);

    // Ready count starts at 0 / 2 and submit button is disabled.
    expect(document.querySelector('[data-testid="decision-queue-ready-count"]')?.textContent).toContain("0 / 2");
    const submitBtn = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]');
    expect(submitBtn?.disabled).toBe(true);
    expect(onSubmitBatch).not.toHaveBeenCalled();
  });

  it("submits distinct per-item explicit options (Mode A) and supports toggling off", async () => {
    const items = [
      makeDecisionTodo("t1", "Release PR", { recommend: "Ship now", options: ["Ship now", "Hold"] }),
      makeDecisionTodo("t2", "Database migration", { options: ["Run online", "Schedule window"] }),
    ];
    const onRefresh = vi.fn();
    const onSubmitBatch = vi.fn(async (batch: readonly TodoDecisionBatchItem[]): Promise<TodoDecisionBatchResponse> => ({
      results: batch.map((b) => ({ todo_id: b.todo_id, ok: true })),
      succeeded: batch.length,
      failed: 0,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel open items={items} onClose={() => {}} onRefresh={onRefresh} onSubmitBatch={onSubmitBatch} />,
      );
    });
    await flush();

    const optHold = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t1"][data-option="Hold"]')!;
    const optOnline = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t2"][data-option="Run online"]')!;

    // Click and toggle off t1, then click again.
    await act(async () => optHold.click());
    expect(optHold.getAttribute("aria-pressed")).toBe("true");
    await act(async () => optHold.click());
    expect(optHold.getAttribute("aria-pressed")).toBe("false");
    await act(async () => optHold.click());
    await act(async () => optOnline.click());
    await flush();

    expect(document.querySelector('[data-testid="decision-queue-ready-count"]')?.textContent).toContain("2 / 2");
    const submitBtn = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!;
    expect(submitBtn.disabled).toBe(false);

    await act(async () => submitBtn.click());
    await flush();

    expect(onSubmitBatch).toHaveBeenCalledTimes(1);
    expect(onSubmitBatch).toHaveBeenCalledWith([
      { todo_id: "t1", option: "Hold", expected_asked_at: NOW, expected_ask_id: "ask-t1" },
      { todo_id: "t2", option: "Run online", expected_asked_at: NOW, expected_ask_id: "ask-t2" },
    ]);
    expect(onRefresh).toHaveBeenCalledTimes(1);
    expect(document.querySelectorAll('[data-testid="decision-queue-item"][data-settled="true"]').length).toBe(2);
  });

  it("supports multi-select shared custom reply (Mode B) both via apply button and direct submit", async () => {
    const items = [
      makeDecisionTodo("t1", "PR A", { options: ["Yes", "No"] }),
      makeDecisionTodo("t2", "PR B", { options: ["Yes", "No"] }),
      makeDecisionTodo("t3", "PR C", { options: ["Fast", "Safe"] }),
    ];
    const onSubmitBatch = vi.fn(async (batch: readonly TodoDecisionBatchItem[]): Promise<TodoDecisionBatchResponse> => ({
      results: batch.map((b) => ({ todo_id: b.todo_id, ok: true })),
      succeeded: batch.length,
      failed: 0,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel open items={items} onClose={() => {}} onSubmitBatch={onSubmitBatch} />,
      );
    });
    await flush();

    // Mode A on t3
    const optSafe = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t3"][data-option="Safe"]')!;
    await act(async () => optSafe.click());

    // Mode B: check t1 and t2, type shared reply, and submit directly without clicking Apply first
    const check1 = document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t1"]')!;
    const check2 = document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t2"]')!;
    await act(async () => check1.click());
    await act(async () => check2.click());

    const input = document.querySelector<HTMLInputElement>('[data-testid="decision-queue-shared-reply"]')!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(input, "Wait until Friday freeze ends");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    expect(document.querySelector('[data-testid="decision-queue-ready-count"]')?.textContent).toContain("3 / 3");
    const submitBtn = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!;
    await act(async () => submitBtn.click());
    await flush();

    expect(onSubmitBatch).toHaveBeenCalledWith([
      { todo_id: "t1", reply: "Wait until Friday freeze ends", expected_asked_at: NOW, expected_ask_id: "ask-t1" },
      { todo_id: "t2", reply: "Wait until Friday freeze ends", expected_asked_at: NOW, expected_ask_id: "ask-t2" },
      { todo_id: "t3", option: "Safe", expected_asked_at: NOW, expected_ask_id: "ask-t3" },
    ]);
  });

  it("handles partial failure by settling succeeded items and preserving failed items with server error", async () => {
    const items = [
      makeDecisionTodo("t1", "Task 1", { options: ["Approve", "Reject"] }),
      makeDecisionTodo("t2", "Task 2", { options: ["Approve", "Reject"] }),
    ];
    const onRefresh = vi.fn();
    const onSubmitBatch = vi.fn(async (): Promise<TodoDecisionBatchResponse> => ({
      results: [
        { todo_id: "t1", ok: true },
        { todo_id: "t2", ok: false, status: 409, error: "decision round is stale" },
      ],
      succeeded: 1,
      failed: 1,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel open items={items} onClose={() => {}} onRefresh={onRefresh} onSubmitBatch={onSubmitBatch} />,
      );
    });
    await flush();

    const opt1 = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t1"][data-option="Approve"]')!;
    const opt2 = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t2"][data-option="Reject"]')!;
    await act(async () => opt1.click());
    await act(async () => opt2.click());
    await flush();

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!.click());
    await flush();

    expect(onRefresh).toHaveBeenCalledTimes(1);
    expect(document.querySelector('[data-testid="decision-queue-item"][data-todo-id="t1"]')?.getAttribute("data-settled")).toBe("true");
    const failedRow = document.querySelector('[data-testid="decision-queue-item"][data-todo-id="t2"]')!;
    expect(failedRow.getAttribute("data-settled")).toBeNull();
    expect(failedRow.querySelector('[data-testid="decision-queue-item-error"]')?.textContent).toContain("decision round is stale");
    expect(document.querySelector('[data-testid="decision-queue-summary"]')?.textContent).toContain("1");
  });

  it("posts structured batch items to POST /todos/decisions/batch via submitTodoDecisionsBatch", async () => {
    apiMock.mockResolvedValueOnce({
      results: [{ todo_id: "t1", ok: true }],
      succeeded: 1,
      failed: 0,
    });
    const res = await submitTodoDecisionsBatch([{ todo_id: "t1", option: "Approve" }]);
    expect(apiMock).toHaveBeenCalledWith(
      "/todos/decisions/batch",
      expect.objectContaining({
        method: "POST",
        json: { items: [{ todo_id: "t1", option: "Approve" }] },
      }),
    );
    expect(res).toEqual({
      results: [{ todo_id: "t1", ok: true }],
      succeeded: 1,
      failed: 0,
    });
  });

  it("clusters decisions by server same-cause groups with group-select checkbox while preserving Mode A and Mode B (#16433)", async () => {
    const items = [
      makeDecisionTodo("t1", "Fix auth", { options: ["Proceed", "Hold"] }),
      makeDecisionTodo("t2", "Fix login", { options: ["Proceed", "Hold"] }),
      makeDecisionTodo("t3", "Update docs", { options: ["Merge", "Skip"] }),
    ];
    const onFetchGroups = vi.fn(async (): Promise<TodoDecisionGroupsResponse> => ({
      groups: [
        {
          key: "blocker:pr-99",
          cause_kind: "shared_blocker",
          label: "org/repo#99",
          url: "https://github.com/org/repo/pull/99",
          todo_ids: [todoID("t1"), todoID("t2")],
          count: 2,
        },
        {
          key: "standalone:t3",
          cause_kind: "singleton",
          label: "Update docs",
          url: "https://user:pw@evil.example/pr/3",
          todo_ids: [todoID("t3")],
          count: 1,
        },
      ],
      total_pending: 3,
    }));
    const onSubmitBatch = vi.fn(async (batch: readonly TodoDecisionBatchItem[]): Promise<TodoDecisionBatchResponse> => ({
      results: batch.map((b) => ({ todo_id: b.todo_id, ok: true })),
      succeeded: batch.length,
      failed: 0,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel
          open
          items={items}
          onClose={() => {}}
          onFetchGroups={onFetchGroups}
          onSubmitBatch={onSubmitBatch}
        />,
      );
    });
    await flush();

    expect(onFetchGroups).toHaveBeenCalledTimes(1);
    const groups = [...document.querySelectorAll('[data-testid="decision-queue-group"]')];
    expect(groups.length).toBe(2);
    expect(groups[0].getAttribute("data-cause-kind")).toBe("shared_blocker");
    expect(groups[0].querySelector('[data-testid="decision-queue-group-link"]')?.getAttribute("href")).toBe(
      "https://github.com/org/repo/pull/99",
    );
    expect(groups[1].querySelector('[data-testid="decision-queue-group-link"]')).toBeNull();
    expect(groups[0].querySelector('[data-testid="decision-queue-group-count"]')?.textContent).toBe("2");

    // Select the shared_blocker group via its group checkbox (Mode B) and pick an explicit option on t3 (Mode A).
    const groupCheck = document.querySelector<HTMLInputElement>(
      '[data-testid="decision-queue-group-select"][data-group-key="blocker:pr-99"]',
    )!;
    await act(async () => groupCheck.click());
    expect(document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t1"]')?.checked).toBe(true);
    expect(document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t2"]')?.checked).toBe(true);
    expect(document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t3"]')?.checked).toBe(false);

    const optMerge = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t3"][data-option="Merge"]')!;
    await act(async () => optMerge.click());

    const input = document.querySelector<HTMLInputElement>('[data-testid="decision-queue-shared-reply"]')!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(input, "Wait for #99");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!.click());
    await flush();

    expect(onSubmitBatch).toHaveBeenCalledWith([
      { todo_id: "t1", reply: "Wait for #99", expected_asked_at: NOW, expected_ask_id: "ask-t1" },
      { todo_id: "t2", reply: "Wait for #99", expected_asked_at: NOW, expected_ask_id: "ask-t2" },
      { todo_id: "t3", option: "Merge", expected_asked_at: NOW, expected_ask_id: "ask-t3" },
    ]);
  });

  it("gracefully falls back to flat list when GET /todos/decisions/groups fails (#16433)", async () => {
    const items = [makeDecisionTodo("t1", "PR A"), makeDecisionTodo("t2", "PR B")];
    const onFetchGroups = vi.fn(async () => {
      throw new Error("409 todos_v2_disabled");
    });

    await act(async () => {
      root.render(
        <DecisionQueuePanel open items={items} onClose={() => {}} onFetchGroups={onFetchGroups} />,
      );
    });
    await flush();

    expect(document.querySelectorAll('[data-testid="decision-queue-group"]').length).toBe(0);
    expect(document.querySelectorAll('[data-testid="decision-queue-item"]').length).toBe(2);
  });

  it("uses AA accent-ink/surface selected pills and neutral attention badges without bg-orange-tint (#18345)", async () => {
    const items = [makeDecisionTodo("t1", "PR A", { options: ["Merge", "Hold"], recommend: "Merge" })];
    const onSubmitBatch = vi.fn(async () => ({
      results: [{ todo_id: "t1", ok: true }],
      succeeded: 1,
      failed: 0,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel
          open
          items={items}
          onClose={() => {}}
          onSubmitBatch={onSubmitBatch}
          onFetchGroups={async () => ({ groups: [], total_pending: 1 })}
        />,
      );
    });
    await flush();

    const optMerge = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-option="Merge"]')!;
    const recBadge = optMerge.querySelector<HTMLElement>('[data-testid="decision-queue-recommended-badge"]')!;
    expect(recBadge.className).toContain("bg-field");
    expect(recBadge.className).toContain("text-attention");
    expect(recBadge.className).not.toContain("bg-orange-tint");

    await act(async () => optMerge.click());
    await flush();

    expect(optMerge.className).toContain("bg-accent-ink");
    expect(optMerge.className).toContain("text-surface");
    expect(optMerge.className).not.toContain("text-white");
    expect(recBadge.className).toContain("bg-surface");
    expect(recBadge.className).toContain("text-accent-ink");
    expect(recBadge.className).not.toContain("bg-white/20");

    const itemCard = document.querySelector<HTMLElement>('[data-testid="decision-queue-item"]')!;
    expect(itemCard.className).toContain("bg-accent-tint");
    expect(itemCard.className).not.toContain("bg-accent-tint/20");

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!.click());
    await flush();
    expect(itemCard.className).not.toContain("opacity-60");
  });

  it("supports clickable title drill-down, visible leads_to consequences, and clickable EvidenceLink (#18345)", async () => {
    const items: DecisionQueueItem[] = [
      {
        ...makeDecisionTodo("t1", "Ship API migration", { recommend: "Run online" }),
        ask: {
          outcome: "decide",
          verdict: "Choose migration path",
          question: "Run online migration or schedule maintenance?",
          recommend: "Run online",
          link: "https://github.com/acme/api/pull/42",
          asked_at: NOW,
          options: [
            { label: "Run online", leads_to: "Zero downtime, takes 20 minutes" },
            { label: "Maintenance window", leads_to: "5-minute write pause tonight" },
          ],
        },
      },
    ];
    const onOpenTodo = vi.fn();

    await act(async () => {
      root.render(
        <DecisionQueuePanel
          open
          items={items}
          onClose={() => {}}
          onOpenTodo={onOpenTodo}
          onFetchGroups={async () => ({ groups: [], total_pending: 1 })}
        />,
      );
    });
    await flush();

    // Title drills down into todo detail without toggling checkbox
    const openBtn = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-open-todo"][data-todo-id="t1"]')!;
    expect(openBtn).not.toBeNull();
    await act(async () => openBtn.click());
    expect(onOpenTodo).toHaveBeenCalledExactlyOnceWith("t1");
    expect(document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t1"]')?.checked).toBe(false);

    // Consequences (leads_to) are rendered visibly below options
    const leads = document.querySelector<HTMLElement>('[data-testid="decision-queue-leads"]')!;
    expect(leads).not.toBeNull();
    expect(leads.textContent).toContain("Run online");
    expect(leads.textContent).toContain("Zero downtime, takes 20 minutes");
    expect(leads.textContent).toContain("Maintenance window");
    expect(leads.textContent).toContain("5-minute write pause tonight");

    // Evidence link is rendered visibly and clickable
    const evidenceLink = document.querySelector<HTMLAnchorElement>('[data-testid="decision-queue-evidence"] a')!;
    expect(evidenceLink).not.toBeNull();
    expect(evidenceLink.href).toBe("https://github.com/acme/api/pull/42");
    expect(evidenceLink.textContent).toContain("PR #42");
    expect(evidenceLink.target).toBe("_blank");
  });

  it("requires two-step confirmation for irreversible and visible_to_others items and disarms on edit (#18345)", async () => {
    const items: DecisionQueueItem[] = [
      {
        ...makeDecisionTodo("t1", "Delete legacy bucket", { options: ["Delete now", "Keep archive"] }),
        ask: {
          ...makeDecisionTodo("t1", "Delete legacy bucket", { options: ["Delete now", "Keep archive"] }).ask!,
          why_owner: "irreversible",
        },
      },
      {
        ...makeDecisionTodo("t2", "Publish changelog", { options: ["Publish", "Hold"] }),
        ask: {
          ...makeDecisionTodo("t2", "Publish changelog", { options: ["Publish", "Hold"] }).ask!,
          why_owner: "visible_to_others",
        },
      },
    ];
    const onSubmitBatch = vi.fn(async (batch: readonly TodoDecisionBatchItem[]): Promise<TodoDecisionBatchResponse> => ({
      results: batch.map((b) => ({ todo_id: b.todo_id, ok: true })),
      succeeded: batch.length,
      failed: 0,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel
          open
          items={items}
          onClose={() => {}}
          onSubmitBatch={onSubmitBatch}
          onFetchGroups={async () => ({ groups: [], total_pending: 2 })}
        />,
      );
    });
    await flush();

    // Caution badges use neutral bg-field + text-attention
    const badges = [...document.querySelectorAll<HTMLElement>('[data-testid="decision-queue-caution-badge"]')];
    expect(badges).toHaveLength(2);
    expect(badges[0].dataset.whyOwner).toBe("irreversible");
    expect(badges[1].dataset.whyOwner).toBe("visible_to_others");
    for (const badge of badges) {
      expect(badge.className).toContain("bg-field");
      expect(badge.className).toContain("text-attention");
      expect(badge.className).not.toContain("bg-orange-tint");
    }

    const optDelete = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t1"][data-option="Delete now"]')!;
    const submitBtn = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!;
    await act(async () => optDelete.click());
    await flush();

    // First click arms confirmation without submitting
    await act(async () => submitBtn.click());
    await flush();
    expect(onSubmitBatch).not.toHaveBeenCalled();
    expect(document.querySelector('[data-testid="decision-queue-confirm-banner"]')).not.toBeNull();
    expect(submitBtn.getAttribute("aria-pressed")).toBe("true");
    expect(submitBtn.className).toContain("bg-accent-ink");
    expect(submitBtn.className).toContain("text-surface");
    expect(document.querySelector('[data-testid="decision-queue-item"][data-todo-id="t1"]')?.getAttribute("data-confirm-armed")).toBe("true");

    // Changing selection disarms confirmation
    const optPublish = document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t2"][data-option="Publish"]')!;
    await act(async () => optPublish.click());
    await flush();
    expect(document.querySelector('[data-testid="decision-queue-confirm-banner"]')).toBeNull();

    // First click with 2 high-impact items arms again; second click submits
    await act(async () => submitBtn.click());
    await flush();
    expect(onSubmitBatch).not.toHaveBeenCalled();
    expect(document.querySelector('[data-testid="decision-queue-confirm-banner"]')?.textContent).toContain("2");

    await act(async () => submitBtn.click());
    await flush();
    expect(onSubmitBatch).toHaveBeenCalledExactlyOnceWith([
      { todo_id: "t1", option: "Delete now", expected_asked_at: NOW, expected_ask_id: "ask-t1" },
      { todo_id: "t2", option: "Publish", expected_asked_at: NOW, expected_ask_id: "ask-t2" },
    ]);
  });

  it("simplifies Mode B to direct submission without an Apply button and submits on Enter (#18345)", async () => {
    const items = [makeDecisionTodo("t1", "PR A"), makeDecisionTodo("t2", "PR B")];
    const onSubmitBatch = vi.fn(async (batch: readonly TodoDecisionBatchItem[]): Promise<TodoDecisionBatchResponse> => ({
      results: batch.map((b) => ({ todo_id: b.todo_id, ok: true })),
      succeeded: batch.length,
      failed: 0,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel
          open
          items={items}
          onClose={() => {}}
          onSubmitBatch={onSubmitBatch}
          onFetchGroups={async () => ({ groups: [], total_pending: 2 })}
        />,
      );
    });
    await flush();

    expect(document.querySelector('[data-testid="decision-queue-apply-reply"]')).toBeNull();

    await act(async () => document.querySelector<HTMLInputElement>('[data-testid="decision-queue-check"][data-todo-id="t1"]')!.click());
    const input = document.querySelector<HTMLInputElement>('[data-testid="decision-queue-shared-reply"]')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Wait for QA sign-off");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    expect(document.querySelector('[data-testid="decision-queue-item-shared-preview"]')?.textContent).toContain("Wait for QA sign-off");
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();

    expect(onSubmitBatch).toHaveBeenCalledExactlyOnceWith([
      { todo_id: "t1", reply: "Wait for QA sign-off", expected_asked_at: NOW, expected_ask_id: "ask-t1" },
    ]);
  });

  it("binds drafts and submissions to expected_ask_id + expected_asked_at and surfaces clear 409 stale conflict with refresh (#18345)", async () => {
    const askId1 = `todo:decision@${NOW}`;
    const askId2 = "todo:decision@2026-11-26T00:05:00Z";
    const t1 = {
      ...makeDecisionTodo("t1", "Rollout A", { options: ["Approve", "Hold"] }),
      ask_id: todoAskID(askId1),
    };
    const t2 = makeDecisionTodo("t2", "Rollout B", { options: ["Approve", "Hold"] });
    const onRefresh = vi.fn();
    const onSubmitBatch = vi.fn(async (): Promise<TodoDecisionBatchResponse> => ({
      results: [
        { todo_id: "t1", ok: false, status: 409, error: "decision round is stale" },
        { todo_id: "t2", ok: true },
      ],
      succeeded: 1,
      failed: 1,
    }));

    await act(async () => {
      root.render(
        <DecisionQueuePanel
          open
          items={[t1, t2]}
          onClose={() => {}}
          onRefresh={onRefresh}
          onSubmitBatch={onSubmitBatch}
          onFetchGroups={async () => ({ groups: [], total_pending: 2 })}
        />,
      );
    });
    await flush();

    await act(async () =>
      document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t1"][data-option="Approve"]')!.click(),
    );
    await act(async () =>
      document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t2"][data-option="Hold"]')!.click(),
    );
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-submit"]')!.click());
    await flush();

    expect(onSubmitBatch).toHaveBeenCalledWith([
      { todo_id: "t1", option: "Approve", expected_asked_at: NOW, expected_ask_id: askId1 },
      { todo_id: "t2", option: "Hold", expected_asked_at: NOW, expected_ask_id: "ask-t2" },
    ]);

    // 409 stale conflict renders clear conflict alert + Refresh action
    const staleAlert = document.querySelector<HTMLElement>('[data-testid="decision-queue-item-error"][data-conflict="stale"]')!;
    expect(staleAlert).not.toBeNull();
    expect(staleAlert.textContent).toContain("This decision changed or was already answered");
    expect(staleAlert.textContent).toContain("decision round is stale");

    const refreshBtn = staleAlert.querySelector<HTMLButtonElement>('[data-testid="decision-queue-refresh-stale"]')!;
    expect(refreshBtn).not.toBeNull();
    onRefresh.mockClear();
    await act(async () => refreshBtn.click());
    await flush();
    expect(onRefresh).toHaveBeenCalledTimes(1);

    // Updating t1's ask_id resets its stale draft & error cleanly
    const t1Updated = { ...t1, ask_id: todoAskID(askId2), asked_at: "2026-11-26T00:05:00Z" };
    await act(async () => {
      root.render(
        <DecisionQueuePanel
          open
          items={[t1Updated, t2]}
          onClose={() => {}}
          onRefresh={onRefresh}
          onSubmitBatch={onSubmitBatch}
          onFetchGroups={async () => ({ groups: [], total_pending: 2 })}
        />,
      );
    });
    await flush();
    expect(document.querySelector('[data-testid="decision-queue-item-error"]')).toBeNull();
    expect(
      document.querySelector<HTMLButtonElement>('[data-testid="decision-queue-option"][data-todo-id="t1"][data-option="Approve"]')?.getAttribute("aria-pressed"),
    ).toBe("false");
  });
});


it("shows each evidence link without a legacy link in the decision queue (#22595)", async () => {
  const item = makeDecisionTodo("multi", "Review the demo");
  const ask = { ...item.ask, link: undefined, links: [
    { label: "Preview", url: "https://example.com/preview" },
    { label: "Report", url: "https://example.com/report" },
  ] };
  await act(async () => root.render(<DecisionQueuePanel open items={[{ ...item, ask }]} onClose={() => {}} onFetchGroups={async () => ({ groups: [], total_pending: 1 })} />));
  await flush();
  expect([...document.querySelectorAll<HTMLAnchorElement>('[data-testid="decision-queue-evidence"] a')].map(a => a.href)).toEqual([
    "https://example.com/preview", "https://example.com/report",
  ]);
});
