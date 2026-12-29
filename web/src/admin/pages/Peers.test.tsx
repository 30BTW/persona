// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { t } from "../../i18n";
import { setCsrf, setTransport } from "../api";
import { share } from "../store";
import type { DiscoveredHub, MeshView, PeerProbe, PeersView } from "../types";
import { Peers } from "./Peers";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const deferred = <T,>() => {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
};

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const dialogButton = (label: string) =>
  [...(dialog()?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === label) as HTMLButtonElement | undefined;

const typeValue = async (el: HTMLInputElement | HTMLTextAreaElement, value: string) => {
  await act(async () => {
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    const setter = Object.getOwnPropertyDescriptor(proto, "value")!.set!;
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

const discovered: DiscoveredHub[] = [
  { hub_id: "hub-alpha", name: "Hub Alpha", addresses: ["https://alpha.example.com:18662"], fp: "SHA256:AAAA", version: "1.0.0" },
  { hub_id: "hub-beta", name: "Hub Beta", addresses: ["https://beta.example.com:18662"], fp: "SHA256:BBBB", version: "1.0.0" },
];

const peersView: PeersView = { peers: [], discovered };

const makeProbe = (id: string, name: string, fp: string): PeerProbe => ({
  hub_id: id,
  name,
  fp,
  tls_port: 18662,
  version: "1.0.0",
});

beforeEach(() => {
  setCsrf("tok");
  share({ tls: { listen: ":18662", port: 18662, fp: "SHA256:SELF" }, mesh: null });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  share({ tls: undefined, mesh: undefined });
});

describe("admin Peers dialogs", () => {
  it("ignores stale AddPeer probe responses after switching discovered hubs or editing the address", async () => {
    const probeA = deferred<Response>();
    const probeB = deferred<Response>();
    const probeC = deferred<Response>();
    const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      const body = init?.body ? JSON.parse(String(init.body)) as { address?: string } : undefined;
      if (path === "/peers" && (init?.method ?? "GET") === "GET") return reply(peersView);
      if (path === "/peers/probe" && init?.method === "POST") {
        if (body?.address === "https://alpha.example.com:18662") return probeA.promise;
        if (body?.address === "https://beta.example.com:18662") return probeB.promise;
        if (body?.address === "https://gamma.example.com:18662") return probeC.promise;
      }
      return reply({}, 404);
    });

    await act(async () => root.render(<Peers />));
    await flush();

    const linkBtns = [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === t("admin-pages-peers.link_ellipsis"));
    expect(linkBtns).toHaveLength(2);

    // Open AddPeer for Hub Alpha (starts probing alpha), cancel, then open AddPeer for Hub Beta (starts probing beta).
    await act(async () => linkBtns[0].click());
    await flush();
    await act(async () => dialogButton(t("common.cancel"))!.click());
    await flush();
    await act(async () => linkBtns[1].click());
    await flush();
    expect(dialogButton(t("admin-pages-peers.check"))?.getAttribute("aria-busy")).toBe("true");

    // Hub Alpha's probe arrives while Hub Beta is still probing: must NOT show Alpha's fingerprint or clear probing spinner.
    await act(async () => probeA.resolve(reply(makeProbe("hub-alpha", "Hub Alpha", "SHA256:AAAA"))));
    await flush();
    expect(dialog()?.textContent ?? "").not.toContain("SHA256:AAAA");
    expect(dialog()?.textContent ?? "").not.toContain("hub-alpha");
    expect(dialogButton(t("admin-pages-peers.check"))?.getAttribute("aria-busy")).toBe("true");

    // Hub Beta's probe arrives: shows Beta's fingerprint.
    await act(async () => probeB.resolve(reply(makeProbe("hub-beta", "Hub Beta", "SHA256:BBBB"))));
    await flush();
    expect(dialog()?.textContent ?? "").toContain("SHA256:BBBB");
    expect(dialogButton(t("admin-pages-peers.check"))?.getAttribute("aria-busy")).not.toBe("true");

    // Start probing gamma, then edit the address to delta before gamma answers: gamma's late fingerprint must be ignored.
    const addrInput = dialog()!.querySelector<HTMLInputElement>("input")!;
    await typeValue(addrInput, "https://gamma.example.com:18662");
    await act(async () => dialogButton(t("admin-pages-peers.check"))!.click());
    await flush();
    await typeValue(addrInput, "https://delta.example.com:18662");
    await flush();

    await act(async () => probeC.resolve(reply(makeProbe("hub-gamma", "Hub Gamma", "SHA256:CCCC"))));
    await flush();
    expect(dialog()?.textContent ?? "").not.toContain("SHA256:CCCC");
    const codeField = dialog()!.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(codeField.disabled).toBe(true);
  });

  it("prevents duplicate AddPeer join submissions and fences stale join errors across reopen", async () => {
    const joinDef = deferred<Response>();
    let joinCalls = 0;
    const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      const body = init?.body ? JSON.parse(String(init.body)) as { address?: string } : undefined;
      if (path === "/peers" && (init?.method ?? "GET") === "GET") return reply(peersView);
      if (path === "/peers/probe" && init?.method === "POST") {
        return reply(
          body?.address === "https://beta.example.com:18662"
            ? makeProbe("hub-beta", "Hub Beta", "SHA256:BBBB")
            : makeProbe("hub-alpha", "Hub Alpha", "SHA256:AAAA"),
        );
      }
      if (path === "/peers" && init?.method === "POST") {
        joinCalls++;
        return joinDef.promise;
      }
      return reply({}, 404);
    });

    await act(async () => root.render(<Peers />));
    await flush();

    const linkBtns = [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === t("admin-pages-peers.link_ellipsis"));
    await act(async () => linkBtns[0].click());
    await flush();
    await typeValue(dialog()!.querySelector<HTMLTextAreaElement>("textarea")!, "persona://peer?code=alpha");

    const confirmBtn = dialogButton(t("admin-pages-peers.link"))!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    await flush();
    expect(joinCalls).toBe(1);

    // Cancel and open Hub Beta while Hub Alpha's join is still in flight.
    await act(async () => dialogButton(t("common.cancel"))!.click());
    await flush();
    await act(async () => linkBtns[1].click());
    await flush();
    await typeValue(dialog()!.querySelector<HTMLTextAreaElement>("textarea")!, "persona://peer?code=beta");
    expect(dialogButton(t("admin-pages-peers.link"))!.disabled).toBe(false);

    // Late join failure from Hub Alpha must not leak into Hub Beta's dialog.
    await act(async () => joinDef.resolve(reply({ error: "alpha-join-boom" }, 500)));
    await flush();
    expect(dialog()?.textContent ?? "").not.toContain("alpha-join-boom");
  });

  it("prevents synchronous double-submit in SetCenter", async () => {
    const centerDef = deferred<Response>();
    let centerCalls = 0;
    const mesh: MeshView = {
      term: 1,
      role: "center",
      center: { hub_id: "h0", name: "Primary", online: true },
      hubs: [
        { hub_id: "h0", name: "Primary", role: "center", online: true, self: true, paired: true },
        { hub_id: "h1", name: "Branch", role: "member", online: true, self: false, paired: true },
      ],
    };
    share({ mesh });
    const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/peers" && (init?.method ?? "GET") === "GET") return reply({ peers: [], discovered: [] });
      if (path === "/peers/h1/center" && init?.method === "POST") {
        centerCalls++;
        return centerDef.promise;
      }
      return reply({}, 404);
    });

    await act(async () => root.render(<Peers />));
    await flush();

    const makePrimary = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("admin-pages-peers.set_center")) as HTMLButtonElement;
    expect(makePrimary).toBeTruthy();
    await act(async () => makePrimary.click());
    await flush();

    const confirmBtn = dialogButton(t("admin-pages-peers.set_center"))!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    await flush();
    expect(centerCalls).toBe(1);

    await act(async () => centerDef.resolve(reply(mesh)));
    await flush();
  });
});
