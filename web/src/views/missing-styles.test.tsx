// @vitest-environment jsdom
// The whole stylesheet cannot be had while the owner stays in the main conversation, then opens a page, a dialog or an
// extension beside it. It fails (a deploy took the file away, the network is gone: an error of the link either way), or
// nothing answers. Each with and without a part of the drawn chat that loads on demand (#39902).
import { act, Suspense, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Route } from "../lib/router";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("./settings/ExtensionView", () => ({ ExtensionUI: () => <p>extension</p> }));

type How = "fails" | "is never answered";
const CHAT: Route = { name: "persona" };
const SETTINGS: Route = { name: "settings" };

let host: HTMLElement;
let root: Root;
let show: (route: Route, beside?: "dialog" | "extension") => Promise<void>;

const whole = () => document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]');
const text = () => host.textContent;
const later = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
const comes = () => act(async () => whole()!.onload!(new Event("load")));

const fails = () => act(async () => void whole()!.dispatchEvent(new Event("error")));

/** The main conversation as App.tsx draws it, its first messages in, with a `piece` of its own from another chunk. */
async function start(piece: boolean) {
  history.replaceState(null, "", "/");
  document.head.innerHTML = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css"><script type="module" src="./assets/main-old.js"></script>';
  const { startI18n, i18nRest } = await import("../i18n");
  const { deferMainRestCatalog, openFirstScreenGate } = await import("../lib/first-screen-gate");
  const { lazyPage } = await import("../lib/lazy-page");
  const { lazyDialog } = await import("./LazyOverlay");
  const { PageBoundary } = await import("./PageBoundary");
  const { ExtensionUI } = await import("./extensions/ExtensionSlots");
  // as hold-lazy-imports.ts wraps every import in the build
  const chunk = <T,>(it: T) => () => Promise.resolve(i18nRest()).then(() => it);
  const Piece = lazyPage(chunk(() => <p>piece</p>));
  const Settings = lazyPage(chunk(() => <p>settings</p>), { routes: ["settings"] });
  const Dialog = lazyDialog(chunk(({ open }: { open: boolean; onClose: () => void }) => (open ? <p>dialog</p> : null)));
  await startI18n("en", deferMainRestCatalog);
  const main = (route: Route): ReactNode =>
    route.name === "settings" ? <Settings /> : <div>chat{piece && <Suspense fallback={null}><Piece /></Suspense>}</div>;
  show = (route, beside) => act(async () => root.render(
    <>
      <PageBoundary page={route.name}>
        <Suspense fallback={<p>loading</p>}>{main(route)}</Suspense>
      </PageBoundary>
      <Dialog open={beside === "dialog"} onClose={() => {}} />
      {beside === "extension" && <PageBoundary page="panel"><Suspense fallback={<p>loading</p>}><ExtensionUI extension="shelf" ui="reader" /></Suspense></PageBoundary>}
    </>,
  ));
  await show(CHAT);
  expect(whole()).toBeNull(); // not before the first messages
  await act(async () => openFirstScreenGate());
  await vi.waitFor(() => expect(whole()).not.toBeNull());
  await act(async () => void (await import("../i18n/locales/en/_meta.json?catalog=client-rest" as string))); // the words are in
}

beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.spyOn(console, "error").mockImplementation(() => {}); // React names the error a boundary caught
  vi.stubGlobal("caches", undefined);
  sessionStorage.clear();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  if (whole()) await comes(); // the module's listeners go with its part
  host.remove();
  document.head.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe.each<How>(["fails", "is never answered"])("the whole stylesheet %s", (how) => {
  describe.each([["without", false], ["with", true]])("%s a part of the chat that loads on demand", (_, piece) => {
    const chat = piece ? "chatpiece" : "chat";

    it("leaves the chat drawn without a reload, and is had later", async () => {
      await start(piece);
      if (how === "fails") await fails();
      await later(30_000);
      expect(text()).toBe(chat);
      expect(sessionStorage.length).toBe(0);
      await comes();
      expect(document.head.querySelectorAll("link")).toHaveLength(1);
      expect(text()).toBe(chat);
    });

    it("a page that needs it waits, and recovers as from a script that is gone", async () => {
      vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 404 }))); // a deploy took the build away
      await start(piece);
      await show(SETTINGS);
      expect(text()).toBe("loading");
      if (how !== "fails") return;
      await fails();
      expect(text()).toBe("loading"); // it asked once more
      await fails();
      await vi.waitFor(() => expect(sessionStorage.length).toBe(1)); // it reloads, at an address that links the whole file itself
    });

    it("a page that needs it does not reload when the server is unreachable offline", async () => {
      if (how !== "fails") return;
      vi.stubGlobal("fetch", vi.fn(() => Promise.reject(new TypeError("Failed to fetch"))));
      await start(piece);
      await show(SETTINGS);
      expect(text()).toBe("loading");
      await fails();
      await fails();
      await vi.waitFor(() => expect(host.querySelector('[role="alert"]')).not.toBeNull());
      expect(sessionStorage.length).toBe(0);
    });

    it("a dialog opens all the same", async () => {
      await start(piece);
      await show(CHAT, "dialog");
      if (how === "fails") await fails();
      await later(3_000);
      expect(text()).toBe(`${chat}dialog`);
    });

    it("an extension opens beside the chat, which stays", async () => {
      await start(piece);
      await show(CHAT, "extension");
      if (how === "fails") await fails();
      await later(3_000);
      expect(text()).toBe(`${chat}extension`);
      expect(sessionStorage.length).toBe(0);
    });
  });
});
