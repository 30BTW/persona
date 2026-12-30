// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { navHistoryShortcutHint } from "../../NavHistoryMenu";
import { navHistoryAriaKeyshortcuts } from "../../../lib/shortcuts";
import { navigate } from "../../../lib/router";
import { navHistorySnapshot, resetNavHistory, setCurrentNavTitle } from "../../../lib/nav-stack";
import { NavHistoryArrows, preloadNavHistoryMenu } from "./NavHistoryArrows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

beforeAll(async () => {
  await preloadNavHistoryMenu();
});

let host: HTMLDivElement;
let root: Root;

const buttons = () => ({
  back: host.querySelector<HTMLButtonElement>("[data-nav-history-back]")!,
  forward: host.querySelector<HTMLButtonElement>("[data-nav-history-forward]")!,
});
const menu = () => document.body.querySelector<HTMLElement>("[data-nav-history-menu]");
const items = () => [...document.body.querySelectorAll<HTMLButtonElement>('[data-nav-history-menu] [role="menuitem"]')];

async function backTo(pathname: string) {
  await act(async () => {
    await new Promise<void>((resolve) => {
      addEventListener("popstate", () => resolve(), { once: true });
      history.back();
    });
  });
  expect(location.pathname).toBe(pathname);
}

beforeEach(() => {
  resetNavHistory();
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetNavHistory();
  history.replaceState(null, "", "/");
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("NavHistoryArrows", () => {
  it("shows exact disabled states, target titles and platform shortcut hints without aria-label masking the button content", async () => {
    navHistorySnapshot();
    setCurrentNavTitle(t("sidebar.main_chat"));
    navigate("/overview");
    setCurrentNavTitle("总览");
    act(() => root.render(<NavHistoryArrows />));
    const first = buttons();
    expect(first.back.getAttribute("aria-disabled")).toBeNull();
    expect(first.forward.getAttribute("aria-disabled")).toBe("true");
    // disabled arrows stay legible in both themes (the dark canvas needs more opacity than the light one)
    expect(first.forward.className).toContain("opacity-55");
    expect(first.forward.className).toContain("dark:opacity-70");
    expect(first.back.className).not.toContain("opacity-55");
    expect(first.back.getAttribute("aria-keyshortcuts")).toBe(navHistoryAriaKeyshortcuts("back"));
    expect(first.back.getAttribute("aria-label")).toBeNull();
    expect(first.back.textContent).toContain(t("sidebar.nav_history_back"));
    expect(first.forward.textContent).toContain(t("sidebar.nav_history_forward"));
    expect(first.back.getAttribute("aria-haspopup")).toBe("menu");
    const tipText = () => document.body.querySelector("[data-nav-history-tooltip]")?.textContent;
    act(() => { first.back.focus(); });
    expect(tipText()).toBe(`${t("sidebar.nav_history_hint_back_to", { title: t("sidebar.main_chat") })} (${navHistoryShortcutHint("back")})`);
    const describedBy = first.back.getAttribute("aria-describedby");
    expect(describedBy).toBeTruthy();
    expect(document.getElementById(describedBy!)?.textContent).toBe(tipText());
    act(() => { first.back.blur(); });
    expect(tipText()).toBeUndefined();
    act(() => { first.forward.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })); });
    expect(tipText()).toBe(t("sidebar.nav_history_hint_forward_unavailable"));
    act(() => { first.forward.dispatchEvent(new MouseEvent("mouseout", { bubbles: true })); });

    act(() => {
      navigate("/inbox");
      setCurrentNavTitle("收件箱");
    });
    act(() => root.render(<NavHistoryArrows />));
    await backTo("/overview");
    act(() => root.render(<NavHistoryArrows />));
    const atOverview = buttons();
    expect(atOverview.back.getAttribute("aria-disabled")).toBeNull();
    expect(atOverview.forward.getAttribute("aria-disabled")).toBeNull();
    act(() => { atOverview.forward.focus(); });
    expect(tipText()).toBe(`${t("sidebar.nav_history_hint_forward_to", { title: "收件箱" })} (${navHistoryShortcutHint("forward")})`);
    act(() => { atOverview.forward.blur(); });
    act(() => { atOverview.back.focus(); });
    expect(tipText()).toBe(`${t("sidebar.nav_history_hint_back_to", { title: t("sidebar.main_chat") })} (${navHistoryShortcutHint("back")})`);
    act(() => { atOverview.back.blur(); });
  });

  it("moves back and forward with the arrows", () => {
    navigate("/overview");
    navigate("/inbox");
    const go = vi.spyOn(history, "go");
    act(() => root.render(<NavHistoryArrows />));
    act(() => buttons().back.click());
    expect(go).toHaveBeenLastCalledWith(-1);
    go.mockClear();
    act(() => buttons().forward.click());
    expect(go).not.toHaveBeenCalled();
  });

  it("opens the history menu on right-click, marks the current page, jumps to a chosen entry and closes on Escape", () => {
    navigate("/overview");
    setCurrentNavTitle("总览");
    navigate("/inbox");
    setCurrentNavTitle("收件箱");
    navigate("/settings");
    setCurrentNavTitle("设置");
    const go = vi.spyOn(history, "go");
    act(() => root.render(<NavHistoryArrows />));
    const trigger = buttons().back;
    act(() => { trigger.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 40, clientY: 30 })); });
    const panel = menu()!;
    expect(panel).not.toBeNull();
    expect(panel.getAttribute("role")).toBe("menu");
    const rows = items();
    expect(rows.map((row) => row.textContent)).toEqual(["/", "总览", "收件箱", "设置当前页面"]);
    expect(rows[3]!.getAttribute("aria-current")).toBe("page");
    expect(document.activeElement).toBe(rows[3]);

    act(() => rows[1]!.click());
    expect(go).toHaveBeenLastCalledWith(-2);
    expect(menu()).toBeNull();

    act(() => { trigger.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 40, clientY: 30 })); });
    expect(menu()).not.toBeNull();
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })); });
    expect(menu()).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("closes the menu when clicking outside, and supports keyboard context-menu opening and arrow navigation", () => {
    navigate("/overview");
    setCurrentNavTitle("总览");
    navigate("/inbox");
    setCurrentNavTitle("收件箱");
    act(() => root.render(<NavHistoryArrows />));
    const trigger = buttons().forward;
    act(() => { trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true })); });
    expect(menu()).not.toBeNull();
    const rows = items();
    expect(document.activeElement).toBe(rows[rows.length - 1]);
    act(() => { rows[rows.length - 1]!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true })); });
    expect(document.activeElement).toBe(rows[rows.length - 2]);
    act(() => { rows[rows.length - 2]!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true })); });
    expect(document.activeElement).toBe(rows[rows.length - 1]);
    act(() => { document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })); });
    expect(menu()).toBeNull();
  });

  it("opens the menu on a long press and swallows the click that follows it", () => {
    vi.useFakeTimers();
    navigate("/overview");
    setCurrentNavTitle("总览");
    const go = vi.spyOn(history, "go");
    act(() => root.render(<NavHistoryArrows />));
    const trigger = buttons().back;
    act(() => { trigger.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0, clientX: 20, clientY: 20 })); });
    act(() => { vi.advanceTimersByTime(500); });
    expect(menu()).not.toBeNull();
    act(() => {
      trigger.dispatchEvent(new MouseEvent("pointerup", { bubbles: true, button: 0 }));
      trigger.click();
    });
    expect(go).not.toHaveBeenCalled();
    act(() => { vi.advanceTimersByTime(700); });
  });
});
