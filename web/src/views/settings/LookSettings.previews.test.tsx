// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { PHONE_NAV_KEY, setPhoneNavMode } from "../../lib/phone-nav";
import { setSidebarIconMode } from "../../lib/sidebar-icons";
import { avatarParts } from "../../ui/CodingAgentAvatar";
import { AppearancePage } from "../settings-v2/AppearancePage";
import { CompactRowHints } from "./SettingsParts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  window.matchMedia = (query) => ({
    matches: false,
    media: query,
    onchange: null,
    addListener() {},
    removeListener() {},
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent: () => false,
  });
});

let host: HTMLDivElement;
let root: Root;

beforeAll(() => avatarParts.load());
beforeEach(async () => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root.render(
      <CompactRowHints.Provider value={true}>
        <AppearancePage />
      </CompactRowHints.Provider>,
    );
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

function find<E extends HTMLElement>(selector: string, within: ParentNode = host): E {
  const element = within.querySelector<E>(selector);
  expect(element, selector).not.toBeNull();
  return element!;
}

const row = (anchor: string) => `[data-settings-row="${anchor}"]`;
const preview = (name: string) => find(`[data-appearance-preview="${name}"]`);

it("shows the three real Agent marks and updates their circle and badge together", () => {
  const strip = preview("agent-icons");
  const avatars = [...strip.querySelectorAll<HTMLElement>("[data-coding-agent-avatar]")];
  const backdrop = () => Array.from(avatars, (avatar) => avatar.dataset.avatarBackdrop);
  const badges = () => Array.from(avatars, (avatar) => avatar.dataset.hostingEngine);

  expect(avatars.map((avatar) => avatar.dataset.codingAgentAvatar)).toEqual(["claude", "codex", "agy"]);
  expect(backdrop()).toEqual([undefined, undefined, undefined]);
  expect(badges()).toEqual(["orca", "herdr", "paseo"]);

  const [, circle] = host.querySelectorAll<HTMLButtonElement>(`${row("agent-icon-backdrop")} [role="radio"]`);
  const badge = find<HTMLButtonElement>(`${row("agent-engine-badge")} [role="switch"]`);
  act(() => circle.click());
  expect(backdrop()).toEqual(["circle", "circle", "circle"]);
  expect(badges()).toEqual(["orca", "herdr", "paseo"]);

  act(() => badge.click());
  expect(backdrop()).toEqual(["circle", "circle", "circle"]);
  expect(badges()).toEqual([undefined, undefined, undefined]);
  act(() => badge.click());
  expect(badges()).toEqual(["orca", "herdr", "paseo"]);
});

it("opens the topic strip and moves the message marks independently within one chat sketch", () => {
  const chat = preview("conversation");
  const topics = find("[data-topics-shown]", chat);
  const rail = () => find("[data-message-rail]", chat).dataset.messageRail;
  const toggle = find<HTMLButtonElement>(`${row("conversation-topics-bar")} [role="switch"]`);
  const [right, left] = host.querySelectorAll<HTMLButtonElement>(`${row("nav-rail-side")} [role="radio"]`);

  expect([topics.dataset.topicsShown, rail()]).toEqual(["false", "right"]);
  act(() => toggle.click());
  expect([topics.dataset.topicsShown, rail()]).toEqual(["true", "right"]);
  act(() => left.click());
  expect([topics.dataset.topicsShown, rail()]).toEqual(["true", "left"]);
  act(() => toggle.click());
  expect([topics.dataset.topicsShown, rail()]).toEqual(["false", "left"]);
  act(() => right.click());
  expect([topics.dataset.topicsShown, rail()]).toEqual(["false", "right"]);
});

it.each([
  { name: "sidebar-icons", key: "persona.sidebar-icons", alternate: "colored", reset: () => setSidebarIconMode("monochrome") },
  { name: "phone-nav", key: PHONE_NAV_KEY, alternate: "tabs", reset: () => setPhoneNavMode("switch") },
])("selects $name by clicking the diagram or using the keyboard and follows preference updates", ({ name, key, alternate, reset }) => {
  const group = preview(name);
  const [first, second] = group.querySelectorAll<HTMLButtonElement>('[role="radio"]');
  const selection = () => [first, second].map((button) => [button.getAttribute("aria-checked"), button.tabIndex]);
  expect(selection()).toEqual([["true", 0], ["false", -1]]);

  act(() => find('[aria-hidden="true"].block', second).click());
  expect(selection()).toEqual([["false", -1], ["true", 0]]);
  expect(localStorage.getItem(key)).toBe(alternate);

  act(() => second.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })));
  expect(document.activeElement).toBe(first);
  expect(selection()).toEqual([["true", 0], ["false", -1]]);
  expect(localStorage.getItem(key)).toBeNull();

  act(() => second.click());
  act(reset);
  expect(selection()).toEqual([["true", 0], ["false", -1]]);
});

it("keeps the appearance hints readable even in the compact Settings shell", () => {
  const hints = [
    ["tray-height", "tray_height_hint"],
    ["agent-icon-backdrop", "agent_icon_backdrop_hint"],
    ["agent-engine-badge", "agent_engine_badge_hint"],
    ["sidebar-icons", "sidebar_icons_hint"],
    ["phone-nav", "phone_nav_hint"],
    ["conversation-topics-bar", "conversation_topics_bar_hint"],
    ["nav-rail-side", "nav_rail_side_hint"],
  ];
  for (const [anchor, key] of hints) {
    const hint = find(`${row(anchor)} [data-row-hint]`);
    expect(hint.textContent).toBe(t(`ui-look.${key}`));
    expect(hint.hasAttribute("data-compact-hint"), anchor).toBe(false);
    expect(hint.classList.contains("truncate"), anchor).toBe(false);
  }
});
