// @vitest-environment jsdom
// The pipeline recovery surface: server-recommended actions with revision/idempotency keys, second confirmation for
// skip_review, friendly conflict handling, attention/handler wording and folded technical details.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";
import { createPrng } from "../../test/mbt-engine";

const api = vi.hoisted(() => vi.fn());
const refreshTodos = vi.hoisted(() => vi.fn(async () => {}));
const askConfirm = vi.hoisted(() => vi.fn(async () => true));
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../lib/store", async (orig) => ({ ...(await orig<typeof import("../../lib/store")>()), refreshTodos }));
vi.mock("../../ui/confirm", () => ({ askConfirm }));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));

import {
  PipelineAttentionSummary, PipelineRecoveryActions, PipelineTechnicalDetails, rolePipelineRecoveryError,
} from "./role-pipeline-recovery";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const summary = (over: Partial<RolePipelineSummary> = {}): RolePipelineSummary => ({
  state: "needs_user",
  effective_state: "blocked",
  revision: 7,
  current: 1,
  total: 3,
  rework_rounds: 0,
  max_rework_rounds: 2,
  stages: [
    { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
    { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
    { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
  ],
  updated_at: "2026-12-23T08:00:00Z",
  visible_in_dock: true,
  attention_state: "owner_action_required",
  owner_action_required: true,
  handler: { kind: "owner" },
  human_reason: "Stage 2 (@dev) is blocked and needs your decision before the pipeline can continue.",
  suggested_actions: ["retry_stage", "unblock", "handoff_supervisor", "archive"],
  technical_detail: "state=needs_user stage=2/3 effective=blocked; last_receipt=blocked: /usr/local/bin/check",
  ...over,
});

beforeEach(() => {
  api.mockReset();
  refreshTodos.mockClear();
  askConfirm.mockClear();
  toast.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PipelineAttentionSummary", () => {
  it("names auto-processing with its handler and progress", () => {
    act(() => root.render(
      <PipelineAttentionSummary summary={summary({
        state: "running", effective_state: "receipt_missing",
        attention_state: "auto_processing", owner_action_required: false,
        handler: { kind: "stage_agent", role: collaborationRoleSlug("@dev"), retry_count: 1, max_retries: 2 },
      })} />,
    ));
    const line = host.querySelector("[data-pipeline-attention]");
    expect(line?.getAttribute("data-pipeline-attention")).toBe("auto_processing");
    expect(line?.getAttribute("data-pipeline-handler")).toBe("stage_agent");
    expect(line?.textContent).toContain("自动处理中");
    expect(host.querySelector("[data-pipeline-handler-label]")?.textContent).toContain("@dev");
    expect(host.querySelector("[data-pipeline-handler-label]")?.textContent).toContain("1/2");
    expect(host.querySelector("[data-pipeline-progress]")?.textContent).toBe("2/3");
  });

  it("names owner action required and hides terminal pipelines", () => {
    act(() => root.render(<PipelineAttentionSummary summary={summary()} />));
    expect(host.querySelector("[data-pipeline-attention]")?.getAttribute("data-pipeline-attention")).toBe("owner_action_required");
    expect(host.textContent).toContain("需你手动处理");
    act(() => root.render(<PipelineAttentionSummary summary={summary({
      state: "completed", effective_state: "completed", attention_state: "terminal", owner_action_required: false, suggested_actions: [],
    })} />));
    expect(host.querySelector("[data-pipeline-attention]")).toBeNull();
  });
});

describe("PipelineRecoveryActions", () => {
  it("renders only the server's suggested actions and sends the revision and idempotency key", async () => {
    api.mockResolvedValue({ pipeline: { todo_id: "todo_1" } });
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["retry_stage", "archive"] as never })} />,
    ));
    const buttons = [...host.querySelectorAll<HTMLButtonElement>("[data-recovery-action]")];
    expect(buttons.map((b) => b.dataset.recoveryAction)).toEqual(["retry_stage", "archive"]);
    await act(async () => { buttons[0].click(); });
    expect(api).toHaveBeenCalledWith("/tasks/todo_1/pipeline/recover", expect.objectContaining({
      method: "POST",
      json: {
        action: "retry_stage",
        expected_revision: 7,
        idempotency_key: expect.any(String),
      },
    }));
    expect(refreshTodos).toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith("已执行", "ok");
  });

  it("asks for a second confirmation before skip_review and cancels cleanly", async () => {
    askConfirm.mockResolvedValueOnce(false);
    api.mockResolvedValue({ pipeline: { todo_id: "todo_1" } });
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["skip_review"] })} />,
    ));
    const skip = host.querySelector<HTMLButtonElement>('[data-recovery-action="skip_review"]')!;
    await act(async () => { skip.click(); });
    expect(askConfirm).toHaveBeenCalledWith(expect.objectContaining({ destructive: true, confirmLabel: "确认跳过评审" }));
    expect(api).not.toHaveBeenCalled();

    askConfirm.mockResolvedValueOnce(true);
    await act(async () => { skip.click(); });
    expect(api).toHaveBeenCalledWith("/tasks/todo_1/pipeline/recover", expect.objectContaining({
      json: expect.objectContaining({ action: "skip_review", expected_revision: 7 }),
    }));
  });

  it("refreshes on a 409 conflict and shows plain-language copy, never the raw error", async () => {
    api.mockRejectedValueOnce(new ApiError(409, "go stack trace /secret/internal/path", { code: "pipeline_revision_conflict" }));
    expect(rolePipelineRecoveryError(new ApiError(409, "raw", { code: "pipeline_revision_conflict" }))).toEqual({
      text: "流水线状态已更新，已为你刷新，请再试一次。", refresh: true,
    });
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["unblock"] })} />,
    ));
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-recovery-action="unblock"]')!.click(); });
    expect(refreshTodos).toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith("流水线状态已更新，已为你刷新，请再试一次。", "error");
    expect(toast.mock.calls.map((call) => String(call[0])).join(" ")).not.toContain("stack trace");
  });

  it("says why a stage could not start again, in the server's words, and refreshes", async () => {
    const why = "阶段 2 没有开始：@core 选中的 Agent 在这台电脑上不能强制只读。原因没变的话，再试还会一样。";
    api.mockRejectedValueOnce(new ApiError(409, why, { code: "pipeline_stage_not_started", error: why }));
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["retry_stage"] })} />,
    ));
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-recovery-action="retry_stage"]')!.click(); });
    expect(refreshTodos).toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith(why, "error");
    // No other failure shows the server's words: an older server has no such code, and a 5xx may carry internal ones.
    expect(rolePipelineRecoveryError(new ApiError(503, why, { code: "internal" })).text).toBe("操作没有成功，请稍后再试。");
    expect(rolePipelineRecoveryError(new ApiError(409, "", { code: "pipeline_stage_not_started" })).text).toBe("流水线状态已更新，已为你刷新，请再试一次。");
  });

  it("renders nothing when the server did not suggest any actions", () => {
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: [] })} />,
    ));
    expect(host.querySelector("[data-pipeline-recovery]")).toBeNull();
  });
});

describe("PipelineTechnicalDetails", () => {
  it("is folded by default and reveals raw diagnostics only after opening", () => {
    act(() => root.render(<PipelineTechnicalDetails summary={summary()} />));
    expect(host.querySelector("[data-pipeline-technical-detail]")).toBeNull();
    const toggle = host.querySelector<HTMLButtonElement>("[data-pipeline-technical-details] button")!;
    expect(toggle.textContent).toContain("技术详情");
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-pipeline-technical-detail]")?.textContent).toContain("/usr/local/bin/check");
  });
});

describe("PipelineRecoveryActions concurrency and scope fencing", () => {
  const deferred = <T,>() => {
    let resolve!: (value: T) => void;
    let reject!: (reason: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  };

  const clickSync = (el: HTMLElement) => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };

  const flush = async () => {
    for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
  };

  it("blocks duplicate recovery submits, fences skip_review across task switch/unmount during askConfirm, and suppresses stale toasts", async () => {
    const apiGate = deferred<{ pipeline: { todo_id: string } }>();
    const confirmGate = deferred<boolean>();
    const onChanged = vi.fn();

    api.mockImplementation(() => apiGate.promise);
    askConfirm.mockImplementation(() => confirmGate.promise);

    act(() => root.render(
      <PipelineRecoveryActions
        todoId="todo_1"
        manager="assistant"
        summary={summary({ suggested_actions: ["retry_stage", "skip_review", "archive"] })}
        onChanged={onChanged}
      />,
    ));

    // 1. Synchronous double-click on retry_stage + archive must send only ONE recover call.
    const retryBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="retry_stage"]')!;
    const archiveBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="archive"]')!;
    await act(async () => {
      clickSync(retryBtn);
      clickSync(retryBtn);
      clickSync(archiveBtn);
    });
    expect(api).toHaveBeenCalledTimes(1);

    // 2. Switch to todo_2 while todo_1's recover is in flight; settle todo_1:
    //    must NOT fire onChanged or stale toast for todo_1.
    act(() => root.render(
      <PipelineRecoveryActions
        todoId="todo_2"
        manager="assistant"
        summary={summary({ revision: 9, suggested_actions: ["retry_stage", "skip_review"] })}
        onChanged={onChanged}
      />,
    ));
    toast.mockClear();
    onChanged.mockClear();
    await act(async () => apiGate.resolve({ pipeline: { todo_id: "todo_1" } }));
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(onChanged).not.toHaveBeenCalled();

    // 3. Click skip_review on todo_2: while askConfirm is open, clicking retry_stage or skip_review again must be blocked.
    const skipBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="skip_review"]')!;
    const retryBtn2 = host.querySelector<HTMLButtonElement>('[data-recovery-action="retry_stage"]')!;
    await act(async () => {
      clickSync(skipBtn);
      clickSync(skipBtn);
      clickSync(retryBtn2);
    });
    expect(askConfirm).toHaveBeenCalledTimes(1);
    expect(api).toHaveBeenCalledTimes(1);

    // 4. Switch to todo_3 while askConfirm is open, then resolve askConfirm(true):
    //    must NOT invoke skip_review on stale todo_2!
    act(() => root.render(
      <PipelineRecoveryActions
        todoId="todo_3"
        manager="assistant"
        summary={summary({ revision: 11, suggested_actions: ["skip_review"] })}
        onChanged={onChanged}
      />,
    ));
    await act(async () => confirmGate.resolve(true));
    await flush();
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("cancels skip_review when pipeline revision changes under the same task and manager, while allowing unchanged-revision confirms", async () => {
    const staleConfirm = deferred<boolean>();
    const controlConfirm = deferred<boolean>();
    const onChanged = vi.fn();

    api.mockResolvedValue({ pipeline: { todo_id: "todo_1" } });
    askConfirm
      .mockImplementationOnce(() => staleConfirm.promise)
      .mockImplementationOnce(() => controlConfirm.promise);

    // 1. Negative fail-closed boundary: same todoId and manager, revision moves 7 -> 8 while askConfirm is open.
    act(() => root.render(
      <PipelineRecoveryActions
        todoId="todo_1"
        manager="assistant"
        summary={summary({ revision: 7, suggested_actions: ["skip_review"] })}
        onChanged={onChanged}
      />,
    ));

    const skipBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="skip_review"]')!;
    await act(async () => {
      clickSync(skipBtn);
    });
    expect(askConfirm).toHaveBeenCalledTimes(1);
    expect(api).not.toHaveBeenCalled();

    // Rerender with the exact same todoId and manager (scopeKey unchanged), advancing only summary.revision 7 -> 8.
    act(() => root.render(
      <PipelineRecoveryActions
        todoId="todo_1"
        manager="assistant"
        summary={summary({ revision: 8, suggested_actions: ["skip_review"] })}
        onChanged={onChanged}
      />,
    ));

    await act(async () => staleConfirm.resolve(true));
    await flush();
    expect(api).not.toHaveBeenCalled();
    expect(onChanged).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();

    // 2. Unchanged-revision control: busy lock was released and confirming with same scope + unchanged revision 8 succeeds.
    const skipBtnAfter = host.querySelector<HTMLButtonElement>('[data-recovery-action="skip_review"]')!;
    await act(async () => {
      clickSync(skipBtnAfter);
    });
    expect(askConfirm).toHaveBeenCalledTimes(2);
    expect(api).not.toHaveBeenCalled();

    // Same-scope rerender keeping revision 8 unchanged must NOT block confirmation.
    act(() => root.render(
      <PipelineRecoveryActions
        todoId="todo_1"
        manager="assistant"
        summary={summary({
          revision: 8,
          human_reason: "Refreshed while confirmation dialog is open with identical revision.",
          suggested_actions: ["skip_review"],
        })}
        onChanged={onChanged}
      />,
    ));

    await act(async () => controlConfirm.resolve(true));
    await flush();
    expect(api).toHaveBeenCalledTimes(1);
    expect(api).toHaveBeenCalledWith("/tasks/todo_1/pipeline/recover", expect.objectContaining({
      method: "POST",
      json: expect.objectContaining({
        action: "skip_review",
        expected_revision: 8,
        idempotency_key: expect.any(String),
      }),
    }));
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(toast).toHaveBeenCalledWith("已执行", "ok");
  });

  it("maintains single-flight recovery, confirm fencing, and scope/unmount isolation across seeded interleavings", async () => {
    const clickSync = (el: HTMLElement) => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    };
    const scopes = [
      { todoId: "todo_a", manager: "mgr_1", revision: 3 },
      { todoId: "todo_b", manager: "mgr_1", revision: 5 },
      { todoId: "todo_a", manager: "mgr_2", revision: 8 },
    ] as const;

    const hits = {
      duplicateActionBlocked: 0,
      confirmConcurrentBlocked: 0,
      staleConfirmDropped: 0,
      sameScopeRevisionConfirmDropped: 0,
      confirmedSkipExecuted: 0,
      staleSettlementSuppressed: 0,
      currentSettlementSucceeded: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6421);
      const onChanged = vi.fn();

      interface PendingConfirm {
        scopeIdx: number;
        epoch: number;
        pinnedRevision: number;
        resolve: (ok: boolean) => void;
      }
      interface PendingRecover {
        scopeIdx: number;
        epoch: number;
        action: string;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pendingConfirms: PendingConfirm[] = [];
      const pendingRecovers: PendingRecover[] = [];
      const revisions: number[] = scopes.map((sc) => sc.revision);
      let mounted = true;
      let scopeIdx = 0;
      let prevScopeIdx = -1;
      let epoch = 0;
      let confirmsInEpoch = 0;
      let recoversInEpoch = 0;

      askConfirm.mockImplementation(() => {
        confirmsInEpoch++;
        const pinnedRevision = revisions[scopeIdx]!;
        return new Promise<boolean>((resolve) => {
          pendingConfirms.push({ scopeIdx, epoch, pinnedRevision, resolve });
        });
      });

      api.mockImplementation((path: string, init: { json?: { action?: string; expected_revision?: number } }) => {
        const expectedPath = `/tasks/${scopes[scopeIdx]!.todoId}/pipeline/recover`;
        expect(path, `seed=${seed}: recover posted to wrong task ${path} vs ${expectedPath}`).toBe(expectedPath);
        expect(
          init?.json?.expected_revision,
          `seed=${seed}: recover posted stale revision ${init?.json?.expected_revision} vs ${revisions[scopeIdx]}`,
        ).toBe(revisions[scopeIdx]);
        recoversInEpoch++;
        return new Promise((resolve, reject) => {
          pendingRecovers.push({ scopeIdx, epoch, action: init?.json?.action ?? "", resolve, reject });
        });
      });

      const renderScope = () => {
        const sc = scopes[scopeIdx]!;
        act(() => root.render(
          <PipelineRecoveryActions
            todoId={sc.todoId}
            manager={sc.manager}
            summary={summary({ revision: revisions[scopeIdx]!, suggested_actions: ["retry_stage", "skip_review", "archive"] })}
            onChanged={onChanged}
          />,
        ));
      };

      renderScope();

      const settleConfirm = async (idx: number) => {
        const [item] = pendingConfirms.splice(idx, 1);
        if (!item) return;
        const scopeStale = !mounted || item.epoch !== epoch;
        const revisionStale = !scopeStale && item.pinnedRevision !== revisions[scopeIdx];
        const ok = revisionStale ? true : rng.bool(0.75);
        const before = recoversInEpoch;
        await act(async () => item.resolve(ok));
        await flush();
        if (scopeStale) {
          expect(recoversInEpoch, `seed=${seed}: stale skip_review confirm triggered recover`).toBe(before);
          if (!mounted) hits.unmountSettledSafely++;
          else hits.staleConfirmDropped++;
        } else if (revisionStale) {
          expect(recoversInEpoch, `seed=${seed}: same-scope revision-bumped confirm triggered recover`).toBe(before);
          hits.sameScopeRevisionConfirmDropped++;
        } else if (ok) {
          expect(recoversInEpoch).toBe(before + 1);
          hits.confirmedSkipExecuted++;
        }
      };

      const settleRecover = async (idx: number) => {
        const [item] = pendingRecovers.splice(idx, 1);
        if (!item) return;
        const stale = !mounted || item.epoch !== epoch;
        const fail = rng.bool(0.35);
        toast.mockClear();
        onChanged.mockClear();
        await act(async () => {
          if (fail) item.reject(new ApiError(409, "conflict", { code: "pipeline_revision_conflict" }));
          else item.resolve({ pipeline: { todo_id: scopes[item.scopeIdx]!.todoId } });
        });
        await flush();
        if (stale) {
          expect(toast, `seed=${seed}: stale recover emitted toast`).not.toHaveBeenCalled();
          expect(onChanged, `seed=${seed}: stale recover fired onChanged`).not.toHaveBeenCalled();
          if (!mounted) hits.unmountSettledSafely++;
          else hits.staleSettlementSuppressed++;
        } else if (!fail) {
          expect(toast).toHaveBeenCalledTimes(1);
          expect(onChanged).toHaveBeenCalledTimes(1);
          hits.currentSettlementSucceeded++;
        }
      };

      for (let step = 0; step < 16; step++) {
        if (seed % 2 === 0 && step >= 7 && (pendingConfirms.length > 0 || pendingRecovers.length > 0)) break;
        const roll = rng.next();
        const hasCurrentConfirm = pendingConfirms.some((p) => p.epoch === epoch);
        const hasCurrentRecover = pendingRecovers.some((p) => p.epoch === epoch);

        if (!hasCurrentConfirm && !hasCurrentRecover && roll < 0.35) {
          const retryBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="retry_stage"]')!;
          const archiveBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="archive"]')!;
          const before = recoversInEpoch;
          await act(async () => {
            clickSync(retryBtn);
            clickSync(retryBtn);
            clickSync(archiveBtn);
          });
          expect(recoversInEpoch).toBe(before + 1);
          hits.duplicateActionBlocked++;
        } else if (!hasCurrentConfirm && !hasCurrentRecover && roll < 0.62) {
          const skipBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="skip_review"]')!;
          const retryBtn = host.querySelector<HTMLButtonElement>('[data-recovery-action="retry_stage"]')!;
          const beforeConfirms = confirmsInEpoch;
          const beforeRecovers = recoversInEpoch;
          await act(async () => {
            clickSync(skipBtn);
            clickSync(skipBtn);
            clickSync(retryBtn);
          });
          expect(confirmsInEpoch).toBe(beforeConfirms + 1);
          expect(recoversInEpoch).toBe(beforeRecovers);
          hits.confirmConcurrentBlocked++;
        } else if (hasCurrentConfirm && roll < 0.70) {
          // Same-scope revision update while skip_review confirm is pending (todoId, manager, and epoch unchanged).
          revisions[scopeIdx] = revisions[scopeIdx]! + 1;
          renderScope();
        } else if (roll < 0.78) {
          const others = [0, 1, 2].filter((i) => i !== scopeIdx);
          const next = prevScopeIdx >= 0 && prevScopeIdx !== scopeIdx && rng.bool(0.5) ? prevScopeIdx : rng.pick(others);
          if (next === prevScopeIdx) hits.abaSwitch++;
          prevScopeIdx = scopeIdx;
          scopeIdx = next;
          epoch++;
          confirmsInEpoch = 0;
          recoversInEpoch = 0;
          renderScope();
        } else if (pendingConfirms.length > 0 && (pendingRecovers.length === 0 || rng.bool(0.55))) {
          const staleIdx = pendingConfirms.findIndex((p) => p.epoch !== epoch);
          await settleConfirm(staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(pendingConfirms.length));
        } else if (pendingRecovers.length > 0) {
          const staleIdx = pendingRecovers.findIndex((p) => p.epoch !== epoch);
          await settleRecover(staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(pendingRecovers.length));
        }
      }

      if (pendingConfirms.length > 0 || pendingRecovers.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pendingConfirms.length > 0) await settleConfirm(0);
        while (pendingRecovers.length > 0) await settleRecover(0);
      } else {
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateActionBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.confirmConcurrentBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.staleConfirmDropped).toBeGreaterThanOrEqual(2);
    expect(hits.sameScopeRevisionConfirmDropped).toBeGreaterThanOrEqual(2);
    expect(hits.confirmedSkipExecuted).toBeGreaterThanOrEqual(2);
    expect(hits.staleSettlementSuppressed).toBeGreaterThanOrEqual(2);
    expect(hits.currentSettlementSucceeded).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });

  it("sets refresh: true on 503 and surfaces localized pipeline_notify_failed message", () => {
    const notifyErr = new ApiError(503, "无法通知主管，请确认监督功能已开启后重试。", { code: "pipeline_notify_failed" });
    expect(rolePipelineRecoveryError(notifyErr)).toEqual({
      text: "无法通知主管，请确认监督功能已开启后重试。",
      refresh: true,
    });
    const generic503 = new ApiError(503, "backend busy", { code: "service_unavailable" });
    expect(rolePipelineRecoveryError(generic503).refresh).toBe(true);
  });
});
