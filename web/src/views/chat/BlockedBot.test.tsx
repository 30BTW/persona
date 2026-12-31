// @vitest-environment jsdom
// What stands in place of a blocked bot's chat, its page and its chat's side panels: one line, and the words left on this
// device. An outcome nobody knows is said as that. In the browser: e2e/ui/bot-blocked.spec.ts.
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ApiError, setToken } from "../../lib/api";
import { resetBotBlockedForTests } from "../../lib/bot-blocked";
import { botNews } from "../../lib/bot-shut";
import { storePageDraft } from "../../lib/drafts";
import { keepFailed, update } from "../../lib/outbox";
import type { Panel } from "../../lib/panel";
import { reset } from "../../lib/store";
import { SidePanel } from "../shell/overlays/SidePanel";
import { BlockedBot } from "./BlockedBot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.mock("../session/ChangesPanel", () => ({ ChangesPanel: () => <p>What the chat changed</p> }));

let host: HTMLDivElement;
let root: Root;
let asked: string[];
beforeEach(() => {
  localStorage.clear();
  setToken("t1");
  resetBotBlockedForTests();
  asked = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string) => { asked.push(url); return Response.json({}); }));
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});
const draw = async (node: ReactNode) => {
  await act(async () => root.render(node));
  await act(async () => { await vi.dynamicImportSettled(); });
};
const words = () => [...host.querySelectorAll("[data-bot-kept] li p")].map((p) => p.textContent);

it("keeps the draft and what did not go, says what is not certain, and asks for nothing", async () => {
  const message = (id: string, text: string) => ({ id, text, images: [], at: Date.now() });
  storePageDraft("m1/side", "周五前问一下 Mia");
  keepFailed("m1", "side", message("a", "浇花"), new ApiError(403, "This Bot is handled in Orca only.", { code: "bot_blocked", delivered: "none" }));
  keepFailed("m1", "side", message("b", "关窗"), new ApiError(502, "", { delivered: "unknown" }));
  await draw(<BlockedBot mid="m1" sid="side" />);
  expect(host.textContent).toContain("请在 Orca 中处理");
  expect(words()).toEqual(["周五前问一下 Mia", "浇花", "This Bot is handled in Orca only.", "关窗", "还不能确定这条是否已送达。"]);
  expect(host.querySelectorAll("textarea, input")).toHaveLength(0);
  expect(asked).toEqual([]);
});

it("lets a message go once its receipt says that the computer has it", async () => {
  keepFailed("m1", "side", { id: "b", text: "关窗", images: [], at: Date.now() }, new ApiError(502, "", { delivered: "unknown" }));
  await draw(<BlockedBot mid="m1" sid="side" />);
  expect(words()).toEqual(["关窗", "还不能确定这条是否已送达。"]);
  await act(async () => update("m1/side", "b", { delivered: true }));
  expect(words()).toEqual([]);
});

it("takes the place of a side panel of that chat, and of no other", async () => {
  const panel = (sid: string): Panel => ({ kind: "changes", mid: "m1", sid });
  const show = (sid: string) => draw(<SidePanel deps={{ panel: panel(sid), narrow: false, maximized: false, canGoBack: false, isPhone: false, closePanel: () => {}, closeOnBack: false, room: 1200, readStoredWidth: () => 600 }} />);
  await show("side");
  expect(host.textContent).toContain("What the chat changed");
  await act(async () => botNews({ refused: "/sessions/m1/side/items" }));
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(host.textContent).not.toContain("What the chat changed");
  expect(host.textContent).toContain("请在 Orca 中处理");
  await show("other");
  expect(host.textContent).toContain("What the chat changed");
});
