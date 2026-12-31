// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DesktopHubGroup } from "../../../spec/desktop-bridge";
import { clearTemporaryViewToken, setTemporaryViewToken, setToken } from "./api";
import { storedCredentials } from "./compatibility";
import { hubToRemember } from "./desktop-hub-rosters";
import { LEGACY_SCHEME } from "./compatibility";
import { availableAddresses, groupSavedHubs, hubSessionReport, isPairingLink, pairingLinkHost, reportHubSession, signInFromDesktop } from "./desktop-hub-session";

const TOKEN = `jd_${"a1".repeat(24)}`;
const HELLO = {
  type: "hello",
  hub_id: "hub-a",
  hub_name: "Home",
  fp: "main-key",
  fp_next: "next-key",
  tls_port: 18662,
  public_url: "https://hub.example",
  endpoints: [{ url: "http://192.0.2.10:18660", kind: "lan" }, { url: 7 }],
  mesh: { hubs: [
    { hub_id: "hub-a", name: "Home", self: true, center: true, online: true, endpoints: ["https://hub.example"] },
    { hub_id: "hub-m", name: "Studio", online: true, endpoints: ["http://203.0.113.5:18660"], tls_port: "18662", fp: "member-key", fp_next: "" },
    { hub_id: "hub-o", name: "Mini", endpoints: null },
    { name: "nameless" },
  ] },
};

let bridge: { [K in "reportHubSession" | "takeHubSignIn" | "forgetHubSignIn"]: ReturnType<typeof vi.fn> };
const fetcher = vi.fn<typeof fetch>();

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  clearTemporaryViewToken();
  setToken("");
  fetcher.mockReset();
  vi.stubGlobal("fetch", fetcher);
  bridge = { reportHubSession: vi.fn(), takeHubSignIn: vi.fn(async () => undefined), forgetHubSignIn: vi.fn(async () => {}) };
  Object.assign(window, { personaDesktop: bridge });
});

afterEach(() => {
  Reflect.deleteProperty(window, "personaDesktop");
  vi.unstubAllGlobals();
});

describe("hub session report", () => {
  it("passes the signed-in hub's addresses, keys and linked hubs to the desktop app", () => {
    expect(hubSessionReport(HELLO, TOKEN)).toEqual({
      hubId: "hub-a",
      hubName: "Home",
      endpoints: ["http://192.0.2.10:18660", "https://hub.example"],
      tlsPort: 18662,
      fp: "main-key",
      fpNext: "next-key",
      mesh: [
        { hubId: "hub-a", name: "Home", online: true, self: true, center: true, endpoints: ["https://hub.example"] },
        { hubId: "hub-m", name: "Studio", online: true, self: false, center: false, endpoints: ["http://203.0.113.5:18660"], tlsPort: 18662, fp: "member-key" },
        { hubId: "hub-o", name: "Mini", online: false, self: false, center: false, endpoints: [] },
      ],
      deviceToken: TOKEN,
    });
    expect(hubSessionReport({ type: "hello" }, TOKEN)).toBeUndefined();
    expect(hubSessionReport(HELLO, "the-hub-master-token")).not.toHaveProperty("deviceToken");
  });

  it("never reports a read-only view, a temporary view link or a sign-in that has since changed", () => {
    setToken(TOKEN);
    reportHubSession({ ...HELLO, read_only: true }, TOKEN);
    reportHubSession(HELLO, `jd_${"b2".repeat(24)}`);
    expect(bridge.reportHubSession).not.toHaveBeenCalled();
    reportHubSession(HELLO, TOKEN);
    expect(bridge.reportHubSession).toHaveBeenCalledTimes(1);
    setToken("");
    setTemporaryViewToken("jv_view");
    reportHubSession(HELLO, "jv_view");
    expect(bridge.reportHubSession).toHaveBeenCalledTimes(1);
  });
});

describe("sign-in handed over by the desktop app", () => {
  it("reuses the same device token without creating another device", async () => {
    bridge.takeHubSignIn.mockResolvedValue(TOKEN);
    fetcher.mockImplementation(async (url) => Response.json(String(url).endsWith("/auth/tokens") ? { current: "dev_1", tokens: [] } : {}));
    await expect(signInFromDesktop()).resolves.toBe(true);
    expect(storedCredentials()).toMatchObject({ token: TOKEN, tokenId: "dev_1" });
    expect(fetcher.mock.calls.every(([, init]) => (init?.method ?? "GET") === "GET")).toBe(true);
  });

  it("forgets a rejected token and does not try the same one again", async () => {
    bridge.takeHubSignIn.mockResolvedValue(TOKEN);
    fetcher.mockResolvedValue(Response.json({ error: "unauthorized" }, { status: 401 }));
    await expect(signInFromDesktop()).resolves.toBe(false);
    expect(bridge.forgetHubSignIn).toHaveBeenCalledExactlyOnceWith(TOKEN);
    expect(storedCredentials().token).toBe("");

    fetcher.mockClear();
    await expect(signInFromDesktop(TOKEN)).resolves.toBe(false);
    expect(fetcher).not.toHaveBeenCalled();
  });

  it("keeps the saved sign-in when the hub cannot be reached", async () => {
    bridge.takeHubSignIn.mockResolvedValue(TOKEN);
    fetcher.mockRejectedValue(new TypeError("Failed to fetch"));
    await expect(signInFromDesktop()).rejects.toThrow();
    expect(bridge.forgetHubSignIn).not.toHaveBeenCalled();
  });

  it("does nothing in a browser or an older desktop app", async () => {
    Object.assign(window, { personaDesktop: {} });
    await expect(signInFromDesktop()).resolves.toBe(false);
    Reflect.deleteProperty(window, "personaDesktop");
    await expect(signInFromDesktop(TOKEN)).resolves.toBe(false);
    expect(fetcher).not.toHaveBeenCalled();
  });
});

describe("saved hubs of one group", () => {
  const address = (url: string, extra = {}) => ({ url, source: "paired" as const, enabled: true, online: true, inUse: false, ...extra });
  const group: DesktopHubGroup = {
    url: "https://hub.example/", current: true, members: 1,
    addresses: [address("https://hub.example/"), address("https://192.0.2.10:18662/", { enabled: false }), address("https://member.example/", { online: false })],
  };

  it("shows one entry per group and leaves other hubs and browsers unchanged", () => {
    const hubs = [{ url: "https://192.0.2.10:18662" }, { url: "https://other.example" }, { url: "https://hub.example" }];
    expect(groupSavedHubs(hubs, [group])).toEqual([
      { hub: hubs[2], group, others: [hubs[0]] },
      { hub: hubs[1], others: [] },
    ]);
    expect(groupSavedHubs(hubs, []).map((entry) => entry.hub)).toEqual(hubs);
    const named = groupSavedHubs([{ ...hubs[0]!, label: "Home" }, hubs[2]!], [group]);
    expect(named[0]?.hub).toEqual({ ...hubs[2], label: "Home" });
    expect(availableAddresses(group)).toBe(1);
  });

  it("keeps a hub on its own row when it is also linked from another hub", () => {
    const address = (url: string, member = false) => ({ url, source: "paired" as const, enabled: true, online: true, inUse: false, ...(member ? { member } : {}) });
    const alpha = { url: "https://alpha.example/", current: true, members: 1, addresses: [address("https://alpha.example/"), address("https://beta.example/", true), address("https://relay.example/", true)] };
    const beta = { url: "https://beta.example/", current: false, members: 1, addresses: [address("https://beta.example/"), address("https://beta-lan.example/"), address("https://relay.example/", true)] };
    const hubs = ["https://alpha.example", "https://beta.example", "https://beta-lan.example", "https://relay.example"].map((url) => ({ url, added: 1 }));
    expect(groupSavedHubs(hubs, [alpha, beta]).map((entry) => [entry.hub.url, entry.group?.url, entry.others.map((other) => other.url)])).toEqual([
      ["https://alpha.example", "https://alpha.example/", []],
      ["https://beta.example", "https://beta.example/", ["https://beta-lan.example"]],
      ["https://relay.example", undefined, []],
    ]);
    expect(groupSavedHubs(hubs.slice(0, 2), [alpha]).map((entry) => entry.group?.url)).toEqual(["https://alpha.example/", undefined]);
    const throughBeta = { ...alpha, addresses: alpha.addresses.map((known) => ({ ...known, inUse: known.url === "https://beta.example/" })) };
    expect(groupSavedHubs(hubs.slice(0, 2), [throughBeta])).toHaveLength(1);
    const labelled = { ...hubs[1]!, label: "Work" };
    expect(groupSavedHubs([labelled, hubs[0]!], [throughBeta, beta])).toEqual([{ hub: hubs[0], group: throughBeta, others: [] }]);
    const claims = { ...alpha, addresses: [alpha.addresses[0]!, { ...address("https://beta.example/"), source: "mesh" as const }] };
    expect(groupSavedHubs(hubs.slice(0, 2), [claims]).map((entry) => entry.group?.url)).toEqual(["https://alpha.example/", undefined]);
    vi.stubGlobal("personaDesktop", { hubGroups: () => [{ ...alpha, addresses: [...alpha.addresses, { ...address(`${location.origin}/`, true), inUse: true }] }] });
    expect(hubToRemember()).toBe("https://alpha.example");
    vi.stubGlobal("personaDesktop", undefined);
    expect(hubToRemember()).toBe(location.origin);
  });

  it("recognizes pairing links and the host they name", () => {
    expect(isPairingLink(" persona://pair?url=https%3A%2F%2Fhub.example&token=jp_x ")).toBe(true);
    expect(isPairingLink(`${LEGACY_SCHEME}://pair?url=https%3A%2F%2Fhub.example&token=jp_x`)).toBe(true);
    expect(isPairingLink("persona://link?url=https%3A%2F%2Fhub.example")).toBe(false);
    expect(isPairingLink("https://hub.example")).toBe(false);
    expect(pairingLinkHost("persona://pair?url=https%3A%2F%2Fhub.example%3A8443%2Fp&token=jp_x")).toBe("hub.example:8443");
    expect(pairingLinkHost("persona://pair?token=jp_x")).toBe("");
  });
});
