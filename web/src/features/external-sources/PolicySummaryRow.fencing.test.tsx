// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { ApiError, setToken } from "../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { ExternalPolicy, ExternalRef } from "./api";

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

interface PendingRead {
  id: number;
  kind: "single" | "batch";
  owner: string;
  manager: string;
  refs: ExternalRef[];
  signal?: AbortSignal;
  d: Deferred<unknown>;
}

const harness = vi.hoisted(() => ({
  nextId: 1,
  ownerLabel: "owner-a",
  reads: [] as PendingRead[],
  dialogProps: null as null | {
    manager: string;
    onClose: () => void;
    onSaved?: (savedRef: ExternalRef, savedPolicy: ExternalPolicy) => void;
  },
}));

vi.mock("./api", async (orig) => {
  const real = await orig<typeof import("./api")>();
  return {
    ...real,
    readExternalPolicy: vi.fn((manager: string, ref: ExternalRef, signal?: AbortSignal) => {
      const d = deferred<unknown>();
      harness.reads.push({
        id: harness.nextId++,
        kind: "single",
        owner: harness.ownerLabel,
        manager,
        refs: [ref],
        signal,
        d,
      });
      return d.promise;
    }),
    readExternalPoliciesBatch: vi.fn((manager: string, refs: ExternalRef[], signal?: AbortSignal) => {
      const d = deferred<unknown>();
      harness.reads.push({
        id: harness.nextId++,
        kind: "batch",
        owner: harness.ownerLabel,
        manager,
        refs,
        signal,
        d,
      });
      return d.promise;
    }),
  };
});

vi.mock("./ChannelDefaultsDialog", () => ({
  ChannelDefaultsDialog: (props: {
    manager: string;
    onClose: () => void;
    onSaved?: (savedRef: ExternalRef, savedPolicy: ExternalPolicy) => void;
  }) => {
    harness.dialogProps = props;
    return (
      <div role="dialog" data-testid="mock-channel-defaults-dialog">
        dialog-{props.manager}
      </div>
    );
  },
}));

import { PolicySummaryGroup, PolicySummaryRow } from "./PolicySummaryRow";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;
let tokSeq = 0;

function switchOwner(label: string) {
  harness.ownerLabel = label;
  setToken(`policy-${label}-${++tokSeq}`);
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  harness.nextId = 1;
  harness.reads = [];
  harness.dialogProps = null;
  switchOwner("owner-a");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  localStorage.clear();
  vi.clearAllMocks();
});

describe("PolicySummaryRow & PolicySummaryGroup credential fencing", () => {
  it("clears optimistic policy and closes ChannelDefaultsDialog immediately on credential switch", async () => {
    const ref: ExternalRef = { provider: "github" };
    await act(async () => {
      root.render(<PolicySummaryRow manager="assistant" externalRef={ref} />);
    });
    await flush();

    const readA = harness.reads.find((r) => r.owner === "owner-a")!;
    expect(readA).toBeDefined();
    await act(async () => readA.d.resolve({ policy: undefined }));
    await flush();

    // Owner A opens ChannelDefaultsDialog and saves an optimistic digest policy (45 min).
    const rowBtn = host.querySelector<HTMLButtonElement>('[data-policy-provider="github"] button')!;
    await act(async () => rowBtn.click());
    await flush();
    expect(host.querySelector('[data-testid="mock-channel-defaults-dialog"]')).not.toBeNull();
    const savedCbA = harness.dialogProps!.onSaved!;

    await act(async () => {
      savedCbA(ref, { mode: "digest", digest_interval_minutes: 45 });
    });
    await flush();
    expect(host.querySelector('[data-policy-summary]')?.textContent).toContain("45");

    // Switch to Owner B while dialog is open and optimistic policy is active.
    await act(async () => switchOwner("owner-b"));
    await flush();

    // Dialog must close immediately, and Owner A's optimistic "45" policy must NOT appear while Owner B loads.
    expect(host.querySelector('[data-testid="mock-channel-defaults-dialog"]')).toBeNull();
    expect(host.querySelector('[data-policy-summary]')?.textContent).not.toContain("45");

    // Even if Owner A's stale saved callback fires late after switching to Owner B, it must be ignored.
    await act(async () => {
      savedCbA(ref, { mode: "digest", digest_interval_minutes: 99 });
    });
    await flush();
    expect(host.querySelector('[data-policy-summary]')?.textContent).not.toContain("99");

    // Even when Owner B's server returns policy: undefined (same base as Owner A!), Owner A's optimistic policy must stay gone.
    const readB = harness.reads.find((r) => r.owner === "owner-b")!;
    expect(readB).toBeDefined();
    await act(async () => readB.d.resolve({ policy: undefined }));
    await flush();
    expect(host.querySelector('[data-policy-summary]')?.textContent).not.toContain("45");
  });

  it("resets PolicySummaryGroup unsupported row cache on credential switch so supported providers reappear for the new owner", async () => {
    const ref: ExternalRef = { provider: "github" };
    const items = [{ externalRef: ref }];
    await act(async () => {
      root.render(<PolicySummaryGroup manager="assistant" items={items} batch={false} />);
    });
    await flush();

    // Owner A's hub returns 404 (unsupported) -> PolicySummaryGroup hides the row and unmounts the card.
    const readA = harness.reads.find((r) => r.owner === "owner-a")!;
    expect(readA).toBeDefined();
    await act(async () => readA.d.reject(new ApiError(404, "not found", { code: "not_found" }, true)));
    await flush();
    expect(host.querySelector('[data-policy-provider="github"]')).toBeNull();

    // Switch credentials to Owner B (whose hub DOES support external source policies).
    await act(async () => switchOwner("owner-b"));
    await flush();

    // Row must reappear and fetch for Owner B instead of staying permanently hidden by Owner A's 404 cache.
    expect(host.querySelector('[data-policy-provider="github"]')).not.toBeNull();
    const readB = harness.reads.find((r) => r.owner === "owner-b")!;
    expect(readB).toBeDefined();
    await act(async () => readB.d.resolve({ policy: { mode: "digest", digest_interval_minutes: 30 } }));
    await flush();
    expect(host.querySelector('[data-policy-summary]')?.textContent).toContain("30");
  });

  it("MBT: preserves strict credential isolation for optimistic policies, dialogs, and reads across bounded seeded interleavings", async () => {
    type Action =
      | { kind: "switchOwner" }
      | { kind: "openDialog" }
      | { kind: "saveOptimistic" }
      | { kind: "settle"; reqId: number; minutes: number | null; unsupported?: boolean };

    interface ModelState {
      owner: string;
      ownerMinutes: number;
      dialogOpen: boolean;
      expectedMinutes: number | null;
      pending: Array<{ id: number; owner: string }>;
    }

    const cov = {
      switchWithDialogOpen: 0,
      switchWithOptimistic: 0,
      switchWithReadPending: 0,
      staleReadDropped: 0,
      freshReadApplied: 0,
      optimisticApplied: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const ref: ExternalRef = { provider: "github" };
      let ownerIdx = 1;
      const byId = new Map<number, PendingRead>();
      const capture = () => {
        const added: PendingRead[] = [];
        for (const r of harness.reads) {
          if (!byId.has(r.id)) {
            byId.set(r.id, r);
            added.push(r);
          }
        }
        return added;
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { dialogOpen: boolean; shownMinutes: number | null }
      > = {
        name: "policy-summary-row-credential-fencing",
        async initial() {
          harness.reads = [];
          harness.dialogProps = null;
          byId.clear();
          ownerIdx = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          const owner = `mbt-s${seed}-o${ownerIdx}`;
          switchOwner(owner);
          await act(async () => {
            root.render(<PolicySummaryRow manager="assistant" externalRef={ref} />);
          });
          await flush();
          const added = capture();
          return {
            owner,
            ownerMinutes: ownerIdx * 10,
            dialogOpen: false,
            expectedMinutes: null,
            pending: added.map((r) => ({ id: r.id, owner: r.owner })),
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const choices: Action[] = [{ kind: "switchOwner" }];
          if (!s.dialogOpen && host.querySelector('[data-policy-provider="github"]')) {
            choices.push({ kind: "openDialog" });
          }
          if (s.dialogOpen) {
            choices.push({ kind: "saveOptimistic" });
          }
          if (s.pending.length > 0) {
            const picked = rng.pick(s.pending);
            const m = Number(/o(\d+)$/.exec(picked.owner)![1]) * 10;
            choices.push({ kind: "settle", reqId: picked.id, minutes: rng.bool(0.8) ? m : null });
          }
          return choices;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pending: [...s.pending] };
          switch (action.kind) {
            case "switchOwner": {
              if (s.dialogOpen) cov.switchWithDialogOpen += 1;
              if (s.expectedMinutes !== null) cov.switchWithOptimistic += 1;
              if (s.pending.some((p) => p.owner === s.owner)) cov.switchWithReadPending += 1;
              ownerIdx += 1;
              const owner = `mbt-s${seed}-o${ownerIdx}`;
              await act(async () => switchOwner(owner));
              await flush();
              const added = capture();
              next.owner = owner;
              next.ownerMinutes = ownerIdx * 10;
              next.dialogOpen = false;
              next.expectedMinutes = null;
              for (const r of added) next.pending.push({ id: r.id, owner: r.owner });
              break;
            }
            case "openDialog": {
              const btn = host.querySelector<HTMLButtonElement>('[data-policy-provider="github"] button')!;
              await act(async () => btn.click());
              await flush();
              next.dialogOpen = true;
              break;
            }
            case "saveOptimistic": {
              const savedCb = harness.dialogProps!.onSaved!;
              await act(async () => {
                savedCb(ref, { mode: "digest", digest_interval_minutes: s.ownerMinutes });
              });
              await flush();
              const added = capture();
              for (const r of added) next.pending.push({ id: r.id, owner: r.owner });
              next.expectedMinutes = s.ownerMinutes;
              cov.optimisticApplied += 1;
              break;
            }
            case "settle": {
              const entry = next.pending.find((p) => p.id === action.reqId)!;
              next.pending = next.pending.filter((p) => p.id !== action.reqId);
              const req = byId.get(action.reqId)!;
              byId.delete(action.reqId);
              const isLatestForOwner = !next.pending.some((p) => p.owner === entry.owner && p.id > entry.id);
              await act(async () => {
                req.d.resolve({
                  policy: action.minutes !== null ? { mode: "digest", digest_interval_minutes: action.minutes } : undefined,
                });
              });
              await flush();
              if (entry.owner !== next.owner) {
                cov.staleReadDropped += 1;
              } else if (!req.signal?.aborted && isLatestForOwner) {
                cov.freshReadApplied += 1;
                if (action.minutes !== null) next.expectedMinutes = action.minutes;
              }
              break;
            }
          }

          const summary = host.querySelector('[data-policy-summary]')?.textContent ?? "";
          const match = /(\d+)/.exec(summary);
          return {
            state: next,
            observed: {
              dialogOpen: host.querySelector('[data-testid="mock-channel-defaults-dialog"]') !== null,
              shownMinutes: match ? Number(match[1]) : null,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.dialogOpen !== stateAfter.dialogOpen) {
            errs.push(`dialogOpen=${String(observed.dialogOpen)} expected=${String(stateAfter.dialogOpen)}`);
          }
          if (observed.shownMinutes !== null && observed.shownMinutes !== stateAfter.ownerMinutes) {
            errs.push(`foreign owner digest minutes=${observed.shownMinutes} leaked into active owner ${stateAfter.owner} (expected ${stateAfter.ownerMinutes} or null)`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchWithDialogOpen).toBeGreaterThan(0);
    expect(cov.switchWithOptimistic).toBeGreaterThan(0);
    expect(cov.switchWithReadPending).toBeGreaterThan(0);
    expect(cov.staleReadDropped).toBeGreaterThan(0);
    expect(cov.freshReadApplied).toBeGreaterThan(0);
    expect(cov.optimisticApplied).toBeGreaterThan(0);
  });
});
