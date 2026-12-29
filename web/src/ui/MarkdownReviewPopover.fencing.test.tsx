// @vitest-environment jsdom
import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../sharing/ReviewShareDialog", () => ({
  default: ({ draft, onClose }: { draft: { markdown: string; mid: string; itemId?: string }; onClose: () => void }) => (
    <div data-testid="mock-review-share-dialog" data-mid={draft.mid} data-item={draft.itemId}>
      <span>{draft.markdown}</span>
      <button type="button" data-testid="mock-review-close" onClick={onClose}>close</button>
    </div>
  ),
}));

import { initI18n } from "../i18n";
import { credentialOwner, setToken } from "../lib/api";
import { createPrng } from "../test/mbt-engine";
import { Toasts } from "./atoms";
import { MarkdownReviewPopover } from "./MarkdownReviewPopover";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Flight {
  id: number;
  url: string;
  owner: string;
  aborted: boolean;
  settled: boolean;
  resolve: (r: Response) => void;
  reject: (e: unknown) => void;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;
let flights: Flight[];
let nextId = 0;

function installFetch(abortRejectsOdd = false) {
  flights = [];
  nextId = 0;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    return new Promise<Response>((resolve, reject) => {
      const entry: Flight = {
        id: ++nextId,
        url,
        owner: credentialOwner(),
        aborted: false,
        settled: false,
        resolve: (r) => { entry.settled = true; resolve(r); },
        reject: (e) => { entry.settled = true; reject(e); },
      };
      init?.signal?.addEventListener("abort", () => {
        entry.aborted = true;
        if (abortRejectsOdd && entry.id % 2 === 1 && !entry.settled) {
          entry.reject(new DOMException("aborted", "AbortError"));
        }
      }, { once: true });
      flights.push(entry);
    });
  }));
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

function makeAnchor(): React.RefObject<HTMLAnchorElement | null> {
  const ref = createRef<HTMLAnchorElement>();
  const el = document.createElement("a");
  el.getBoundingClientRect = () => ({ left: 100, top: 100, right: 200, bottom: 120, width: 100, height: 20, x: 100, y: 100, toJSON() {} });
  host.append(el);
  ref.current = el;
  return ref;
}

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));

beforeEach(() => {
  setToken("mrp-owner-a");
  installFetch(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
  vi.unstubAllGlobals();
});

describe("MarkdownReviewPopover concurrency and lifecycle fencing", () => {
  it("aborts in-flight read when parent closes open=false so ReviewShareDialog never pops open late", async () => {
    const anchorRef = makeAnchor();
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <>
          <MarkdownReviewPopover
            open
            anchorRef={anchorRef}
            mid="m1"
            cwd="/repo"
            path="/repo/doc.md"
            onKeepOpen={() => {}}
            onLeaveSoon={() => {}}
            onClose={onClose}
          />
          <Toasts />
        </>,
      );
    });

    const publishBtn = document.querySelector<HTMLButtonElement>("[data-markdown-review-popover] button")!;
    await act(async () => { publishBtn.click(); });
    expect(flights).toHaveLength(1);
    const flight = flights[0]!;

    // Parent closes the popover while readMachineMarkdown is still in flight.
    await act(async () => {
      root.render(
        <>
          <MarkdownReviewPopover
            open={false}
            anchorRef={anchorRef}
            mid="m1"
            cwd="/repo"
            path="/repo/doc.md"
            onKeepOpen={() => {}}
            onLeaveSoon={() => {}}
            onClose={onClose}
          />
          <Toasts />
        </>,
      );
    });
    expect(flight.aborted).toBe(true);

    // Late resolution must NOT pop open ReviewShareDialog or invoke onClose again.
    await act(async () => {
      flight.resolve(json({ text: "# Late Doc", size: 10 }));
    });
    await flush();
    expect(document.querySelector('[data-testid="mock-review-share-dialog"]')).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("aborts reads, closes stale ReviewShareDialog, and ignores late responses across hub and cwd switches", async () => {
    const anchorRef = makeAnchor();
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <>
          <MarkdownReviewPopover
            open
            anchorRef={anchorRef}
            mid="m1"
            cwd="/repo-a"
            path="README.md"
            onKeepOpen={() => {}}
            onLeaveSoon={() => {}}
            onClose={onClose}
          />
          <Toasts />
        </>,
      );
    });

    const publishBtn = document.querySelector<HTMLButtonElement>("[data-markdown-review-popover] button")!;
    await act(async () => { publishBtn.click(); });
    expect(flights).toHaveLength(1);
    const flight1 = flights[0]!;

    // Changing cwd while read is in flight must abort the read.
    await act(async () => {
      root.render(
        <>
          <MarkdownReviewPopover
            open
            anchorRef={anchorRef}
            mid="m1"
            cwd="/repo-b"
            path="README.md"
            onKeepOpen={() => {}}
            onLeaveSoon={() => {}}
            onClose={onClose}
          />
          <Toasts />
        </>,
      );
    });
    expect(flight1.aborted).toBe(true);
    await act(async () => { flight1.resolve(json({ text: "# Stale cwd A", size: 13 })); });
    await flush();
    expect(document.querySelector('[data-testid="mock-review-share-dialog"]')).toBeNull();

    // Open ReviewShareDialog on Hub A, then switch to Hub B: stale dialog must close immediately.
    const publishBtn2 = document.querySelector<HTMLButtonElement>("[data-markdown-review-popover] button")!;
    await act(async () => { publishBtn2.click(); });
    expect(flights).toHaveLength(2);
    await act(async () => { flights[1]!.resolve(json({ text: "# Hub A Doc", size: 11 })); });
    await flush();
    expect(document.querySelector('[data-testid="mock-review-share-dialog"]')?.textContent).toContain("# Hub A Doc");

    await act(async () => { setToken("mrp-owner-b"); });
    await flush();
    expect(document.querySelector('[data-testid="mock-review-share-dialog"]')).toBeNull();
  });

  it("seeded MBT: fences MarkdownReviewPopover reads and ReviewShareDialog drafts across open, target, owner, and unmount interleavings", async () => {
    installFetch(true);
    const anchorRef = makeAnchor();
    const targets = [
      { mid: "m1", cwd: "/a", path: "/a/one.md" },
      { mid: "m2", cwd: "/b", path: "/b/two.md" },
    ];

    const stats = {
      publishStarted: 0,
      doubleClicksBlocked: 0,
      openToggles: 0,
      targetSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      draftsOpened: 0,
      staleSettled: 0,
      errors: 0,
      abortedFlights: 0,
    };

    for (const seed of [11, 41, 71, 107]) {
      const rng = createPrng(seed);
      flights = [];
      nextId = 0;
      const ownerTag = new Map<string, string>();
      let ownerIdx = 0;
      let mounted = true;
      let open = true;
      let targetIdx = 0;

      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-mrp-${tag}`));
        ownerTag.set(credentialOwner(), tag);
      };

      const renderPop = async () => {
        const tgt = targets[targetIdx]!;
        await act(async () => {
          root.render(
            mounted ? (
              <>
                <MarkdownReviewPopover
                  open={open}
                  anchorRef={anchorRef}
                  mid={tgt.mid}
                  cwd={tgt.cwd}
                  path={tgt.path}
                  onKeepOpen={() => {}}
                  onLeaveSoon={() => {}}
                  onClose={() => { open = false; }}
                />
                <Toasts />
              </>
            ) : null,
          );
        });
      };

      await switchOwner();
      await renderPop();

      for (let step = 0; step < 65; step++) {
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;
        const curTarget = targets[targetIdx]!;
        const pending = flights.filter((f) => !f.settled);

        if (mounted) {
          const dlg = document.querySelector<HTMLElement>('[data-testid="mock-review-share-dialog"]');
          if (dlg) {
            const m = (dlg.textContent ?? "").match(/DOC\[([^|\]]+)\|([^\]]+)\]/);
            expect(m).not.toBeNull();
            expect(m![1]).toBe(curTag);
            expect(m![2]).toBe(curTarget.mid);
          }
        }

        const roll = rng.int(100);
        const closeDlgBtn = document.querySelector<HTMLButtonElement>('[data-testid="mock-review-close"]');
        const pubBtn = document.querySelector<HTMLButtonElement>("[data-markdown-review-popover] button");

        if (closeDlgBtn && roll < 30) {
          await act(async () => { closeDlgBtn.click(); });
          open = true;
          await renderPop();
        } else if (pubBtn && !pubBtn.disabled && roll < 35) {
          const before = flights.length;
          await act(async () => {
            pubBtn.click();
            pubBtn.click();
          });
          const after = flights.length;
          expect(after - before).toBeLessThanOrEqual(1);
          if (after - before === 1) {
            stats.publishStarted++;
            stats.doubleClicksBlocked++;
          }
        } else if (mounted && roll < 48) {
          open = !open;
          stats.openToggles++;
          await renderPop();
        } else if (mounted && roll < 60) {
          targetIdx = 1 - targetIdx;
          open = true;
          stats.targetSwitches++;
          await renderPop();
        } else if (roll < 72) {
          await switchOwner();
          open = true;
          stats.ownerSwitches++;
          await renderPop();
        } else if (roll < 80) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          else open = true;
          await renderPop();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const fTag = ownerTag.get(flight.owner) ?? "unk";
          const midMatch = flight.url.match(/\/machines\/([^/]+)\/file/);
          const fMid = midMatch ? decodeURIComponent(midMatch[1]!) : "";
          const sameScope = mounted && open && !flight.aborted && flight.owner === curOwner && fMid === curTarget.mid;

          if (rng.bool(0.75)) {
            await act(async () => {
              flight.resolve(json({ text: `DOC[${fTag}|${fMid}]`, size: 20 }));
            });
            await flush();
            if (sameScope) stats.draftsOpened++;
            else stats.staleSettled++;
          } else {
            await act(async () => {
              flight.resolve(json({ error: `read-err-${flight.id}` }, 500));
            });
            await flush();
            if (sameScope) stats.errors++;
            else stats.staleSettled++;
          }
        }
      }

      stats.abortedFlights += flights.filter((f) => f.aborted).length;
      for (const f of flights.filter((x) => !x.settled)) {
        await act(async () => f.resolve(json({ text: "", size: 0 })));
      }
      await flush();
    }

    expect(stats.publishStarted).toBeGreaterThan(5);
    expect(stats.doubleClicksBlocked).toBeGreaterThan(5);
    expect(stats.openToggles).toBeGreaterThan(3);
    expect(stats.targetSwitches).toBeGreaterThan(4);
    expect(stats.ownerSwitches).toBeGreaterThan(4);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.draftsOpened).toBeGreaterThan(2);
    expect(stats.staleSettled).toBeGreaterThan(2);
    expect(stats.abortedFlights).toBeGreaterThan(3);
  });
});
