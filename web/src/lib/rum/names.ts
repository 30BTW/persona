// What the page's operations and pages are called (lib/rum/rum.ts, docs/web/web.md "Telemetry"). Every name that
// leaves the page comes from this file: a route's own name, a fixed table, a region and an action read from an
// element's role. Never an id, a text, a label, a class or the variable part of a data-testid.
import type { Route } from "../router";

/** The settings categories a page type keeps (views/settings/nav.ts TABS; names.test.ts keeps them in step). Any
 *  other `?tab=` is just `settings`. */
export const SETTINGS_TABS: ReadonlySet<string> = new Set([
  "general", "appearance", "messaging", "persona", "prompts", "notifications", "models", "agents", "integrations",
  "channels", "connectors", "sources", "extensions", "shortcuts", "advanced", "devices", "hub", "managers", "knowledge",
  "avatar", "labs",
]);

/** A page's type: the route's name, with the view of a chat, the settings category or a built-in module's id
 *  (`modules`: the ids the app registered). An extension's page is `extension`, whichever it is. */
export function pageType(route: Route, search: string, modules: readonly string[]): string {
  switch (route.name) {
    case "persona":
      return "assistant";
    case "persona-new":
      return "assistant.new";
    case "agent-new":
      return "agent.new";
    case "session":
    case "tab":
      return route.view ? `${route.name}.${route.view}` : route.name;
    case "settings": {
      let tab: string | null = null;
      try {
        tab = new URLSearchParams(search).get("tab");
      } catch {
        tab = null;
      }
      return tab && SETTINGS_TABS.has(tab) ? `settings/${tab}` : "settings";
    }
    case "module":
      return modules.includes(route.module) ? `module/${route.module}` : "module";
    case "extension":
    case "ext-terminal":
      return "extension";
    default:
      return route.name;
  }
}

/** The chat a route shows, for telling one chat from the next (never sent). */
export function chatOf(route: Route): { mid?: string; sid: string } | null {
  if ((route.name === "session" || route.name === "tab" || route.name === "persona") && route.sid) {
    return { mid: route.mid, sid: route.sid };
  }
  return null;
}

/** Operations named by the control's own data-testid (the whole value; names.test.ts checks each is in a component). */
export const OP_BY_TESTID: Readonly<Record<string, string>> = {
  "composer-send": "chat.send",
  "composer-expanded-send": "chat.send",
  "composer-stop": "chat.stop",
  "composer-expand": "composer.expand",
  "composer-collapse": "composer.collapse",
  "chat-width-toggle": "chat.width",
  "chat-items-retry": "chat.retry",
  "chat-items-retry-inline": "chat.retry",
  "chat-failure-retry": "chat.retry",
  "chat-mark-read": "chat.mark_read",
  "chat-locate-in-sidebar": "chat.locate",
  "panel-pin-toggle": "panel.pin",
  "draft-agent-submit": "agent.new",
  // Inbox & assistant tray
  "inbox-create-task-submit": "inbox.create_task",
  "inbox-add-todo-trigger": "inbox.add_todo",
  "inbox-hand-off-trigger": "inbox.handoff",
  "inbox-link-task-trigger": "inbox.link_task",
  "inbox-link-task-submit": "inbox.link_task",
  "inbox-bulk-link-task": "inbox.bulk_link",
  "inbox-retry": "inbox.retry",
  "tray-open-inbox": "inbox.open",
  "tray-accept-all": "tasks.accept_all",
  "tray-all-tasks": "tasks.open",
  // Tasks, personal to-dos & workspace board
  "tasks-new-btn": "tasks.new",
  "task-toggle-done": "tasks.toggle_done",
  "task-done-check-btn": "tasks.done_check",
  "task-refresh-btn": "tasks.refresh",
  "task-hand-over": "tasks.handover",
  "task-delete-btn": "tasks.delete",
  "task-open-active-agent": "tasks.open_agent",
  "tasks-switch-workspace": "tasks.switch_board",
  "tw-switch-basic": "tasks.switch_list",
  "board-select-cards": "board.select",
  "personal-todos-add-submit": "todos.add",
  "personal-todo-checkbox": "todos.toggle",
  "board-card-checkbox": "todos.toggle",
  "personal-todo-handoff-send": "todos.handoff",
  // Knowledge, recordings & meetings
  "recording-delete": "recording.delete",
  "handoff-send": "recording.handoff",
  "meeting-start": "recording.start",
  "meeting-quick-start": "recording.start",
  "meeting-stop": "recording.stop",
  "meeting-stop-confirm": "recording.stop",
  "meeting-pause": "recording.pause",
  "meeting-bookmark": "recording.bookmark",
  "meeting-join": "meeting.join",
  "meeting-ask-send": "meeting.ask",
  "lark-join": "meeting.join",
  // Command palette
  "palette-agent-filter": "palette.filter",
  "runtime-search-retry": "palette.retry",
  "saved-search-save": "palette.save_search",
  // Machines & live screen
  "reconnect": "machine.reconnect",
  "redeploy-confirm": "machine.redeploy",
  "services-refresh": "machine.services_refresh",
  "storage-scan-hotspots": "machine.storage_scan",
  "machine-file-download": "machine.file_download",
  "screen-stats-toggle": "screen.stats",
};

/** Operations named by the first request they make: the method and the path's pattern (error-reports.ts pathPattern). */
export const OP_BY_REQUEST: Readonly<Record<string, string>> = {
  "POST /sessions/:id/:id/messages": "chat.send",
  "POST /sessions/:id/:id/interrupt": "chat.stop",
  "POST /sessions/:id/:id/rename": "chat.rename",
  "POST /sessions/:id/:id/fork": "chat.fork",
  "POST /sessions/:id/:id/rewind": "chat.rewind",
  "POST /sessions/:id/:id/close": "chat.close",
  "POST /interactions/:id/resolve": "card.answer",
  // Overview
  "POST /assistant/conversations/:id/today": "overview.load",
  "POST /assistant/feed/:id/dismiss": "overview.dismiss",
  "POST /assistant/notifications/seen": "overview.seen",
  // Inbox
  "POST /inbox/done": "inbox.done",
  "POST /inbox/bulk": "inbox.bulk",
  "POST /inbox/refresh": "inbox.refresh",
  "POST /inbox/merge": "inbox.merge",
  "POST /inbox/todo": "inbox.add_todo",
  // Tasks, personal to-dos & workspace board
  "GET /modules/task-workspace/board": "board.load",
  "GET /tasks/revision": "tasks.sync",
  "POST /tasks": "tasks.create",
  "PATCH /tasks/:id": "tasks.update",
  "POST /tasks/from-inbox": "inbox.create_task",
  "POST /tasks/:id/accept": "tasks.accept",
  "POST /modules/personal-todos/items": "todos.add",
  "PATCH /modules/personal-todos/items/:id": "todos.update",
  "DELETE /modules/personal-todos/items/:id": "todos.delete",
  "POST /todos": "todos.add",
  "PATCH /todos/:id": "todos.update",
  // Knowledge
  "GET /kb-search": "kb.search",
  "GET /kb/stats": "kb.stats",
  "PUT /kb/projects/:id": "kb.save_project",
  // Recordings & meetings
  "GET /recordings": "recording.list",
  "POST /recordings/:id/stop": "recording.stop",
  "POST /recordings/:id/handoff": "recording.handoff",
  "POST /meetings/join": "meeting.join",
  "POST /meetings/bookings": "meeting.book",
  // Command palette
  "GET /assistant/search": "palette.search",
  "POST /assistant/ai-search": "palette.ai_search",
  "GET /machines/:id/fs/find": "palette.find_files",
  // Office / file convert
  "GET /machines/:id/file/convert": "office.convert",
  // Machines metrics & panes
  "GET /machines/:id/metrics": "machine.metrics",
  "GET /machines/:id/panes": "machine.panes",
  "POST /machines/:id/reconnect": "machine.reconnect",
};

/** An operation a request starts when no table names it. */
export const REQUEST_OP = "ui.request";

/** The operation a data-testid on the control or one of its two nearest marked ancestors names, or null. */
export function testidOp(target: Element): string | null {
  let el: Element | null = target.closest("[data-testid]");
  for (let i = 0; el && i < 3; i++) {
    const id = el.getAttribute("data-testid") ?? "";
    if (Object.hasOwn(OP_BY_TESTID, id)) return OP_BY_TESTID[id]!;
    el = el.parentElement?.closest("[data-testid]") ?? null;
  }
  return null;
}

const REGIONS: readonly (readonly [string, string])[] = [
  ['[role="dialog"],dialog', "dialog"],
  ['[role="menu"],[role="listbox"]', "menu"],
  ["[data-sidebar-root],[data-sidebar-rail]", "sidebar"],
  ["aside", "panel"],
  ["main", "main"],
  ["nav", "nav"],
];

/** Where on the page an element is: dialog, menu, sidebar, panel, main, nav or other. */
export function regionOf(el: Element): string {
  for (const [selector, name] of REGIONS) if (el.closest(selector)) return name;
  return "other";
}

const CONTROL =
  'button,a[href],input,summary,[role="button"],[role="switch"],[role="checkbox"],[role="tab"],[role="menuitem"],' +
  '[role="menuitemcheckbox"],[role="menuitemradio"],[role="option"],[role="radio"],[role="link"],[aria-expanded]';

/** The control an input landed on, if any. */
export function controlOf(target: EventTarget | null): Element | null {
  return target instanceof Element ? target.closest(CONTROL) : null;
}

/** What pressing the control does, from its role and state: expand, collapse, toggle, choose, tab, link or press. Null
 *  for a field one types in: typing is not an operation. */
export function actionOf(el: Element): string | null {
  const expanded = el.getAttribute("aria-expanded");
  if (expanded === "false") return "expand";
  if (expanded === "true") return "collapse";
  const tag = el.tagName.toLowerCase();
  const role = el.getAttribute("role");
  const type = tag === "input" ? ((el as HTMLInputElement).type || "text").toLowerCase() : "";
  if (role === "switch" || role === "checkbox" || role === "menuitemcheckbox" || type === "checkbox") return "toggle";
  if (role === "radio" || role === "menuitemradio" || role === "menuitem" || role === "option" || type === "radio") return "choose";
  if (role === "tab") return "tab";
  if (tag === "summary") return (el.parentElement as HTMLDetailsElement | null)?.open ? "collapse" : "expand";
  if (tag === "a" || role === "link") return "link";
  if (tag === "button" || role === "button" || type === "button" || type === "submit") return "press";
  return null;
}

/** The page's own build: the hash in its entry script's file name (assets/main-<hash>.js), which changes with any of
 *  the app's code, as each file's hash covers the names of those it loads. Undefined for a development build. */
export function entryBuild(scripts: readonly string[], href: string): string | undefined {
  for (const src of scripts) {
    try {
      const m = /\/assets\/main-([A-Za-z0-9_-]{8})\.js$/.exec(new URL(src, href).pathname);
      if (m) return m[1];
    } catch {
      // not a URL
    }
  }
  return undefined;
}

const TEXT_INPUTS = new Set(["", "text", "search", "email", "url", "tel", "password", "number"]);

/** Whether a key on el types into it: a text area, a text input or an editable element. */
export function typingTarget(el: EventTarget | null): boolean {
  if (!(el instanceof HTMLElement)) return false;
  if (el.isContentEditable || el instanceof HTMLTextAreaElement || el.closest('[contenteditable]:not([contenteditable="false"])')) return true;
  return el instanceof HTMLInputElement && TEXT_INPUTS.has(el.type.toLowerCase());
}

/** The composer's field (data-composer-input, views/chat/ComposerField.tsx), when el is in it. */
export function inComposer(el: EventTarget | null): boolean {
  return el instanceof Element && el.closest("[data-composer-input]") !== null;
}
