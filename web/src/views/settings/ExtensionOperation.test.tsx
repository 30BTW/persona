// @vitest-environment jsdom
// The steps of an install (#3277): each step with its state, the download's bar, where it failed and why, and a retry
// only when the hub says it can.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { ExtensionOperation } from "../../lib/extension-operations";
import { createPrng } from "../../test/mbt-engine";
import { OperationSteps } from "./ExtensionOperation";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const base: ExtensionOperation = {
  id: "op1",
  kind: "install",
  extension: "larkext",
  state: "running",
  step: "download",
  steps: [
    { id: "download", state: "running", bytes: 8 << 20, total: 16 << 20 },
    { id: "verify", state: "pending" },
    { id: "nodes", state: "skipped" },
  ],
  retryable: false,
  started_at: "2026-11-06T00:00:00Z",
  updated_at: "2026-11-06T00:00:01Z",
};

describe("OperationSteps", () => {
  it("draws the steps it takes, the download as a bar", () => {
    const html = renderToStaticMarkup(<OperationSteps op={base} />);
    expect(html).toContain("下载");
    expect(html).toContain("校验");
    expect(html).not.toContain("同步到电脑"); // skipped
    expect(html).toContain('aria-valuenow="50"');
    expect(html).toContain("8.0 MB / 16.0 MB");
  });

  it("shows where it stopped, why, and a retry when it can", () => {
    const failed: ExtensionOperation = {
      ...base,
      state: "failed",
      error: "下载卡住了",
      error_code: "download_stalled",
      retryable: true,
      steps: [{ id: "download", state: "failed", bytes: 1 << 20, total: 16 << 20 }, { id: "verify", state: "pending" }],
    };
    const html = renderToStaticMarkup(<OperationSteps op={failed} onRetry={async () => {}} />);
    expect(html).toContain("在「下载」步骤中断");
    expect(html).toContain("原因：下载卡住了");
    expect(html).toContain("重试");
    expect(renderToStaticMarkup(<OperationSteps op={{ ...failed, retryable: false }} onRetry={async () => {}} />)).not.toContain("重试");
  });

  it("lists the tools step's programs, the machine's own and the one downloading with its bar (#4507)", () => {
    const op: ExtensionOperation = {
      ...base,
      step: "tools",
      steps: [
        { id: "download", state: "done", bytes: 1 << 20 },
        { id: "tools", state: "running", bytes: 3 << 20, total: 12 << 20, tools: [{ name: "node", state: "done", reused: true }, { name: "example-cli", state: "running" }] },
        { id: "install", state: "pending" },
      ],
    };
    const html = renderToStaticMarkup(<OperationSteps op={op} />);
    expect(html).toContain("安装命令行工具");
    expect(html).toContain("node");
    expect(html).toContain("使用本机已有版本");
    expect(html).toContain("example-cli");
    expect(html).toContain('aria-label="example-cli"');
    expect(html).toContain('aria-valuenow="25"');
    const failed = renderToStaticMarkup(<OperationSteps op={{ ...op, state: "failed", step: "tools", error: "example-cli：校验不对", error_code: "tools_failed" }} />);
    expect(failed).toContain("命令行工具安装失败：example-cli：校验不对");
  });
});

describe("OperationSteps fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
  };

  const buttonByText = (label: string) =>
    [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(label));

  beforeEach(async () => {
    await initI18n("en");
    await act(async () => setToken("op-init"));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    await initI18n("zh-Hans");
  });

  it("blocks same-tick double retry/cancel, recovers from rejections without unhandled errors, and isolates busy state across op.id and credential switches", async () => {
    interface PendingAction {
      id: number;
      opId: string;
      kind: "retry" | "cancel";
      owner: string;
      settled: boolean;
      resolve: () => void;
      reject: (e: Error) => void;
    }
    const actions: PendingAction[] = [];
    const makeAction = (opId: string, kind: "retry" | "cancel") => () =>
      new Promise<void>((resolve, reject) => {
        const entry: PendingAction = {
          id: actions.length + 1,
          opId,
          kind,
          owner: credentialOwner(),
          settled: false,
          resolve: () => { entry.settled = true; resolve(); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        actions.push(entry);
      });

    const failedOp = (id: string): ExtensionOperation => ({
      ...base,
      id,
      state: "failed",
      retryable: true,
      error: "network timeout",
    });

    const onDismiss = vi.fn();
    await act(async () => setToken("op-owner-a"));
    await act(async () =>
      root.render(
        <OperationSteps
          op={failedOp("op-1")}
          onRetry={makeAction("op-1", "retry")}
          onDismiss={onDismiss}
        />,
      ),
    );
    await flush();

    // 1. Same-tick double click on Retry + simultaneous Dismiss must dispatch only ONE onRetry and 0 onDismiss.
    await act(async () => {
      buttonByText(t("settings-extensionmarket.op_retry"))!.click();
      buttonByText(t("settings-extensionmarket.op_retry"))!.click();
      buttonByText(t("settings-extensionmarket.op_dismiss"))!.click();
    });
    expect(actions).toHaveLength(1);
    expect(onDismiss).not.toHaveBeenCalled();
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(true);

    // 2. Rejecting onRetry recovers busy cleanly without unhandled rejection.
    await act(async () => actions[0].reject(new Error("retry-failed")));
    await flush();
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(false);

    // 3. Switching op.id while op-1 retry is in flight resets busy immediately for op-2,
    // and op-1 settling must NOT clear op-2's active busy state!
    await act(async () => buttonByText(t("settings-extensionmarket.op_retry"))!.click());
    expect(actions).toHaveLength(2);

    await act(async () =>
      root.render(
        <OperationSteps
          op={failedOp("op-2")}
          onRetry={makeAction("op-2", "retry")}
          onDismiss={onDismiss}
        />,
      ),
    );
    await flush();
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(false);

    // Start retry on op-2.
    await act(async () => buttonByText(t("settings-extensionmarket.op_retry"))!.click());
    expect(actions).toHaveLength(3);
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(true);

    // Old op-1 finishes while op-2 is still busy -> op-2 MUST remain busy!
    await act(async () => actions[1].resolve());
    await flush();
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(true);

    // 4. Switching credential owner resets busy immediately; op-2 settling on old owner does not affect new owner.
    await act(async () => setToken("op-owner-b"));
    await flush();
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(false);
    await act(async () => buttonByText(t("settings-extensionmarket.op_retry"))!.click());
    expect(actions).toHaveLength(4);
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(true);

    await act(async () => actions[2].resolve());
    await flush();
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(true);

    await act(async () => actions[3].resolve());
    await flush();
    expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(false);
  });

  it("maintains busy isolation across op.id, owner switches, and rejections under seeded interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      opId: string;
      owner: string;
      epoch: number;
      settled: boolean;
      resolve: () => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];

    const stats = {
      clicks: 0,
      doubleClicksBlocked: 0,
      opSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      resolves: 0,
      rejects: 0,
      staleBusyPreserved: 0,
    };

    for (const seed of [19, 47, 73, 109]) {
      const rng = createPrng(seed);
      flights.length = 0;

      let ownerIdx = 0;
      let curOpId = "op-a";
      let mounted = true;
      let scopeEpoch = 0;

      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-op-${seed}-${ownerIdx}`));
      };
      await switchOwner();

      const makeOp = (id: string): ExtensionOperation => ({
        ...base,
        id,
        state: "failed",
        retryable: true,
        error: "err",
      });

      const renderCur = async () => {
        if (!mounted) {
          await act(async () => root.render(null));
          return;
        }
        const boundOp = curOpId;
        const boundEpoch = scopeEpoch;
        await act(async () =>
          root.render(
            <OperationSteps
              op={makeOp(boundOp)}
              onRetry={() =>
                new Promise<void>((resolve, reject) => {
                  const entry: InFlight = {
                    id: flights.length + 1,
                    opId: boundOp,
                    owner: credentialOwner(),
                    epoch: boundEpoch,
                    settled: false,
                    resolve: () => { entry.settled = true; resolve(); },
                    reject: (e) => { entry.settled = true; reject(e); },
                  };
                  flights.push(entry);
                })
              }
              onDismiss={() => {}}
            />,
          ),
        );
      };
      await renderCur();
      await flush();

      for (let step = 0; step < 55; step++) {
        const pending = flights.filter((f) => !f.settled);
        const curOwner = credentialOwner();
        const activeInCurrentScope = pending.some((f) => f.owner === curOwner && f.opId === curOpId && f.epoch === scopeEpoch);
        if (mounted) {
          expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(activeInCurrentScope);
        }

        const roll = rng.int(100);
        if (mounted && roll < 30 && !activeInCurrentScope) {
          const retryBtn = buttonByText(t("settings-extensionmarket.op_retry"))!;
          const before = flights.length;
          const dbl = rng.bool(0.5);
          await act(async () => {
            retryBtn.click();
            if (dbl) retryBtn.click();
          });
          expect(flights.length - before).toBe(1);
          stats.clicks++;
          if (dbl) stats.doubleClicksBlocked++;
        } else if (mounted && roll < 46) {
          curOpId = curOpId === "op-a" ? "op-b" : "op-a";
          scopeEpoch++;
          stats.opSwitches++;
          await renderCur();
          await flush();
        } else if (roll < 60) {
          await switchOwner();
          scopeEpoch++;
          stats.ownerSwitches++;
          await renderCur();
          await flush();
        } else if (roll < 70) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          else scopeEpoch++;
          await renderCur();
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const otherActiveNow = pending.some(
            (f) => f.id !== flight.id && f.owner === curOwner && f.opId === curOpId && f.epoch === scopeEpoch,
          );
          if (rng.bool(0.6)) {
            stats.resolves++;
            await act(async () => flight.resolve());
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`fail-${flight.id}`)));
          }
          await flush();
          if (mounted && otherActiveNow) {
            expect(buttonByText(t("settings-extensionmarket.op_dismiss"))?.disabled).toBe(true);
            stats.staleBusyPreserved++;
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve());
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.clicks).toBeGreaterThan(10);
    expect(stats.doubleClicksBlocked).toBeGreaterThan(2);
    expect(stats.opSwitches).toBeGreaterThan(4);
    expect(stats.ownerSwitches).toBeGreaterThan(4);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.resolves).toBeGreaterThan(4);
    expect(stats.rejects).toBeGreaterThan(2);
    expect(stats.staleBusyPreserved).toBeGreaterThan(0);
  });
});
