// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { LarkMessage } from "../../lib/inbox";
import { createPrng } from "../../test/mbt-engine";
import { LarkTopicDialog, useTopicReplies } from "./LarkTopicCard";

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
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

const msg = (id: string, text: string, position = "1"): LarkMessage => ({
  id,
  position,
  sender_name: "Tester",
  text,
  reply_count: 3,
  created_at: "2026-12-20T10:00:00Z",
});

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));

beforeEach(() => {
  setToken("ltc-owner-a");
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

describe("LarkTopicDialog and useTopicReplies fencing", () => {
  it("deduplicates double-clicks on older(), prevents cross-topic merge corruption, and clears error on retry", async () => {
    const topicA = msg("topic-a", "Root A", "10");
    const topicB = msg("topic-b", "Root B", "20");
    const renderMsg = (m: LarkMessage) => <div data-msg-id={m.id}>{m.text}</div>;

    await act(async () => {
      root.render(<LarkTopicDialog topic={topicA} account={1} renderMessage={renderMsg} onClose={() => {}} />);
    });
    expect(flights).toHaveLength(1);
    await act(async () => {
      flights[0]!.resolve(json({
        messages: [msg("a-r2", "A reply 2", "2")],
        has_older: true,
        older_cursor: "cur-a-1",
      }));
    });
    await flush();
    expect(document.body.textContent).toContain("A reply 2");

    // Rapid double-click on Load older must issue only ONE before=cur-a-1 fetch.
    const olderBtn = () => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("older") || b.textContent?.includes("Earlier") || b.textContent?.includes("Load"));
    const btn1 = olderBtn()!;
    expect(btn1).toBeTruthy();
    await act(async () => {
      btn1.click();
      btn1.click();
    });
    expect(flights).toHaveLength(2);
    expect(flights[1]!.url).toContain("before=cur-a-1");

    // First older() fails -> error shown; retry older() succeeds -> error MUST clear.
    await act(async () => {
      flights[1]!.resolve(json({ error: "Older fetch failed" }, 500));
    });
    await flush();
    expect(document.body.textContent).toContain("Older fetch failed");

    await act(async () => { olderBtn()!.click(); });
    expect(flights).toHaveLength(3);
    await act(async () => {
      flights[2]!.resolve(json({
        messages: [msg("a-r1", "A reply 1", "1")],
        has_older: true,
        older_cursor: "cur-a-2",
      }));
    });
    await flush();
    expect(document.body.textContent).toContain("A reply 1");
    expect(document.body.textContent).not.toContain("Older fetch failed");

    // Start another older() on Topic A, then switch to Topic B before it settles.
    await act(async () => { olderBtn()!.click(); });
    expect(flights).toHaveLength(4);
    const staleOlderA = flights[3]!;

    await act(async () => {
      root.render(<LarkTopicDialog topic={topicB} account={1} renderMessage={renderMsg} onClose={() => {}} />);
    });
    // Topic A's replies must vanish immediately on switch.
    expect(document.body.textContent).not.toContain("A reply 1");
    expect(document.body.textContent).not.toContain("A reply 2");
    expect(staleOlderA.aborted).toBe(true);
    expect(flights).toHaveLength(5);

    // Resolve Topic B initial load, then resolve stale Topic A older() late.
    await act(async () => {
      flights[4]!.resolve(json({
        messages: [msg("b-r1", "B reply 1", "1")],
        has_older: false,
      }));
    });
    await flush();
    expect(document.body.textContent).toContain("B reply 1");

    await act(async () => {
      staleOlderA.resolve(json({
        messages: [msg("a-r0", "LEAKED A REPLY 0", "0")],
        has_older: true,
        older_cursor: "cur-a-leaked",
      }));
    });
    await flush();
    expect(document.body.textContent).not.toContain("LEAKED A REPLY 0");
    expect(document.body.textContent).toContain("B reply 1");
  });

  it("resets LarkTopicDialog and recreates useTopicReplies queue on credential owner switch", async () => {
    const seenQueues: unknown[] = [];
    const topicA = msg("topic-shared", "Root Shared", "10");
    const renderMsg = (m: LarkMessage) => <div data-msg-id={m.id}>{m.text}</div>;

    function Harness() {
      const q = useTopicReplies("feed-1", 1);
      if (seenQueues.at(-1) !== q) seenQueues.push(q);
      return <LarkTopicDialog topic={topicA} account={1} renderMessage={renderMsg} onClose={() => {}} />;
    }

    await act(async () => { root.render(<Harness />); });
    expect(seenQueues).toHaveLength(1);
    expect(flights).toHaveLength(1);
    const flightA = flights[0]!;

    await act(async () => {
      flightA.resolve(json({ messages: [msg("hub-a-r1", "Hub A thread reply", "1")], has_older: false }));
    });
    await flush();
    expect(document.body.textContent).toContain("Hub A thread reply");

    // Switch hubs: queue must be recreated and Hub A's thread reply must clear immediately.
    await act(async () => { setToken("ltc-owner-b"); });
    expect(seenQueues).toHaveLength(2);
    expect(document.body.textContent).not.toContain("Hub A thread reply");
    expect(flights).toHaveLength(2);

    await act(async () => {
      flights[1]!.resolve(json({ messages: [msg("hub-b-r1", "Hub B thread reply", "1")], has_older: false }));
    });
    await flush();
    expect(document.body.textContent).toContain("Hub B thread reply");
  });

  it("seeded MBT: fences initial loads and older() pagination across topic, account, owner switches, and unmount", async () => {
    installFetch(true);
    const renderMsg = (m: LarkMessage) => <div data-msg-id={m.id}>{m.text}</div>;
    const topics = [msg("t1", "Topic 1", "1"), msg("t2", "Topic 2", "2")];
    const accounts = [1, 2];

    const stats = {
      topicSwitches: 0,
      accountSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      olderClicks: 0,
      olderDupsBlocked: 0,
      initialResolved: 0,
      olderResolved: 0,
      rejected: 0,
      staleSettled: 0,
      abortedFlights: 0,
    };

    for (const seed of [23, 53, 89, 131]) {
      const rng = createPrng(seed);
      flights = [];
      nextId = 0;
      const ownerTag = new Map<string, string>();
      let ownerIdx = 0;
      let mounted = true;
      let topicIdx = 0;
      let acctIdx = 0;

      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-ltc-${tag}`));
        ownerTag.set(credentialOwner(), tag);
      };

      const renderDlg = async () => {
        await act(async () => {
          root.render(
            mounted
              ? <LarkTopicDialog topic={topics[topicIdx]!} account={accounts[acctIdx]} renderMessage={renderMsg} onClose={() => {}} />
              : null,
          );
        });
      };

      await switchOwner();
      await renderDlg();

      for (let step = 0; step < 65; step++) {
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;
        const curTopic = topics[topicIdx]!;
        const curAcct = accounts[acctIdx]!;
        const pending = flights.filter((f) => !f.settled);

        if (mounted) {
          const thread = document.querySelector<HTMLElement>('[data-testid="lark-topic-thread"]');
          const text = thread?.textContent ?? "";
          // Invariant: every rendered reply marker MUST belong to the active (owner, topic, account).
          for (const m of text.matchAll(/REP\[([^|\]]+)\|([^|\]]+)\|([^\]]+)\]/g)) {
            expect(m[1]).toBe(curTag);
            expect(m[2]).toBe(curTopic.id);
            expect(m[3]).toBe(String(curAcct));
          }
        }

        const roll = rng.int(100);
        const olderBtn = mounted
          ? [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("older") || b.textContent?.includes("Earlier") || b.textContent?.includes("Load"))
          : undefined;
        if (olderBtn && !olderBtn.disabled && roll < 32) {
          const beforeCount = flights.filter((f) => f.url.includes("before=")).length;
          await act(async () => {
            olderBtn.click();
            olderBtn.click();
          });
          const afterCount = flights.filter((f) => f.url.includes("before=")).length;
          expect(afterCount - beforeCount).toBeLessThanOrEqual(1);
          if (afterCount - beforeCount === 1) {
            stats.olderClicks++;
            stats.olderDupsBlocked++;
          }
        } else if (mounted && roll < 22) {
          topicIdx = 1 - topicIdx;
          stats.topicSwitches++;
          await renderDlg();
        } else if (mounted && roll < 34) {
          acctIdx = 1 - acctIdx;
          stats.accountSwitches++;
          await renderDlg();
        } else if (roll < 46) {
          await switchOwner();
          stats.ownerSwitches++;
        } else if (roll < 54) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderDlg();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const fTag = ownerTag.get(flight.owner) ?? "unk";
          const topicMatch = flight.url.match(/\/lark\/messages\/([^/]+)\/thread/);
          const fTopic = topicMatch ? decodeURIComponent(topicMatch[1]!) : "";
          const acctMatch = flight.url.match(/[?&]ol_account=(\d+)/);
          const fAcct = acctMatch ? acctMatch[1]! : "";
          const isOlder = flight.url.includes("before=");
          const sameScope = mounted && !flight.aborted && flight.owner === curOwner && fTopic === curTopic.id && fAcct === String(curAcct);

          if (rng.bool(0.75)) {
            await act(async () => {
              flight.resolve(json({
                messages: [msg(`r-${flight.id}`, `REP[${fTag}|${fTopic}|${fAcct}]`, String(flight.id))],
                has_older: true,
                older_cursor: `cur-${flight.id}`,
              }));
            });
            await flush();
            if (sameScope) {
              if (isOlder) stats.olderResolved++;
              else stats.initialResolved++;
            } else {
              stats.staleSettled++;
            }
          } else {
            await act(async () => {
              flight.resolve(json({ error: `err-${flight.id}` }, 500));
            });
            await flush();
            if (sameScope) stats.rejected++;
            else stats.staleSettled++;
          }
        }
      }

      stats.abortedFlights += flights.filter((f) => f.aborted).length;
      for (const f of flights.filter((x) => !x.settled)) {
        await act(async () => f.resolve(json({ messages: [], has_older: false })));
      }
      await flush();
    }

    expect(stats.topicSwitches).toBeGreaterThan(5);
    expect(stats.accountSwitches).toBeGreaterThan(3);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.initialResolved).toBeGreaterThan(4);
    expect(stats.olderClicks).toBeGreaterThan(3);
    expect(stats.olderDupsBlocked).toBeGreaterThan(3);
    expect(stats.olderResolved).toBeGreaterThan(1);
    expect(stats.rejected).toBeGreaterThan(0);
    expect(stats.staleSettled).toBeGreaterThan(2);
    expect(stats.abortedFlights).toBeGreaterThan(3);
  });
});
