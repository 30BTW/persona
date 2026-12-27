// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, credentialOwner, getToken, setToken } from "./api";
import { CROSS_TAB_RELOAD_LOCK_KEY, RELOAD_LOCK_LEASE_MS, resetEdgeAuthForTests } from "./edge-auth";
import { chooseManager, resetManagerChoice, setRosterDefault } from "./manager-choice";
import { registerSignInPreserver, resetSignInPreservationForTests, signInPreservationState } from "./sign-in-preservation";
import { taskTrustContext } from "./task-trust";

// Integration coverage without mocking ./edge-auth: verifies real api() -> reloadForSignIn() event dispatch.
let answer: (response: Response) => void;

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  resetEdgeAuthForTests();
  resetSignInPreservationForTests();
  resetManagerChoice();
  setRosterDefault("assistant");
  setToken("synthetic-token-a");
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => { answer = resolve; })));
});

afterEach(() => {
  resetEdgeAuthForTests();
  resetSignInPreservationForTests();
  resetManagerChoice();
  setToken("");
  sessionStorage.clear();
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const proxyRedirect = () => new Response(null, { status: 302, headers: { Location: "/synthetic-login" } });
const proxyHtml401 = () => new Response("<html>synthetic login</html>", { status: 401, headers: { "Content-Type": "text/html" } });

describe("api + real edge-auth event dispatch", () => {
  it("dispatches persona:edge-auth-expired exactly once when a 302 is suppressed by the 60s reload guard", async () => {
    const events: Event[] = [];
    const onExpired = (ev: Event) => { events.push(ev); };
    window.addEventListener("persona:edge-auth-expired", onExpired);
    try {
      sessionStorage.setItem("persona.edge-reload", String(Date.now()));
      const pending = api("/machines", { timeout: 0 }).catch((error: unknown) => error);
      answer(proxyRedirect());
      expect(await pending).toBeInstanceOf(Error);
      expect(events).toHaveLength(1);
      expect(events[0]!.cancelable).toBe(true);
    } finally {
      window.removeEventListener("persona:edge-auth-expired", onExpired);
    }
  });

  it("dispatches persona:edge-auth-expired exactly once when suppressed by an active cross-tab lease", async () => {
    const events: Event[] = [];
    const onExpired = (ev: Event) => { events.push(ev); };
    window.addEventListener("persona:edge-auth-expired", onExpired);
    try {
      const now = Date.now();
      localStorage.setItem(CROSS_TAB_RELOAD_LOCK_KEY, JSON.stringify({
        owner: "peer-tab",
        nonce: "n-1",
        at: now,
        expiresAt: now + RELOAD_LOCK_LEASE_MS,
      }));
      const pending = api("/machines", { timeout: 0 }).catch((error: unknown) => error);
      answer(proxyRedirect());
      expect(await pending).toBeInstanceOf(Error);
      expect(events).toHaveLength(1);
      expect(events[0]!.cancelable).toBe(true);
    } finally {
      window.removeEventListener("persona:edge-auth-expired", onExpired);
    }
  });

  it("does not dispatch persona:edge-auth-expired when preserveForSignInReload defers reload for unsent work", async () => {
    const onExpired = vi.fn();
    window.addEventListener("persona:edge-auth-expired", onExpired);
    const unregister = registerSignInPreserver({ hasWork: () => true });
    try {
      const pending = api("/machines", { timeout: 0 }).catch((error: unknown) => error);
      answer(proxyRedirect());
      expect(await pending).toBeInstanceOf(Error);
      expect(signInPreservationState().required).toBe(true);
      expect(onExpired).not.toHaveBeenCalled();
    } finally {
      unregister();
      window.removeEventListener("persona:edge-auth-expired", onExpired);
    }
  });

  it.each(["redirect", "html401"] as const)("dispatches no persona:edge-auth-expired for a stale %s even inside the 60s guard window", async (kind) => {
    const onExpired = vi.fn();
    window.addEventListener("persona:edge-auth-expired", onExpired);
    try {
      sessionStorage.setItem("persona.edge-reload", String(Date.now()));
      const resp = () => (kind === "redirect" ? proxyRedirect() : proxyHtml401());

      const context = taskTrustContext();
      const switchedManager = api("/task-trust?key=synthetic", {
        method: "DELETE",
        token: getToken(),
        tokenOwner: credentialOwner(),
        isAuthContextCurrent: () => context === taskTrustContext(),
      }).catch((error: unknown) => error);
      chooseManager("work");
      answer(resp());
      expect(await switchedManager).toBeInstanceOf(Error);

      chooseManager(null);
      const switchedToken = api("/machines", { timeout: 0 }).catch((error: unknown) => error);
      setToken("synthetic-token-b");
      answer(resp());
      expect(await switchedToken).toBeInstanceOf(Error);

      const retiredContext = api("/machines", {
        token: "synthetic-probe",
        timeout: 0,
        isAuthContextCurrent: () => false,
      }).catch((error: unknown) => error);
      answer(resp());
      expect(await retiredContext).toBeInstanceOf(Error);

      expect(onExpired).not.toHaveBeenCalled();
    } finally {
      window.removeEventListener("persona:edge-auth-expired", onExpired);
    }
  });
});
