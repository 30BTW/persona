// Settings (docs/web/web.md): appearance, where the assistant runs, "Models" (every launcher: rc-file and PATH ones synced, the
// built-in claude, Persona ones kept by the hub — docs/integrations/launchers.md), this browser and the other devices, about. The same data as the app's Settings.
import { BASE, stripBase } from "../lib/base";
import { replaceReturnedEntry, href, subscribeRoute } from "../lib/router";
import { takeOverlayEntry } from "../lib/back-close";
import { useScrollMemory } from "../lib/scroll-memory";
import { Fragment, Suspense, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useStore } from "../lib/store";
import { composing } from "../lib/send-history";
import { Button, cx, EASE, IconButton, Loading } from "../ui/atoms";
import { NoticeDot } from "../ui/NoticeDot";
import { useHasUnseenLabs } from "../lib/labs-seen";
import { Icon, type IconName } from "../ui/icons";
import { ExtensionThemePicker } from "../ui/ExtensionThemePicker";
import { useWebShells, WebShellPicker } from "./settings/WebShellPicker";
import { setTheme, useTheme, type Theme } from "./theme";
import { Group, Row, SettingsHint, Switch, SettingMetaBadge } from "./settings/SettingsParts";
import { SettingsChapter, SettingsTocLayout } from "./settings/SettingsToc";
import { LanguageRow } from "./settings/LanguageRow";
import { AccountLanguageRow } from "./settings/AccountLanguageRow";
import { AgentIconStyleRows, ConversationTopicsBarRow, FontRows, NavRailSideRow, PhoneNavRow, RecentChatsRow, SidebarIconsRow, SidebarUsageRow, SurfaceStyleRow, TextSizeRow, ThemeColorPicker, ToneRow, TrayHeightRow, TurnLoadingStyleRows } from "./settings/LookSettings";
import { UsageSettingsRow } from "./settings/UsageSettingsRow";
import { showTurnedOnPage } from "../lib/sidebar-pages";
import { setStarredEnabled, useStarredSetting } from "../lib/starred-summary";
import { setNeedsYouAutoOpen, useNeedsYouAutoOpen } from "../lib/needs-you-auto-open";
import { setMainChatReturnPosition, useMainChatReturnPosition } from "../lib/main-chat-return";
import { setReplyMotionEnabled, useReplyMotionSetting } from "../ui/stream/motion";
import { setAgentDetails, useAgentDetails } from "../lib/context-usage";
import { LocalApprovalSettings } from "./settings/LocalApprovalSettings";
import { setSidebarTerminals, useSidebarTerminals } from "../lib/sidebar-terminals";
import { setShellEntry, useHomeShells, useShellEntrySetting } from "../lib/shell-entry";
import { setPutInTerminal, usePutInTerminalSetting } from "../lib/put-in-terminal-pref";
import { HubList } from "./Hubs";
import { About } from "./settings/About";
import { KnowledgeSelection } from "./settings/KnowledgeSelection";
import { SavedPrompts } from "./settings/SavedPrompts";
import { useInboxSourcesShown } from "../lib/subscriptions";
import { ModelsSettings } from "./settings/ModelsSettings";
import { ASSISTANT_PREFIXES } from "./settings/assistant-prefixes";
import { MODELS_VIEW_PARAM, modelsPageOfAnchor, requestedModelsPage, type ModelsPage } from "./settings/models-pages";
import { HiddenAgentDirs } from "./settings/HiddenAgentDirs";
import { HerdrSessions } from "./settings/HerdrSessions";
import { AgentSettings } from "./settings/AgentSettings";
import { SidebarPagesGroup } from "./settings/SidebarPages";
import { StartPageGroup } from "./settings/StartPage";
import { AgentsDisplayRow } from "./settings/AgentsDisplayRow";
import { AgentGroup } from "./settings/AgentGroup";
import { ReadGroup } from "./settings/ReadGroup";
import { AssistantSettings } from "./settings/AssistantSettings";
import { PersonaPicker } from "./assistant/PersonaPicker";
import { TriageSettings } from "./settings/TriageSettings";
import { TranslationSettings } from "./settings/TranslationSettings";
import { ShortcutSettings } from "./settings/ShortcutSettings";
import { NotificationSettings } from "./settings/NotificationSettings";
import { DesktopSettings } from "./settings/DesktopSettings";
import { DevModeRows } from "./settings/DevModeSettings";
import { Devices } from "./settings/Devices";
import { settingsTarget } from "../lib/channels";
import { otherManager, pinManagerAt, useChosenManager, useShownManager } from "../lib/manager-choice";
import { HubSettings } from "./settings/HubSettings";
import { RecoverySettings } from "./settings/RecoverySettings";
import { ManagersSettings } from "./settings/ManagersSettings";
import { Models } from "./settings/ModelProviders";
import { TerminalModeRow } from "./settings/TerminalModeSetting";
import { AgentOpenRow } from "./settings/AgentOpenSetting";
import { ADVANCED_HUB_TABS, AGENT_KINDS, categoryState, FROM_LIST, integrationChildState, integrationParent, isAdvancedHubTab, isAssistantGroupTab, isAssistantModuleTab, isCoreTab, isModuleTab, itemIsPage, itemState, navGroups, openedFromSub, redirectLegacySettings, settingsAt, settingsHref, stepsToList, tabInfo, TAB_INFO, type AgentTab, type SettingsSection, type Tab } from "./settings/nav";
import { integrationHref, integrationManager, integrationScope, isIntegrationDetailRoute, type IntegrationsRoute, type IntegrationView } from "../lib/settings-href";
import { decodeIntegrationsRoute, readIntegrationsAddress, readIntegrationsLink } from "./settings/integrations/compat/legacy-routes";
import { clearLastSettingsPage, lastSettingsHref, readLastSettingsPage, writeLastSettingsPage } from "./settings/last-page";
import { moduleFeaturesSource } from "../core/module-features";
import { useModuleStates } from "../core/module-host";
import { ModuleSettingsPage } from "../core/ModuleSettingsPage";
import { searchSettings, type SearchGroup } from "./settings/search";
import { SettingsOverview, type OverviewApi } from "./settings/SettingsOverview";
import { spiedSection, useSpied, type Spied } from "./settings/spied-section";
import { GroupAction, GroupFooter, GroupTitle, hasFooter } from "./settings/SettingsGroups";
import { SHEET_QUERY, useMedia } from "../ui/overlay";
import { lazyPage } from "../lib/lazy-page";
import { t } from "../i18n";
import { settingsPrefill } from "../lib/settings-prefill";

/** What the current assistant's pages ask of its manager besides their merged lists and configuration editors (which
 *  name it themselves): the model providers, session triage, mail accounts, the chat connector (all its routes: accounts, status, message display), the
 *  chat bot, and the messages sent as you. Pinned to the current assistant while one of those pages is open. */


// ── page ────────────────────────────────────────────────

// Integrations and its detail editors load on demand, or ahead of navigation on hover or focus.
const Integrations = lazyPage(() => import("./settings/Integrations").then((m) => m.Integrations));
// Labs and the shared configuration form load on first use.
const LabsSettings = lazyPage(() => import("./settings/Labs").then((m) => m.LabsSettings));
const MessagesSettings = lazyPage(() => import("./settings/MessagesSettings").then((m) => m.MessagesSettings));
const ModuleFeaturesForm = lazyPage(() => import("./settings/configuration/ConfigurationForm").then((m) => m.ConfigurationForm));
const TAB_PAGES: Partial<Record<Tab, { preload: () => Promise<unknown> }>> = { integrations: Integrations, messaging: MessagesSettings };
// a failed load is not kept (lazyPage): opening the page asks again, and PageBoundary shows the failure then
const preloadTab = (k: Tab) => void TAB_PAGES[k]?.preload().catch(() => {});

function isBareSettingsLocation({ path, search, hash }: { path: string; search: string; hash: string }): boolean {
  return (path === "/settings" || path === "/settings/") && search === "" && hash === "";
}

function readSettingsLocation(restoreOnMount = false) {
  const at = { path: stripBase(location.pathname), search: location.search, hash: location.hash, state: history.state as unknown };
  return { ...at, lastPage: restoreOnMount && isBareSettingsLocation(at) ? readLastSettingsPage() : null };
}

function popSettingsItem() {
  if (!takeOverlayEntry()) return history.back();
  history.replaceState(null, "", location.href);
  history.go(-2);
}

export function Settings({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  // a module switched on or off adds or takes away its categories (core/module-host.ts settingsTabs)
  useModuleStates();
  const phone = useMedia(SHEET_QUERY);
  // The current assistant's group (docs/assistant/managers.md "The current assistant"): its pages read and write that
  // assistant only. Their merged lists are filtered by it, its configuration editors name it, and what else they ask of
  // its manager (ASSISTANT_PREFIXES) names it while the page is open.
  const picked = useChosenManager();
  const targetManager = useShownManager();
  const [address, setAddress] = useState(() => readSettingsLocation(true));
  const restoreHref = address.lastPage ? lastSettingsHref(address.lastPage, picked) : null;
  const restored = restoreHref ? new URL(restoreHref, location.origin) : null;
  const path = restored?.pathname ?? address.path;
  const searchAt = restored?.search ?? address.search;
  const integrationAddress = useMemo(() => readIntegrationsAddress(searchAt, path, address.hash), [searchAt, path, address.hash]);
  const integration = integrationAddress?.route;
  const namedManager = integration && integrationManager(integration.scope);
  const other = namedManager && namedManager !== targetManager ? namedManager : undefined;
  const unavailable = integration?.view.kind === "unavailable";
  const redirect = redirectLegacySettings(searchAt, address.hash, path, integrationAddress);
  const canonical = redirect ? new URL(redirect, location.origin) : { search: searchAt, hash: address.hash };
  const at = unavailable ? { tab: "integrations" as const, sub: null, section: null } : settingsAt(canonical.search, canonical.hash);
  const listed = phone && !at.tab;
  const tab: Tab = at.tab ?? "general";
  const shown = (k: Tab) => isCoreTab(k) || isModuleTab(k);
  const offered = !unavailable && shown(tab);
  const replacement = restoreHref ? (at.tab && offered ? redirect ?? restoreHref : null) : redirect;
  useLayoutEffect(() => {
    // Resolve the remembered entry in place. Any subsequent Settings navigation discards the mount's candidate.
    if (!restoreHref && !redirect) return;
    if (replacement && (!restoreHref || isBareSettingsLocation(readSettingsLocation()))) {
      history.replaceState(history.state, "", BASE + replacement);
    }
    setAddress(readSettingsLocation());
  }, [restoreHref, redirect, replacement]);
  const advancedReturn = useRef<"parent" | "child" | null>(null);
  // External in-app navigation to /settings (e.g. "Change in Settings" from the sidebar while Settings is already open).
  useEffect(() => subscribeRoute(() => {
    const path = stripBase(location.pathname);
    if (path === "/settings" || path.startsWith("/settings/")) {
      const target = settingsAt(location.search, location.hash);
      if (advancedReturn.current === "parent" && target.tab !== "advanced") {
        // A sidebar selection can replace Advanced between Back and Forward. Return to the child's
        // entry before replacing it so both the actual previous page and later history survive.
        advancedReturn.current = "child";
        history.forward();
        return;
      }
      if (advancedReturn.current === "child" && target.tab && isAdvancedHubTab(target.tab)) {
        replaceReturnedEntry(BASE + settingsHref("advanced", null, false), categoryState(history.state));
      }
      advancedReturn.current = null;
      setAddress(readSettingsLocation());
    }
  }), []);
  const advancedChild = isAdvancedHubTab(tab);
  const rawHashAnchor = canonical.hash.startsWith("#") ? canonical.hash.slice(1) : "";
  const linkedManager =
    at.section === "repositories"
    || at.section === "knowledge-items"
    || (tab === "persona" && (rawHashAnchor === "default-permissions" || rawHashAnchor === "inbox-twin"))
    || isAssistantModuleTab(tab)
      ? new URLSearchParams(canonical.search).get("manager") ?? undefined : undefined;
  const manager = namedManager ?? linkedManager ?? otherManager(picked ?? undefined);
  const parent = integration ? integrationParent(address.state) : null;
  // one scroller shows the list and every page: each keeps its own spot, and Back to the list lands where it was (#5133).
  // An item that opens in a dialog over its category's page (a model purpose) is not a page: the key leaves it out, so
  // opening and closing it leave the page where it was (#4282).
  const scroller = useRef<HTMLDivElement>(null);
  const { sub } = at;
  // Settings › Models is pages (settings/models-pages.ts): the one this address asks for, each with its own spot.
  const modelsPage = tab === "models" ? requestedModelsPage(canonical.search, canonical.hash, sub) : null;
  const flowScrollKey = integration?.view.kind === "data-flow" && integration.view.tab ? `:${integration.view.tab}` : "";
  // Settings as one long page on a desktop (SettingsOverview.tsx, the owner 2026-12-02): every category the sidebar lists,
  // in its groups; an item's page (a channel, an extension, an integration's page, the hub's recovery), the Advanced
  // pages and the phone keep the page of their own.
  const overviewGroups = navGroups()
    .map((g) => ({ key: g.key, title: <span className="flex items-center gap-2"><GroupTitle group={g.key} compact /><GroupAction group={g.key} /></span>, tabs: g.tabs.filter(shown) }))
    .filter((g) => g.tabs.length > 0);
  const overviewTabs = overviewGroups.flatMap((g) => g.tabs);
  const itemPageOpen = (Boolean(sub) && tab !== "models") || Boolean(integration && integration.view.kind !== "list" && integration.view.kind !== "data-flow");
  const overview = !phone && !listed && !restoreHref && !unavailable && !itemPageOpen && overviewTabs.includes(tab);
  // the page of Models on show, kept while the address names another section of the long page
  const lastModelsPage = useRef<ModelsPage | null>(null);
  // Settings as one long page is one page whichever section is being read: Back to it lands where it was
  useScrollMemory(
    scroller,
    listed ? "settings" : overview ? "settings/overview" : `settings/${tab}/${namedManager ? `${namedManager}/` : ""}${itemIsPage(tab) ? `${at.sub ?? ""}${flowScrollKey}` : (modelsPage ?? "")}`,
    { visitAtTop: !overview },
  );
  const view = integration?.view;
  // The host excludes both the Settings navigation and the app sidebar (including a resized sidebar).
  const [wideIntegrations, setWideIntegrations] = useState(false);
  useLayoutEffect(() => {
    const host = scroller.current;
    if (!host || restoreHref || tab !== "integrations" || phone) return;
    // Reserve 440px for the detail beside the 300px list, including its page padding.
    const measure = () => setWideIntegrations(host.clientWidth >= 740);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(host);
    return () => observer.disconnect();
  }, [tab, phone, restoreHref]);
  const extensionPrefill = tab === "integrations" ? settingsPrefill(canonical.search) : undefined;
  const assistantTab = isAssistantGroupTab(tab);
  useLayoutEffect(() => (
    !restoreHref && assistantTab && !unavailable ? pinManagerAt(ASSISTANT_PREFIXES, manager) : undefined
  ), [assistantTab, manager, unavailable, restoreHref]);
  // A new assistant starts at the current category's top level, even when the previous page named an owner.
  const pickSeen = useRef(picked);
  useLayoutEffect(() => {
    if (pickSeen.current === picked) return;
    pickSeen.current = picked;
    if (!assistantTab) return;
    history.replaceState(categoryState(history.state), "", BASE + settingsHref(tab, null, phone));
    setAddress(readSettingsLocation());
  }, [tab, assistantTab, phone, picked]);
  const settled = !restoreHref && !redirect && offered;
  useEffect(() => {
    if (!settled) return;
    const current = readSettingsLocation();
    if (current.path !== address.path || current.search !== address.search || current.hash !== address.hash) return;
    if (listed) {
      clearLastSettingsPage();
    } else {
      // General can be unnamed on desktop. Store its explicit URL so it also opens as a page on a phone.
      const search = at.tab || new URLSearchParams(address.search).has("tab") ? address.search : "?tab=general";
      writeLastSettingsPage(address.path, search, picked, address.hash);
    }
  }, [address, at.tab, listed, picked, settled]);
  useEffect(() => {
    const validRawHash = rawHashAnchor && /^[A-Za-z0-9_-]+$/.test(rawHashAnchor) ? rawHashAnchor : null;
    const targetAnchor = at.section ?? validRawHash;
    if (!targetAnchor || listed || unavailable) return;
    const section = at.section ? document.getElementById(`settings-${at.section}`) : null;
    if (!section) {
      setScrollAnchor(tab === "integrations" && targetAnchor === "lark" ? "lark-display" : targetAnchor);
      return;
    }
    section.scrollIntoView?.({ block: "start" });
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => section.scrollIntoView?.({ block: "start" }));
    observer.observe(section);
    if (scroller.current) observer.observe(scroller.current);
    const timer = setTimeout(() => observer.disconnect(), 500);
    return () => { clearTimeout(timer); observer.disconnect(); };
  }, [tab, at.section, rawHashAnchor, canonical.search, listed, unavailable]);
  const contentId = useId();
  const openIntegration = (
    next: IntegrationsRoute,
    action: "push" | "replace" | "root" = "push",
    conflictingHref?: string,
    anchor?: string,
  ) => {
    let to = conflictingHref ?? integrationHref(next.view, integrationManager(next.scope), next.filter);
    if (anchor) to += `#${anchor}`;
    const state: unknown = history.state;
    if (action !== "root" && to === stripBase(location.pathname) + location.search + location.hash) return;
    if (listed) history.pushState({ [FROM_LIST]: true }, "", BASE + to);
    else if (action === "push" && integration && integration.view.kind !== "unavailable") {
      const child = integrationChildState(state, integration);
      if (takeOverlayEntry()) history.replaceState(child, "", BASE + to);
      else history.pushState(child, "", BASE + to);
    } else {
      history.replaceState(action === "replace" ? state : categoryState(state), "", BASE + to);
    }
    setAddress(readSettingsLocation());
  };
  const pick = (k: Tab, id: string | null = null, section?: SettingsSection, options?: { anchor?: string; manager?: string; view?: ModelsPage }) => {
    if (k === "integrations") {
      if (k === tab && !id && parent?.view.kind === "list" && parent.scope.kind === "current") return popSettingsItem();
      return openIntegration(decodeIntegrationsRoute("integrations", id), id ? "push" : "root", undefined, options?.anchor);
    }
    const state: unknown = history.state;
    // on one long page the category is the section being read
    const from = overview ? spiedSection() ?? tab : tab;
    // Out of an item's page opened on its category's page: back to that page's entry, as Back does, so neither a copy of
    // it nor the item is left to go back to. A sheet open over the item has an entry of its own on top: off with both,
    // its marker taken first so its close does not go back once more.
    const returningToAdvanced = advancedChild && k === "advanced";
    if (((k === tab && sub && !id) || returningToAdvanced) && openedFromSub(state)) {
      if (returningToAdvanced) advancedReturn.current = "parent";
      return popSettingsItem();
    }
    let to = settingsHref(k, id, phone, options?.manager, section);
    // a section's fragment names its own page, so the page is named only without one
    if (k === "models" && options?.view && !section) to += `&${MODELS_VIEW_PARAM}=${options.view}`;
    if (options?.anchor) to += `#${options.anchor}`;
    // from the phone's list the category goes on top of it, and an item's page on top of its category's page, so Back
    // returns to each; another item of the category keeps the entry's way back, another category only the way to the list
    if (listed) history.pushState({ [FROM_LIST]: true }, "", BASE + to);
    else if ((k === from && !sub && id && itemIsPage(k)) || (from === "advanced" && isAdvancedHubTab(k))) {
      if (takeOverlayEntry()) history.replaceState(itemState(state), "", BASE + to);
      else history.pushState(itemState(state), "", BASE + to);
    } else {
      const sameParent = (k === tab && sub && id) || (advancedChild && isAdvancedHubTab(k));
      const nextState = sameParent && openedFromSub(state) ? state : categoryState(state);
      history.replaceState(nextState, "", BASE + to);
    }
    setAddress(readSettingsLocation());
  };
  const toList = () => {
    const steps = stepsToList(history.state);
    if (steps) return steps === 1 ? history.back() : history.go(-steps);
    history.replaceState(null, "", href({ name: "settings" }));
    setAddress(readSettingsLocation());
  };
  const itemOpen = phone && !!sub && itemIsPage(tab);
  const integrationUp = integration && (parent || integration.view.kind !== "list" || other);
  const up = integrationUp ? { label: integrationBackLabel(parent?.view) }
    : itemOpen ? { label: t("settings.back_to", { name: tabInfo(tab).label }) } : null;
  const backLabel = advancedChild ? t("settings.back_to", { name: TAB_INFO.advanced.label }) : up?.label ?? t("settings.back");
  const backIntegration = () => {
    if (!integration) return;
    if (parent && !(other && parent.view.kind === "list")) return popSettingsItem();
    openIntegration({ scope: integrationScope(), view: { kind: "list" }, filter: unavailable || other ? "all" : integration.filter }, "root");
  };
  const goBack = () => {
    if (advancedChild) pick("advanced");
    else if (integrationUp) backIntegration();
    else if (itemOpen) pick(tab);
    else toList();
  };
  // Settings search: filters the sidebar categories, and jumps to a group or a setting's row inside a page (scroll +
  // brief highlight).
  const [query, setQuery] = useState("");
  const Navigation = unavailable ? SettingsNav : SettingsNavWithWebShells;
  // Wide extension plugin_page views (code/diff/split/columns/graph/scene/map) expand to the full extension page width.
  const [extensionPageWide, setExtensionPageWide] = useState(false);
  const [scrollAnchor, setScrollAnchor] = useState<string | null>(null);
  useEffect(() => {
    if (!scrollAnchor) return;
    const box = scroller.current;
    const find = () => box?.querySelector<HTMLElement>(`[data-settings-group="${scrollAnchor}"], [data-settings-row="${scrollAnchor}"]`) ?? document.getElementById(scrollAnchor);
    let card: HTMLElement | null = null;
    let prev = "";
    let timer: ReturnType<typeof setTimeout> | undefined;
    let observer: MutationObserver | undefined;
    let resize: ResizeObserver | undefined;
    let settleTimer: ReturnType<typeof setTimeout> | undefined;
    // a group's card is lit, a row itself; a row is brought to the middle, a group to the top
    const show = (el: HTMLElement) => {
      clearTimeout(timer);
      const row = el.hasAttribute("data-settings-row");
      const align = () => el.scrollIntoView?.({ block: row ? "center" : "start" });
      align();
      if (typeof ResizeObserver !== "undefined") {
        resize = new ResizeObserver(align);
        resize.observe(el);
        // The viewport can keep its height while async groups above the target grow.
        if (box?.firstElementChild) resize.observe(box.firstElementChild);
        settleTimer = setTimeout(() => resize?.disconnect(), 500);
      }
      card = row ? el : el.querySelector<HTMLElement>(":scope > div") ?? el;
      prev = card.style.boxShadow;
      card.style.boxShadow = "inset 0 0 0 2px var(--accent)";
      timer = setTimeout(() => {
        if (card) card.style.boxShadow = prev;
        setScrollAnchor(null);
      }, 1200);
    };
    const found = find();
    if (found) show(found);
    else if (box && typeof MutationObserver !== "undefined") {
      // a page that reads what it shows first (Devices, hub) draws the group or row a moment later
      observer = new MutationObserver(() => {
        const el = find();
        if (!el) return;
        observer?.disconnect();
        show(el);
      });
      observer.observe(box, { childList: true, subtree: true });
      timer = setTimeout(() => {
        observer?.disconnect();
        setScrollAnchor(null);
      }, 3000);
    } else setScrollAnchor(null);
    return () => {
      observer?.disconnect();
      clearTimeout(timer);
      resize?.disconnect();
      clearTimeout(settleTimer);
      if (card) card.style.boxShadow = prev;
    };
  }, [scrollAnchor, tab]);
  const goGroup = (g: SearchGroup) => {
    setQuery("");
    const agent = g.tab === "agents" ? AGENT_KINDS.find((id) => g.anchor === `settings-${id}`) : undefined;
    const view = g.tab === "models" && g.anchor ? modelsPageOfAnchor(g.anchor) ?? undefined : undefined;
    pick(g.tab, g.sub ?? null, agent, g.sub ? { anchor: g.anchor } : view ? { view } : undefined);
    setScrollAnchor(g.anchor);
  };
  const openSettingsUrl = (url: string, manager?: string) => {
    const owner = manager ?? namedManager;
    const link = readIntegrationsLink(url, owner);
    if (link) {
      const { route, path, search, hash } = link;
      const query = new URLSearchParams(search);
      const anchor = link.movedMirror ? "mirrors" : hash.slice(1) || undefined;
      if (route.view.kind === "unavailable") {
        // Keep the action owner in the address so reloads reject the same conflict.
        const inherited = owner && !query.getAll("manager").includes(owner)
          ? `${search ? "&" : "?"}manager=${encodeURIComponent(owner)}` : "";
        return openIntegration(route, "push", path + search + inherited, anchor);
      }
      if (route.scope.kind === "current" && owner !== targetManager) route.scope = integrationScope(owner);
      if (integration && !query.has("filter")) route.filter = integration.filter;
      return openIntegration(route, "push", undefined, anchor);
    }
    const target = settingsTarget(url);
    if (target && (isCoreTab(target.tab) || isModuleTab(target.tab))) {
      pick(target.tab, target.sub, undefined, { anchor: target.anchor, manager: owner });
      if (target.anchor) setScrollAnchor(target.anchor);
    }
  };
  const onExtensionPage = view?.kind === "page";
  const integrationsSplit =
    !listed &&
    !phone &&
    wideIntegrations &&
    tab === "integrations" &&
    !unavailable &&
    !other &&
    Boolean(integration && isIntegrationDetailRoute(integration.view));
  // the current assistant's pages are drawn again for another assistant made current
  const pageKeyOf = (k: Tab) => isAssistantGroupTab(k)
    ? `${k}@${(k === tab ? namedManager ?? linkedManager : undefined) ?? targetManager}`
    : k;
  const pageKey = pageKeyOf(tab);
  const widePage = tab === "integrations";
  const useTocLayout = !listed && !widePage;
  const pageAnimation = { animation: `fade-up 320ms ${EASE} both` };
  // One category's content: the page the address names (`focused`: its item, section and sub-page), or a section of
  // Settings as one long page, at its list level (SettingsOverview.tsx).
  const routed = { sub, integration, unavailable, integrationsSplit, advancedChild, modelsPage, parent, extensionPrefill };
  if (tab === "models") lastModelsPage.current = modelsPage;
  const bodyFor = (k: Tab, focused: boolean) => {
    const sub = focused ? routed.sub : null;
    const section = focused ? at.section : null;
    const integration = focused ? routed.integration : k === "integrations" ? decodeIntegrationsRoute("integrations", null) : undefined;
    const unavailable = focused && routed.unavailable;
    const integrationsSplit = focused && routed.integrationsSplit;
    const advancedChild = focused && routed.advancedChild;
    const modelsPage = focused ? routed.modelsPage : lastModelsPage.current;
    const parent = focused ? routed.parent : null;
    const extensionPrefill = focused ? routed.extensionPrefill : undefined;
    return (
    <>
              {k === "general" && <General onModel={() => pick("models", "translate", "model-config")} />}
              {k === "appearance" && <Appearance />}
              {k === "messaging" && <Suspense fallback={<Loading />}><MessagesSettings /></Suspense>}
              {k === "advanced" && <Advanced onPick={pick} />}
              {advancedChild && !phone && (
                <Button tone="quiet" icon="chevronLeft" aria-label={backLabel} onClick={goBack} className="-ml-2 mb-3">{TAB_INFO.advanced.label}</Button>
              )}
              {k === "persona" && <AssistantProfile manager={linkedManager} revealAnchor={scrollAnchor} onTriageModel={() => pick("models", "agent.triage", "model-config")} />}
              {k === "avatar" && (
                <Group title={t("settings.avatar")} footer={t("settings.avatar_footer")} anchor="avatar">
                  <PersonaPicker onExtensions={() => pick("integrations")} />
                </Group>
              )}
              {k === "notifications" && <NotificationSettings />}
              {k === "knowledge" && <KnowledgeSelection manager={linkedManager} />}
              {k === "prompts" && <SavedPrompts />}
              {k === "models" && <>
                {!overview && <h2 className="mb-2 px-1 text-[15px] font-semibold text-ink">{TAB_INFO.models.label}</h2>}
                {/* one page per layer of execution (#18378); a use that closes stays on its page */}
                <ModelsSettings
                  requested={modelsPage}
                  onPage={(view) => pick("models", null, undefined, { view })}
                  manager={manager}
                  providers={<Models />}
                  purpose={sub}
                  onPurpose={(id) => pick("models", id, undefined, id ? undefined : { view: "uses" })}
                  onProviders={() => pick("models", null, "providers")}
                  onJump={(target) => {
                    if (target === "providers") pick("models", null, "providers");
                    else if (target.startsWith("purpose:")) pick("models", target.slice("purpose:".length), undefined);
                    else if (target.startsWith("agent:")) {
                      const agent = target.slice("agent:".length);
                      if ((AGENT_KINDS as readonly string[]).includes(agent)) pick("agents", null, agent as AgentTab);
                    }
                  }}
                />
              </>}
              {k === "agents" && <>
                <SettingsChapter id="agents-general" title={t("settings-toc.agents_general")}>
                  <Group title={t("settings.agent_preferences")} anchor="agents-display"><AgentsDisplayRow /></Group>
                  <HiddenAgentDirs />
                  <HerdrSessions />
                </SettingsChapter>
                <AgentSections section={section} />
              </>}
              {k === "integrations" && unavailable && (
                <Group>
                  <div className="px-4 py-3" data-integrations-unavailable>
                    {!phone && <Button tone="quiet" icon="chevronLeft" onClick={backIntegration} className="-ml-2">{integrationBackLabel(parent?.view)}</Button>}
                    <SettingsHint>{t("settings-integrations.link_conflict")}</SettingsHint>
                  </div>
                </Group>
              )}
              {k === "integrations" && integration && !unavailable && (
                <Suspense fallback={integrationsSplit ? <div className="p-6"><Loading /></div> : <Loading />}>
                  <Integrations
                    route={integration}
                    prefill={extensionPrefill}
                    twoCol={integrationsSplit}
                    headerBack={phone}
                    parentView={parent?.view}
                    onBack={backIntegration}
                    onOpen={openIntegration}
                    onPageWide={setExtensionPageWide}
                    onSettings={openSettingsUrl}
                  />
                </Suspense>
              )}
              {k === "shortcuts" && <ShortcutSettings />}
              {k === "labs" && <Suspense fallback={<Loading />}><LabsSettings /></Suspense>}
              {k === "devices" && <Devices />}
              {k === "hub" && (sub === "recovery" ? <RecoverySettings onBack={() => pick("hub")} /> : <>
                <HubSettings onOpenRecovery={() => pick("hub", "recovery")} />
                <SettingsChapter id="hub-agents" title={t("workspace-board.setting_group")} showHeading={false}>
                  <AgentGroup />
                  <ReadGroup />
                </SettingsChapter>
              </>)}
              {k === "managers" && <ManagersSettings />}
              {!isCoreTab(k) && <ModuleSettingsPage tab={k} manager={linkedManager} />}
    </>
    );
  };
  const tabBody = restoreHref ? <Loading /> : bodyFor(tab, true);
  const overviewApi = useRef<OverviewApi>(null);
  // the section being read names the address (no new history entry, no new draw of the page): a reload, a copied link and
  // the remembered page land there
  const nameSection = (k: Tab) => {
    const to = settingsHref(k, null, false);
    if (stripBase(location.pathname) + location.search + location.hash === to) return false;
    history.replaceState(history.state, "", BASE + to);
    writeLastSettingsPage("/settings", new URL(to, location.origin).search, picked, "");
    return true;
  };
  const onSpy = (k: Tab) => {
    // the address's own extras (the manager a link named, a row's fragment) stay while it names the same category
    if ((new URLSearchParams(location.search).get("tab") ?? "general") !== k) nameSection(k);
  };
  // the sidebar's categories and a search result go to their section; anything with a page of its own opens it. A
  // category asked for is the address as a whole (what it named before, a dialog's purpose, goes with it).
  const goSection = (k: Tab) => {
    if (!overview || !overviewTabs.includes(k)) return pick(k);
    overviewApi.current?.go(k);
    if (nameSection(k)) setAddress(readSettingsLocation());
  };
  const goGroupHere = (g: SearchGroup) => {
    const agent = g.tab === "agents" ? AGENT_KINDS.find((id) => g.anchor === `settings-${id}`) : undefined;
    const view = g.tab === "models" && g.anchor ? modelsPageOfAnchor(g.anchor) : undefined;
    if (!overview || !overviewTabs.includes(g.tab) || g.sub || agent || view) return goGroup(g);
    setQuery("");
    overviewApi.current?.go(g.tab, () => setScrollAnchor(g.anchor));
  };
  const overviewAnchor = scrollAnchor ?? at.section ?? (rawHashAnchor && /^[A-Za-z0-9_-]+$/.test(rawHashAnchor) ? rawHashAnchor : null);
  return (
    <div className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        {phone && at.tab && !restoreHref ? (
          <>
            <IconButton icon="chevronLeft" label={backLabel} onClick={goBack} />
            <h1 className="min-w-0 truncate text-[14px] font-semibold text-ink">{tabInfo(tab).label}</h1>
          </>
        ) : (
          <>
            <IconButton icon="sidebar" label={t("settings.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
            <h1 className="shrink-0 whitespace-nowrap text-[14px] font-semibold text-ink">{t("settings.title")}</h1>
          </>
        )}
      </header>
      <div className="flex min-h-0 min-w-0 flex-1">
        {!phone && !restoreHref && (
          <Navigation tab={tab} overview={overview} query={query} onQuery={setQuery} shown={shown} onPick={goSection} onGroup={goGroupHere} onChapter={(id) => overviewApi.current?.chapter(id)} contentId={contentId} />
        )}
        <div
          ref={scroller}
          id={contentId}
          role={listed ? undefined : "region"}
          // one long page names the section being read itself (SettingsOverview.tsx)
          aria-label={listed || overview ? undefined : tabInfo(tab).label}
          tabIndex={0}
          data-integrations-split-host={integrationsSplit ? "" : undefined}
          className={cx(
            "min-h-0 min-w-0 flex-1 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent",
            integrationsSplit ? "flex h-full overflow-hidden" : "overflow-y-auto overscroll-contain",
          )}
        >
          {listed ? (
            <div className="px-4 py-5" style={pageAnimation}>
              <SettingsList shown={shown} onPick={pick} />
            </div>
          ) : overview ? (
            <SettingsOverview api={overviewApi} scrollerRef={scroller} groups={overviewGroups} target={tab} activeAnchor={overviewAnchor} render={(k) => <Fragment key={pageKeyOf(k)}>{bodyFor(k, k === tab)}</Fragment>} onSpy={onSpy} />
          ) : useTocLayout ? (
            <SettingsTocLayout key={pageKey} scrollerRef={scroller} activeAnchor={scrollAnchor} contentStyle={pageAnimation}>
              {tabBody}
            </SettingsTocLayout>
          ) : (
            <div
              key={pageKey}
              className={
                integrationsSplit
                  ? "flex h-full min-h-0 min-w-0 flex-1 overflow-hidden"
                  : cx(
                      "mx-auto px-5 py-6 sm:px-8",
                      onExtensionPage && extensionPageWide
                        ? "max-w-[1680px]"
                        : widePage
                          ? "max-w-[1120px]"
                          : "max-w-[760px]",
                    )
              }
              style={pageAnimation}
            >
              {tabBody}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function integrationBackLabel(parent?: IntegrationView): string {
  if (parent?.kind === "data-flow") return t("settings.back_to", { name: t("subscriptions.view_graph") });
  if (parent?.kind === "catalog") return t("settings.back_to", { name: t("settings-extensionmarket.market_title") });
  if (parent && parent.kind !== "list") return t("settings-extensionview.back");
  return t("settings.back_to", { name: TAB_INFO.integrations.label });
}

const AGENT_LABEL: Record<AgentTab, string> = { claude: "Claude Code", codex: "Codex", agy: "Antigravity", omp: "omp", grok: "Grok" };

function isAgentSection(section: SettingsSection | null): section is AgentTab {
  return section != null && (AGENT_KINDS as readonly string[]).includes(section);
}

/** The original stacked launcher sections. Each heading folds its own settings; all start open. */
function AgentSections({ section }: { section: SettingsSection | null }) {
  const [closed, setClosed] = useState<ReadonlySet<string>>(() => new Set());
  useEffect(() => {
    if (!isAgentSection(section)) return;
    setClosed((cur) => {
      if (!cur.has(section)) return cur;
      const next = new Set(cur);
      next.delete(section);
      return next;
    });
  }, [section]);
  const toggle = (id: AgentTab) => {
    setClosed((cur) => {
      const next = new Set(cur);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };
  return (
    <>
      {AGENT_KINDS.map((id) => {
        const shown = !closed.has(id);
        return (
          <SettingsChapter key={id} id={`agent-${id}`} title={AGENT_LABEL[id]} showHeading={false}>
            <section id={`settings-${id}`} className="scroll-mt-4">
              <button
                type="button"
                aria-expanded={shown}
                aria-controls={`settings-${id}-body`}
                aria-label={t(shown ? "settings-agentsettings.hide_agent" : "settings-agentsettings.show_agent", { agent: AGENT_LABEL[id] })}
                onClick={() => toggle(id)}
                className="mb-2 flex w-full items-center gap-1 px-1 py-0.5 text-left"
              >
                <h2 className="text-[15px] font-semibold text-ink">{AGENT_LABEL[id]}</h2>
                <Icon name="chevronRight" size={14} className={cx("shrink-0 text-ink-3 transition-transform", shown && "rotate-90")} />
              </button>
              <div id={`settings-${id}-body`} hidden={!shown}>
                <AgentSettings agent={id} />
              </div>
            </section>
          </SettingsChapter>
        );
      })}
    </>
  );
}

function SettingsNavWithWebShells(props: Parameters<typeof SettingsNav>[0]) {
  const hasWebShells = useWebShells().length > 0;
  return <SettingsNav {...props} hasWebShells={hasWebShells} />;
}

/** The desktop left sidebar: a sticky "Settings" title and search box, then the grouped categories. */
function SettingsNav({ tab, overview, query, onQuery, hasWebShells, shown, onPick, onGroup, onChapter, contentId }: {
  tab: Tab;
  /** Settings is one long page: the section being read is the current category. */
  overview: boolean;
  query: string;
  onQuery: (q: string) => void;
  hasWebShells?: boolean;
  shown: (k: Tab) => boolean;
  onPick: (k: Tab) => void;
  onGroup: (g: SearchGroup) => void;
  onChapter: (id: string) => void;
  contentId: string;
}) {
  const nav = useRef<HTMLElement>(null);
  const labsUnseen = useHasUnseenLabs();
  const spied = useSpied();
  if (overview && spied.section) tab = spied.section;
  // on one long page the category being read lists its chapters, the one being read marked
  const chapters = overview && spied.section && spied.chapters.length ? spied : null;
  // A deep link or a width change can select a category below the sidebar's fold.
  useEffect(() => {
    nav.current?.querySelector('[aria-current="page"]')?.scrollIntoView?.({ block: "nearest" });
  }, [tab, query]);
  const search = searchSettings(query, useInboxSourcesShown(), hasWebShells);
  const tabs = search.tabs.filter(shown);
  const selected = isAdvancedHubTab(tab) && (!query || !tabs.includes(tab)) ? "advanced" : tab;
  const groups = search.groups.filter((g) => shown(g.tab));
  const none = !!query && !tabs.length && !groups.length;
  return (
    <aside className="flex w-[236px] shrink-0 flex-col border-r border-line bg-inset">
      <div className="shrink-0 border-b border-line px-3 pt-3 pb-2.5">
        <div className="text-[14px] font-semibold text-ink">{t("settings.title")}</div>
        <label className="mt-2 flex h-8 items-center gap-2 rounded-control bg-surface px-2.5 shadow-btn focus-within:shadow-[inset_0_0_0_1px_var(--accent)]">
          <Icon name="search" size={13} stroke={2} className="shrink-0 text-ink-3" />
          <input
            value={query}
            onChange={(e) => onQuery(e.target.value)}
            // Esc clears what was typed; Enter opens the first result (not while an input method is composing, nor the Enter
            // that confirms its text, which Safari sends with isComposing already false)
            onKeyDown={(e) => {
              if (e.key === "Escape" && query) {
                e.preventDefault();
                e.stopPropagation();
                onQuery("");
              } else if (e.key === "Enter" && query && !composing(e.nativeEvent)) {
                e.preventDefault();
                if (tabs.length) onPick(tabs[0]);
                else if (groups.length) onGroup(groups[0]);
              }
            }}
            placeholder={t("settings.search_placeholder_settings")}
            aria-label={t("settings.search_settings")}
            className="min-w-0 flex-1 bg-transparent text-[13px] text-ink outline-none placeholder:text-ink-3"
          />
          {query && <IconButton icon="x" label={t("settings.clear")} size={22} iconSize={12} onClick={() => onQuery("")} />}
        </label>
      </div>
      <nav ref={nav} aria-label={t("settings.categories")} className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-2">
        {query ? (
          <>
            {tabs.map((k) => <NavRow key={k} k={k} selected={selected === k} notice={k === "labs" && labsUnseen} contentId={contentId} onPick={onPick} />)}
            {groups.length > 0 && <div className="px-3 pt-3 pb-1 text-[11px] font-medium text-ink-3">{t("settings.search_in_page")}</div>}
            {groups.map((g) => <GroupResult key={`${g.tab}/${g.anchor}/${g.group}`} g={g} onGroup={onGroup} />)}
            {none && <p className="px-3 py-3 text-[12.5px] leading-relaxed text-ink-3">{t("settings.search_no_results")}</p>}
          </>
        ) : (
          navGroups().map((g) => {
            const its = g.tabs.filter(shown);
            if (!its.length) return null;
            return (
              <div key={g.key} data-settings-nav-group={g.key}>
                {g.key !== "labs" && (
                  <div className="flex items-center gap-1 pt-1 pr-1 pl-3 text-[11px] font-medium text-ink-3">
                    <span className="min-w-0 flex-1"><GroupTitle group={g.key} compact /></span>
                    <GroupAction group={g.key} />
                  </div>
                )}
                {its.map((k) => (
                  <Fragment key={k}>
                    <NavRow k={k} selected={selected === k} notice={k === "labs" && labsUnseen} contentId={contentId} onPick={onPick} />
                    {chapters?.section === k && <NavChapters spied={chapters} onChapter={onChapter} />}
                  </Fragment>
                ))}
                {hasFooter(g.key) && <p className="px-3 pt-1 pb-1.5 text-[11px] leading-snug text-ink-3"><GroupFooter group={g.key} /></p>}
              </div>
            );
          })
        )}
      </nav>
    </aside>
  );
}

function NavRow({ k, selected, notice, contentId, onPick }: { k: Tab; selected: boolean; notice: boolean; contentId: string; onPick: (k: Tab) => void }) {
  const info = tabInfo(k);
  return (
    <button
      type="button"
      onClick={() => onPick(k)}
      onPointerEnter={() => preloadTab(k)}
      onFocus={() => preloadTab(k)}
      aria-current={selected ? "page" : undefined}
      aria-controls={contentId}
      aria-label={notice ? `${info.label}, ${t("sidebar.labs_unseen")}` : undefined}
      className={cx(
        "relative flex h-8 w-full items-center gap-2 rounded-[7px] px-2.5 text-left text-[13px] transition-colors",
        selected ? "bg-accent-tint font-medium text-accent-ink" : "text-ink-2 hover:bg-hover hover:text-ink",
      )}
    >
      {selected && <span aria-hidden className="absolute left-0 top-1/2 h-4 w-[2px] -translate-y-1/2 rounded-full bg-accent" />}
      <Icon name={info.icon} size={15} className="shrink-0" />
      <span className="truncate" title={info.label}>{info.label}</span>
      {notice && <NoticeDot />}
    </button>
  );
}

function NavChapters({ spied, onChapter }: { spied: Spied; onChapter: (id: string) => void }) {
  return (
    <div data-settings-nav-chapters className="my-0.5 ml-4 border-l border-line pl-1.5">
      {spied.chapters.map((c) => (
        <button
          key={c.id}
          type="button"
          onClick={() => onChapter(c.id)}
          aria-current={c.id === spied.chapter ? "location" : undefined}
          className={cx(
            "flex h-7 w-full items-center rounded-[7px] px-2 text-left text-tree-row transition-colors",
            c.id === spied.chapter ? "font-medium text-ink" : "text-ink-3 hover:bg-hover hover:text-ink-2",
          )}
        >
          <span className="truncate" title={c.title}>{c.title}</span>
        </button>
      ))}
    </div>
  );
}

// a result wraps rather than cutting the setting's name ("Agents › Claude Code › Thinking effort" is longer than the sidebar)
function GroupResult({ g, onGroup }: { g: SearchGroup; onGroup: (g: SearchGroup) => void }) {
  return (
    <button type="button" onClick={() => onGroup(g)} className="flex w-full items-center gap-1.5 rounded-[7px] px-3 py-1.5 text-left text-[12.5px] text-ink-2 transition-colors hover:bg-hover hover:text-ink">
      <span className="min-w-0 break-words">
        <span className="font-medium text-ink">{tabInfo(g.tab).label}</span>
        <span className="mx-1 text-ink-3">›</span>
        <span>{g.group}</span>
      </span>
    </button>
  );
}

/** The phone's first page of Settings: the categories in grouped cards, each opening its page (as on iOS). */
function SettingsList({ shown, onPick }: { shown: (k: Tab) => boolean; onPick: (k: Tab) => void }) {
  const labsUnseen = useHasUnseenLabs();
  return (
    <nav aria-label={t("settings.categories")}>
      {navGroups().map((g) => {
        const tabs = g.tabs.filter(shown);
        if (!tabs.length) return null;
        return (
          <Group key={g.key} anchor={`nav-${g.key}`} title={g.key === "labs" ? undefined : <GroupTitle group={g.key} />} right={g.key === "assistant" ? <GroupAction group={g.key} /> : undefined} footer={hasFooter(g.key) ? <GroupFooter group={g.key} /> : undefined}>
            {tabs.map((k) => (
              <Row key={k} icon={tabInfo(k).icon} label={tabInfo(k).label} hint={tabInfo(k).hint} onClick={() => onPick(k)}>
                {k === "labs" && labsUnseen ? <><NoticeDot /><span className="sr-only">{t("sidebar.labs_unseen")}</span></> : undefined}
              </Row>
            ))}
          </Group>
        );
      })}
    </nav>
  );
}

// ── Appearance & General ─────────────────────────────────────────────

function Appearance() {
  const theme = useTheme();
  const themes: { k: Theme; label: string; icon: IconName }[] = [
    { k: "system", label: t("language.system"), icon: "monitor" },
    { k: "light", label: t("settings.theme_light"), icon: "sun" },
    { k: "dark", label: t("settings.theme_dark"), icon: "moon" },
  ];

  return (
    <>
      <SettingsChapter id="appearance-theme" title={t("settings.appearance")} showHeading={false}>
        <Group title={t("settings.appearance")} anchor="appearance">
          <div className="flex gap-2 p-3" data-settings-row="theme">
            {themes.map((th) => (
              <button
                key={th.k}
                type="button"
                onClick={() => setTheme(th.k)}
                aria-pressed={theme === th.k}
                className={cx(
                  "flex flex-1 items-center justify-center gap-2 whitespace-nowrap rounded-control px-3 py-2 text-[12.5px] transition-[background-color,box-shadow,color] duration-150",
                  theme === th.k ? "bg-accent-tint font-medium text-accent-ink shadow-[inset_0_0_0_1px_var(--accent)]" : "text-ink-2 shadow-hairline hover:bg-hover",
                )}
              >
                <Icon name={th.icon} size={14} />
                {th.label}
              </button>
            ))}
          </div>
          <ToneRow />
          <ThemeColorPicker />
          <ExtensionThemePicker />
          <SurfaceStyleRow />
          <WebShellPicker />
        </Group>
      </SettingsChapter>

      <SettingsChapter id="appearance-typography" title={t("ui-look.typography")} showHeading={false}>
        <Group title={t("ui-look.typography")} anchor="typography">
          <TextSizeRow />
          <TrayHeightRow />
          <FontRows />
        </Group>
      </SettingsChapter>

      <SettingsChapter id="appearance-icons-nav" title={t("ui-look.icons_and_nav")} showHeading={false}>
        <Group title={t("ui-look.icons_and_nav")} anchor="icons-nav">
          <AgentIconStyleRows />
          <SidebarIconsRow />
          <PhoneNavRow />
          <ConversationTopicsBarRow />
          <NavRailSideRow />
        </Group>
      </SettingsChapter>

      <SettingsChapter id="appearance-turn-loading" title={t("ui-look.turn_loading")} showHeading={false}>
        <Group title={t("ui-look.turn_loading")} anchor="turn-loading">
          <TurnLoadingStyleRows />
        </Group>
      </SettingsChapter>
    </>
  );
}

function General({ onModel }: { onModel: () => void }) {
  const starred = useStarredSetting();
  const autoOpenNeedsYou = useNeedsYouAutoOpen();
  const replyMotion = useReplyMotionSetting();
  const returnPosition = useMainChatReturnPosition();
  const features = moduleFeaturesSource();

  return (
    <>
      <SettingsChapter id="general-basics" title={t("settings-toc.general_basics")}>
        <Group title={t("settings-nav.tab_general")} anchor="general-basics">
          <LanguageRow />
          <AccountLanguageRow />
          <Row label={t("settings.reply_motion")} hint={t("settings.reply_motion_hint")} wrapHint anchor="reply-motion">
            <Switch on={replyMotion} onChange={setReplyMotionEnabled} label={t("settings.reply_motion")} />
          </Row>
          <RecentChatsRow />
          <Row label={t("settings.starred_messages")} hint={t("settings.starred_messages_hint")} wrapHint anchor="starred-messages">
            <Switch on={starred} onChange={(on) => { setStarredEnabled(on); if (on) showTurnedOnPage("starred"); }} label={t("settings.starred_messages")} />
          </Row>
          <SidebarUsageRow />
          <UsageSettingsRow />
          <Row label={t("settings.needs_you_auto_open")} hint={t("settings.needs_you_auto_open_hint")} wrapHint stackOnNarrow anchor="needs-you-auto-open">
            <Switch on={autoOpenNeedsYou} onChange={setNeedsYouAutoOpen} label={t("settings.needs_you_auto_open")} />
          </Row>
          <Row label={t("settings.main_chat_return_position")} hint={t("settings.main_chat_return_position_hint")} wrapHint stackOnNarrow anchor="main-chat-return-position">
            <select
              value={returnPosition}
              onChange={(e) => setMainChatReturnPosition(e.target.value === "restore" ? "restore" : "latest")}
              aria-label={t("settings.main_chat_return_position")}
              className="min-h-11 max-w-full rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)] max-sm:w-full"
            >
              <option value="latest">{t("settings.main_chat_return_latest")}</option>
              <option value="restore">{t("settings.main_chat_return_restore")}</option>
            </select>
          </Row>
        </Group>

        <DesktopSettings />
        <StartPageGroup />
        <SidebarPagesGroup />
        <LocalApprovalSettings />
      </SettingsChapter>

      <SettingsChapter id="general-features" title={t("settings-toc.general_features")}>
        {features && (
          <div className="mb-6">
            <Suspense fallback={<Loading />}><ModuleFeaturesForm source={features} /></Suspense>
          </div>
        )}

        <section id="settings-translation" className="scroll-mt-4">
          <TranslationSettings onConfigure={onModel} />
        </section>
      </SettingsChapter>

      <SettingsChapter id="general-agents" title={t("settings.agent_preferences")} showHeading={false}>
        <AgentPreferences />
      </SettingsChapter>

      <SettingsChapter id="general-hub-about" title={t("settings-toc.general_hub_about")}>
        <HubList />
        <About />
        <Group title={t("settings.about_persona")} anchor="about-persona">
          <Row label={t("settings.source_code")} stackOnNarrow>
            <a href="https://github.com/nwverse/persona" target="_blank" rel="noopener noreferrer" className="touch-hit break-all text-accent-ink underline underline-offset-2">
              github.com/nwverse/persona
            </a>
          </Row>
          <DevModeRows />
        </Group>
      </SettingsChapter>
    </>
  );
}

/** Keep both server-wide management pages one level below Advanced. */
function Advanced({ onPick }: { onPick: (k: Tab) => void }) {
  return (
    <Group title={t("settings-nav.group_hub")} right={<SettingMetaBadge kind="server" />}>
      {ADVANCED_HUB_TABS.map(k => (
        <Row key={k} {...TAB_INFO[k]} wrapHint onClick={() => onPick(k)} />
      ))}
    </Group>
  );
}

/** The assistant's profile (the current assistant's): About me, memory, skills, scheduled tasks and where it runs, then
 *  session triage. Its avatar is the hub's (the Avatar page), and what was about this browser is under General. */
function AssistantProfile({ onTriageModel, manager, revealAnchor }: { onTriageModel: () => void; manager?: string; revealAnchor?: string | null }) {
  return (
    <>
      <AssistantSettings bare manager={manager} revealAnchor={revealAnchor} />
      <TriageSettings onModel={onTriageModel} />
    </>
  );
}

/** This browser's own switches for Agents (where they open, the terminal, the sidebar, the details shown). */
function AgentPreferences() {
  const workBrowserReady = useStore((s) => s.features.includes("sessions_dimensions"));
  const sidebarTerminals = useSidebarTerminals();
  const homeShells = useHomeShells();
  const shellEntry = useShellEntrySetting();
  const putInTerminal = usePutInTerminalSetting();
  const agentDetails = useAgentDetails();
  return (
    <Group title={t("settings.agent_preferences")} anchor="agent-preferences">
      <AgentOpenRow />
      <TerminalModeRow />
      {!workBrowserReady && <Row label={t("settings.sidebar_terminals")} hint={t("settings.sidebar_terminals_hint")} wrapHint>
        <Switch on={sidebarTerminals} onChange={setSidebarTerminals} label={t("settings.sidebar_terminals")} />
      </Row>}
      {homeShells && <Row label={t("settings.sidebar_shell")} hint={t("settings.sidebar_shell_hint")} wrapHint anchor="sidebar-shell">
        <Switch on={shellEntry} onChange={setShellEntry} label={t("settings.sidebar_shell")} />
      </Row>}
      {homeShells && <Row label={t("settings.put_in_terminal")} hint={t("settings.put_in_terminal_hint")} wrapHint anchor="put-in-terminal">
        <Switch on={putInTerminal} onChange={setPutInTerminal} label={t("settings.put_in_terminal")} />
      </Row>}
      <Row label={t("context.details")} hint={t("context.details_hint")} wrapHint anchor="agent-details">
        <Switch on={agentDetails} onChange={setAgentDetails} label={t("context.details")} />
      </Row>
    </Group>
  );
}

/** Settings › General's line under "Runs on": the computer by name; none yet ("" from the hub) says so; nothing before it is read. */
export function assistantFooter(machine: string | undefined, loaded: boolean): string | undefined {
  if (machine) return t("settings.assistant_footer", { machine });
  return loaded ? t("settings.assistant_footer_none") : undefined;
}

export { About, AgentPreferences, AgentSections, Devices, LocalApprovalSettings, Models };
export { LauncherDetailDialog } from "./settings/ModelProviders";
