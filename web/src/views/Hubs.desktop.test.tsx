// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DesktopHubGroup, DesktopSwitchHubResult } from "../../../spec/desktop-bridge";
import { initI18n, t } from "../i18n";
import { NO_LINK } from "../lib/connection";
import { here, loadHubs, saveHubs } from "../lib/hubs";
import { ConnectionDetails } from "./ConnectionDetailsPopover";
import { HubList } from "./Hubs";

const toast = vi.hoisted(() => vi.fn());
vi.mock("../ui/atoms", async (original) => ({ ...(await original<typeof import("../ui/atoms")>()), toast }));

const LINK = "persona://pair?url=https%3A%2F%2Fnew.example%3A8443&hub=hub-n&token=jp_secret";
const address = (url: string, extra = {}) => ({ url, source: "paired" as const, enabled: true, online: true, inUse: false, ...extra });
const currentGroup = (): DesktopHubGroup => ({
  url: `${here()}/`, hubId: "hub-a", hubName: "Home", current: true, activeUrl: "https://192.0.2.10:18662/", members: 2,
  addresses: [address(`${here()}/`), address("https://192.0.2.10:18662/", { inUse: true }), address("https://off.example/", { enabled: false })],
});
const otherGroup: DesktopHubGroup = {
  url: "https://work.example/", current: false, members: 0,
  addresses: [address("https://work.example/"), address("https://work-lan.example/")],
};

let host: HTMLDivElement;
let root: Root;
let groups: readonly DesktopHubGroup[];
let publish: (next: readonly DesktopHubGroup[]) => void;
const openLocalSettings = vi.fn();
const pairHub = vi.fn<(link: string, options?: unknown) => Promise<DesktopSwitchHubResult>>();

function useDesktop() {
  Object.assign(window, { personaDesktop: {
    hubGroups: () => groups,
    onHubGroupsChange: (update: typeof publish) => { publish = update; return () => {}; },
    openLocalSettings,
    pairHub,
  } });
}

const buttons = (label: string) => [...document.querySelectorAll("button")].filter((button) => button.textContent?.trim() === label);
const click = (button: HTMLElement | undefined) => act(async () => { button!.click(); });
const render = (node: React.ReactNode) => act(async () => { root.render(node); });

async function type(value: string, index = 0) {
  const input = document.querySelectorAll<HTMLInputElement>('[role="dialog"] input')[index]!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  vi.spyOn(Element.prototype, "getClientRects").mockReturnValue([{}] as unknown as DOMRectList);
  await initI18n("en");
  localStorage.clear();
  toast.mockReset();
  openLocalSettings.mockReset();
  pairHub.mockReset();
  groups = [currentGroup(), otherGroup];
  saveHubs([
    { url: here(), name: "Home", added: 1 },
    { url: "https://work.example", name: "Work", added: 2 },
    { url: "https://192.0.2.10:18662", name: "Home LAN", added: 3 },
    { url: "https://work-lan.example", name: "Work LAN", added: 4 },
  ]);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Reflect.deleteProperty(window, "personaDesktop");
  vi.restoreAllMocks();
});

describe("saved servers in the desktop app", () => {
  it("shows each server once with the address in use and opens its address settings", async () => {
    useDesktop();
    await render(<HubList />);
    expect(host.textContent).toContain("Home");
    expect(host.textContent).not.toContain("Home LAN");
    expect(host.textContent).not.toContain("Work LAN");
    expect(host.textContent).toContain("192.0.2.10:18662");
    expect(host.textContent).toContain(t("hubs.addresses_available", { count: 2 }));
    expect(host.textContent).toContain(t("hubs.linked_servers", { count: 2 }));
    expect(buttons(t("hubs.manage_addresses"))).toHaveLength(1);
    await click(buttons(t("hubs.manage_addresses"))[0]);
    expect(openLocalSettings).toHaveBeenCalledTimes(1);

    await act(async () => publish([{ ...currentGroup(), activeUrl: `${here()}/`, members: 0 }, otherGroup]));
    expect(host.textContent).not.toContain("192.0.2.10:18662");
    expect(host.textContent).not.toContain("Linked servers");
  });

  it("removes and restores every saved address of a server together", async () => {
    useDesktop();
    await render(<HubList />);
    await click(host.querySelector<HTMLElement>(`[aria-label="${t("hubs.remove_label", { name: "Work" })}"]`)!);
    expect(loadHubs().map((hub) => hub.url)).toEqual([here(), "https://192.0.2.10:18662"]);
    const undo = toast.mock.calls.at(-1)![2] as { run: () => void };
    await act(async () => undo.run());
    expect(loadHubs().map((hub) => hub.url)).toEqual([here(), "https://work.example", "https://192.0.2.10:18662", "https://work-lan.example"]);
  });

  it("renames every saved address of a server together", async () => {
    saveHubs(loadHubs().map((hub) => hub.url === "https://work-lan.example" ? { ...hub, label: "Office" } : hub));
    useDesktop();
    await render(<HubList />);
    expect(host.textContent).toContain("Office");
    await click([...document.querySelectorAll<HTMLButtonElement>("button")].filter((button) => button.getAttribute("aria-label")?.includes(t("hubs.rename")) || button.textContent?.trim() === t("hubs.rename")).at(-1));
    await type("Studio");
    await click(buttons(t("common.save")).at(-1));
    expect(loadHubs().filter((hub) => hub.label === "Studio").map((hub) => hub.url).sort()).toEqual(["https://work-lan.example", "https://work.example"]);
  });

  it("pairs from a pasted link through the desktop app", async () => {
    useDesktop();
    pairHub.mockResolvedValueOnce({ ok: false, error: "This Hub does not match the pairing link" }).mockResolvedValueOnce({ ok: false, cancelled: true }).mockResolvedValueOnce({ ok: true });
    await render(<HubList />);
    await click(buttons(t("hubs.add_hub"))[0]);
    await type(LINK);
    await type("Office", 1);
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.textContent).toContain(t("hubs.will_pair", { host: "new.example:8443" }));
    await click(buttons(t("hubs.add"))[0]);
    expect(pairHub).toHaveBeenLastCalledWith(LINK, { label: "Office", knownHubs: expect.arrayContaining([expect.objectContaining({ url: "https://work.example" })]) });
    expect(dialog.querySelector('[role="alert"]')?.textContent).toBe("This Hub does not match the pairing link");
    await click(buttons(t("hubs.add"))[0]);
    expect(document.querySelector('[role="dialog"] [role="alert"]')).toBeNull();
    await click(buttons(t("hubs.add"))[0]);
    expect(toast).toHaveBeenLastCalledWith(t("hubs.added", { name: "Office" }), undefined);
    expect(JSON.stringify(localStorage)).not.toContain("jp_secret");
  });

  it("keeps the browser list and dialog unchanged", async () => {
    await render(<HubList />);
    for (const name of ["Home", "Work", "Home LAN", "Work LAN"]) expect(host.textContent).toContain(name);
    expect(buttons(t("hubs.manage_addresses"))).toHaveLength(0);
    await click(buttons(t("hubs.add_hub"))[0]);
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.textContent).toContain(t("hubs.address_hint"));
    await type(LINK);
    expect(dialog.querySelector('[role="alert"]')?.textContent).toBe(t("lib-hubs.url_scheme"));
    expect(buttons(t("hubs.add"))[0]!.disabled).toBe(true);
  });
});

describe("connection details", () => {
  it("names the address in use and links to its settings only in the desktop app", async () => {
    await render(<ConnectionDetails conn="online" link={NO_LINK} now={1} />);
    expect(host.textContent).not.toContain("192.0.2.10:18662");
    expect(buttons(t("hubs.manage_addresses"))).toHaveLength(0);
    await act(async () => root.unmount());
    root = createRoot(host);
    useDesktop();
    await render(<ConnectionDetails conn="online" link={NO_LINK} now={1} />);
    expect(host.textContent).toContain("192.0.2.10:18662");
    await click(buttons(t("hubs.manage_addresses"))[0]);
    expect(openLocalSettings).toHaveBeenCalledTimes(1);
  });
});
