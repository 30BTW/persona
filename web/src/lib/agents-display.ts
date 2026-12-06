// One acknowledged display choice for the paired hub's default manager. Inventory
// and to-do attribution stay unchanged. The old local key is migration input only.
import { useSyncExternalStore } from "react";
import { api, credentialOwner, onCredentialChange } from "./api";
import { BOTMUX_MODE_KEY, LEGACY_BOTMUX_HIDDEN_KEY } from "./botmux-mode";
import { setKeepSeenAcrossNavigation } from "./seen-rows";

const PATH = "/agents/display-settings";
/** `sort_by_activity` is the effective value (saved choice, else the hub's initial default, else off).
 * `show_filter` remains readable for older hubs but no longer locks the always-available Filter. */
/** `botmux_owner_union_id` is the BotMux Owner Union ID ("" for none), absent from a hub without it. */
/** `grouping` and `sort` are the Agents list's, one choice every client follows (#18750): "" while nobody chose one,
 *  absent from an older hub, where this browser keeps its own. */
export interface AgentsDisplay { show_botmux: boolean; configured: boolean; use_herdr_tab_name?: boolean; sort_by_activity?: boolean; show_filter?: boolean; keep_seen_unread?: boolean; botmux_owner_union_id?: string; grouping?: string; sort?: string; row_style?: string; hide_agent_introduced_unread?: boolean }
export type DisplayChange = { show_botmux: boolean } | { use_herdr_tab_name: boolean } | { sort_by_activity: boolean } | { keep_seen_unread: boolean } | { botmux_owner_union_id: string } | { grouping: string } | { sort: AgentSort } | { row_style: AgentRowStyle } | { hide_agent_introduced_unread: boolean };
interface State { value: AgentsDisplay | null; saving: boolean; error?: unknown; change?: DisplayChange }
let state: State = { value: null, saving: false };
let revision = 0;
let reading: Promise<void> | undefined;
const ACTIVITY_REFRESH_INTERVAL = 60_000;
let lastReadAt = -Infinity;
const listeners = new Set<() => void>();
const snapshot = () => state;
const subscribe = (f: () => void) => { listeners.add(f); return () => { listeners.delete(f); }; };
const set = (next: State) => { state = next; setKeepSeenAcrossNavigation(next.value?.keep_seen_unread === true); listeners.forEach((f) => f()); };
function checked(value: AgentsDisplay): AgentsDisplay {
  if (typeof value.show_botmux !== "boolean" || typeof value.configured !== "boolean" ||
    (value.use_herdr_tab_name !== undefined && typeof value.use_herdr_tab_name !== "boolean") ||
    (value.sort_by_activity !== undefined && typeof value.sort_by_activity !== "boolean") ||
    (value.show_filter !== undefined && typeof value.show_filter !== "boolean") ||
    (value.keep_seen_unread !== undefined && typeof value.keep_seen_unread !== "boolean") ||
    (value.botmux_owner_union_id !== undefined && typeof value.botmux_owner_union_id !== "string") ||
    (value.grouping !== undefined && typeof value.grouping !== "string") ||
    (value.sort !== undefined && typeof value.sort !== "string") ||
    (value.row_style !== undefined && typeof value.row_style !== "string") ||
    (value.hide_agent_introduced_unread !== undefined && typeof value.hide_agent_introduced_unread !== "boolean")) throw new Error("Invalid Agents display settings");
  return value;
}
function legacyHidden() {
  try {
    return localStorage.getItem(LEGACY_BOTMUX_HIDDEN_KEY) === "1" || localStorage.getItem(BOTMUX_MODE_KEY) === "hide";
  } catch {
    return false;
  }
}
function forgetLegacy() {
  try {
    localStorage.removeItem(LEGACY_BOTMUX_HIDDEN_KEY);
    if (localStorage.getItem(BOTMUX_MODE_KEY) === "hide") localStorage.removeItem(BOTMUX_MODE_KEY);
  } catch { /* a later read may retry */ }
}

/** Explicit calls read immediately; automatic session activity shares one read per minute. Stale reads cannot undo a save or a new credential. */
export function refreshAgentsDisplay(fromActivity = false): Promise<void> {
  credentialOwner();
  if (fromActivity && Date.now() - lastReadAt < ACTIVITY_REFRESH_INTERVAL) return Promise.resolve();
  if (state.saving) return Promise.resolve();
  if (reading) return reading;
  lastReadAt = Date.now();
  const mine = revision;
  const work = (async () => {
    try {
      let value = checked(await api<AgentsDisplay>(PATH));
      if (mine !== revision) return;
      if (!value.configured && legacyHidden()) {
        value = checked(await api<AgentsDisplay>(PATH, { method: "PUT", json: { show_botmux: false, only_if_unset: true } }));
      }
      if (mine !== revision) return;
      if (value.configured) forgetLegacy();
      set(state.change === undefined ? { value, saving: false } : { ...state, value });
    } catch (error) {
      if (mine === revision && state.change === undefined) set({ ...state, error });
    }
  })();
  reading = work;
  void work.finally(() => { if (reading === work) reading = undefined; });
  return work;
}

export async function saveAgentsDisplay(input: boolean | DisplayChange): Promise<void> {
  credentialOwner();
  if (state.saving) return;
  const mine = ++revision;
  const change = typeof input === "boolean" ? { show_botmux: input } : input;
  set({ value: state.value, saving: true, change });
  try {
    const value = checked(await api<AgentsDisplay>(PATH, { method: "PUT", json: change }));
    if (mine !== revision) return;
    if (value.configured) forgetLegacy();
    set({ value, saving: false });
  } catch (error) {
    if (mine === revision) set({ ...state, saving: false, error });
  }
}

export function resetAgentsDisplay() {
  revision++;
  localSort = undefined;
  localRowStyle = undefined;
  reading = undefined;
  lastReadAt = -Infinity;
  set({ value: null, saving: false });
}
onCredentialChange(resetAgentsDisplay);
export function useAgentsDisplay() {
  return useSyncExternalStore(subscribe, snapshot, snapshot);
}

export function retryAgentsDisplay(): Promise<void> {
  return state.change === undefined ? refreshAgentsDisplay() : saveAgentsDisplay(state.change);
}

// A session-list refresh also refreshes display settings. Rows subscribe to
// the choice they use so a fresh answer or error with the same choice does not
// redraw them.
const botmuxHidden = () => state.value?.show_botmux !== true;
const herdrTabName = () => state.value?.use_herdr_tab_name === true;
const displayEditable = () => state.value !== null && !state.saving;

export function useBotmuxHidden(): boolean {
  // An unavailable preference might hide these sessions. Keep the last acknowledged choice.
  return useSyncExternalStore(subscribe, botmuxHidden, botmuxHidden);
}

/** Whether the display choice is loaded and not being saved. */
export function useAgentsDisplayEditable(): boolean {
  return useSyncExternalStore(subscribe, displayEditable, displayEditable);
}

export function useHerdrTabName(): boolean {
  return useSyncExternalStore(subscribe, herdrTabName, herdrTabName);
}

/** How the Agents list orders its rows (#18750): `priority` the hub's rank (error, needs you, done, working, idle), then
 *  the latest update, as the iPhone orders them, and what a browser that never chose shows (the hub keeping no choice);
 *  `updated` the latest update only; `structural` the stable order of computers, workspaces, tabs and panes (#11801). */
export type AgentSort = "priority" | "updated" | "structural";
const AGENT_SORTS: readonly AgentSort[] = ["priority", "updated", "structural"];
const LOCAL_SORT = "persona.agentSort";
function readLocalSort(): AgentSort {
  try {
    const v = localStorage.getItem(LOCAL_SORT);
    return v === "structural" ? "structural" : "priority";
  } catch {
    return "priority";
  }
}
let localSort: AgentSort | undefined;
/** The order shown now: the hub's choice, else (an older hub) its activity switch on, else this browser's own. */
const agentSort = (): AgentSort => {
  const v = state.value;
  const hub = AGENT_SORTS.find((x) => x === v?.sort);
  if (hub) return hub;
  if (v?.sort_by_activity === true) return "updated";
  return (localSort ??= readLocalSort());
};

/** The Agents list's order, the same on every device on a hub that keeps it. */
export function useAgentSort(): AgentSort {
  return useSyncExternalStore(subscribe, agentSort, agentSort);
}

/** Chooses the Agents list's order: on the hub when it keeps one (every device follows), else its activity switch for
 *  the two orders it can say, and this browser keeps the choice either way for an older hub. */
export function chooseAgentSort(sort: AgentSort) {
  localSort = sort === "updated" ? localSort : sort;
  try {
    if (sort !== "updated") localStorage.setItem(LOCAL_SORT, sort);
  } catch { /* the hub keeps it where it can */ }
  set({ ...state });
  if (state.value?.sort !== undefined) void saveAgentsDisplay({ sort });
  else if (state.value?.sort_by_activity !== undefined && (sort === "updated" || state.value.sort_by_activity)) void saveAgentsDisplay({ sort_by_activity: sort === "updated" });
}

/** How an Agent's row is drawn (#18851), the iPhone's four: `avatar` (the agent's avatar, title and time, two lines of
 *  what it last said, where it runs), `compact` (title and time, one line of what it said), `cards` (a card per agent,
 *  its state's colour down the side), `list` (one line: the agent's mark, its state, title and time; the default). */
export type AgentRowStyle = "avatar" | "compact" | "cards" | "list";
const ROW_STYLES: readonly AgentRowStyle[] = ["avatar", "compact", "cards", "list"];
const LOCAL_ROW_STYLE = "persona.agentRowStyle";
let localRowStyle: AgentRowStyle | undefined;
const readLocalRowStyle = (): AgentRowStyle => {
  try {
    return ROW_STYLES.find((x) => x === localStorage.getItem(LOCAL_ROW_STYLE)) ?? "list";
  } catch {
    return "list";
  }
};
/** The style shown now: the hub's choice, else this browser's own. */
const rowStyle = (): AgentRowStyle => ROW_STYLES.find((x) => x === state.value?.row_style) ?? (localRowStyle ??= readLocalRowStyle());
export function useAgentRowStyle(): AgentRowStyle {
  return useSyncExternalStore(subscribe, rowStyle, rowStyle);
}
/** Chooses the row style: on the hub when it keeps one (every device follows), and in this browser either way. */
export function chooseAgentRowStyle(style: AgentRowStyle) {
  localRowStyle = style;
  try {
    localStorage.setItem(LOCAL_ROW_STYLE, style);
  } catch { /* the hub keeps it where it can */ }
  set({ ...state });
  if (state.value?.row_style !== undefined) void saveAgentsDisplay({ row_style: style });
}

/** The hub's grouping for the Agents list ("" or undefined: none, or an older hub). */
const hubGrouping = () => state.value?.grouping || undefined;
export function useHubGrouping(): string | undefined {
  return useSyncExternalStore(subscribe, hubGrouping, hubGrouping);
}

/** Saves the Agents list's grouping on the hub, when it keeps one, so every device follows it. */
export function shareGrouping(grouping: string) {
  if (state.value?.grouping !== undefined && state.value.grouping !== grouping) void saveAgentsDisplay({ grouping });
}

const sortByActivity = () => state.value?.sort_by_activity === true;

/** Settings › Agents › "Sort Agents by recent activity": off until the hub says on (older hubs never do). */
export function useSortByActivity(): boolean {
  return useSyncExternalStore(subscribe, sortByActivity, sortByActivity);
}

const keepSeenUnread = () => state.value?.keep_seen_unread === true;

/** Settings › Agents › "Keep read Agents in Unread": off until the hub says on (older hubs never do). */
export function useKeepSeenUnread(): boolean {
  return useSyncExternalStore(subscribe, keepSeenUnread, keepSeenUnread);
}

const hideAgentIntroducedUnread = () => state.value?.hide_agent_introduced_unread === true;
const agentIntroducedUnreadSupported = () => state.value?.hide_agent_introduced_unread !== undefined;

/** Settings › Agents › quiet agent-introduced Unread notifications and filter: off by default and on older hubs. */
export function useHideAgentIntroducedUnread(): boolean {
  return useSyncExternalStore(subscribe, hideAgentIntroducedUnread, hideAgentIntroducedUnread);
}

/** Whether the paired hub supports `hide_agent_introduced_unread`. */
export function useAgentIntroducedUnreadSupported(): boolean {
  return useSyncExternalStore(subscribe, agentIntroducedUnreadSupported, agentIntroducedUnreadSupported);
}

/** Tests: the hub's answer as already read (no request). */
export function seedAgentsDisplay(value: AgentsDisplay) {
  revision++;
  localSort = undefined;
  localRowStyle = undefined;
  set({ value, saving: false });
}
