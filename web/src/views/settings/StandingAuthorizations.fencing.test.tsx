// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { StandingAuthorizations } from "./StandingAuthorizations";

interface ApiCall {
  id: number;
  path: string;
  method: "GET" | "DELETE";
  manager: string;
  owner: string;
  signal?: AbortSignal;
  isAuthContextCurrent?: () => boolean;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (
      path: string,
      options?: {
        method?: string;
        headers?: Record<string, string>;
        signal?: AbortSignal;
        isAuthContextCurrent?: () => boolean;
      },
    ) =>
      new Promise((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          method: options?.method === "DELETE" ? "DELETE" : "GET",
          manager: options?.headers?.[MANAGER_HEADER] ?? "",
          owner: actual.credentialOwner(),
          signal: options?.signal,
          isAuthContextCurrent: options?.isAuthContextCurrent,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
  };
});

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

const mkGrant = (id: string, quote: string) => ({
  id,
  machine_id: "computer-1",
  directory: `/work/${id}`,
  actions: ["merge"],
  conditions: [],
  quote,
  source: "Main conversation",
  granted_at: "2026-11-11T07:36:00Z",
  reversible: true,
});

let host: HTMLDivElement;
let root: Root;

const buttonsByLabel = (label: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === label);

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("standing-init");
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("StandingAuthorizations fencing", () => {
  it("reloads and closes open revocation dialog when credentialOwner changes with the same manager", async () => {
    await act(async () => setToken("standing-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<StandingAuthorizations manager="mgr-1" />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", manager: "mgr-1", owner: ownerA });

    await act(async () => calls[0].resolve({ revision: 1, authorizations: [mkGrant("grant-a", "Owner A grant")] }));
    expect(host.textContent).toContain("Owner A grant");

    // Open revocation dialog and start DELETE under Owner A.
    await act(async () => buttonsByLabel(t("settings-standing.revoke"))[0].click());
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("Owner A grant");
    await act(async () => buttonsByLabel(t("settings-standing.confirm_revoke"))[0].click());
    expect(calls).toHaveLength(2);
    const delA = calls[1];
    expect(delA).toMatchObject({ method: "DELETE", manager: "mgr-1", owner: ownerA });

    // Switch credentialOwner while keeping manager="mgr-1" (same prop, no key remount).
    await act(async () => setPairedToken("standing-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    // Dialog and Owner A's grant must clear synchronously and Owner B GET must fire.
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(host.textContent).not.toContain("Owner A grant");
    expect(calls).toHaveLength(3);
    expect(calls[2]).toMatchObject({ method: "GET", manager: "mgr-1", owner: ownerB });

    await act(async () => calls[2].resolve({ revision: 9, authorizations: [mkGrant("grant-a", "Owner B grant")] }));
    expect(host.textContent).toContain("Owner B grant");

    // Owner A's late DELETE success must NOT remove Owner B's same-ID grant or fire a toast.
    await act(async () => delA.resolve({ ok: true, revision: 2 }));
    expect(host.textContent).toContain("Owner B grant");
    expect(toasts).toHaveLength(0);
  });

  it("closes revocation dialog and drops stale DELETE failure when manager changes in place", async () => {
    await act(async () => setToken("standing-mgr-switch"));
    await act(async () => root.render(<StandingAuthorizations manager="mgr-a" />));
    await act(async () => calls[0].resolve({ revision: 1, authorizations: [mkGrant("grant-shared", "Manager A grant")] }));

    await act(async () => buttonsByLabel(t("settings-standing.revoke"))[0].click());
    await act(async () => buttonsByLabel(t("settings-standing.confirm_revoke"))[0].click());
    const delA = calls[1];
    expect(delA).toMatchObject({ method: "DELETE", manager: "mgr-a" });

    // Switch manager in place (as in AssistantSettings / AgentCommunicationScopes).
    await act(async () => root.render(<StandingAuthorizations manager="mgr-b" />));
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(calls[2]).toMatchObject({ method: "GET", manager: "mgr-b" });
    await act(async () => calls[2].resolve({ revision: 3, authorizations: [mkGrant("grant-b", "Manager B grant")] }));
    expect(host.textContent).toContain("Manager B grant");

    // Manager A's late DELETE failure must NOT pop Manager A's failed dialog on Manager B.
    await act(async () => delA.reject(new Error("mgr-a-delete-failed")));
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(host.textContent).not.toContain("Manager A grant");
    // Manager B must still be able to open and submit its own revocation immediately.
    await act(async () => buttonsByLabel(t("settings-standing.revoke"))[0].click());
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("Manager B grant");
    await act(async () => buttonsByLabel(t("settings-standing.confirm_revoke"))[0].click());
    expect(calls.filter((c) => c.method === "DELETE" && c.manager === "mgr-b")).toHaveLength(1);
  });

  it("passes isAuthContextCurrent on GET and DELETE and flips it false after manager switch or unmount", async () => {
    await act(async () => setToken("standing-auth-fence"));
    await act(async () => root.render(<StandingAuthorizations manager="mgr-a" />));
    const getA1 = calls[0];
    expect(typeof getA1.isAuthContextCurrent).toBe("function");
    expect(getA1.isAuthContextCurrent!()).toBe(true);

    await act(async () => getA1.resolve({ revision: 1, authorizations: [mkGrant("grant-a", "Manager A grant")] }));
    await act(async () => buttonsByLabel(t("settings-standing.revoke"))[0].click());
    await act(async () => buttonsByLabel(t("settings-standing.confirm_revoke"))[0].click());
    const delA = calls[1];
    expect(delA.method).toBe("DELETE");
    expect(typeof delA.isAuthContextCurrent).toBe("function");
    expect(delA.isAuthContextCurrent!()).toBe(true);

    // Switch to mgr-b with the same credential: retired mgr-a GET/DELETE predicates must both flip false.
    await act(async () => root.render(<StandingAuthorizations manager="mgr-b" />));
    const getB = calls[2];
    expect(getA1.isAuthContextCurrent!()).toBe(false);
    expect(delA.isAuthContextCurrent!()).toBe(false);
    expect(typeof getB.isAuthContextCurrent).toBe("function");
    expect(getB.isAuthContextCurrent!()).toBe(true);

    // Round-trip back to mgr-a: earlier mgr-a and mgr-b predicates remain false while the new GET is current.
    await act(async () => root.render(<StandingAuthorizations manager="mgr-a" />));
    const getA2 = calls[3];
    expect(getA1.isAuthContextCurrent!()).toBe(false);
    expect(delA.isAuthContextCurrent!()).toBe(false);
    expect(getB.isAuthContextCurrent!()).toBe(false);
    expect(getA2.isAuthContextCurrent!()).toBe(true);

    await act(async () => getA2.resolve({ revision: 2, authorizations: [mkGrant("grant-a2", "Manager A grant 2")] }));
    await act(async () => buttonsByLabel(t("settings-standing.revoke"))[0].click());
    await act(async () => buttonsByLabel(t("settings-standing.confirm_revoke"))[0].click());
    const delA2 = calls[4];
    expect(delA2.isAuthContextCurrent!()).toBe(true);

    // Unmount with DELETE in flight: both GET and DELETE predicates must immediately flip false.
    await act(async () => root.unmount());
    expect(getA2.isAuthContextCurrent!()).toBe(false);
    expect(delA2.isAuthContextCurrent!()).toBe(false);
    root = createRoot(host);
  });

  it("bounded seeded interleaving property holds across owner/manager switches, refresh, double-clicks, and unmount", async () => {
    const seeds = [17, 41, 67, 97, 131];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitchSameManager: 0,
      managerSwitch: 0,
      staleGetAborted: 0,
      staleDeleteDropped: 0,
      liveDeleteSucceeded: 0,
      liveDeleteFailed: 0,
      doubleClickBlocked: 0,
      unmountDrop: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`sa-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: string = managers[0];
      let mounted = true;
      let viewEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        grants: { id: string; quote: string }[] | null;
        dialog: { id: string; quote: string; status: "confirm" | "busy" | "failed" } | null;
      } = { grants: null, dialog: null };
      let expectedToasts = 0;

      interface Tracked {
        call: ApiCall;
        viewEpoch: number;
        grant?: { id: string; quote: string };
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = (grant?: { id: string; quote: string }) => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, viewEpoch, grant });
            if (c.method === "GET") activeGetId = c.id;
          }
        }
      };
      const startNewView = () => {
        viewEpoch++;
        activeGetId = null;
        model.grants = null;
        model.dialog = null;
      };

      await act(async () => root.render(<StandingAuthorizations manager={curManager} />));
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          expect(typeof req.call.isAuthContextCurrent).toBe("function");
          if (!mounted || req.viewEpoch !== viewEpoch) {
            expect(req.call.isAuthContextCurrent?.()).toBe(false);
          }
          if (req.call.method === "GET" && (!mounted || req.viewEpoch !== viewEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const liveDeletes = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "DELETE" && mounted && r.viewEpoch === viewEpoch,
        );
        expect(liveDeletes.length).toBeLessThanOrEqual(1);
        expect(toasts.length).toBe(expectedToasts);

        if (!mounted) return;
        const bodyText = document.body.textContent ?? "";
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner || req.call.manager !== curManager) {
            expect(bodyText).not.toContain(`quote-${req.call.owner}-${req.call.manager}-${req.call.id}`);
          }
        }
        const dialog = document.querySelector('[role="dialog"]');
        if (model.dialog === null) {
          expect(dialog).toBeNull();
        } else {
          expect(dialog).not.toBeNull();
          expect(dialog!.textContent).toContain(model.dialog.quote);
          if (model.dialog.status === "failed") {
            expect(dialog!.textContent).toContain(t("settings-standing.delete_failed"));
          }
        }
        if (model.grants !== null) {
          expect(host.querySelectorAll("article")).toHaveLength(model.grants.length);
          for (const g of model.grants) {
            expect(host.textContent).toContain(g.quote);
          }
        }
      };

      for (let step = 0; step < 38; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.viewEpoch === viewEpoch);
        const liveDel = pending.find((r) => r.call.method === "DELETE" && mounted && r.viewEpoch === viewEpoch);
        const staleReqs = pending.filter((r) => !mounted || r.viewEpoch !== viewEpoch);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            if (req.call.method === "GET") {
              expect(req.call.signal?.aborted).toBe(true);
              hits.staleGetAborted++;
            } else {
              hits.staleDeleteDropped++;
            }
            hits.unmountDrop++;
            await act(async () => {
              if (rng.bool(0.5)) {
                req.call.resolve(
                  req.call.method === "GET"
                    ? { revision: req.call.id, authorizations: [mkGrant("g-stale", `quote-${req.call.owner}-${req.call.manager}-${req.call.id}`)] }
                    : { ok: true, revision: req.call.id },
                );
              } else {
                req.call.reject(new Error(`stale-${req.call.id}`));
              }
            });
          } else {
            mounted = true;
            startNewView();
            root = createRoot(host);
            await act(async () => root.render(<StandingAuthorizations manager={curManager} />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 22 && liveGet) {
          if (rng.bool(0.8)) {
            const g1 = { id: "shared-id", quote: `quote-${liveGet.call.owner}-${liveGet.call.manager}-${liveGet.call.id}` };
            model.grants = [g1];
            await act(async () =>
              liveGet.call.resolve({ revision: liveGet.call.id, authorizations: [mkGrant(g1.id, g1.quote)] }),
            );
          } else {
            model.grants = null;
            await act(async () => liveGet.call.reject(new Error(`get-err-${liveGet.call.id}`)));
          }
        } else if (action < 42 && liveDel) {
          if (rng.bool(0.55)) {
            model.grants = (model.grants ?? []).filter((g) => g.id !== liveDel.grant?.id);
            model.dialog = null;
            expectedToasts++;
            hits.liveDeleteSucceeded++;
            await act(async () => liveDel.call.resolve({ ok: true, revision: liveDel.call.id + 10 }));
          } else {
            if (model.dialog) model.dialog = { ...model.dialog, status: "failed" };
            hits.liveDeleteFailed++;
            await act(async () => liveDel.call.reject(new Error(`del-err-${liveDel.call.id}`)));
          }
        } else if (action < 56 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
          } else {
            hits.staleDeleteDropped++;
          }
          await act(async () => {
            if (rng.bool(0.5)) {
              req.call.resolve(
                req.call.method === "GET"
                  ? { revision: req.call.id, authorizations: [mkGrant("shared-id", `quote-${req.call.owner}-${req.call.manager}-${req.call.id}`)] }
                  : { ok: true, revision: req.call.id },
              );
            } else {
              req.call.reject(new Error(`stale-${req.call.id}`));
            }
          });
        } else if (action < 72 && model.grants && model.grants.length > 0 && !model.dialog) {
          const revokeBtn = buttonsByLabel(t("settings-standing.revoke"))[0];
          if (revokeBtn) {
            const g = model.grants[0];
            model.dialog = { id: g.id, quote: g.quote, status: "confirm" };
            await act(async () => revokeBtn.click());
            const confirmBtn = buttonsByLabel(t("settings-standing.confirm_revoke"))[0];
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            model.dialog = { id: g.id, quote: g.quote, status: "busy" };
            await act(async () => {
              confirmBtn.click();
              if (doDouble) confirmBtn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls(g);
          }
        } else if (action < 82) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          hits.ownerSwitchSameManager++;
          startNewView();
          syncNewCalls();
        } else if (action < 92) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          hits.managerSwitch++;
          startNewView();
          await act(async () => root.render(<StandingAuthorizations manager={curManager} />));
          syncNewCalls();
        } else {
          mounted = false;
          startNewView();
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameManager).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.staleDeleteDropped).toBeGreaterThan(0);
    expect(hits.liveDeleteSucceeded).toBeGreaterThan(0);
    expect(hits.liveDeleteFailed).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
