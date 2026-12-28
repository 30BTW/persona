// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../../test/mbt-engine";
import type { Item, ItemsPage, Session } from "../../../lib/types";
import type { ExportReadRequest, ExportTarget } from "./ExportDialog";

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  toast: vi.fn(),
  copyText: vi.fn(),
}));

vi.mock("../../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../lib/api")>()),
  api: mocks.api,
}));
vi.mock("../../../ui/atoms", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../ui/atoms")>()),
  toast: mocks.toast,
  copyText: mocks.copyText,
}));

const { initI18n, t } = await import("../../../i18n");
const { credentialOwner, setToken } = await import("../../../lib/api");
const { ExportDialog, openExportDialog } = await import("./ExportDialog");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const sessionA: Session = {
  machine_id: "mac-a",
  session_id: "sess-a",
  agent: "claude",
  cwd: "/repo/alpha",
  title: "Alpha Thread",
} as Session;

const sessionB: Session = {
  machine_id: "mac-b",
  session_id: "sess-b",
  agent: "claude",
  cwd: "/repo/beta",
  title: "Beta Thread",
} as Session;

const targetA: ExportTarget = {
  session: sessionA,
  title: "Alpha Thread",
  machineName: "Mac A",
  assistant: false,
};

const targetB: ExportTarget = {
  session: sessionB,
  title: "Beta Thread",
  machineName: "Mac B",
  assistant: false,
};

function makeItems(tag: string): Item[] {
  return [
    { id: `${tag}-u1`, seq: 1, role: "user", kind: "text", text: `Prompt ${tag}`, ts: "2026-12-01T10:00:00Z" },
    {
      id: `${tag}-tool`,
      seq: 2,
      role: "assistant",
      kind: "tool_use",
      tool_name: "Bash",
      tool_use_id: `${tag}-t1`,
      tool_input: { command: `cmd-${tag}` },
      ts: "2026-12-01T10:01:00Z",
    },
    { id: `${tag}-a1`, seq: 3, role: "assistant", kind: "text", text: `Reply ${tag}`, ts: "2026-12-01T10:02:00Z" },
  ];
}

const flush = async (ticks = 5) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const byTestId = (id: string) => document.querySelector<HTMLElement>(`[data-testid="${id}"]`);

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  vi.clearAllMocks();
  setToken("tok-hub-a", "id-a");
  mocks.copyText.mockResolvedValue(true);
  URL.createObjectURL = vi.fn(() => "blob:export-test");
  URL.revokeObjectURL = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.useRealTimers();
});

describe("ExportDialog concurrency, scope, and credential-owner fencing", () => {
  it("stops hub pagination on credentialOwner switch, clears ready immediately, and does not stitch cross-hub pages", async () => {
    const page1HubA = deferred<ItemsPage>();
    const page1HubB = deferred<ItemsPage>();
    const calls: Array<{ owner: string; path: string }> = [];

    mocks.api.mockImplementation((path: string) => {
      const owner = credentialOwner();
      calls.push({ owner, path });
      if (calls.length === 1) return page1HubA.promise;
      if (path.includes("before_seq")) {
        throw new Error(`Unexpected cross-hub pagination call: ${path}`);
      }
      return page1HubB.promise;
    });

    const onClose = vi.fn();
    await act(async () => {
      root.render(<ExportDialog open target={targetA} personaName="Assistant" onClose={onClose} />);
    });
    expect(calls).toHaveLength(1);
    const ownerA = calls[0].owner;

    // Switch credential owner while page 1 of Hub A is in flight.
    await act(async () => {
      setToken("tok-hub-b", "id-b");
    });
    await flush();

    // A second request should have started for Hub B (NOT a before_seq continuation of Hub A).
    expect(calls).toHaveLength(2);
    expect(calls[1].owner).not.toBe(ownerA);
    expect(calls[1].path).not.toContain("before_seq");

    // Late resolution of Hub A page 1 with has_more=true MUST NOT fetch page 2 on Hub B or overwrite Hub B state.
    await act(async () => {
      page1HubA.resolve({
        items: [{ id: "hubA-2", seq: 2, role: "assistant", kind: "text", text: "Hub A secret", ts: "2026-12-01T10:02:00Z" }],
        has_more: true,
      });
    });
    await flush();

    expect(calls).toHaveLength(2);
    expect((byTestId("export-copy") as HTMLButtonElement).disabled).toBe(true);

    // Hub B completes cleanly and becomes ready.
    await act(async () => {
      page1HubB.resolve({ items: makeItems("hubB"), has_more: false });
    });
    await flush();

    expect((byTestId("export-copy") as HTMLButtonElement).disabled).toBe(false);
    await act(async () => {
      byTestId("export-copy")!.click();
    });
    await flush();
    expect(mocks.copyText).toHaveBeenCalledWith(expect.stringContaining("Reply hubB"), { done: t("chat-export.copied") });
    expect(mocks.copyText).not.toHaveBeenCalledWith(expect.stringContaining("Hub A secret"), expect.anything());
  });

  it("clears stale ready state on close/reopen so stale markdown cannot be exported before the fresh read completes", async () => {
    const firstRead = deferred<{ items: Item[]; partial: boolean }>();
    const secondRead = deferred<{ items: Item[]; partial: boolean }>();
    const onReadConversation = vi
      .fn<NonNullable<Parameters<typeof ExportDialog>[0]["onReadConversation"]>>()
      .mockReturnValueOnce(firstRead.promise)
      .mockReturnValueOnce(secondRead.promise);
    const onCopy = vi.fn().mockResolvedValue(true);
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <ExportDialog
          open
          target={targetA}
          personaName="Assistant"
          onClose={onClose}
          onReadConversation={onReadConversation}
          onCopy={onCopy}
        />,
      );
    });
    await act(async () => {
      firstRead.resolve({ items: makeItems("open1"), partial: false });
    });
    await flush();
    expect((byTestId("export-copy") as HTMLButtonElement).disabled).toBe(false);

    // Close and reopen with the same target.
    await act(async () => {
      root.render(
        <ExportDialog
          open={false}
          target={targetA}
          personaName="Assistant"
          onClose={onClose}
          onReadConversation={onReadConversation}
          onCopy={onCopy}
        />,
      );
    });
    await act(async () => {
      root.render(
        <ExportDialog
          open
          target={targetA}
          personaName="Assistant"
          onClose={onClose}
          onReadConversation={onReadConversation}
          onCopy={onCopy}
        />,
      );
    });

    // Buttons must be disabled immediately while the second read is pending.
    expect((byTestId("export-copy") as HTMLButtonElement).disabled).toBe(true);
    expect((byTestId("export-download") as HTMLButtonElement).disabled).toBe(true);
    expect(byTestId("export-status")!.textContent).toContain(t("chat-export.reading", { n: 0 }));

    await act(async () => {
      secondRead.resolve({ items: makeItems("open2"), partial: false });
    });
    await flush();
    expect((byTestId("export-copy") as HTMLButtonElement).disabled).toBe(false);
  });

  it("blocks same-tick duplicate and cross-action clicks and drops late notices/onClose after close, target switch, or unmount", async () => {
    const copyGate = deferred<boolean>();
    const downloadGate = deferred<void>();
    const onReadConversation = vi.fn(async () => ({ items: makeItems("dup"), partial: false }));
    const onCopy = vi.fn(() => copyGate.promise);
    const onDownload = vi.fn(() => downloadGate.promise);
    const onNotice = vi.fn();
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <ExportDialog
          open
          target={targetA}
          personaName="Assistant"
          onClose={onClose}
          onReadConversation={onReadConversation}
          onCopy={onCopy}
          onDownload={onDownload}
          onNotice={onNotice}
        />,
      );
    });
    await flush();

    // Same-tick double-click on Copy + click on Download must only trigger ONE onCopy call.
    await act(async () => {
      byTestId("export-copy")!.click();
      byTestId("export-copy")!.click();
      byTestId("export-download")!.click();
    });
    expect(onCopy).toHaveBeenCalledTimes(1);
    expect(onDownload).not.toHaveBeenCalled();
    expect((byTestId("export-copy") as HTMLButtonElement).disabled).toBe(true);
    expect((byTestId("export-download") as HTMLButtonElement).disabled).toBe(true);
    expect((byTestId("export-work") as HTMLInputElement).disabled).toBe(true);

    // Close and reopen while onCopy is still pending.
    await act(async () => {
      root.render(
        <ExportDialog
          open={false}
          target={targetA}
          personaName="Assistant"
          onClose={onClose}
          onReadConversation={onReadConversation}
          onCopy={onCopy}
          onDownload={onDownload}
          onNotice={onNotice}
        />,
      );
    });
    await act(async () => {
      root.render(
        <ExportDialog
          open
          target={targetB}
          personaName="Assistant"
          onClose={onClose}
          onReadConversation={onReadConversation}
          onCopy={onCopy}
          onDownload={onDownload}
          onNotice={onNotice}
        />,
      );
    });
    await flush();

    // Late resolution of the superseded onCopy MUST NOT toast or close the reopened dialog.
    await act(async () => {
      copyGate.resolve(true);
    });
    await flush();
    expect(onNotice).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // Now start an async download on targetB, double-click it, then unmount before settlement.
    await act(async () => {
      byTestId("export-download")!.click();
      byTestId("export-download")!.click();
    });
    expect(onDownload).toHaveBeenCalledTimes(1);

    act(() => root.unmount());
    await act(async () => {
      downloadGate.resolve(undefined);
    });
    await flush();
    expect(onNotice).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // Re-create root so afterEach unmount is clean.
    root = createRoot(host);
  });

  it("closes the detached openExportDialog portal automatically on credentialOwner change", async () => {
    vi.useFakeTimers();
    const readGate = deferred<{ items: Item[]; partial: boolean }>();
    const onReadConversation = vi.fn(() => readGate.promise);

    act(() => {
      openExportDialog(targetA, { personaName: "Assistant", onReadConversation });
    });
    expect(document.querySelector("[data-export-dialog]")).not.toBeNull();

    // Switch credential owner while portal is open.
    act(() => {
      setToken("tok-hub-b", "id-b");
    });
    act(() => {
      vi.advanceTimersByTime(450);
    });

    expect(document.querySelector("[data-export-dialog]")).toBeNull();
    // Late read settlement after hub switch must not throw or re-open.
    await act(async () => {
      readGate.resolve({ items: makeItems("portal"), partial: false });
      await Promise.resolve();
    });
    expect(document.querySelector("[data-export-dialog]")).toBeNull();
  });

  it("preserves single-flight actions, scope isolation, and zero stale close/notice under seeded random interleavings", async () => {
    const SEEDS = 16;
    const STEPS = 70;

    let currentReadResolved = 0;
    let staleReadSettled = 0;
    let blockedDuplicateClicks = 0;
    let currentActionCompleted = 0;
    let staleActionSettled = 0;
    let ownerSwitches = 0;
    let closeReopens = 0;

    for (let seed = 1; seed <= SEEDS; seed++) {
      const prng = createPrng(seed * 7919);
      let open = true;
      let targetKey: "A" | "B" = "A";
      let hubKey: "hub-a" | "hub-b" = "hub-a";
      setToken(`tok-${seed}-hub-a`, `id-${seed}-a`);

      interface ReadFlight {
        id: number;
        owner: string;
        targetKey: "A" | "B";
        work: boolean;
        epoch: number;
        req: ExportReadRequest;
        gate: Deferred<{ items: Item[]; partial: boolean }>;
        settled: boolean;
      }
      interface ActionFlight {
        id: number;
        kind: "copy" | "download";
        owner: string;
        targetKey: "A" | "B";
        epoch: number;
        markdown: string;
        gate: Deferred<boolean | void>;
        settled: boolean;
      }

      let modelEpoch = 0;
      let nextReadId = 0;
      let nextActionId = 0;
      const readFlights: ReadFlight[] = [];
      const actionFlights: ActionFlight[] = [];
      let closeCount = 0;
      let noticeCount = 0;
      let expectedCloseDelta = 0;
      let expectedNoticeDelta = 0;

      const onClose = vi.fn(() => {
        closeCount += 1;
      });
      const onNotice = vi.fn((_msg: string, _tone: "ok" | "error" | "info") => {
        noticeCount += 1;
      });

      const onReadConversation = vi.fn((req: ExportReadRequest) => {
        const gate = deferred<{ items: Item[]; partial: boolean }>();
        readFlights.push({
          id: ++nextReadId,
          owner: credentialOwner(),
          targetKey,
          work: req.work,
          epoch: modelEpoch,
          req,
          gate,
          settled: false,
        });
        return gate.promise;
      });

      const onCopy = vi.fn((markdown: string) => {
        // Check single-flight invariant for current epoch: never more than 1 unsettled action in the same epoch!
        const activeInEpoch = actionFlights.filter((f) => !f.settled && f.epoch === modelEpoch);
        expect(activeInEpoch.length).toBe(0);
        const gate = deferred<boolean | void>();
        actionFlights.push({
          id: ++nextActionId,
          kind: "copy",
          owner: credentialOwner(),
          targetKey,
          epoch: modelEpoch,
          markdown,
          gate,
          settled: false,
        });
        return gate.promise as Promise<boolean>;
      });

      const onDownload = vi.fn((file: { name: string; markdown: string }) => {
        const activeInEpoch = actionFlights.filter((f) => !f.settled && f.epoch === modelEpoch);
        expect(activeInEpoch.length).toBe(0);
        const gate = deferred<boolean | void>();
        actionFlights.push({
          id: ++nextActionId,
          kind: "download",
          owner: credentialOwner(),
          targetKey,
          epoch: modelEpoch,
          markdown: file.markdown,
          gate,
          settled: false,
        });
        return gate.promise as Promise<void>;
      });

      const renderCurrent = async () => {
        await act(async () => {
          root.render(
            <ExportDialog
              open={open}
              target={targetKey === "A" ? targetA : targetB}
              personaName="Assistant"
              onClose={onClose}
              onReadConversation={onReadConversation}
              onCopy={onCopy}
              onDownload={onDownload}
              onNotice={onNotice}
            />,
          );
        });
      };

      await renderCurrent();

      for (let step = 0; step < STEPS; step++) {
        const pendingReads = readFlights.filter((f) => !f.settled);
        const pendingActions = actionFlights.filter((f) => !f.settled);
        const currentOwner = credentialOwner();
        const isCurrentRead = (f: ReadFlight) =>
          open && f.epoch === modelEpoch && f.owner === currentOwner && f.targetKey === targetKey && !f.req.stopped();
        const isCurrentAction = (f: ActionFlight) =>
          open && f.epoch === modelEpoch && f.owner === currentOwner && f.targetKey === targetKey;

        const copyBtn = byTestId("export-copy") as HTMLButtonElement | null;
        const dlBtn = byTestId("export-download") as HTMLButtonElement | null;
        const workInput = byTestId("export-work") as HTMLInputElement | null;

        const roll = prng.next();

        if (pendingReads.length > 0 && roll < 0.30) {
          // Settle a read flight (preferring a mix of current and stale).
          const staleReads = pendingReads.filter((f) => !isCurrentRead(f));
          const liveReads = pendingReads.filter((f) => isCurrentRead(f));
          const pickStale = staleReads.length > 0 && (liveReads.length === 0 || prng.next() < 0.45);
          const f = pickStale ? prng.pick(staleReads) : prng.pick(liveReads);
          const wasCurrent = isCurrentRead(f);
          f.settled = true;

          // Emit a progress ping right before settling (stale progress must be ignored).
          await act(async () => {
            f.req.progress(5);
          });

          if (prng.next() < 0.8) {
            const tag = `${f.owner}-${f.targetKey}-${f.work ? "w" : "nw"}-${f.id}`;
            await act(async () => {
              f.gate.resolve({ items: makeItems(tag), partial: false });
            });
          } else {
            await act(async () => {
              f.gate.reject(new Error(`read-fail-${f.id}`));
            });
          }
          await flush(3);

          if (wasCurrent) {
            currentReadResolved += 1;
          } else {
            staleReadSettled += 1;
          }
        } else if (pendingActions.length > 0 && roll < 0.56) {
          // Settle an action flight (mix of live and stale).
          const staleActs = pendingActions.filter((f) => !isCurrentAction(f));
          const liveActs = pendingActions.filter((f) => isCurrentAction(f));
          const pickStale = staleActs.length > 0 && (liveActs.length === 0 || prng.next() < 0.5);
          const f = pickStale ? prng.pick(staleActs) : prng.pick(liveActs);
          const wasCurrent = isCurrentAction(f);
          f.settled = true;

          const beforeClose = closeCount;
          const beforeNotice = noticeCount;
          const okResult = prng.next() < 0.7;

          await act(async () => {
            if (f.kind === "copy") {
              if (okResult) f.gate.resolve(true);
              else if (prng.next() < 0.5) f.gate.resolve(false);
              else f.gate.reject(new Error("copy-err"));
            } else {
              if (okResult) f.gate.resolve(undefined);
              else f.gate.reject(new Error("dl-err"));
            }
          });
          await flush(3);

          if (wasCurrent) {
            currentActionCompleted += 1;
            expectedNoticeDelta = 1;
            expectedCloseDelta = okResult ? 1 : 0;
            expect(noticeCount - beforeNotice).toBe(expectedNoticeDelta);
            expect(closeCount - beforeClose).toBe(expectedCloseDelta);
          } else {
            staleActionSettled += 1;
            expect(noticeCount - beforeNotice).toBe(0);
            expect(closeCount - beforeClose).toBe(0);
          }
        } else if (open && copyBtn && !copyBtn.disabled && dlBtn && !dlBtn.disabled && roll < 0.74) {
          // Click copy or download (often double-clicking in the same tick to test busyRef fencing).
          const beforeActions = actionFlights.length;
          const isCopy = prng.next() < 0.5;
          const burst = prng.next() < 0.65 ? 2 : 1;
          await act(async () => {
            for (let k = 0; k < burst; k++) {
              if (isCopy) copyBtn.click();
              else dlBtn.click();
            }
            if (burst === 2) {
              // Also try cross-button click in same tick!
              if (isCopy) dlBtn.click();
              else copyBtn.click();
            }
          });
          expect(actionFlights.length - beforeActions).toBe(1);
          if (burst === 2) blockedDuplicateClicks += 1;

          // Verify exported markdown belongs strictly to the CURRENT (owner, target) scope!
          const started = actionFlights[actionFlights.length - 1];
          expect(started.markdown).toContain(`Reply ${currentOwner}-${targetKey}-`);
          expect(started.markdown).toContain(targetKey === "A" ? "# Alpha Thread" : "# Beta Thread");
        } else if (open && workInput && !workInput.disabled && roll < 0.82) {
          modelEpoch += 1;
          await act(async () => {
            workInput.click();
          });
          await flush(2);
        } else if (roll < 0.89) {
          // Switch credential owner.
          hubKey = hubKey === "hub-a" ? "hub-b" : "hub-a";
          ownerSwitches += 1;
          modelEpoch += 1;
          await act(async () => {
            setToken(`tok-${seed}-${hubKey}-${step}`, `id-${seed}-${step}`);
          });
          await flush(2);
        } else if (roll < 0.95) {
          // Toggle open (close/reopen).
          open = !open;
          closeReopens += 1;
          modelEpoch += 1;
          await renderCurrent();
          await flush(2);
        } else {
          // Switch target session.
          targetKey = targetKey === "A" ? "B" : "A";
          modelEpoch += 1;
          await renderCurrent();
          await flush(2);
        }
      }

      // Clean unmount and flush any leftover pending flights: ZERO post-unmount notices or closes.
      const beforeUnmountClose = closeCount;
      const beforeUnmountNotice = noticeCount;
      act(() => root.unmount());
      for (const f of readFlights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.resolve({ items: makeItems("post-unmount"), partial: false });
        }
      }
      for (const f of actionFlights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.resolve(f.kind === "copy" ? true : undefined);
        }
      }
      await flush(3);
      expect(closeCount).toBe(beforeUnmountClose);
      expect(noticeCount).toBe(beforeUnmountNotice);

      root = createRoot(host);
    }

    // Anti-vacuity assertions.
    expect(currentReadResolved).toBeGreaterThanOrEqual(30);
    expect(staleReadSettled).toBeGreaterThanOrEqual(20);
    expect(blockedDuplicateClicks).toBeGreaterThanOrEqual(15);
    expect(currentActionCompleted).toBeGreaterThanOrEqual(15);
    expect(staleActionSettled).toBeGreaterThanOrEqual(10);
    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(closeReopens).toBeGreaterThanOrEqual(15);
  });
});
