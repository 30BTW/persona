// @vitest-environment jsdom
// Settings › Connectors / Channels keep their list beside the open item from 900 px (Settings.tsx, audit
// item 68): the list marks the open item's row as current, and in that narrow column each row puts its state under its
// name, so the name has the row's width. A list on its own keeps its state at the row's end and marks nothing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setToken } from "../../lib/api";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { ChannelList } from "./Channels";
import { ConnectorList } from "./HubConnector";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const CONNECTORS = [
  { id: "github", name: "GitHub", status: "ok", account: "example-user" },
  { id: "telegram", name: "Telegram", status: "not_signed_in" },
];
const CHANNELS = [
  { id: "wechat", name: "WeChat with a long name", kind: "im", source: "builtin", installed: true, enabled: true, state: "connected", account: { name: "Example user" }, capabilities: {}, bind: "qr" },
  { id: "example-team", name: "Example Team", kind: "im", source: "plugin", installed: true, enabled: true, state: "error", error: "token expired", capabilities: {}, bind: "fields" },
];

const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
let host: HTMLDivElement;
let root: Root;
/** The hub's lists, each item `manager`'s (none: the default's). */
const hubWith = (manager?: string) => {
  const own = <T,>(items: T[]) => (manager ? items.map((x) => ({ ...x, manager })) : items);
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
    const path = new URL(String(input), "http://hub.test").pathname.replace(/^\/api\/v1/, "");
    if (path === "/connectors") return Promise.resolve(json({ connectors: own(CONNECTORS) }));
    if (path === "/channels") return Promise.resolve(json({ channels: CHANNELS }));
    return Promise.resolve(json({}));
  }));
};
beforeEach(() => {
  setToken("fixture-token");
  resetManagerChoice();
  hubWith();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.unstubAllGlobals();
});
const draw = async (ui: React.ReactNode) => {
  await act(async () => root.render(ui));
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
/** The row (a button) whose text has `name`. */
const row = (name: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(name))!;
/** The column holding the row's name, and whether the state text is in it (under the name) or after it. */
const stateUnderName = (r: HTMLElement, name: string, state: string) => {
  const nameEl = [...r.querySelectorAll<HTMLElement>("span")].find((s) => s.textContent === name)!;
  const column = [...r.children].find((c) => c.contains(nameEl))!;
  expect(r.textContent).toContain(state);
  return column.textContent!.includes(state);
};

describe("a settings list beside the open item", () => {
  it("marks the open connector and puts each connector's state under its name", async () => {
    await draw(<ConnectorList openBeside="github" onOpen={() => {}} />);
    const open = host.querySelector<HTMLButtonElement>('[data-connector-row="github"]')!;
    expect(open.getAttribute("aria-current")).toBe("true");
    expect(host.querySelector('[data-connector-row="telegram"]')!.hasAttribute("aria-current")).toBe(false);
    expect(stateUnderName(open, "GitHub", "example-user")).toBe(true);
    await draw(<ConnectorList onOpen={() => {}} />);
    expect(host.querySelectorAll("[aria-current]")).toHaveLength(0);
    expect(stateUnderName(host.querySelector<HTMLButtonElement>('[data-connector-row="github"]')!, "GitHub", "example-user")).toBe(false);
  });

  it("marks the open channel and puts each channel's state under its name", async () => {
    await draw(<ChannelList openBeside="wechat" onOpen={() => {}} onMarketItem={() => {}} />);
    const open = row("WeChat with a long name");
    expect(open.getAttribute("aria-current")).toBe("true");
    expect(row("Example Team").hasAttribute("aria-current")).toBe(false);
    expect(stateUnderName(open, CHANNELS[0].name, "已连接")).toBe(true);
    // in the size the other two lists use for a state under a name
    const state = [...open.querySelectorAll<HTMLElement>("span")].find((s) => s.textContent === "已连接" && s.querySelector("span"))!;
    expect(state.className).toContain("text-submeta");
    expect(state.className).not.toContain("text-[12px]");
    await draw(<ChannelList onOpen={() => {}} onMarketItem={() => {}} />);
    expect(host.querySelectorAll("[aria-current]")).toHaveLength(0);
    expect(stateUnderName(row("WeChat with a long name"), CHANNELS[0].name, "已连接")).toBe(false);
  });

  // an address without @manager opens the current assistant's copy (the item's page says so), so that copy's row is the
  // one marked, as with the default assistant
  it("opens and marks the current assistant's copy with an unqualified address", async () => {
    hubWith("work");
    chooseManager("work");
    const onOpen = vi.fn();
    await draw(<ConnectorList openBeside="github" onOpen={onOpen} />);
    const connector = row("GitHub");
    expect(connector.getAttribute("aria-current")).toBe("true");
    await act(async () => connector.click());
    await draw(<ChannelList openBeside="wechat" onOpen={onOpen} onMarketItem={() => {}} />);
    const channel = row("WeChat with a long name");
    expect(channel.getAttribute("aria-current")).toBe("true");
    await act(async () => channel.click());
    expect(onOpen.mock.calls).toEqual([["github"], ["wechat"]]);
    // the same id of another assistant, named in the address, is not this one's
    await draw(<ConnectorList openBeside="github@home" onOpen={() => {}} />);
    expect(host.querySelectorAll("[aria-current]")).toHaveLength(0);
    await draw(<ChannelList openBeside="wechat@home" onOpen={() => {}} onMarketItem={() => {}} />);
    expect(host.querySelectorAll("[aria-current]")).toHaveLength(0);
  });
});
