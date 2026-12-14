// The right-hand workspace's tab row (#30419; Settings › Labs "Right-hand workspace"): beside an Agent chat, the side
// panel's top is a row of ui/Tabs — Files, Terminal, Screen, each while the Agent has it, and one temporary tab with × for
// what was opened from a message — with ⤢ and × at its end. lib/workspace.ts files each panel under its tab and keeps
// every tab's back stack; ⌥⌘1–9 (Ctrl+Alt elsewhere) choose the row's tabs while it is shown.
import { lazy, Suspense, useEffect, useRef, useSyncExternalStore, type ReactNode } from "react";
import { standaloneOn } from "../core/module-host";
import { t } from "../i18n";
import { executionMachineId } from "../lib/mesh";
import type { Panel } from "../lib/panel";
import { useRoute } from "../lib/router";
import { SCREEN_PAGE, showsScreen } from "../lib/screen-offer";
import { outboxKey } from "../lib/outbox";
import { canShowTerminal, terminalWaits } from "../lib/session-view";
import { chordOfEvent } from "../lib/shortcuts";
import { useStore } from "../lib/store";
import { chooseTab, closeTempTab, homeTab, pageOfRoute, subscribeWorkspace, useWorkspaceLab, watchWorkspace, workspaceOf, workspaceVersion, type WorkspaceTab } from "../lib/workspace";
import type { IconName } from "../ui/icons";
import type { TabItem } from "../ui/Tabs";

// the row itself (ui/Tabs) loads apart from the side panel: see views/WorkspaceRow.tsx
const loadRow = () => import("./WorkspaceRow");
const WorkspaceTabRow = lazy(() => loadRow().then((m) => ({ default: m.WorkspaceTabRow })));

type Fixed = Exclude<WorkspaceTab, "temp">;

const FIXED: readonly Fixed[] = ["files", "terminal", "screen"];

/** What a panel is called (the side panel's label, the temporary tab's fallback words). */
export function panelLabel(p: Panel) {
  if (p.kind === "conversation-tasks") return t("sidepanel.conversation_tasks");
  if (p.kind === "subagent") return t("sidepanel.subagent");
  if (p.kind === "usage") return t("sidepanel.usage");
  if (p.kind === "inbox-chat") return t("sidepanel.inbox_chat");
  if (p.kind === "extension-conversation") return t("sidepanel.inbox_chat");
  if (p.kind === "card-details") return t("ui-disclosure.details");
  if (p.kind === "message") return t("chat-messagepins.panel_title");
  if (p.kind === "screen") return t("sidepanel.screen");
  if (p.kind === "terminal") return t("session-terminalpanel.title");
  return p.kind === "files" ? t("sidepanel.files") : p.kind === "git" ? "Git" : p.kind === "review" ? t("sidepanel.review") : p.kind === "changes" ? t("sidepanel.changes") : p.kind === "file" ? t("sidepanel.files") : p.kind === "preview" ? t("sidepanel.preview") : p.kind === "team" ? t("sidepanel.team") : p.kind === "sides" ? t("sidepanel.sides") : p.kind === "background" ? t("sidepanel.background") : p.kind === "task" ? t("sidepanel.task") : p.kind === "agent" ? t("sidepanel.agent") : t("sidepanel.link");
}

/** The temporary tab's words: a file's name, a link's title or host, else what the panel is. */
function tempLabel(p: Panel): string {
  if (p.kind === "file") return p.path.split("/").filter(Boolean).pop() || panelLabel(p);
  if (p.kind === "link") {
    if (p.title) return p.title;
    try {
      return new URL(p.url).host || panelLabel(p);
    } catch {
      return panelLabel(p);
    }
  }
  return panelLabel(p);
}

const TEMP_ICON: Partial<Record<Panel["kind"], IconName>> = {
  file: "file", link: "link", review: "git", changes: "git", git: "git", files: "folder", preview: "web", background: "history",
  subagent: "robot", task: "todo", agent: "robot", team: "users", sides: "sideSessions", message: "pin",
  "conversation-tasks": "todo", "inbox-chat": "inbox", "extension-conversation": "chat", usage: "gauge", terminal: "terminal", screen: "monitor", "card-details": "info",
};

/** The workspace for the panel shown: its tab row, given the controls for its end (⤢, ×), and the Terminal tab's terminal
 *  the panel keeps mounted while another tab is shown; undefined while the trial is off or the page is not an Agent chat
 *  with a tab to show. */
export interface WorkspaceView {
  row: (end: ReactNode) => ReactNode;
  terminal?: Extract<Panel, { kind: "terminal" }>;
  screen?: Extract<Panel, { kind: "screen" }>;
}

export function useWorkspaceRow(panel: Panel | null): WorkspaceView | undefined {
  const on = useWorkspaceLab();
  const page = pageOfRoute(useRoute());
  useEffect(() => {
    if (!on) return;
    watchWorkspace();
    void loadRow();
  }, [on]);
  useSyncExternalStore(subscribeWorkspace, workspaceVersion, workspaceVersion);
  const session = useStore((s) => (on && page ? (s.sessions[page.mid] ?? []).find((x) => x.session_id === page.sid) : undefined));
  const screenMid = session ? executionMachineId(session) : "";
  const screenOffered = useStore((s) => {
    const m = screenMid ? s.machines.find((x) => x.id === screenMid) : undefined;
    return Boolean(m && showsScreen(m) && standaloneOn(SCREEN_PAGE, s));
  });
  // the terminal waits on a dialog (#7343): the dot the chat header's terminal button has, on the tab
  const waits = useStore((s) => Boolean(session && terminalWaits(
    session,
    s.interactions.filter((ix) => ix.machine_id === session.machine_id && ix.session_id === session.session_id),
    s.outbox[outboxKey(session.machine_id, session.session_id)] ?? [],
  )));
  const shown = Boolean(on && page && session && !session.assistant && panel);
  const own: Partial<Record<Fixed, Panel>> = {};
  if (shown && session) {
    if (session.cwd) own.files = { kind: "files", mid: session.machine_id, sid: session.session_id, cwd: session.cwd };
    if (canShowTerminal(session)) own.terminal = { kind: "terminal", mid: session.machine_id, sid: session.session_id };
    if (screenOffered) own.screen = { kind: "screen", mid: screenMid };
  }
  const ws = shown && page ? workspaceOf(page) : {};
  const ids = FIXED.filter((id) => own[id] || ws.active === id);
  const words: Record<Fixed, [string, IconName]> = {
    files: [t("sidepanel.files"), "folder"],
    terminal: [t("session-terminalpanel.title"), "terminal"],
    screen: [t("chat-chatview.screen"), "monitor"],
  };
  const dot = (
    <span data-terminal-waits className="flex shrink-0">
      <span aria-hidden className="size-1.5 rounded-full bg-status-needs" />
      <span className="sr-only">{t("chat-chatview.terminal_waits_you")}</span>
    </span>
  );
  const items: TabItem<WorkspaceTab>[] = ids.map((id) => ({
    id, label: words[id][0], icon: words[id][1], closable: false, testId: `workspace-tab-${id}`,
    trailing: id === "terminal" && waits && ws.active !== "terminal" ? dot : undefined,
  }));
  if (ws.temp) items.push({ id: "temp", label: tempLabel(ws.temp), icon: TEMP_ICON[ws.temp.kind] ?? "file", testId: "workspace-tab-temp" });
  const value: WorkspaceTab = ws.active ?? (page && panel ? homeTab(page, panel) : "temp");
  const choose = (id: WorkspaceTab) => {
    if (page) chooseTab(page, id, id === "temp" ? undefined : own[id]);
  };
  const live = shown && ids.length > 0;

  // ⌥⌘1–9: the row's tabs by place, while it is shown
  const keys = useRef({ items, choose });
  keys.current = { items, choose };
  useEffect(() => {
    if (!live) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.repeat) return;
      const chord = chordOfEvent(e);
      const n = chord?.match(/^Mod\+Alt\+([1-9])$/)?.[1];
      const item = n ? keys.current.items[Number(n) - 1] : undefined;
      if (!item) return;
      e.preventDefault();
      keys.current.choose(item.id);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [live]);

  if (!live || !page) return undefined;
  const row = (end: ReactNode) => (
    <Suspense fallback={null}>
      <WorkspaceTabRow items={items} value={value} onChange={choose} onClose={() => closeTempTab(page, (id) => own[id])} end={end} />
    </Suspense>
  );
  return { row, terminal: ws.terminal, screen: ws.screen };
}
