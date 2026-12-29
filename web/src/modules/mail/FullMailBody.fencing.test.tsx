// @vitest-environment jsdom
import "./test-register";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { InboxItem, MailAccount } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";
import { ItemManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { MailMessage } from "./mail";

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

interface PendingReq {
  id: number;
  kind: "accounts" | "message" | "flags" | "translate";
  owner: string;
  uid: number;
  signal?: AbortSignal;
  d: Deferred<unknown>;
}

const harness = vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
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
  return {
    nextId: 1,
    pending: [] as PendingReq[],
    toasts: [] as { text: string; tone?: string }[],
    translateEnabled: false,
    deferAccounts: false,
    ownerLabel: "owner-a",
    accountsByOwner: new Map<string, MailAccount[]>(),
  };
});

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn((path: string, init?: { method?: string; signal?: AbortSignal }) => {
      if (path === "/mail/accounts") {
        if (harness.deferAccounts) {
          const d = deferred<unknown>();
          harness.pending.push({
            id: harness.nextId++,
            kind: "accounts",
            owner: harness.ownerLabel,
            uid: 0,
            signal: init?.signal,
            d,
          });
          return d.promise;
        }
        const accounts = harness.accountsByOwner.get(harness.ownerLabel) ?? [
          { id: "acc-1", email: `${harness.ownerLabel}@example.com` },
        ];
        return Promise.resolve({ accounts });
      }
      if (path.includes("/flags")) {
        const d = deferred<unknown>();
        const match = /\/mail\/messages\/[^/]+\/(\d+)\/flags/.exec(path);
        harness.pending.push({
          id: harness.nextId++,
          kind: "flags",
          owner: harness.ownerLabel,
          uid: match ? Number(match[1]) : 101,
          signal: init?.signal,
          d,
        });
        return d.promise;
      }
      const match = /\/mail\/messages\/[^/]+\/(\d+)/.exec(path);
      if (match) {
        const d = deferred<unknown>();
        harness.pending.push({
          id: harness.nextId++,
          kind: "message",
          owner: harness.ownerLabel,
          uid: Number(match[1]),
          signal: init?.signal,
          d,
        });
        return d.promise;
      }
      return Promise.resolve({});
    }),
  };
});

vi.mock("../../lib/translate", async (orig) => {
  const real = await orig<typeof import("../../lib/translate")>();
  return {
    ...real,
    useTranslatePrefs: () => ({ enabled: harness.translateEnabled, target: "zh-Hans", mail: true, chats: [] }),
    isForeignCached: () => true,
    translateMail: vi.fn((_accountID: string, uid: number) => {
      const d = deferred<unknown>();
      harness.pending.push({
        id: harness.nextId++,
        kind: "translate",
        owner: harness.ownerLabel,
        uid,
        d,
      });
      return d.promise;
    }),
  };
});

vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return {
    ...real,
    toast: vi.fn((text: string, tone?: "ok" | "error") => {
      harness.toasts.push({ text, tone });
      return real.toast(text, tone);
    }),
  };
});

import { setToken } from "../../lib/api";
import { FullMailBody } from "./FullMailBody";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const setFieldValue = (el: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement, value: string) => {
  const proto =
    el instanceof HTMLTextAreaElement
      ? HTMLTextAreaElement.prototype
      : el instanceof HTMLSelectElement
        ? HTMLSelectElement.prototype
        : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
};

const makeItem = (uids = [101]): InboxItem => ({
  id: "mail:acc-1:t1:101",
  source: "mail",
  kind: "mail",
  account: "acc-1",
  account_name: "me@example.com",
  title: "Subject",
  preview: "Preview",
  count: uids.length,
  tier: "action",
  version: "v1",
  read: false,
  mail: { account_id: "acc-1", mailbox: "INBOX", uids, from: { name: "Sender", email: "sender@example.com" } },
});

const makeMsg = (owner: string, uid = 101, seen = false, extra?: Partial<MailMessage>): MailMessage => ({
  uid,
  message_id: `<${owner}-${uid}@example.com>`,
  subject: `Subject ${owner} #${uid}`,
  from: { name: "Sender", email: `sender-${owner}@example.com` },
  to: [{ email: `${owner}@example.com` }, { email: "colleague@example.com" }],
  text: `Body for ${owner} uid ${uid}`,
  seen,
  ...extra,
});

const findButtonByText = (container: ParentNode, label: string) =>
  [...container.querySelectorAll("button")].find((b) => b.textContent?.trim() === label);

let host: HTMLDivElement;
let root: Root;
let tokenSeq = 0;

function switchOwner(label: string) {
  harness.ownerLabel = label;
  setToken(`${label}-${++tokenSeq}`);
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetMailForTests();
  resetManagerChoice();
  setRosterDefault("mgr-1");
  harness.nextId = 1;
  harness.pending = [];
  harness.toasts = [];
  harness.translateEnabled = false;
  harness.deferAccounts = false;
  harness.accountsByOwner.clear();
  switchOwner("owner-a");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetMailForTests();
  resetManagerChoice();
  vi.clearAllMocks();
});

describe("FullMailBody credential owner fencing", () => {
  it("clears loaded body, aborts in-flight message fetch, and discards edited reply drafts across credential switch", async () => {
    harness.accountsByOwner.set("owner-a", [
      { id: "acc-1", email: "alice@example.com" },
      { id: "acc-2", email: "alice-alt@example.com" },
    ]);
    harness.accountsByOwner.set("owner-b", [
      { id: "acc-1", email: "bob@example.com" },
    ]);
    const item = makeItem([101]);
    await act(async () => {
      root.render(
        <ItemManager.Provider value="mgr-1">
          <FullMailBody item={item} />
        </ItemManager.Provider>,
      );
    });
    const reqA = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-a")!;
    expect(reqA).toBeDefined();

    // Owner A loads its mail, opens Reply, and edits recipients, account, subject, and body.
    await act(async () => reqA.d.resolve({ message: makeMsg("owner-a", 101, false) }));
    await flush();
    expect(host.textContent).toContain("Body for owner-a uid 101");

    const replyBtnA = findButtonByText(host, t("inbox-inboxbodies.reply"))!;
    await act(async () => replyBtnA.click());
    await flush();
    const dialogA = document.querySelector('[role="dialog"]')!;
    expect(dialogA).not.toBeNull();

    const fromA = dialogA.querySelector<HTMLSelectElement>(`select[aria-label="${t("inbox-composedialog.from")}"]`)!;
    const toA = dialogA.querySelector<HTMLInputElement>(`input[aria-label="${t("inbox-composedialog.to")}"]`)!;
    const subjectA = dialogA.querySelector<HTMLInputElement>(`input[aria-label="${t("inbox-composedialog.subject")}"]`)!;
    const bodyA = dialogA.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("inbox-composedialog.body")}"]`)!;
    await act(async () => {
      setFieldValue(fromA, "acc-2");
      setFieldValue(toA, "secret-recipient@example.com");
      setFieldValue(subjectA, "Confidential Owner A subject");
      setFieldValue(bodyA, "Confidential unsent reply from Owner A");
    });
    expect(bodyA.value).toBe("Confidential unsent reply from Owner A");

    // Switch to Owner B while Owner A's edited reply is open: body and dialog must vanish immediately.
    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(host.textContent).not.toContain("Body for owner-a uid 101");
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    const reqB = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-b")!;
    expect(reqB).toBeDefined();

    // Owner B loads its own message and clicks Reply: must start fresh, never restoring Owner A's unsent edits.
    await act(async () => reqB.d.resolve({ message: makeMsg("owner-b", 101, false) }));
    await flush();
    expect(host.textContent).toContain("Body for owner-b uid 101");

    const replyBtnB = findButtonByText(host, t("inbox-inboxbodies.reply"))!;
    await act(async () => replyBtnB.click());
    await flush();
    const dialogB = document.querySelector('[role="dialog"]')!;
    expect(dialogB).not.toBeNull();
    const fromB = dialogB.querySelector<HTMLSelectElement>(`select[aria-label="${t("inbox-composedialog.from")}"]`)!;
    const toB = dialogB.querySelector<HTMLInputElement>(`input[aria-label="${t("inbox-composedialog.to")}"]`)!;
    const subjectB = dialogB.querySelector<HTMLInputElement>(`input[aria-label="${t("inbox-composedialog.subject")}"]`)!;
    const bodyB = dialogB.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("inbox-composedialog.body")}"]`)!;
    expect(fromB.value).toBe("acc-1");
    expect(toB.value).toBe("sender-owner-b@example.com");
    expect(subjectB.value).toBe("Re: Subject owner-b #101");
    expect(bodyB.value).toContain("Body for owner-b uid 101");
    expect(bodyB.value).not.toContain("Confidential unsent reply from Owner A");

    // Switch to Owner C while Owner C fetches, then switch to Owner D while Owner C is in flight:
    // Owner C's in-flight fetch must be aborted and ignored if settled late.
    await act(async () => switchOwner("owner-c"));
    await flush();
    const reqC = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-c")!;
    expect(reqC).toBeDefined();
    await act(async () => switchOwner("owner-d"));
    await flush();
    expect(reqC.signal?.aborted).toBe(true);
    await act(async () => reqC.d.resolve({ message: makeMsg("owner-c", 101, false) }));
    await flush();
    expect(host.textContent).not.toContain("Body for owner-c uid 101");

    const reqD = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-d")!;
    expect(reqD).toBeDefined();
    await act(async () => reqD.d.resolve({ message: makeMsg("owner-d", 101, false) }));
    await flush();
    expect(host.textContent).toContain("Body for owner-d uid 101");
  });

  it("clears stale mail accounts on mounted credential switch, refetches for the new owner, and drops stale in-flight accounts", async () => {
    harness.deferAccounts = true;
    const item = makeItem([101]);
    await act(async () => {
      root.render(
        <ItemManager.Provider value="mgr-1">
          <FullMailBody item={item} />
        </ItemManager.Provider>,
      );
    });
    await flush();

    const accA = harness.pending.find((r) => r.kind === "accounts" && r.owner === "owner-a")!;
    const reqA = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-a")!;
    expect(accA).toBeDefined();
    expect(reqA).toBeDefined();

    await act(async () => {
      accA.d.resolve({
        accounts: [{ id: "acc-1", email: "alice@example.com", web_url: "https://mail.google.com/mail/u/0/#inbox" }],
      });
      reqA.d.resolve({
        message: makeMsg("owner-a", 101, false, {
          from: { name: "Sender", email: "sender@example.com" },
          to: [{ email: "alice@example.com" }, { email: "bob@example.com" }],
        }),
      });
    });
    await flush();

    // Owner A has Gmail open link and Reply All enabled (excluding alice@example.com).
    const openBtnA = host.querySelector<HTMLButtonElement>('[data-testid="mail-open-platform"]');
    expect(openBtnA?.textContent).toContain("Gmail");
    const replyAllA = findButtonByText(host, t("inbox-inboxbodies.reply_all"))!;
    expect(replyAllA.disabled).toBe(false);

    // Switch to Owner B while staying mounted on the SAME manager: Owner A's accounts must clear immediately
    // and Owner B must issue a fresh /mail/accounts request.
    await act(async () => switchOwner("owner-b"));
    await flush();
    const accB = harness.pending.find((r) => r.kind === "accounts" && r.owner === "owner-b")!;
    const reqB = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-b")!;
    expect(accB).toBeDefined();
    expect(reqB).toBeDefined();

    // Resolve Owner B's message before Owner B's accounts arrive: stale Owner A account must NOT enable Reply All or show Gmail.
    await act(async () => {
      reqB.d.resolve({
        message: makeMsg("owner-b", 101, false, {
          from: { name: "Sender", email: "sender@example.com" },
          to: [{ email: "alice@example.com" }, { email: "carol@example.com" }],
        }),
      });
    });
    await flush();
    expect(host.querySelector('[data-testid="mail-open-platform"]')).toBeNull();
    expect(findButtonByText(host, t("inbox-inboxbodies.reply_all"))!.disabled).toBe(true);

    // Switch to Owner C while Owner B's accounts fetch is still in flight.
    await act(async () => switchOwner("owner-c"));
    await flush();
    const accC = harness.pending.find((r) => r.kind === "accounts" && r.owner === "owner-c")!;
    const reqC = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-c")!;
    expect(accC).toBeDefined();
    expect(reqC).toBeDefined();

    await act(async () => {
      reqC.d.resolve({
        message: makeMsg("owner-c", 101, false, {
          from: { name: "Sender", email: "sender@example.com" },
          to: [{ email: "alice@example.com" }, { email: "carol@example.com" }],
        }),
      });
      // Owner B's stale accounts response arrives late: must NOT repopulate Owner C's account cache.
      accB.d.resolve({
        accounts: [{ id: "acc-1", email: "bob-stale@example.com", web_url: "https://mail.google.com/mail/u/0/#inbox" }],
      });
    });
    await flush();
    expect(host.querySelector('[data-testid="mail-open-platform"]')).toBeNull();
    expect(findButtonByText(host, t("inbox-inboxbodies.reply_all"))!.disabled).toBe(true);

    // Once Owner C's accounts resolve, Outlook link and Reply All reflect Owner C's identity.
    await act(async () => {
      accC.d.resolve({
        accounts: [{ id: "acc-1", email: "carol@example.com", web_url: "https://outlook.live.com/mail/" }],
      });
    });
    await flush();
    const openBtnC = host.querySelector<HTMLButtonElement>('[data-testid="mail-open-platform"]');
    expect(openBtnC?.textContent).toContain("Outlook");
    const replyAllC = findButtonByText(host, t("inbox-inboxbodies.reply_all"))!;
    expect(replyAllC.disabled).toBe(false);

    await act(async () => replyAllC.click());
    await flush();
    const dialogC = document.querySelector('[role="dialog"]')!;
    const fromC = dialogC.querySelector<HTMLSelectElement>(`select[aria-label="${t("inbox-composedialog.from")}"]`)!;
    const toC = dialogC.querySelector<HTMLInputElement>(`input[aria-label="${t("inbox-composedialog.to")}"]`)!;
    expect(fromC.textContent).toContain("carol@example.com");
    expect(fromC.textContent).not.toContain("alice@example.com");
    expect(fromC.textContent).not.toContain("bob-stale@example.com");
    expect(toC.value).toBe("sender@example.com, alice@example.com");
  });

  it("drops late markRead and translation settlements from a prior credential owner without poisoning the new owner", async () => {
    harness.translateEnabled = true;
    const item = makeItem([101]);
    await act(async () => {
      root.render(
        <ItemManager.Provider value="mgr-1">
          <FullMailBody item={item} />
        </ItemManager.Provider>,
      );
    });
    const reqA = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-a")!;
    await act(async () => reqA.d.resolve({ message: makeMsg("owner-a", 101, false) }));
    await flush();

    const transA = harness.pending.find((r) => r.kind === "translate" && r.owner === "owner-a")!;
    expect(transA).toBeDefined();

    // Owner A clicks Mark as read while it stays pending.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="mail-mark-read"]')!.click());
    const flagA = harness.pending.find((r) => r.kind === "flags" && r.owner === "owner-a")!;
    expect(flagA).toBeDefined();

    // Switch to Owner B before Owner A's markRead and translation finish.
    await act(async () => switchOwner("owner-b"));
    await flush();
    const reqB = harness.pending.find((r) => r.kind === "message" && r.owner === "owner-b")!;
    await act(async () => reqB.d.resolve({ message: makeMsg("owner-b", 101, false) }));
    await flush();
    expect(host.textContent).toContain("Body for owner-b uid 101");
    expect(host.querySelector('[data-testid="mail-mark-read"]')).not.toBeNull();

    // Owner A's late markRead and translation settle: must NOT toast, hide Owner B's mark-read button, or show Owner A's translation.
    await act(async () => {
      flagA.d.resolve({ ok: true });
      transA.d.resolve({ subject: "Translated A", text: "Owner A secret translation" });
    });
    await flush();
    expect(harness.toasts).toEqual([]);
    expect(host.textContent).not.toContain("Owner A secret translation");
    expect(host.querySelector('[data-testid="mail-mark-read"]')).not.toBeNull();

    // Owner B can still click Mark as read (not poisoned by Owner A's markedSeenRef).
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="mail-mark-read"]')!.click());
    const flagB = harness.pending.find((r) => r.kind === "flags" && r.owner === "owner-b")!;
    expect(flagB).toBeDefined();
    await act(async () => flagB.d.resolve({ ok: true }));
    await flush();
    expect(harness.toasts).toHaveLength(1);
    expect(harness.toasts[0].tone).toBe("ok");
    expect(host.querySelector('[data-testid="mail-mark-read"]')).toBeNull();
  });

  it("maintains strict owner isolation for accounts, message reads, mark-read flags, and edited reply drafts across bounded seeded interleavings", async () => {
    type Action =
      | { kind: "switchOwner" }
      | { kind: "markRead" }
      | { kind: "openAndEditReply" }
      | { kind: "settle"; reqId: number; ok: boolean };

    interface ModelState {
      owner: string;
      ownerSeq: number;
      loadedOwner: string | null;
      accountsOwner: string | null;
      markedRead: boolean;
      markingInFlight: boolean;
      replyOpen: boolean;
      replyEditedByOwner: string | null;
      toastCount: number;
      pending: Array<{ id: number; kind: "accounts" | "message" | "flags"; owner: string }>;
    }

    const cov = {
      ownerSwitchWhileMessagePending: 0,
      ownerSwitchWhileLoaded: 0,
      ownerSwitchWhileMarkPending: 0,
      ownerSwitchWhileEditedReplyOpen: 0,
      staleMessageDropped: 0,
      staleFlagDropped: 0,
      staleAccountsDropped: 0,
      freshMessageApplied: 0,
      freshFlagApplied: 0,
      freshAccountsApplied: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const item = makeItem([101]);
      let ownerCounter = 1;
      const byId = new Map<number, PendingReq>();

      const capturePending = () => {
        const added: PendingReq[] = [];
        for (const req of harness.pending) {
          if (!byId.has(req.id) && (req.kind === "accounts" || req.kind === "message" || req.kind === "flags")) {
            byId.set(req.id, req);
            added.push(req);
          }
        }
        return added;
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        {
          shownOwner: string | null;
          hasMarkReadBtn: boolean;
          replyAllEnabled: boolean;
          replyOpen: boolean;
          replyBody: string | null;
          replyFromEmail: string | null;
          toastCount: number;
        }
      > = {
        name: "full-mail-body-owner-fencing",
        async initial() {
          harness.pending = [];
          harness.toasts = [];
          harness.translateEnabled = false;
          harness.deferAccounts = true;
          resetMailForTests();
          byId.clear();
          ownerCounter = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          const owner = `mbt-s${seed}-o${ownerCounter}`;
          switchOwner(owner);
          await act(async () => {
            root.render(
              <ItemManager.Provider value="mgr-1">
                <FullMailBody item={item} />
              </ItemManager.Provider>,
            );
          });
          await flush();
          const added = capturePending();
          return {
            owner,
            ownerSeq: ownerCounter,
            loadedOwner: null,
            accountsOwner: null,
            markedRead: false,
            markingInFlight: false,
            replyOpen: false,
            replyEditedByOwner: null,
            toastCount: 0,
            pending: added.map((r) => ({ id: r.id, kind: r.kind as "accounts" | "message" | "flags", owner: r.owner })),
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [{ kind: "switchOwner" }];
          if (s.loadedOwner === s.owner && !s.markedRead && !s.markingInFlight) {
            list.push({ kind: "markRead" });
          }
          if (s.loadedOwner === s.owner && !s.replyOpen) {
            list.push({ kind: "openAndEditReply" });
          }
          if (s.pending.length > 0) {
            const picked = rng.pick(s.pending);
            list.push({ kind: "settle", reqId: picked.id, ok: rng.bool(0.75) });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pending: [...s.pending] };
          switch (action.kind) {
            case "switchOwner": {
              if (s.pending.some((p) => p.kind === "message" && p.owner === s.owner)) cov.ownerSwitchWhileMessagePending += 1;
              if (s.loadedOwner === s.owner) cov.ownerSwitchWhileLoaded += 1;
              if (s.markingInFlight) cov.ownerSwitchWhileMarkPending += 1;
              if (s.replyOpen && s.replyEditedByOwner === s.owner) cov.ownerSwitchWhileEditedReplyOpen += 1;
              ownerCounter += 1;
              const owner = `mbt-s${seed}-o${ownerCounter}`;
              await act(async () => switchOwner(owner));
              await flush();
              const added = capturePending();
              next.owner = owner;
              next.ownerSeq = ownerCounter;
              next.loadedOwner = null;
              next.accountsOwner = null;
              next.markedRead = false;
              next.markingInFlight = false;
              next.replyOpen = false;
              next.replyEditedByOwner = null;
              for (const r of added) next.pending.push({ id: r.id, kind: r.kind as "accounts" | "message" | "flags", owner: r.owner });
              break;
            }
            case "markRead": {
              await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="mail-mark-read"]')!.click());
              const added = capturePending();
              next.markingInFlight = true;
              for (const r of added) next.pending.push({ id: r.id, kind: r.kind as "accounts" | "message" | "flags", owner: r.owner });
              break;
            }
            case "openAndEditReply": {
              const btn = findButtonByText(host, t("inbox-inboxbodies.reply"))!;
              await act(async () => btn.click());
              await flush();
              const body = document.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("inbox-composedialog.body")}"]`)!;
              await act(async () => {
                setFieldValue(body, `Draft for ${s.owner}`);
              });
              next.replyOpen = true;
              next.replyEditedByOwner = s.owner;
              break;
            }
            case "settle": {
              const entry = next.pending.find((p) => p.id === action.reqId)!;
              next.pending = next.pending.filter((p) => p.id !== action.reqId);
              const req = byId.get(action.reqId)!;
              byId.delete(action.reqId);
              await act(async () => {
                if (action.ok) {
                  if (entry.kind === "accounts") {
                    req.d.resolve({ accounts: [{ id: "acc-1", email: `${entry.owner}@example.com` }] });
                  } else if (entry.kind === "message") {
                    req.d.resolve({ message: makeMsg(entry.owner, 101, false) });
                  } else {
                    req.d.resolve({ ok: true });
                  }
                } else {
                  req.d.reject(new Error("Synthetic failure"));
                }
              });
              await flush();

              const isCurrent = entry.owner === next.owner;
              if (entry.kind === "accounts") {
                if (!isCurrent) cov.staleAccountsDropped += 1;
                else if (action.ok) {
                  cov.freshAccountsApplied += 1;
                  next.accountsOwner = entry.owner;
                }
              } else if (entry.kind === "message") {
                if (!isCurrent) cov.staleMessageDropped += 1;
                else if (action.ok) {
                  cov.freshMessageApplied += 1;
                  next.loadedOwner = entry.owner;
                }
              } else {
                if (!isCurrent) cov.staleFlagDropped += 1;
                else {
                  next.markingInFlight = false;
                  next.toastCount += 1;
                  if (action.ok) {
                    cov.freshFlagApplied += 1;
                    next.markedRead = true;
                  }
                }
              }
              break;
            }
          }

          const bodyText = host.querySelector("[data-mail-plain-text]")?.textContent ?? "";
          const match = /^Body for (mbt-s\d+-o\d+) uid 101$/.exec(bodyText);
          const replyAllBtn = findButtonByText(host, t("inbox-inboxbodies.reply_all"));
          const dialog = document.querySelector('[role="dialog"]');
          const replyBody = dialog?.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("inbox-composedialog.body")}"]`)?.value ?? null;
          const replyFromSelect = dialog?.querySelector<HTMLSelectElement>(`select[aria-label="${t("inbox-composedialog.from")}"]`) ?? null;
          return {
            state: next,
            observed: {
              shownOwner: match ? match[1]! : null,
              hasMarkReadBtn: host.querySelector('[data-testid="mail-mark-read"]') !== null,
              replyAllEnabled: Boolean(replyAllBtn && !replyAllBtn.disabled),
              replyOpen: dialog !== null,
              replyBody,
              replyFromEmail: replyFromSelect?.textContent ?? null,
              toastCount: harness.toasts.length,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.shownOwner !== stateAfter.loadedOwner) {
            errs.push(`shownOwner=${String(observed.shownOwner)} expected=${String(stateAfter.loadedOwner)}`);
          }
          const expectedMarkBtn = stateAfter.loadedOwner === stateAfter.owner && !stateAfter.markedRead;
          if (observed.hasMarkReadBtn !== expectedMarkBtn) {
            errs.push(`hasMarkReadBtn=${String(observed.hasMarkReadBtn)} expected=${String(expectedMarkBtn)}`);
          }
          const expectedReplyAll = stateAfter.loadedOwner === stateAfter.owner && stateAfter.accountsOwner === stateAfter.owner;
          if (observed.replyAllEnabled !== expectedReplyAll) {
            errs.push(`replyAllEnabled=${String(observed.replyAllEnabled)} expected=${String(expectedReplyAll)}`);
          }
          if (observed.replyOpen !== stateAfter.replyOpen) {
            errs.push(`replyOpen=${String(observed.replyOpen)} expected=${String(stateAfter.replyOpen)}`);
          }
          if (observed.replyOpen && observed.replyBody !== `Draft for ${stateAfter.owner}`) {
            errs.push(`replyBody=${String(observed.replyBody)} expected=Draft for ${stateAfter.owner}`);
          }
          if (observed.replyOpen && stateAfter.accountsOwner === stateAfter.owner) {
            if (!observed.replyFromEmail?.includes(`${stateAfter.owner}@example.com`)) {
              errs.push(`replyFromEmail=${String(observed.replyFromEmail)} missing ${stateAfter.owner}@example.com`);
            }
          }
          if (observed.toastCount !== stateAfter.toastCount) {
            errs.push(`toastCount=${observed.toastCount} expected=${stateAfter.toastCount}`);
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

    expect(cov.ownerSwitchWhileMessagePending).toBeGreaterThan(0);
    expect(cov.ownerSwitchWhileLoaded).toBeGreaterThan(0);
    expect(cov.ownerSwitchWhileMarkPending).toBeGreaterThan(0);
    expect(cov.ownerSwitchWhileEditedReplyOpen).toBeGreaterThan(0);
    expect(cov.staleMessageDropped).toBeGreaterThan(0);
    expect(cov.staleFlagDropped).toBeGreaterThan(0);
    expect(cov.staleAccountsDropped).toBeGreaterThan(0);
    expect(cov.freshMessageApplied).toBeGreaterThan(0);
    expect(cov.freshFlagApplied).toBeGreaterThan(0);
    expect(cov.freshAccountsApplied).toBeGreaterThan(0);
  });
});
