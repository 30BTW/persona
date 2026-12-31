// @vitest-environment jsdom
// Cmd+K Palette inline Settings search, VS Code-style quick toggles, jump-mode commands, and ranking.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { registerModule, resetModulesForTest } from "../core/module-host";
import { initI18n, t } from "../i18n";
import { setAgentDetails } from "../lib/context-usage";
import { attentionSoundEnabled, setAttentionSoundEnabled } from "../lib/attention";
import type { PaletteCommand } from "../lib/palette";
import { NO_PINS } from "../lib/pins";
import { getPutInTerminal, setPutInTerminal } from "../lib/put-in-terminal-pref";
import { readSettingsScrollMode, writeSettingsScrollMode } from "../lib/settings/scroll-mode";
import { setTheme, themePreference } from "../lib/settings/theme";
import { getShellEntry, HOME_FEATURE, setShellEntry } from "../lib/shell-entry";
import { getAlwaysShowSidebarAgents, setAlwaysShowSidebarAgents } from "../lib/sidebar-agents-visibility";
import { getSidebarTerminals, setSidebarTerminals } from "../lib/sidebar-terminals";
import { setStarredEnabled, starredEnabled } from "../lib/starred-summary";
import type { AssistantInfo, Machine, Session } from "../lib/types";
import { setSurfaceStyle, surfaceStyle } from "../ui/look";
import { replyMotionEnabled, setReplyMotionEnabled } from "../ui/stream/reply-motion";
import { Palette, type PaletteNavPage, type PaletteProps, type PaletteRuntimeSearch, type PaletteSavedSearches } from "./shell/overlays/Palette";
import type { FileRow } from "./palette/FilesSection";
import { QUICK_SETTING_ANCHORS, searchPaletteSettings } from "./palette/SettingsSectionBody";
import { interfaceLayoutItemAnchor } from "./settings-v2/interface-layout-search";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  (g.Element as { prototype: { scrollIntoView?: () => void } }).prototype.scrollIntoView = () => {};
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MACHINES: Machine[] = [{ id: "m1", name: "Workstation", online: true }];

const ASSISTANT: AssistantInfo = {
  machine_id: "m1",
  main: "main-chat",
  conversations: [
    {
      machine_id: "m1",
      session_id: "main-chat",
      title: "Persona",
      cwd: "/assistant",
      status: "idle",
      assistant: true,
      last_text: "Ready",
      updated_at: "2026-12-20T10:00:00Z",
    },
    {
      machine_id: "m1",
      session_id: "exact-session",
      title: "Trip Planning",
      cwd: "/assistant",
      status: "idle",
      assistant: true,
      last_text: "Hotel ideas",
      updated_at: "2026-12-20T09:00:00Z",
    },
  ],
};

const PAGES: PaletteNavPage[] = [
  { k: "settings", label: "设置", icon: "gear", to: { name: "settings" } },
];

const EMPTY_SAVED: PaletteSavedSearches = {
  owner: "test-owner",
  scope: '["test-owner","test-manager"]',
  model: null,
  state: { document: null, loading: false, busy: false, error: "", readonly: false, unsupported: true, canUndo: false, conflict: false },
  module: null,
  failed: false,
  retry: () => {},
};

const EMPTY_RUNTIME: PaletteRuntimeSearch = {
  query: "",
  hits: [],
  loaded: false,
  loading: false,
  loadingMore: false,
  error: "",
  moreError: "",
  hasMore: false,
  total: 0,
  expired: false,
  supported: true,
  retryable: true,
  enabled: false,
  fallback: false,
  Notice: undefined,
  mergeHits: undefined,
  retry: () => {},
  more: () => {},
};

const EMPTY_FILES = { ctx: null, status: "off" as const, rows: [] as FileRow[] };

let host: HTMLDivElement;
let root: Root;

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const waitForEl = async <T extends Element>(selector: string): Promise<T> => {
  let found: T | null = null;
  await vi.waitFor(async () => {
    await flush(2);
    found = document.querySelector<T>(selector);
    expect(found).not.toBeNull();
  });
  return found!;
};

function makeProps(overrides: Partial<PaletteProps> = {}): PaletteProps {
  return {
    open: true,
    onClose: vi.fn(),
    onNewAgent: vi.fn(),
    query: "",
    onQueryChange: vi.fn(),
    sessions: [] as Session[],
    assistant: ASSISTANT,
    machines: MACHINES,
    pins: NO_PINS,
    interactions: [],
    sessionsByMachine: {},
    features: [HOME_FEATURE, "herdr_client"],
    todosSupported: true,
    completeList: true,
    inboxItems: [],
    pages: PAGES,
    sidePanels: [],
    recentChats: { entries: [], current: "" },
    bindings: {},
    preferTab: false,
    credentialOwner: "test-owner",
    manager: "test-manager",
    deletionScope: 0,
    deletionRevision: 0,
    isConversationDeleted: () => false,
    savedSearches: EMPTY_SAVED,
    runtimeSearch: EMPTY_RUNTIME,
    files: EMPTY_FILES,
    panesByMachine: {},
    loadNodeCommands: false,
    onNavigate: vi.fn(),
    onNavigateSetting: vi.fn(),
    onNotify: vi.fn(),
    closeOnBack: false,
    showSettingsSearch: true,
    ...overrides,
  };
}

const mount = async (props: PaletteProps) => {
  await act(async () => {
    root.render(<Palette {...props} />);
  });
  await flush();
};

const options = () => [...document.querySelectorAll<HTMLButtonElement>('[role="option"]')];
const field = () => document.querySelector<HTMLInputElement>('[role="combobox"]')!;

beforeEach(async () => {
  localStorage.clear();
  setAlwaysShowSidebarAgents(false);
  setSidebarTerminals(false);
  setShellEntry(false);
  setPutInTerminal(false);
  setAgentDetails(false);
  setReplyMotionEnabled(true);
  setStarredEnabled(false);
  setAttentionSoundEnabled(false);
  setTheme("system");
  setSurfaceStyle("default");
  writeSettingsScrollMode(false);
  await initI18n("zh-Hans");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  await initI18n("zh-Hans");
  vi.restoreAllMocks();
});

describe("Cmd+K Palette settings search & VS Code-style quick toggles", () => {
  it("finds '在导航中显示 Agents', shows live state, toggles immediately on click/Enter, and navigates on secondary button or Mod+Enter", async () => {
    const onClose = vi.fn();
    const onNavigate = vi.fn();
    const onNavigateSetting = vi.fn();
    const onNotify = vi.fn();
    await mount(makeProps({ query: "在导航中显示 Agents", onClose, onNavigate, onNavigateSetting, onNotify }));

    const row = await waitForEl<HTMLButtonElement>('[data-setting-anchor="sidebar-agents-always-show"]');
    expect(row.getAttribute("data-setting-quick")).toBe("toggle");
    expect(row.querySelector('[data-setting-state]')?.textContent).toBe("已关闭");
    expect(getAlwaysShowSidebarAgents()).toBe(false);

    // Click toggles in place without closing the palette
    await act(async () => row.click());
    await flush();
    expect(getAlwaysShowSidebarAgents()).toBe(true);
    expect(onClose).not.toHaveBeenCalled();
    expect(onNavigate).not.toHaveBeenCalled();
    expect(onNavigateSetting).not.toHaveBeenCalled();
    expect(onNotify).toHaveBeenCalledWith("在导航中显示 Agents：已开启");
    expect(
      document.querySelector('[data-setting-anchor="sidebar-agents-always-show"] [data-setting-state]')?.textContent,
    ).toBe("已开启");

    // Pressing Enter toggles back OFF immediately
    await act(async () => {
      field().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();
    expect(getAlwaysShowSidebarAgents()).toBe(false);
    expect(onNotify).toHaveBeenLastCalledWith("在导航中显示 Agents：已关闭");
    expect(onClose).not.toHaveBeenCalled();

    // Secondary "Open in Settings" affordance closes palette and navigates to the exact setting row
    const openBtn = document.querySelector<HTMLElement>('[data-open-in-settings="sidebar-agents-always-show"]');
    expect(openBtn).not.toBeNull();
    await act(async () => openBtn!.click());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=agents#sidebar-agents-always-show");

    // Mod+Enter also jumps directly to Settings
    onClose.mockClear();
    onNavigateSetting.mockClear();
    await act(async () => {
      field().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=agents#sidebar-agents-always-show");
  });

  it("cycles enum quick settings (Theme, Window style) and toggles other common local switches directly", async () => {
    const onNotify = vi.fn();

    // Theme: system -> light -> dark
    await mount(makeProps({ query: t("settings.theme_dark"), onNotify }));
    const themeRow = document.querySelector<HTMLButtonElement>('[data-setting-anchor="theme"]');
    expect(themeRow).not.toBeNull();
    expect(themeRow!.getAttribute("data-setting-quick")).toBe("enum");
    expect(themePreference()).toBe("system");

    await act(async () => themeRow!.click());
    await flush();
    expect(themePreference()).toBe("light");
    expect(
      document.querySelector('[data-setting-anchor="theme"] [data-setting-state]')?.textContent,
    ).toBe(t("settings.theme_light"));

    await act(async () => document.querySelector<HTMLButtonElement>('[data-setting-anchor="theme"]')!.click());
    await flush();
    expect(themePreference()).toBe("dark");

    // Window style: default -> liquid-glass
    await mount(makeProps({ query: t("ui-look.surface_style"), onNotify }));
    const surfaceRow = document.querySelector<HTMLButtonElement>('[data-setting-anchor="surface-style"]');
    expect(surfaceRow).not.toBeNull();
    await act(async () => surfaceRow!.click());
    await flush();
    expect(surfaceStyle()).toBe("liquid-glass");

    // Common boolean switches via searchPaletteSettings
    for (const [query, anchor, read] of [
      [t("settings-agents.sidebar_terminals"), "sidebar-terminals", getSidebarTerminals],
      [t("settings-agents.sidebar_shell"), "sidebar-shell", getShellEntry],
      [t("settings.put_in_terminal"), "put-in-terminal", getPutInTerminal],
      [t("context.details"), "agent-details", () => localStorage.getItem("agent.details") === "1"],
      [t("settings.reply_motion"), "reply-motion", replyMotionEnabled],
      [t("settings.starred_messages"), "starred-messages", starredEnabled],
      [t("settings-notifications.sound"), "notify-sound", attentionSoundEnabled],
      [t("settings-v2.scroll_mode_label"), "scroll-mode", readSettingsScrollMode],
    ] as const) {
      const before = read();
      const found = searchPaletteSettings(query, { features: [HOME_FEATURE, "herdr_client"] });
      const row = found.rows.find((r) => r.anchor === anchor);
      expect(row?.quick, anchor).toBeDefined();
      row!.quick!.toggle();
      expect(read(), anchor).toBe(!before);
    }

    expect(QUICK_SETTING_ANCHORS.length).toBeGreaterThanOrEqual(25);
  });

  it("navigates directly to Settings on click for non-quick-toggle settings", async () => {
    const onClose = vi.fn();
    const onNavigateSetting = vi.fn();
    await mount(makeProps({ query: t("settings-hubsettings.auto_update"), onClose, onNavigateSetting }));

    const row = document.querySelector<HTMLButtonElement>('[data-setting-anchor="hub-auto-update"]');
    expect(row).not.toBeNull();
    expect(row!.getAttribute("data-setting-quick")).toBeNull();
    expect(document.querySelector('[data-open-in-settings="hub-auto-update"]')).toBeNull();

    await act(async () => row!.click());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=hub#hub-auto-update");
  });

  it("ranks exact setting match above chat-body snippets, while keeping exact session titles ahead of settings", async () => {
    vi.useFakeTimers();
    try {
      const searchAssistant = vi.fn(async () => ({
        query: "在导航中显示 Agents",
        partial: false,
        results: [
          {
            machine_id: "m1",
            session_id: "chat-mention",
            title: "Random Chat",
            archived: false,
            updated_at: "2026-12-20T11:00:00Z",
            title_match: false,
            hits: [{ item_id: "m-1", seq: 1, role: "assistant" as const, snippet: "我刚才提到了在导航中显示 Agents", ranges: [[6, 19]] as [number, number][] }],
          },
        ],
      }));
      await mount(makeProps({ query: "在导航中显示 Agents", searchAssistant }));
      await act(async () => {
        vi.advanceTimersByTime(250);
      });
      await flush();

      const allOpts = options();
      const settingIdx = allOpts.findIndex((el) => el.dataset.settingAnchor === "sidebar-agents-always-show");
      const chatIdx = allOpts.findIndex((el) => el.textContent?.includes("Random Chat"));
      expect(settingIdx).toBeGreaterThanOrEqual(0);
      expect(chatIdx).toBeGreaterThan(settingIdx);
    } finally {
      vi.useRealTimers();
    }
  });

  it("searches and executes commands directly in default Cmd+K mode without typing '>'", async () => {
    const runSplit = vi.fn();
    const onClose = vi.fn();
    const commands: PaletteCommand[] = [
      { id: "app:open-split-stage", title: t("palette.open_split_stage"), section: "全局", icon: "grid", keywords: "split 分屏", run: runSplit },
    ];
    await mount(makeProps({ query: "分屏", commands, onClose }));

    const cmdBtn = options().find((el) => el.textContent?.includes(t("palette.open_split_stage")));
    expect(cmdBtn).toBeDefined();
    await act(async () => cmdBtn!.click());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(runSplit).toHaveBeenCalledTimes(1);
  });

  it("caps settings hits by default and expands inline to reveal all matches beyond 40 with true totalCount", async () => {
    await initI18n("en");
    const onClose = vi.fn();
    await mount(makeProps({ query: "a", onClose }));

    const initialCount = document.querySelectorAll("[data-setting-anchor]").length;
    expect(initialCount).toBeLessThanOrEqual(6);
    const moreBtn = document.querySelector<HTMLButtonElement>("[data-settings-show-more]");
    expect(moreBtn).not.toBeNull();
    const expectedTotal = searchPaletteSettings("a", { features: [HOME_FEATURE, "herdr_client"], expandAll: true }).totalCount;
    expect(expectedTotal).toBeGreaterThan(40);
    expect(moreBtn!.textContent).toContain(String(expectedTotal));

    await act(async () => moreBtn!.click());
    await flush();
    expect(onClose).not.toHaveBeenCalled();
    expect(document.querySelectorAll("[data-setting-anchor]").length).toBeGreaterThan(40);
    expect(document.querySelector("[data-settings-show-more]")).toBeNull();
  });

  it("routes direction-notes to task-workspace when tasks_contracts_v1 is enabled and to memory otherwise", async () => {
    // Core-only lane (#13932): register task-workspace through the module host with a synthetic descriptor.
    registerModule({
      id: "task-workspace",
      feature: "module.task-workspace",
      title: () => "Task Workspace",
      description: () => "Task Workspace",
      load: async () => ({}),
    });
    try {
      const onNavigateSetting = vi.fn();
      await mount(makeProps({
        query: t("settings-directionnotes.title"),
        features: ["tasks_contracts_v1"],
        onNavigateSetting,
      }));

      const row = document.querySelector<HTMLButtonElement>('[data-setting-anchor="direction-notes"]');
      expect(row).not.toBeNull();
      await act(async () => row!.click());
      expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=integrations&integration=builtin_module%3Atask-workspace#direction-notes");

      onNavigateSetting.mockClear();
      await mount(makeProps({
        query: t("settings-directionnotes.title"),
        features: [],
        onNavigateSetting,
      }));
      const memoryRow = document.querySelector<HTMLButtonElement>('[data-setting-anchor="direction-notes"]');
      expect(memoryRow).not.toBeNull();
      await act(async () => memoryRow!.click());
      expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=memory#direction-notes");
    } finally {
      resetModulesForTest();
    }
  });

  it("passes assistant feature placement and direction_decisions_wait availability into palette settings search", async () => {
    const onNavigateSetting = vi.fn();
    const promotedAssistant: AssistantInfo = {
      ...ASSISTANT,
      manager: "test-manager",
      features: [
        {
          id: "sidebar_keep_place",
          stage: "stable",
          effective: true,
          source: "channel",
          display_placement: "advanced",
          settings_target: "appearance.sidebar-keep-place",
        },
      ],
    };

    await mount(makeProps({
      query: t("settings-labs.sidebar_keep_place_title"),
      assistant: promotedAssistant,
      onNavigateSetting,
    }));
    const promotedRow = document.querySelector<HTMLButtonElement>('[data-setting-anchor="sidebar-keep-place"]');
    expect(promotedRow).not.toBeNull();
    await act(async () => promotedRow!.click());
    expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=appearance#sidebar-keep-place");

    // Older hub without direction_decisions_wait omits the row; newer hub with boolean field includes it.
    await mount(makeProps({
      query: t("settings-assistantsettings.direction_decisions_wait"),
      assistant: promotedAssistant,
    }));
    expect(document.querySelector('[data-setting-anchor="direction-decisions-wait"]')).toBeNull();

    const newerAssistant = {
      ...promotedAssistant,
      direction_decisions_wait: true,
    } as NonNullable<PaletteProps["assistant"]>;
    await mount(makeProps({
      query: t("settings-assistantsettings.direction_decisions_wait"),
      assistant: newerAssistant,
    }));
    expect(document.querySelector('[data-setting-anchor="direction-decisions-wait"]')).not.toBeNull();
  });

  it("preserves explicit ?manager= and owned integration manager scope on assistant-scoped Palette links", async () => {
    const priorUrl = location.pathname + location.search + location.hash;
    try {
      // Case 1: explicit ?manager=assistant-b while global shown manager is assistant-a
      history.replaceState(null, "", "/settings?tab=safety&manager=assistant-b");
      const onNavigateSetting = vi.fn();
      await mount(makeProps({
        route: { name: "settings" },
        manager: "assistant-a",
        query: t("settings-assistantsettings.approval_inline_preview"),
        onNavigateSetting,
      }));
      const safetyRow = await waitForEl<HTMLButtonElement>('[data-setting-anchor="approval-inline-preview"]');
      await act(async () => safetyRow.click());
      expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=safety&manager=assistant-b#approval-inline-preview");

      // Non-assistant-scoped categories (e.g. hub) do not carry ?manager=
      onNavigateSetting.mockClear();
      await mount(makeProps({
        route: { name: "settings" },
        manager: "assistant-a",
        query: t("settings-hubsettings.auto_update"),
        onNavigateSetting,
      }));
      const hubRow = await waitForEl<HTMLButtonElement>('[data-setting-anchor="hub-auto-update"]');
      await act(async () => hubRow.click());
      expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=hub#hub-auto-update");

      // Case 2: owned integration address for assistant-b
      onNavigateSetting.mockClear();
      history.replaceState(null, "", "/settings?tab=integrations&integration=builtin%3Alark%40assistant-b");
      await mount(makeProps({
        route: { name: "settings" },
        manager: "assistant-a",
        query: t("settings-assistantsettings.approval_inline_preview"),
        onNavigateSetting,
      }));
      const ownedSafetyRow = await waitForEl<HTMLButtonElement>('[data-setting-anchor="approval-inline-preview"]');
      await act(async () => ownedSafetyRow.click());
      expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=safety&manager=assistant-b#approval-inline-preview");

      // Case 3: linked ?manager=assistant-b must not reuse assistant-a's settled Labs feature placements
      // and must preserve ?manager=assistant-b on the linked Labs destination.
      onNavigateSetting.mockClear();
      history.replaceState(null, "", "/settings?tab=agents&manager=assistant-b");
      const assistantAWithAdvanced: AssistantInfo = {
        ...ASSISTANT,
        manager: "assistant-a",
        features: [
          {
            id: "agents_highlights",
            stage: "stable",
            effective: true,
            source: "channel",
            display_placement: "advanced",
            settings_target: "agents.highlights",
          },
        ],
      };
      await mount(makeProps({
        route: { name: "settings" },
        manager: "assistant-a",
        assistant: assistantAWithAdvanced,
        query: t("settings-labs.agents_highlights_title"),
        onNavigateSetting,
      }));
      expect(document.querySelector('[data-setting-anchor="highlights"]')).toBeNull();
      const labsRow = await waitForEl<HTMLButtonElement>(
        '[data-setting-anchor="configuration-assistant-agents-highlights-agents_highlights"]',
      );
      await act(async () => labsRow.click());
      expect(onNavigateSetting).toHaveBeenCalledWith(
        "/settings?tab=labs&manager=assistant-b#configuration-assistant-agents-highlights-agents_highlights",
      );

      // Case 4: linked ?manager=assistant-b with sidebar_keep_place settled carries ?manager=assistant-b
      // on the Appearance settled target, while browser-wide Appearance rows omit ?manager=.
      onNavigateSetting.mockClear();
      const assistantBWithSettledSidebar: AssistantInfo = {
        ...ASSISTANT,
        manager: "assistant-b",
        features: [
          {
            id: "sidebar_keep_place",
            stage: "stable",
            effective: true,
            source: "channel",
            display_placement: "advanced",
            settings_target: "appearance.sidebar-keep-place",
          },
        ],
      };
      await mount(makeProps({
        route: { name: "settings" },
        manager: "assistant-a",
        assistant: assistantBWithSettledSidebar,
        query: t("settings-labs.sidebar_keep_place_title"),
        onNavigateSetting,
      }));
      const settledSidebarRow = await waitForEl<HTMLButtonElement>('[data-setting-anchor="sidebar-keep-place"]');
      await act(async () => settledSidebarRow.click());
      expect(onNavigateSetting).toHaveBeenCalledWith(
        "/settings?tab=appearance&manager=assistant-b#sidebar-keep-place",
      );
    } finally {
      history.replaceState(null, "", priorUrl);
    }
  });

  it("includes Web Shell in Cmd+K when web_shells extensions are available and hides it otherwise", async () => {
    const onNavigateSetting = vi.fn();
    await mount(makeProps({
      query: t("settings-webshell.label"),
      hasWebShells: false,
      onNavigateSetting,
    }));
    expect(document.querySelector('[data-setting-anchor="web-shell"]')).toBeNull();

    await mount(makeProps({
      query: t("settings-webshell.label"),
      hasWebShells: true,
      onNavigateSetting,
    }));
    const row = await waitForEl<HTMLButtonElement>('[data-setting-anchor="web-shell"]');
    await act(async () => row.click());
    expect(onNavigateSetting).toHaveBeenCalledWith("/settings?tab=appearance#web-shell");
  });

  it("omits hub-capability-gated rows in Cmd+K when unsupported and uses design-token chip radius", async () => {
    await mount(makeProps({
      query: t("terminal-full.mode_group"),
      features: [],
    }));
    expect(document.querySelector('[data-setting-anchor="terminal-mode"]')).toBeNull();

    await mount(makeProps({
      query: t("settings-agents.sidebar_agents_always_show"),
      features: [],
    }));
    const row = await waitForEl<HTMLButtonElement>('[data-setting-anchor="sidebar-agents-always-show"]');
    const pill = row.querySelector<HTMLElement>("[data-setting-state]");
    const gear = row.querySelector<HTMLElement>('[data-open-in-settings="sidebar-agents-always-show"]');
    expect(pill?.className).toContain("rounded-chip");
    expect(pill?.className).not.toContain("rounded-[");
    expect(gear?.className).toContain("rounded-chip");
    expect(gear?.className).not.toContain("rounded-[");
  });

  it("preloads settings search when the palette opens and finds granular Interface Layout controls in both jump and '>' command modes", async () => {
    const originAnchor = interfaceLayoutItemAnchor("core/navigation.conversation-row-origin");
    const expectedUrl = `/settings?tab=interface-layout#${originAnchor}`;

    // Open with empty query so settingsSearchParts preloads before typing.
    const onClose = vi.fn();
    const onNavigateSetting = vi.fn();
    await mount(makeProps({ query: "", onClose, onNavigateSetting }));

    // Jump mode: Chinese query for Row Origin Mark
    await mount(makeProps({ query: "行内来源", onClose, onNavigateSetting }));
    const jumpRow = await waitForEl<HTMLButtonElement>(`[data-setting-anchor="${originAnchor}"]`);
    expect(jumpRow.textContent).toContain("行内来源标记");
    await act(async () => jumpRow.click());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onNavigateSetting).toHaveBeenCalledWith(expectedUrl);

    // Command mode ('>'): finds the same Interface Layout control by zh-Hans, English alias, and placement ID
    for (const [lang, q] of [
      ["zh-Hans", ">行内来源"],
      ["en", ">Inline origin"],
      ["en", ">conversation-row-origin"],
      ["ja", ">行ソース"],
    ] as const) {
      await initI18n(lang);
      onClose.mockClear();
      onNavigateSetting.mockClear();
      await mount(makeProps({ query: q, commands: [], onClose, onNavigateSetting }));
      const row = await waitForEl<HTMLButtonElement>(`[data-setting-anchor="${originAnchor}"]`);
      await act(async () => row.click());
      expect(onClose, `${lang}:${q}`).toHaveBeenCalledTimes(1);
      expect(onNavigateSetting, `${lang}:${q}`).toHaveBeenCalledWith(expectedUrl);
    }

    // Command mode ('>') ranks matching commands ahead of settings hits
    await initI18n("zh-Hans");
    const openSettingsCmd = vi.fn();
    const commands: PaletteCommand[] = [
      { id: "app:open-settings", title: "打开设置", section: "全局", icon: "gear", keywords: "设置 settings", run: openSettingsCmd },
    ];
    await mount(makeProps({ query: ">设置", commands, onClose, onNavigateSetting }));
    const allOpts = options();
    const cmdIdx = allOpts.findIndex((el) => el.textContent?.includes("打开设置"));
    const firstSettingIdx = allOpts.findIndex((el) => Boolean(el.dataset.settingAnchor));
    expect(cmdIdx).toBe(0);
    expect(firstSettingIdx).toBeGreaterThan(cmdIdx);
  });

  it("keeps palette search placeholders and AI search chat-only scope copy synced across en, zh-Hans, and ja", async () => {
    for (const [lang, expectedPlaceholderBits, expectedAiScopeBit] of [
      ["en", ["settings", "commands"], "chats only"],
      ["zh-Hans", ["设置", "命令"], "仅限会话"],
      ["ja", ["設定", "コマンド"], "チャットのみ"],
    ] as const) {
      await initI18n(lang);
      const placeholder = t("palette.search_placeholder").toLowerCase();
      for (const bit of expectedPlaceholderBits) {
        expect(placeholder, `${lang} search_placeholder`).toContain(bit.toLowerCase());
      }
      expect(t("palette-ai-search.trigger_title").toLowerCase(), `${lang} ai trigger_title`).toContain(expectedAiScopeBit.toLowerCase());
      expect(t("palette-ai-search.model_local_hint"), `${lang} model_local_hint`).toBeTruthy();
      expect(t("palette-ai-search.no_matches"), `${lang} no_matches`).toBeTruthy();
    }
  });
});
