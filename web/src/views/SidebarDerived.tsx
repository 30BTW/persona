import { pendingPlanCounts } from "../lib/pending-plan-counts";
import { loadFeed, useFeed } from "../lib/feed";
import { arrangePageList, SidebarPageList } from "./SidebarPageList";
import { storedValue, storeValue } from "../lib/compatibility";
// Beautiful UI's Sidebar Nav: workspace row, quick search, sections, one gliding highlight. Persona's main conversation
// is the first entry (the app opens on the assistant); a new conversation and a new agent are the "+" of their sections (#1239).
import { Fragment, lazy, memo, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { NARROW, useMedia } from "../lib/viewport";
import { reportBoundary } from "../lib/error-hook";
import { isChunkError } from "./PageBoundary";
import { keyedRefs } from "../lib/keyed-refs";
import { machineWithHub } from "../lib/mesh";
import { activityOf, baseName, sessionTitle } from "../lib/format";
import { cardState } from "../lib/card-focus";
import { firstAndCurrent } from "../lib/persona-nav";
import { autoOrigin, isContinuation, recentConversations } from "../lib/conversation-origins";
import { conversationGroups, groupConversations, groupOf, groupsSupported, moveGroupTo, usePendingTags, withPendingTags } from "../lib/conversation-groups";
import { isBackgroundSupervisor } from "../lib/background-supervisor";
import { useRecentCount } from "../lib/sidebar-recent";
import { useTagGroupFolds } from "../lib/use-tag-group-folds";
import { directionHint, directionLabel, useDirectionNames, useLeaderCounts } from "../lib/direction-names";
import { sidebarConversations, SidebarMainChatTasks } from "./SidebarDirections";
import { conversationPage } from "../lib/conversation-page";
import { href, navigate, onLinkClick, showsSession, type Route } from "../lib/router";
import { useScrollMemory } from "../lib/scroll-memory";
import { useAgentSessions, useFullAgentSessions } from "../lib/sessions";
import { useHubUnreachable, useStore } from "../lib/store";
import { conversationTitle, newestFirst } from "./assistant/conversations";
import { holdArrangeDown, preloadHoldArrange } from "./assistant/hold-arrange-trigger";
import { sameManager, useShownManager } from "../lib/manager-choice";
import type { Session } from "../lib/types";
import { Collapse, cx, EASE, Menu } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { ListLoading } from "../ui/ListError";
import { StateTally } from "../ui/StatusMark";
import { HubNoticeLine as HubNoticeLineContent } from "./agents/HubNoticeRow";
import type { MenuAt } from "../ui/menu-model";
import { useShellEntry } from "../lib/shell-entry";
import { lazyDialog } from "./LazyOverlay";
import { lazyPage, type LazyPageComponent } from "../lib/lazy-page";
import { useFolded } from "../lib/use-folded";
import { clipsOverflow, glideBox, glideStyle, sameBox, type GlideBox, type Span } from "../lib/glide";
import { sidebarScrollHeld } from "../lib/sidebar-api";
import { jumpHint, useBindings } from "../lib/shortcuts";
import { DispatchedTasksPanel } from "./agents/DispatchedTasksPanel";
import { buildDispatchedTasksModel, type DispatchedTaskItem } from "../lib/agent-task-view";
import type { DerivedPopoverTarget } from "./assistant/DerivedChatsPopover";
import { AgentsAdd } from "./agents/AgentsAdd";
import { hasActiveDimensionFilters } from "../lib/agent-chatlist-filter";
import { useAgentListFilters } from "../lib/agent-list-filters";
import { indexDerivedByConversation } from "../lib/conversation-derived";
import { NoComputers, useAddComputer } from "./machines/AddComputerEntry";
import { SectionAdd } from "./SectionAdd";
import { BADGE_CLASS, DOT_CLASS, type GoFn, GROUP_FILL, HISTORY_ICON, morePagesLabel, morePagesMenu, type NavPage, pageIconStyle, pageLabel, type RegFn, type RowMenuFn, Section, TITLE_ICON_TOUCH, useActiveKey, useGo, useNavPages } from "./SidebarParts";
import { NavPageIcon } from "./extensions/NavPageIcon";
import { InGroupFill, InSidebarRoot, NavRow, PersonalAgents, PersonaRow, SessionRow, SubHeading, unreadShown } from "./SidebarRows";
import type { WorkspaceTreeActions } from "./SidebarTree";
import { CollapseButton, PagesTally } from "./SidebarRail";
import type { PageSection } from "../lib/sidebar-pages";
import { useScope, useScoped, useScopedInteractions, useScopedMachines, useScopedTodos } from "../lib/current-assistant";
import { AssistantSwitcher } from "./AssistantSwitcher";
import { sidebarPending } from "./sidebar-pending";
import { usePendingWorkSessions } from "./sidebar-pending-sessions";
import { useMainWaiting } from "./assistant/use-main-waiting";
import { ShellLive } from "../core/ShellSlots";

// Secondary derived sidebar helpers are lazy-loaded when the Labs flag is active.
const SidebarSpacesLazy = lazy(() => import("./SidebarSpaces").then((m) => ({ default: m.SidebarSpaces })));
/** A lazy part of the sidebar drawn only once its chunk is in, never suspending (see HerdrNotices above). */
function drawnWhenIn(Content: LazyPageComponent<object>, report: string) {
  return memo(function DrawnWhenIn() {
    const [ready, setReady] = useState(Content.ready);
    useEffect(() => {
      if (ready) return;
      let live = true;
      Content.preload().then(
        () => live && setReady(true),
        (error: unknown) => reportBoundary(error, report, isChunkError(error)),
      );
      return () => {
        live = false;
      };
    }, [ready]);
    return ready ? <Content /> : null;
  });
}
const HubNoticeLine = memo(HubNoticeLineContent);
const SidebarUsage = drawnWhenIn(lazyPage(() => import("./UsageBars").then((m) => m.SidebarUsage)), "sidebar_usage");

const AllChatsPopover = lazyDialog(() => import("./assistant/AllChatsPopover").then((m) => m.AllChatsPopover));
const DerivedChatsPopover = lazyDialog(() => import("./assistant/DerivedChatsPopover").then((m) => m.DerivedChatsPopover));
const LocalAgentsTab = lazy(() => import("./agents/LocalAgentsTab").then((m) => ({ default: m.LocalAgentsTab })));
// A conversation row's menu: its code is fetched once the pointer reaches the rows, so the first ⋯ or right click opens
// it at once rather than a beat later (#23823); a lazyPage draws it on that click without a round through Suspense.
const ConversationRowMenu = lazyPage(() => import("./ConversationRowMenu").then((m) => m.default));
const preloadRowMenu = () => void ConversationRowMenu.preload().catch(() => {});
const SidebarTagGroups = lazy(() => import("./SidebarTagGroups"));
const ConversationGroupEditor = lazy(() => import("./ConversationGroupEditor"));
const groupWrites = () => import("../lib/conversation-groups-save");

function reveal(el: HTMLElement): boolean {
  for (let p = el.parentElement; p; p = p.parentElement) {
    const o = getComputedStyle(p).overflowY;
    if (o !== "auto" && o !== "scroll") continue;
    const r = el.getBoundingClientRect();
    const b = p.getBoundingClientRect();
    const pinned = p.querySelector<HTMLElement>(":scope > [data-sidebar-sticky]");
    let top = pinned && !pinned.contains(el) ? pinned.getBoundingClientRect().bottom : b.top;
    for (let group = el.closest("[data-sidebar-group]"); group; group = group.parentElement?.closest("[data-sidebar-group]") ?? null) {
      const heading = group.querySelector<HTMLElement>(":scope > [data-sidebar-group-heading]");
      if (heading && !heading.contains(el)) top = Math.max(top, heading.getBoundingClientRect().bottom);
    }
    if (r.top >= top && r.bottom <= b.bottom) return false;
    p.scrollTop += r.top + r.height / 2 - (b.top + b.height / 2);
    return true;
  }
  return false;
}

function useGlide(activeKey: string) {
  const nav = useRef<HTMLDivElement>(null);
  const track = useRef<HTMLDivElement>(null);
  const rows = useRef(new Map<string, HTMLElement>());
  const lastKey = useRef<string | null>(null);
  const following = useRef(false);
  const hovered = useRef<string | null>(null);
  const gapClear = useRef<ReturnType<typeof setTimeout> | null>(null);
  const [box] = useState(glideStore);
  const active = useRef(activeKey);
  active.current = activeKey;
  const sizes = useRef<ResizeObserver | null>(null);
  const measure = useRef(() => {});
  measure.current = () => {
    const host = track.current ?? nav.current;
    const k = hovered.current;
    const el = k && k !== active.current ? rows.current.get(k) : undefined;
    let next: GlideBox | null = null;
    if (host && el?.isConnected && host.contains(el)) {
      const clips: Span[] = [];
      for (let p = el.parentElement; p && p !== host; p = p.parentElement) if (clipsOverflow(getComputedStyle(p).overflowY)) clips.push(p.getBoundingClientRect());
      next = glideBox(el.getBoundingClientRect(), clips, host.getBoundingClientRect(), host.scrollTop);
    }
    box.set((b) => (next ? (b.on && sameBox(b.at, next) ? b : { at: next, on: true, snap: !b.on }) : b.on ? { at: b.at, on: false } : b));
  };
  useEffect(() => {
    const n = nav.current;
    if (!n) return;
    const stop = () => (following.current = false);
    const events = ["wheel", "touchstart", "pointerdown", "keydown"] as const;
    for (const e of events) n.addEventListener(e, stop, { passive: true });
    let frame = 0;
    const soon = () => {
      if (!frame) frame = requestAnimationFrame(() => ((frame = 0), measure.current()));
    };
    const ro = new ResizeObserver(soon);
    sizes.current = ro;
    const scroller = track.current;
    const watch = () => {
      ro.observe(n);
      for (const c of n.children) ro.observe(c);
      if (scroller) for (const c of scroller.children) ro.observe(c);
      for (const el of rows.current.values()) ro.observe(el);
    };
    watch();
    const mo = new MutationObserver(() => (ro.disconnect(), watch(), soon()));
    mo.observe(n, { childList: true });
    if (scroller) mo.observe(scroller, { childList: true });
    n.addEventListener("transitionend", soon);
    return () => {
      events.forEach((e) => n.removeEventListener(e, stop));
      n.removeEventListener("transitionend", soon);
      mo.disconnect();
      ro.disconnect();
      sizes.current = null;
      cancelAnimationFrame(frame);
      if (gapClear.current) clearTimeout(gapClear.current);
      gapClear.current = null;
    };
  }, []);
  useLayoutEffect(() => {
    if (lastKey.current !== activeKey) {
      lastKey.current = activeKey;
      // a move from the pinned chip leaves the list's scroll alone (lib/sidebar-api.ts holdSidebarScroll)
      following.current = !sidebarScrollHeld(activeKey);
    }
    const open = following.current ? rows.current.get(activeKey) : undefined;
    if (open?.offsetHeight && reveal(open)) setTimeout(() => following.current && open.isConnected && reveal(open), 350);
    measure.current();
  });
  const [reg] = useState<RegFn>(() => {
    const keyed = keyedRefs(rows.current);
    let later = 0;
    const revealLater = () => {
      later = 0;
      const open = following.current ? rows.current.get(active.current) : undefined;
      if (open?.isConnected && open.offsetHeight && reveal(open)) setTimeout(() => following.current && open.isConnected && reveal(open), 350);
    };
    return (k: string) => {
      const set = keyed(k);
      let mine: HTMLElement | null = null;
      return (el: HTMLElement | null) => {
        if (mine && mine !== el) sizes.current?.unobserve(mine);
        set(el);
        mine = el;
        if (el) sizes.current?.observe(el);
        if (el && k === active.current && following.current && !later) later = requestAnimationFrame(revealLater);
      };
    };
  });
  const [hover] = useState(() => (k: string | null) => {
    if (gapClear.current) {
      clearTimeout(gapClear.current);
      gapClear.current = null;
    }
    hovered.current = k;
    measure.current();
  });
  // Clear stale glide when the pointer moves from a registered row onto a non-glide heading, control, or whitespace
  // inside nav, while keeping the row's own .group/row wrapper (overlay ⋯ / pin buttons) and 1px flex gaps smooth.
  const [hoverOver] = useState(() => (e: React.MouseEvent<HTMLElement>) => {
    const k = hovered.current;
    if (!k) return;
    const el = rows.current.get(k);
    const own = el ? (el.closest<HTMLElement>(".group\\/row") ?? el) : null;
    const target = e.target as HTMLElement | null;
    if (own && target && own.contains(target)) {
      if (gapClear.current) {
        clearTimeout(gapClear.current);
        gapClear.current = null;
      }
      return;
    }
    if (target) {
      for (const [rk, r] of rows.current) {
        if ((r.closest<HTMLElement>(".group\\/row") ?? r).contains(target)) {
          if (rk !== k) {
            hover(rk);
          } else if (gapClear.current) {
            clearTimeout(gapClear.current);
            gapClear.current = null;
          }
          return;
        }
      }
    }
    if (own && target && target.classList.contains("gap-px") && target.contains(own)) {
      if (!gapClear.current) {
        gapClear.current = setTimeout(() => {
          gapClear.current = null;
          hover(null);
        }, 40);
      }
      return;
    }
    hover(null);
  });
  const highlight = <GlideHighlight box={box} />;
  return { nav, track, reg, hover, hoverOver, highlight };
}

type GlideState = { at: GlideBox | null; on: boolean; snap?: boolean };

function glideStore() {
  let state: GlideState = { at: null, on: false };
  const subs = new Set<() => void>();
  return {
    get: () => state,
    set(f: (b: GlideState) => GlideState) {
      const next = f(state);
      if (next === state) return;
      state = next;
      subs.forEach((s) => s());
    },
    subscribe(s: () => void) {
      subs.add(s);
      return () => void subs.delete(s);
    },
  };
}

function GlideHighlight({ box }: { box: ReturnType<typeof glideStore> }) {
  const { at, on, snap } = useSyncExternalStore(box.subscribe, box.get, box.get);
  return <span aria-hidden data-glide className="pointer-events-none absolute rounded-[7px] bg-hover" style={glideStyle(at, on, EASE, snap)} />;
}

const NO_CONVERSATIONS: Session[] = [];

function personaChatState(c: Session) {
  const state = activityOf(c);
  if (state === "needs_you" || c.status === "needs_you") return "needs_you";
  if (state === "working" || c.status === "working" || c.starting) return "working";
  return state;
}

const SIDEBAR_PRIMARY_TAB_KEY = "persona.sidebarPrimaryTab";
type PrimaryTab = "chats" | "dispatched" | "local";
type ChatSubTab = "mine" | "continuations" | "tasks";
export function SidebarDerived({ route, onSearch, onNewAgent, onNavigate, workspaceActions, active = true, hideCollapse = false }: { route: Route; onSearch: () => void; onNewAgent: () => void; onNavigate?: () => void; workspaceActions?: WorkspaceTreeActions; active?: boolean; hideCollapse?: boolean }) {
  const bindings = useBindings();
  const searchHint = jumpHint(bindings);
  const assistant = useStore((s) => s.assistant);
  const manager = useShownManager();
  const assistantMachine = assistant?.machine_id;
  const liveChats = useStore((s) => (assistantMachine ? s.sessions[assistantMachine] ?? NO_CONVERSATIONS : NO_CONVERSATIONS));
  const allConversations = useMemo(
    () => sidebarConversations(assistant?.conversations ?? NO_CONVERSATIONS, liveChats, manager),
    [assistant?.conversations, liveChats, manager],
  );
  const unarchived = allConversations.length;
  const { phase, online, total, main: mainConversation, sections, more, order } = useNavPages();
  // every page is in the list again, the ones used now and then (Scheduled tasks, Knowledge, Machines, Settings) under
  // More with the others (the owner, 2026-12-01: as before, folded away)
  const gridPages = useMemo(() => sections.find((g) => !g.id)?.pages ?? [], [sections]);
  const gridMore = more;
  const builtInPages = useMemo(() => gridPages.filter((p) => !p.k.startsWith("p:")), [gridPages]);
  const extensionPages = useMemo(() => gridPages.filter((p) => p.k.startsWith("p:")), [gridPages]);
  // a wide screen lists the pages in groups, as Lark does (SidebarPageList); a phone's drawer keeps the icons
  const pageList = useMemo(() => arrangePageList(sections, gridMore, order), [sections, gridMore, order]);
  const pageNotice = useMemo(() => (active ? <HubNoticeLine /> : null), [active]);
  const mainWaiting = useMainWaiting(active ? mainConversation : undefined);
  const narrow = useMedia(NARROW);
  const routeKey = useActiveKey(route);
  const activeKey = route.name === "history" ? "history" : routeKey;
  const workBrowserReady = useStore((s) => s.features.includes("sessions_dimensions"));
  const shellEntry = useShellEntry();
  const background = assistant?.background_supervisor;
  const mainline = useMemo(() => allConversations.filter((c) => !autoOrigin(c, background) && !isContinuation(c)), [allConversations, background]);
  const { continuations, tasks } = useMemo(() => {
    const live = new Map(liveChats.filter((c) => c.assistant && sameManager(c.manager, manager)).map((c) => [c.session_id, c]));
    const current = (c: Session) => ({ ...c, ...live.get(c.session_id) });
    const others = allConversations.filter((c) => c.session_id !== assistant?.main);
    return {
      continuations: newestFirst(others.filter((c) => isContinuation(c) && autoOrigin(c, background) !== "task").map(current)),
      tasks: newestFirst(others.filter((c) => autoOrigin(c, background) === "task").map(current)),
    };
  }, [allConversations, liveChats, manager, assistant?.main, background]);
  const leaders = useMemo(
    () => (assistant?.leaders ?? []).filter((id) => id !== assistant?.main && !isBackgroundSupervisor(assistant, id)),
    [assistant],
  );
  const isLeader = (id: string) => leaders.includes(id);
  const conversationById = useMemo(
    () => new Map(allConversations.map((c) => [c.session_id, c])),
    [allConversations],
  );
  const conversationOf = (id: string) => conversationById.get(id);
  const directionNames = useDirectionNames(leaders.map((id) => `${id}\u0000${conversationOf(id)?.title ?? ""}`).join("\u0001"));
  const baseCounts = useLeaderCounts();
  const pinnedChats = leaders.flatMap((id) => {
    const chat = conversationOf(id);
    return chat && mainline.includes(chat) ? [chat] : [];
  });
  const [allChats, setAllChats] = useState<HTMLElement | null>(null);
  const [derivedPopover, setDerivedPopover] = useState<{ target: DerivedPopoverTarget; anchor: HTMLElement } | null>(null);
  const closeAllChats = useCallback(() => setAllChats(null), []);
  const closeDerivedPopover = useCallback(() => setDerivedPopover(null), []);
  const toggleAllChats = useCallback((el: HTMLElement) => {
    setDerivedPopover(null);
    setAllChats((cur) => (cur ? null : el));
  }, []);
  const onChatRowClick = useCallback((s: Session, anchor: HTMLElement) => {
    setAllChats(null);
    setDerivedPopover((cur) => (cur?.target.kind === "conversation" && cur.target.conversation.session_id === s.session_id
      ? null
      : { target: { kind: "conversation", conversation: s }, anchor }));
  }, []);
  const onOpenTaskPopover = useCallback((item: DispatchedTaskItem, anchor: HTMLElement) => {
    setAllChats(null);
    const title = item.isFallback ? t("sidebar.other_dispatched") : item.title;
    setDerivedPopover((cur) => (cur?.target.kind === "task" && cur.target.key === item.key
      ? null
      : { target: { kind: "task", key: item.key, title, todo: item.todo, sessions: item.sessions }, anchor }));
  }, []);
  const listedChats = useMemo(() => allConversations.filter((c) => c.session_id !== assistant?.main), [allConversations, assistant?.main]);
  const chatRoute = useCallback((c: Session) => conversationPage(c.session_id, c.machine_id, c.manager), []);
  const recentCount = useRecentCount();
  const ownChats = recentConversations(mainline, assistant?.main, leaders, background, false, assistant?.conversation_order);
  // the conversation groups (#25940), as in Sidebar.tsx
  const canGroup = groupsSupported(assistant);
  const groupList = useMemo(() => conversationGroups(assistant), [assistant]);
  const pendingTags = usePendingTags();
  const shownChats = withPendingTags(ownChats, pendingTags);
  const [groupEditor, setGroupEditor] = useState<{ anchor: HTMLElement; chat?: Session; tag?: string } | null>(null);
  const moveToGroup = (id: string, group: string) => {
    const chat = shownChats.find((c) => c.session_id === id);
    if (chat) void groupWrites().then((m) => m.moveToGroup(chat, group));
  };
  const arrangeDown = (e: React.PointerEvent<HTMLElement>) => holdArrangeDown(e, () => ownChats, canGroup ? moveToGroup : undefined);
  const { groups: pinnedTagGroups, ungrouped: ungroupedChats } = useMemo(
    () => groupConversations(shownChats, groupList),
    [shownChats, groupList],
  );
  const hasPinnedTags = pinnedTagGroups.length > 0;
  const recent = firstAndCurrent(ungroupedChats, recentCount, (c) => activeKey === `j:${c.session_id}`);
  const { isFolded: isTagGroupFolded, toggle: toggleTagGroup } = useTagGroupFolds(pinnedTagGroups, activeKey);
  const plans = useFeed((s) => s.plans);
  const scopedTodos = useScopedTodos();
  const agentSessions = useAgentSessions();
  useEffect(() => { if (active && assistant?.main) void loadFeed(assistant.main); }, [active, assistant?.main, manager]);
  const counts = useMemo(() => {
    const owned = new Set(allConversations.map((c) => c.session_id));
    if (assistant?.main) owned.add(assistant.main);
    return pendingPlanCounts(baseCounts, plans, manager, owned);
  }, [baseCounts, plans, allConversations, assistant?.main, manager]);
  const derivedByConv = useMemo(
    () => indexDerivedByConversation(allConversations, agentSessions, scopedTodos),
    [allConversations, agentSessions, scopedTodos],
  );
  const resolvedDerivedTarget = useMemo<DerivedPopoverTarget | null>(() => {
    if (!derivedPopover) return null;
    const tgt = derivedPopover.target;
    if (tgt.kind === "conversation") {
      return { kind: "conversation", conversation: conversationOf(tgt.conversation.session_id) ?? tgt.conversation };
    }
    const freshTodo = tgt.todo ? scopedTodos.find((td) => td.id === tgt.todo!.id) ?? tgt.todo : undefined;
    return { ...tgt, todo: freshTodo, title: freshTodo?.title || tgt.title };
  }, [derivedPopover, conversationOf, scopedTodos]);
  const chats = !!assistant;
  const todosSupported = useStore((s) => s.todosSupported);
  const hubUnreachable = useHubUnreachable();
  const dimFilters = useAgentListFilters();
  const hasDimFilter = hasActiveDimensionFilters(dimFilters);
  const [includeDispatched, setIncludeDispatched] = useState(false);
  const toggleIncludeDispatched = useCallback(() => setIncludeDispatched((v) => !v), []);
  const fullWorkTab = useFullAgentSessions(true, !hasDimFilter);
  const rawWorkSessions = fullWorkTab.loaded || fullWorkTab.sessions.length > 0 ? fullWorkTab.sessions : agentSessions;
  const scopedWorkSessions = useScoped(rawWorkSessions);
  const dispatchedModel = useMemo(
    () => buildDispatchedTasksModel({ sessions: scopedWorkSessions, todos: scopedTodos }),
    [scopedWorkSessions, scopedTodos],
  );
  const localOnly = useMemo(
    () => ({ includeDispatched, onToggleIncludeDispatched: toggleIncludeDispatched, dispatchedKeys: dispatchedModel.dispatchedKeys }),
    [includeDispatched, toggleIncludeDispatched, dispatchedModel.dispatchedKeys],
  );
  const [convMenu, setConvMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt; main?: boolean } | null>(null);
  const onConvMenu = useCallback<RowMenuFn>((s, anchor, at) => setConvMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at })), []);
  const onMainMenu = useCallback<RowMenuFn>((s, anchor, at) => setConvMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at, main: true })), []);
  if (convMenu?.main && convMenu.s.session_id !== assistant?.main) setConvMenu(null);
  const mainlineShown = [...pinnedChats, ...pinnedTagGroups.flatMap((g) => g.items), ...recent];
  const [recentFolded, toggleRecent] = useFolded("recent-chats", false, { holds: recent.some((c) => activeKey === `j:${c.session_id}`) });
  const unreadRecent = recent.filter(unreadShown).length;
  const [chatSubTab, setChatSubTab] = useState<ChatSubTab>("mine");
  const effectiveChatSubTab: ChatSubTab = chatSubTab === "continuations" && continuations.length === 0
    ? "mine"
    : chatSubTab === "tasks" && tasks.length === 0
      ? "mine"
      : chatSubTab;
  const { chatsActiveCount, chatsBadgeCount } = useMemo(() => {
    const activeCount = listedChats.filter((c) => {
      const st = personaChatState(c);
      return st === "working" || st === "needs_you";
    }).length;
    const unreadCount = listedChats.filter(unreadShown).length;
    return { chatsActiveCount: activeCount, chatsBadgeCount: activeCount > 0 ? activeCount : unreadCount };
  }, [listedChats]);
  const { nav, track, reg, hover, hoverOver, highlight } = useGlide(activeKey);
  const go = useGo(onNavigate);
  const goShell = useGoShell(go, route);
  const [savedPrimaryTab, setSavedPrimaryTab] = useState<PrimaryTab>(() => {
    if (hasDimFilter) return "local";
    const raw = storedValue(SIDEBAR_PRIMARY_TAB_KEY);
    if (raw === "chats" || raw === "dispatched" || raw === "local") return raw;
    return chats ? "chats" : "dispatched";
  });
  const prevDimFilter = useRef(hasDimFilter);
  useEffect(() => {
    const was = prevDimFilter.current;
    prevDimFilter.current = hasDimFilter;
    if (!was && hasDimFilter) {
      storeValue(SIDEBAR_PRIMARY_TAB_KEY, "local");
      setSavedPrimaryTab("local");
    }
  }, [hasDimFilter]);
  const showWorkTabs = active && !(narrow && route.name === "agent-list");
  const primaryTab: PrimaryTab = !chats && savedPrimaryTab === "chats"
    ? (todosSupported === false ? "local" : "dispatched")
    : !showWorkTabs && chats
      ? "chats"
      : todosSupported === false && savedPrimaryTab === "dispatched"
        ? "local"
        : savedPrimaryTab;
  const choosePrimaryTab = useCallback((tab: PrimaryTab) => {
    storeValue(SIDEBAR_PRIMARY_TAB_KEY, tab);
    setSavedPrimaryTab(tab);
    hover(null);
  }, [hover]);

  const chatRow = (c: Session, showState = false) => {
    const count = counts.get(c.session_id);
    const derived = derivedByConv.get(c.session_id);
    const hint = directionHint(count, t)
      || (derived?.needs ? t("sidebar.derived_needs", { count: derived.needs })
        : derived?.working ? t("sidebar.derived_running", { count: derived.working })
        : undefined);
    const pinned = isLeader(c.session_id);
    const title = conversationTitle(c);
    const hasDerivedPopover = !narrow;
    return <SessionRow key={c.session_id} s={c} k={`j:${c.session_id}`} reg={reg} hover={hover} active={activeKey === `j:${c.session_id}`} to={chatRoute(c)} go={go}
      label={pinned ? directionLabel(directionNames, c.session_id, title) : title} arrangeId={c.session_id} hint={hint} hintFull keepTrailing={pinned || Boolean(hint)}
      showState={showState} workingMark={Boolean((pinned && count?.running) || (derived && derived.working > 0))} onMenu={onConvMenu} menuLabel={t("conversation-menu.actions")}
      onRowClick={hasDerivedPopover ? onChatRowClick : undefined} hasPopover={hasDerivedPopover} popoverOpen={derivedPopover?.target.kind === "conversation" && derivedPopover.target.conversation.session_id === c.session_id} />;
  };

  const mainChat = {
    active: activeKey === "persona",
    go,
    main: assistant?.main ? (conversationOf(assistant.main) ?? mainConversation) : mainConversation,
    chord: bindings.persona,
    waiting: mainWaiting.count,
    onMenu: onMainMenu,
    unarchivedCount: chats ? unarchived : undefined,
    allChatsOpen: allChats !== null,
    onToggleAllChats: narrow ? undefined : toggleAllChats,
  };
  const showPrimaryTabBar = (chats ? 1 : 0) + (showWorkTabs ? (todosSupported !== false ? 2 : 1) : 0) > 1;
  return (
    <InSidebarRoot.Provider value>
    <aside data-sidebar-root className="flex h-full w-full flex-col bg-canvas">
      <div className="px-2.5 pt-2.5">
        <div className={cx("flex items-center gap-0.5", hideCollapse ? "mb-1" : "mb-2")}>
          <div className="min-w-0 flex-1"><AssistantSwitcher phase={phase} online={online} total={total} route={route} /></div>
          {!hideCollapse && (
            <button type="button" onClick={onSearch} aria-label={t("sidebar.search_sessions")} title={`${t("sidebar.search_sessions")} ${searchHint}`} className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-2 transition-[background-color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.96]">
              <Icon name="search" size={16} stroke={1.8} />
            </button>
          )}
          {!hideCollapse && (
            <button
              type="button"
              data-sidebar-split-btn
              aria-label={t("sidebar.open_split")}
              aria-current={route.name === "split" ? "page" : undefined}
              title={t("sidebar.open_split")}
              onClick={() => {
                navigate({ name: "split" });
                onNavigate?.();
              }}
              className={cx(
                "touch-hit flex size-7 shrink-0 items-center justify-center rounded-control transition-[background-color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.96]",
                route.name === "split" ? "bg-hover text-ink" : "text-ink-2",
              )}
            >
              <Icon name="grid" size={15} stroke={1.8} />
            </button>
          )}
          {!chats && <PersonaRow {...mainChat} />}
          {!narrow && !hideCollapse && <CollapseButton collapsed={false} chord={bindings["left-sidebar"]} />}
        </div>
      </div>

      <div className="relative flex min-h-0 flex-1 flex-col">
      <div ref={nav} data-sidebar-rows onMouseOver={hoverOver} onMouseLeave={() => hover(null)} onPointerEnter={preloadRowMenu} onFocus={preloadRowMenu} className="relative isolate flex min-h-0 flex-1 flex-col scroll-pt-16 px-2.5">
        <div ref={track} data-row-scroller data-sidebar-scroller className="relative min-h-0 flex-1 -mx-2.5 overflow-y-auto overscroll-contain px-2.5 pb-3">
        {highlight}
        {narrow ? (
          <>
            <NavGrid showHubNotice={active} pages={builtInPages} more={gridMore} activeKey={activeKey} go={go} onNavigate={onNavigate} />
            {extensionPages.length > 0 && (
              <div className="mb-1 flex flex-col gap-px">
                {extensionPages.map((p) => <NavRow key={p.k} {...p} reg={reg} hover={hover} active={activeKey === p.k} go={go} />)}
              </div>
            )}
          </>
        ) : (
          <SidebarPageList list={pageList} reg={reg} hover={hover} activeKey={activeKey} go={go} notice={pageNotice} />
        )}
        <Suspense fallback={null}><SidebarSpacesLazy route={route} reg={reg} hover={hover} activeKey={activeKey} go={go} /></Suspense>
        {narrow && sections
          .filter((g) => g.id && g.pages.length > 0)
          .map((g) => <PageGroup showHubNotice={active} key={g.id} group={g} reg={reg} hover={hover} activeKey={activeKey} go={go} />)}

        {(chats || showWorkTabs) && (
          <div data-sidebar-workspace className="mt-2 border-t border-line pt-2">
            {chats && (
              <div className="mb-1.5 flex items-start gap-0.5">
                <div className="min-w-0 flex-1">
                  {narrow ? (
                    <PersonaRow {...mainChat} row />
                  ) : (
                    <SidebarMainChatTasks id={assistant?.main} row={(leading) => <PersonaRow {...mainChat} row leading={leading} />} reg={reg} hover={hover} go={go} onNavigate={onNavigate} />
                  )}
                </div>
                <SectionAdd icon="compose" label={t("sidebar.new_chat")} to={{ name: "persona-new" }} go={go} active={activeKey === "j:new"} />
              </div>
            )}

            {showPrimaryTabBar && (
              <div role="tablist" data-primary-tabs className="mb-1.5 flex min-w-0 items-center gap-0.5 rounded-[8px] bg-hover p-0.5">
                {chats && (
                  <button
                    type="button"
                    role="tab"
                    aria-selected={primaryTab === "chats"}
                    data-primary-tab="chats"
                    onClick={() => choosePrimaryTab("chats")}
                    className={cx(
                      "flex h-7 min-w-0 flex-[0.82] items-center justify-center gap-1 rounded-[6px] px-1.5 text-[12px] transition-colors",
                      primaryTab === "chats" ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-2 hover:text-ink",
                    )}
                  >
                    <span className="truncate">{t("sidebar.camp_chats")}</span>
                    {chatsBadgeCount > 0 && (
                      <span className={cx("shrink-0 rounded-full bg-field px-1.5 text-[10.5px] font-medium tabular-nums", chatsActiveCount > 0 ? "text-orange" : "text-ink-2")}>
                        {chatsBadgeCount}
                      </span>
                    )}
                  </button>
                )}
                {showWorkTabs && todosSupported !== false && (
                  <button
                    type="button"
                    role="tab"
                    aria-selected={primaryTab === "dispatched"}
                    data-primary-tab="dispatched"
                    data-work-tab="dispatched"
                    onClick={() => choosePrimaryTab("dispatched")}
                    className={cx(
                      "flex h-7 min-w-0 flex-[1.09] items-center justify-center gap-1 rounded-[6px] px-1.5 text-[12px] transition-colors",
                      primaryTab === "dispatched" ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-2 hover:text-ink",
                    )}
                  >
                    <span className="truncate">{t("sidebar.camp_dispatched")}</span>
                    {dispatchedModel.activeBadgeCount > 0 && (
                      <span className="shrink-0 rounded-full bg-field px-1.5 text-[10.5px] font-medium text-ink-2 tabular-nums">
                        {dispatchedModel.activeBadgeCount}
                      </span>
                    )}
                  </button>
                )}
                {showWorkTabs && (
                  <button
                    type="button"
                    role="tab"
                    aria-selected={primaryTab === "local"}
                    data-primary-tab="local"
                    data-work-tab="local"
                    onClick={() => choosePrimaryTab("local")}
                    className={cx(
                      "flex h-7 min-w-0 flex-[1.09] items-center justify-center gap-1 rounded-[6px] px-1.5 text-[12px] transition-colors",
                      primaryTab === "local" ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-2 hover:text-ink",
                    )}
                  >
                    <span className="truncate">{t("sidebar.camp_local")}</span>
                    {dispatchedModel.localActiveCount > 0 && (
                      <span className="shrink-0 rounded-full bg-field px-1.5 text-[10.5px] font-medium text-ink-2 tabular-nums">
                        {dispatchedModel.localActiveCount}
                      </span>
                    )}
                  </button>
                )}
              </div>
            )}

            {chats && primaryTab === "chats" && (
              <div data-sidebar-chats-panel className="flex flex-col gap-1.5">
                <div className="flex items-center gap-1 border-b border-line/70 px-1">
                  <div role="tablist" data-chat-sub-tabs className="flex min-w-0 flex-1 items-center gap-3">
                    <button
                      type="button"
                      role="tab"
                      aria-selected={effectiveChatSubTab === "mine"}
                      data-chat-sub-tab="mine"
                      onClick={() => setChatSubTab("mine")}
                      className={cx(
                        "relative -mb-px flex h-7 shrink-0 items-center gap-1 border-b-2 px-0.5 text-[12px] transition-colors",
                        effectiveChatSubTab === "mine" ? "border-ink font-medium text-ink" : "border-transparent text-ink-3 hover:text-ink-2",
                      )}
                    >
                      <span>{t("sidebar.chat_tab_mine")}</span>
                    </button>
                    {continuations.length > 0 && (
                      <button
                        type="button"
                        role="tab"
                        aria-selected={effectiveChatSubTab === "continuations"}
                        data-chat-sub-tab="continuations"
                        onClick={() => setChatSubTab("continuations")}
                        className={cx(
                          "relative -mb-px flex h-7 shrink-0 items-center gap-1 border-b-2 px-0.5 text-[12px] transition-colors",
                          effectiveChatSubTab === "continuations" ? "border-ink font-medium text-ink" : "border-transparent text-ink-3 hover:text-ink-2",
                        )}
                      >
                        <span>{t("sidebar.chat_tab_continuations")}</span>
                        <span className={cx("text-[11px] tabular-nums", effectiveChatSubTab === "continuations" ? "text-ink-2" : "text-ink-3/80")}>{continuations.length}</span>
                      </button>
                    )}
                    {tasks.length > 0 && (
                      <button
                        type="button"
                        role="tab"
                        aria-selected={effectiveChatSubTab === "tasks"}
                        data-chat-sub-tab="tasks"
                        onClick={() => setChatSubTab("tasks")}
                        className={cx(
                          "relative -mb-px flex h-7 shrink-0 items-center gap-1 border-b-2 px-0.5 text-[12px] transition-colors",
                          effectiveChatSubTab === "tasks" ? "border-ink font-medium text-ink" : "border-transparent text-ink-3 hover:text-ink-2",
                        )}
                      >
                        <span>{t("sidebar.chat_tab_tasks")}</span>
                        <span className={cx("text-[11px] tabular-nums", effectiveChatSubTab === "tasks" ? "text-ink-2" : "text-ink-3/80")}>{tasks.length}</span>
                      </button>
                    )}
                  </div>
                </div>

                {effectiveChatSubTab === "mine" && (
                  <>
                    {mainlineShown.length > 0 ? (
                      <InGroupFill.Provider value>
                        <div className={GROUP_FILL} onPointerDown={arrangeDown} onPointerEnter={preloadHoldArrange}>
                          {pinnedChats.map((c) => chatRow(c))}
                          {hasPinnedTags ? (
                            <>
                              <Suspense fallback={null}>
                                <SidebarTagGroups
                                  groups={pinnedTagGroups}
                                  isGroupFolded={isTagGroupFolded}
                                  onToggleGroup={toggleTagGroup}
                                  counts={counts}
                                  renderRow={(c) => chatRow(c)}
                                  editable={canGroup}
                                  onEdit={(tag, anchor) => setGroupEditor({ tag, anchor })}
                                  onReorder={(next) => void groupWrites().then((m) => m.saveGroups(next))}
                                  onUngroup={(tag) => void groupWrites().then((m) => m.ungroup(tag))}
                                />
                              </Suspense>
                              {recent.length > 0 && (
                                <>
                                  <div data-arrange-group-head={canGroup ? "" : undefined} className="rounded-control">
                                    <SubHeading
                                      label={t("sidebar.recent_chats")}
                                      folded={recentFolded}
                                      onToggle={toggleRecent}
                                      help={t("sidebar.recent_chats_help")}
                                      tally={recentFolded && unreadRecent > 0 ? <StateTally chats counts={{ needs_you: 0, working: 0, bg_waiting: 0, unread: unreadRecent }} /> : undefined}
                                    />
                                  </div>
                                  <Collapse open={!recentFolded} sidebarFold>
                                    <div className="sidebar-indent" inert={recentFolded || undefined} data-arrange-group="">
                                      {recent.map((c) => chatRow(c))}
                                    </div>
                                  </Collapse>
                                </>
                              )}
                            </>
                          ) : recent.map((c) => chatRow(c))}
                        </div>
                      </InGroupFill.Provider>
                    ) : (
                      <p className="px-2 py-3 text-center text-[12px] text-ink-3">{t("sidebar.no_match")}</p>
                    )}
                  </>
                )}

                {effectiveChatSubTab === "continuations" && (
                  <InGroupFill.Provider value>
                    <div className={GROUP_FILL}>
                      {continuations.map((c) => chatRow(c, true))}
                    </div>
                  </InGroupFill.Provider>
                )}

                {effectiveChatSubTab === "tasks" && (
                  <InGroupFill.Provider value>
                    <div className={GROUP_FILL}>
                      {tasks.map((c) => chatRow(c, true))}
                    </div>
                  </InGroupFill.Provider>
                )}
              </div>
            )}

            {showWorkTabs && primaryTab === "dispatched" && (
              <div data-sidebar-agents>
                <DispatchedTasksPanel
                  model={dispatchedModel}
                  activeKey={activeKey}
                  activePopoverKey={derivedPopover?.target.kind === "task" ? derivedPopover.target.key : undefined}
                  onOpenTask={narrow ? undefined : onOpenTaskPopover}
                  onNavigate={onNavigate}
                  trailing={!workBrowserReady ? <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} /> : undefined}
                />
              </div>
            )}

            {showWorkTabs && primaryTab === "local" && (
              <div data-sidebar-agents>
                <Suspense fallback={<ListLoading />}>
                  <LocalAgentsTab
                    workspaceActions={workspaceActions}
                    reg={reg}
                    hover={hover}
                    activeKey={activeKey}
                    go={go}
                    onNewAgent={onNewAgent}
                    onNavigate={onNavigate}
                    add={!workBrowserReady}
                    foldable
                    localOnly={localOnly}
                    hubUnreachable={hubUnreachable}
                  />
                </Suspense>
              </div>
            )}
          </div>
        )}

        {/* kept mounted once opened (lazyDialog), so closing plays its way out instead of vanishing */}
        <AllChatsPopover open={allChats !== null} onClose={closeAllChats} anchor={allChats} chats={listedChats} background={background} activeKey={activeKey} routeOf={chatRoute} originFilters />
        {derivedPopover && resolvedDerivedTarget && <DerivedChatsPopover open onClose={closeDerivedPopover} anchor={derivedPopover.anchor} target={resolvedDerivedTarget} conversations={allConversations} activeKey={activeKey} />}

        <PersonalAgents reg={reg} hover={hover} activeKey={activeKey} go={go} />

        {active && workBrowserReady && <PendingAgents route={route} reg={reg} hover={hover} go={go} onNewAgent={onNewAgent} onNavigate={onNavigate} />}
        {!workBrowserReady && <NavRow k="terminal" reg={reg} hover={hover} active={activeKey === "terminal"} to={{ name: "terminal" }} go={go} label={t("work-entry.title")} icon={HISTORY_ICON} />}
        {/* Terminal (/shell) beside History: in the Pending section when that is drawn, else here (lib/shell-entry.ts) */}
        {shellEntry && !(active && workBrowserReady) && <NavRow k="shell" reg={reg} hover={hover} active={route.name === "shell"} to={{ name: "shell" }} go={goShell} label={t("sidebar.nav_shell")} icon="terminal" />}
        </div>
      </div>
      </div>
      {convMenu && (() => {
        const activeSession = conversationOf(convMenu.s.session_id) ?? convMenu.s;
        return (
          <Suspense fallback={null}>
            <ConversationRowMenu
              s={activeSession}
              main={activeSession.session_id === assistant?.main}
              leader={isLeader(activeSession.session_id)}
              builtIn={isBackgroundSupervisor(assistant, activeSession.session_id)}
              anchor={convMenu.anchor}
              at={convMenu.at}
              onClose={() => setConvMenu(null)}
              onNavigate={onNavigate}
              order={ownChats.includes(activeSession) ? ownChats : undefined}
              {...(canGroup && ownChats.includes(activeSession) ? {
                groups: groupList,
                group: groupOf(shownChats.find((c) => c.session_id === activeSession.session_id)?.tags ?? activeSession.tags, groupList),
                onGroup: (action: { kind: "new" } | { kind: "move"; tag: string }) => {
                  setChatSubTab("mine");
                  if (action.kind === "new") setGroupEditor({ anchor: convMenu.anchor, chat: activeSession });
                  else moveToGroup(activeSession.session_id, action.tag);
                },
              } : {})}
            />
          </Suspense>
        );
      })()}
      {groupEditor && (groupEditor.chat || groupList.some((g) => g.tag === groupEditor.tag)) && (() => {
        const { chat, tag, anchor } = groupEditor;
        const index = groupList.findIndex((g) => g.tag === tag);
        return (
          <Suspense fallback={null}>
            <ConversationGroupEditor
              mode={chat ? "new" : "edit"}
              anchor={anchor}
              group={groupList[index]}
              groups={groupList}
              conversations={shownChats}
              chatId={chat?.session_id}
              onCreate={(name, color) => chat && void groupWrites().then((m) => m.moveToGroup(shownChats.find((c) => c.session_id === chat.session_id) ?? chat, name, color))}
              onRename={(to) => tag && void groupWrites().then((m) => m.renameGroup(tag, to))}
              onColor={(color) => void groupWrites().then((m) => m.saveGroups(groupList.map((g) => (g.tag === tag ? { ...g, color } : g))))}
              onMove={(by) => tag && void groupWrites().then((m) => m.saveGroups(moveGroupTo(groupList, tag, index + by)))}
              onUngroup={() => tag && void groupWrites().then((m) => m.ungroup(tag))}
              onClose={() => setGroupEditor(null)}
            />
          </Suspense>
        );
      })()}
      {/* what a module keeps live away from its page (a voice call, #20622): nothing is drawn while nothing is */}
      <ShellLive place="sidebar" />
      {/* subscription rate-limit windows (#2432): nothing is drawn without data */}
      <SidebarUsage />
    </aside>
    </InSidebarRoot.Provider>
  );
}

/** The Terminal row's way there (lib/shell-entry.ts): from the Terminal page itself it takes the place of the shell on
 *  screen, which the page then puts back, so Back does not land on the same shell again. It is lit on any of the page's
 *  addresses; a shell of the opt-in listing is lit too (lib/persona-nav.ts sidebarActiveKey). */
function useGoShell(go: GoFn, route: Route): GoFn {
  const onShell = route.name === "shell";
  return useCallback<GoFn>((to, open) => go(to, () => {
    if (open?.()) return true;
    if (!onShell) return false;
    navigate(to, true);
    return true;
  }), [go, onShell]);
}

function PendingAgents({ route, reg, hover, go, onNewAgent, onNavigate, onShowAgents, onCodeProjects }: {
  route: Route; reg: RegFn; hover: (key: string | null) => void; go: GoFn; onNewAgent: () => void; onNavigate?: () => void; onShowAgents?: () => void; onCodeProjects?: () => void;
}) {
  const scope = useScope();
  const { sessions, loaded } = usePendingWorkSessions(scope.several ? scope.id : undefined);
  const interactions = useScopedInteractions();
  const answered = useStore((s) => s.answered);
  const machines = useScopedMachines();
  const rows = useMemo(() => sidebarPending(sessions, interactions, answered), [sessions, interactions, answered]);
  const shellEntry = useShellEntry();
  const goShell = useGoShell(go, route);
  const [folded, toggle] = useFolded("work-pending", false, { all: false });
  return (
    <Section top title={t("work-entry.pending")} folded={folded} onToggle={toggle} right={<>{onCodeProjects && <SectionAdd icon="folder" label={t("lib-agent-groups.by_code_projects")} onClick={onCodeProjects} />}{onShowAgents && <SectionAdd icon="agent" label={t("work-entry.all")} onClick={onShowAgents} />}<AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} /></>}>
      {loaded && !rows.length && <p className="px-2 py-1.5 text-[12px] text-ink-3">{t("work-entry.pending_empty")}</p>}
      {rows.map((row) => {
        const card = row.cards[0];
        const label = card?.session_title || (row.session && sessionTitle(row.session)) || baseName(card?.cwd) || t("work-entry.pending_request");
        const active = row.to.name === "request" ? route.name === "request" && route.id === row.to.id
          : row.to.name === "session" && showsSession(route, row.to.mid, row.to.sid);
        return <NavRow key={row.key} k={row.key} reg={reg} hover={hover} active={active} to={row.to}
          go={(to) => (e) => { onLinkClick(e, to, card ? cardState(card.id) : null); if (e.defaultPrevented) onNavigate?.(); }}
          label={label} title={[label, machineWithHub(row.machineId, machines), row.cards.length > 1 ? t("sidebar.pending_requests_badge_title", { count: row.cards.length }) : ""].filter(Boolean).join(" · ")} icon="chat" dot="needs_you"
          badge={row.cards.length > 1 ? row.cards.length : undefined} badgeTone="attention" badgeLabel={row.cards.length > 1 ? t("sidebar.pending_requests_badge_title", { count: row.cards.length }) : undefined} />;
      })}
      <NavRow k="work:all" reg={reg} hover={hover} active={false} to={{ name: "terminal" }} go={go} label={t("work-entry.all")} icon={HISTORY_ICON} />
      {shellEntry && <NavRow k="shell" reg={reg} hover={hover} active={route.name === "shell"} to={{ name: "shell" }} go={goShell} label={t("sidebar.nav_shell")} icon="terminal" />}
    </Section>
  );
}

export function AgentsListDerived({ route, onNewAgent, workspaceActions }: { route: Route; onNewAgent: () => void; workspaceActions?: WorkspaceTreeActions }) {
  const activeKey = useActiveKey(route);
  const { nav, reg, hover, hoverOver, highlight } = useGlide(activeKey);
  const go = useGo();
  const bare = useStore((s) => s.loaded && s.machines.length === 0 && Object.keys(s.launches).length === 0);
  const none = useAgentSessions().length === 0 && bare;
  const adding = useAddComputer();
  const scroller = useRef<HTMLDivElement>(null);
  useScrollMemory(scroller, "/agents");
  return (
    <div className="relative flex h-full flex-col">
      <div ref={scroller} data-row-scroller className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div ref={nav} onMouseOver={hoverOver} onMouseLeave={() => hover(null)} className="relative mx-auto max-w-[640px] px-2.5 pb-6">
          {highlight}
          {none ? <NoComputers body={t("agentspage.no_computers_body")} onAdd={adding.open} /> : <AgentsBlock reg={reg} hover={hover} activeKey={activeKey} go={go} onNewAgent={onNewAgent} workspaceActions={workspaceActions} add={false} />}
          <NavRow k="terminal" reg={reg} hover={hover} active={activeKey === "terminal"} to={{ name: "terminal" }} go={go} label={t("work-entry.title")} icon={HISTORY_ICON} />
        </div>
        {adding.dialog}
      </div>
    </div>
  );
}

function PageGroup({ showHubNotice, group, reg, hover, activeKey, go }: { showHubNotice: boolean; group: PageSection<NavPage>; reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const [folded, toggle] = useFolded(`pages:${group.id}`, false, { all: false });
  return (
    <Section top title={group.title ?? t("sidebar.pages")} folded={folded} onToggle={toggle} right={folded ? <PagesTally pages={group.pages} /> : undefined}>
      {group.pages.map((p) => (
        <Fragment key={p.k}>
          <NavRow {...p} reg={reg} hover={hover} active={activeKey === p.k} go={go} />
          {showHubNotice && p.k === "settings" && <HubNoticeLine />}
        </Fragment>
      ))}
    </Section>
  );
}

function navGridColumns(n: number): number {
  return Math.max(1, n <= 6 ? n : Math.min(6, Math.ceil(n / 2)));
}

function NavGrid({ showHubNotice, pages, more = [], activeKey, go, onNavigate }: { showHubNotice?: boolean; pages: NavPage[]; more?: NavPage[]; activeKey: string; go: GoFn; onNavigate?: () => void }) {
  const [menuEl, setMenuEl] = useState<HTMLElement | null>(null);
  const moreActive = more.some((p) => p.k === activeKey);
  const moreBadge = more.find((p) => p.badge !== undefined);
  const columns = navGridColumns(pages.length + (more.length ? 1 : 0));
  const settingsIndex = pages.findIndex((p) => p.k === "settings");
  return (
    <nav aria-label={t("sidebar.pages")} className="mb-1 grid gap-0.5" style={{ gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))` }}>
      {pages.map((p) => {
        const active = activeKey === p.k;
        return (
          <a
            key={p.k}
            href={href(p.to)}
            onClick={go(p.to)}
            title={p.title ?? p.label}
            aria-label={pageLabel(p)}
            aria-current={active ? "page" : undefined}
            className={cx("relative z-10 flex min-h-12 min-w-0 flex-col items-center justify-center gap-1 rounded-[9px] py-1.5 transition-[background-color,transform] duration-150 active:scale-[0.96]", p.k !== "settings" && "px-0.5", active ? "bg-hover" : "hover:bg-hover")}
          >
            <span className={cx("relative", active ? "text-ink" : "text-ink-3")} style={pageIconStyle(p.color, active)}>
              <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={17} templateSize={17} stroke={1.8} />
              {p.badge !== undefined && (
                <span className={cx("absolute -top-1.5 left-2.5 flex h-4 min-w-4 items-center justify-center whitespace-nowrap rounded-full px-1 text-[10px] font-semibold tabular-nums", BADGE_CLASS[p.badgeTone ?? "accent"])}>{p.badge}</span>
              )}
            </span>
            <span className={cx("w-full truncate text-center text-[11px] leading-tight", active ? "font-medium text-ink" : "text-ink-2")}>{p.short ?? p.label}</span>
          </a>
        );
      })}
      {more.length > 0 && (
        <button
          type="button"
          onClick={(e) => setMenuEl(menuEl ? null : e.currentTarget)}
          aria-haspopup="menu"
          aria-expanded={!!menuEl}
          aria-label={morePagesLabel(more)}
          className={cx("relative z-10 flex min-h-12 min-w-0 flex-col items-center justify-center gap-1 rounded-[9px] px-0.5 py-1.5 transition-[background-color,transform] duration-150 active:scale-[0.96]", moreActive || menuEl ? "bg-hover" : "hover:bg-hover")}
        >
          <span className={cx("relative", moreActive ? "text-ink" : "text-ink-3")}>
            <Icon name="more" size={17} stroke={1.8} />
            {moreBadge && <span aria-hidden className={cx("absolute -top-0.5 -right-1 size-2 rounded-full ring-2 ring-canvas", DOT_CLASS[moreBadge.badgeTone ?? "accent"])} />}
          </span>
          <span className={cx("w-full truncate text-center text-[11px] leading-tight", moreActive ? "font-medium text-ink" : "text-ink-2")}>{t("sidebar.more_pages")}</span>
        </button>
      )}
      {showHubNotice && (
        <div className="col-span-full empty:hidden" style={settingsIndex >= 0 ? { gridRowStart: Math.floor(settingsIndex / columns) + 2 } : undefined}>
          <HubNoticeLine onNavigate={onNavigate} />
        </div>
      )}
      {menuEl && (
        <Menu anchor={menuEl} onClose={() => setMenuEl(null)} align="right" width={220} header={t("sidebar.more_pages")} items={morePagesMenu(more, activeKey, onNavigate)} />
      )}
    </nav>
  );
}

type AgentsBlockProps = {
  workspaceActions?: WorkspaceTreeActions;
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  onNewAgent: () => void;
  onNavigate?: () => void;
  add?: boolean;
  foldable?: boolean;
  onOpenTaskPopover?: (item: DispatchedTaskItem, anchor: HTMLElement) => void;
  activeTaskPopoverKey?: string;
};

const SIDEBAR_WORK_TAB_KEY = "persona.sidebarWorkTab";
type WorkTab = "dispatched" | "local";

function AgentsBlock(props: AgentsBlockProps) {
  const todosSupported = useStore((s) => s.todosSupported);
  const hubUnreachable = useHubUnreachable();
  const dimFilters = useAgentListFilters();
  const hasDimFilter = hasActiveDimensionFilters(dimFilters);
  const [savedWorkTab, setSavedWorkTab] = useState<WorkTab>(() => (hasDimFilter || storedValue(SIDEBAR_WORK_TAB_KEY) === "local" ? "local" : "dispatched"));
  const prevDimFilter = useRef(hasDimFilter);
  useEffect(() => {
    const was = prevDimFilter.current;
    prevDimFilter.current = hasDimFilter;
    if (!was && hasDimFilter) {
      storeValue(SIDEBAR_WORK_TAB_KEY, "local");
      setSavedWorkTab("local");
    }
  }, [hasDimFilter]);
  const workTab: WorkTab = todosSupported === false ? "local" : savedWorkTab;
  const chooseWorkTab = useCallback((tab: WorkTab) => {
    storeValue(SIDEBAR_WORK_TAB_KEY, tab);
    setSavedWorkTab(tab);
    props.hover(null);
  }, [props.hover]);
  const [includeDispatched, setIncludeDispatched] = useState(false);
  const toggleIncludeDispatched = useCallback(() => setIncludeDispatched((v) => !v), []);

  const fullTab = useFullAgentSessions(true, !hasDimFilter);
  const summaryTab = useAgentSessions();
  const rawTabSessions = fullTab.loaded || fullTab.sessions.length > 0 ? fullTab.sessions : summaryTab;
  const scopedTabSessions = useScoped(rawTabSessions);
  const tabTodos = useScopedTodos();
  const dispatchedModel = useMemo(
    () => buildDispatchedTasksModel({ sessions: scopedTabSessions, todos: tabTodos }),
    [scopedTabSessions, tabTodos],
  );

  const localOnly = useMemo(
    () => ({ includeDispatched, onToggleIncludeDispatched: toggleIncludeDispatched, dispatchedKeys: dispatchedModel.dispatchedKeys }),
    [includeDispatched, toggleIncludeDispatched, dispatchedModel.dispatchedKeys],
  );

  const tabSwitcher = todosSupported !== false && (
    <div className="flex items-center gap-1 px-1">
      <div role="tablist" data-work-tabs className="grid min-w-0 flex-1 grid-cols-2 gap-1 rounded-[8px] bg-hover p-0.5">
        <button
          type="button"
          role="tab"
          aria-selected={workTab === "dispatched"}
          data-work-tab="dispatched"
          onClick={() => chooseWorkTab("dispatched")}
          className={cx(
            "flex h-7 min-w-0 items-center justify-center gap-1.5 rounded-[6px] px-2 text-[12px] transition-colors",
            workTab === "dispatched" ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-2 hover:text-ink",
          )}
        >
          <span className="truncate">{t("sidebar.camp_dispatched")}</span>
          {dispatchedModel.activeBadgeCount > 0 && (
            <span className="shrink-0 rounded-full bg-field px-1.5 text-[10.5px] font-medium text-ink-2 tabular-nums">
              {dispatchedModel.activeBadgeCount}
            </span>
          )}
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={workTab === "local"}
          data-work-tab="local"
          onClick={() => chooseWorkTab("local")}
          className={cx(
            "flex h-7 min-w-0 items-center justify-center gap-1.5 rounded-[6px] px-2 text-[12px] transition-colors",
            workTab === "local" ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-2 hover:text-ink",
          )}
        >
          <span className="truncate">{t("sidebar.camp_local")}</span>
          {dispatchedModel.localActiveCount > 0 && (
            <span className="shrink-0 rounded-full bg-field px-1.5 text-[10.5px] font-medium text-ink-2 tabular-nums">
              {dispatchedModel.localActiveCount}
            </span>
          )}
        </button>
      </div>
      {workTab === "dispatched" && props.add && (
        <AgentsAdd onNewAgent={props.onNewAgent} onNavigate={props.onNavigate} className={TITLE_ICON_TOUCH} />
      )}
    </div>
  );

  if (workTab === "dispatched") {
    return (
      <div data-sidebar-agents>
        {tabSwitcher}
        <DispatchedTasksPanel
          model={dispatchedModel}
          activeKey={props.activeKey}
          activePopoverKey={props.activeTaskPopoverKey}
          onOpenTask={props.onOpenTaskPopover}
          onNavigate={props.onNavigate}
          trailing={props.add ? <AgentsAdd onNewAgent={props.onNewAgent} onNavigate={props.onNavigate} className={TITLE_ICON_TOUCH} /> : undefined}
        />
      </div>
    );
  }

  return (
    <div data-sidebar-agents>
      {tabSwitcher}
      <Suspense fallback={<ListLoading />}>
        <LocalAgentsTab
          workspaceActions={props.workspaceActions}
          reg={props.reg}
          hover={props.hover}
          activeKey={props.activeKey}
          go={props.go}
          onNewAgent={props.onNewAgent}
          onNavigate={props.onNavigate}
          add={props.add}
          foldable={props.foldable}
          localOnly={localOnly}
          hubUnreachable={hubUnreachable}
        />
      </Suspense>
    </div>
  );
}
