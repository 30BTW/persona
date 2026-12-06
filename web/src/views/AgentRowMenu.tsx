// Actions and node controls for an Agent row's menu, loaded on first open.
import { useEffect } from "react";
import { t } from "../i18n";
import { offerSessionDelete } from "../lib/agent-archives";
import { canMarkAgentSeen, flipMute, flipPin, handToPersona, interruptAgent } from "../lib/agent-actions";
import { errorText } from "../lib/api";
import { canFileSessionToDirection } from "../lib/direction-sessions-gate";
import { ownRow } from "../lib/folded-rows";
import { resumeCommand, sessionCanRename, sessionMenuActions } from "../lib/format";
import { machineWithHub } from "../lib/mesh";
import { sessionNode } from "../lib/node-menu-model";
import { isPinned } from "../lib/pins";
import { navigate } from "../lib/router";
import { isMuted } from "../lib/session-actions";
import { canInterruptAgentRow, getState, markRowSeen, refresh, refreshTodos, useStore } from "../lib/store";
import { unlinkAgentFromTodo } from "../lib/todos";
import type { Session } from "../lib/types";
import { copyText, toast, type MenuItem } from "../ui/atoms";
import { archiveCloseItems, runControlled } from "./agent-menu-layout";
import { isSpatialUi, openAgentSpatial, type AgentRowMenuItemsOptions, type AgentRowMenuProps, type NoticeTone } from "./AgentMenus";
import { preloadSessionDialogs } from "./chat/SessionDialogs";
import { NodeMenu } from "./NodeMenu";

/** What a row's ⋯ (and its right click) offers. `onLinkTodo`: the row can hang on a todo ("Link to to-do…"; "Move to another to-do…" and
 *  "Unlink" when it does). Everything a row offers is here, so a touch screen (no right click; iOS Safari sends no contextmenu on a
 *  long press) reaches it from the ⋯ (#1996). */
export function agentRowMenuItems(s: Session, o: AgentRowMenuItemsOptions): MenuItem[] {
  const { onRename, onDelete, onLinkTodo, onMoveToDirection } = o;
  // "Live link" shows when the chat's ⋯ shows it (sessionMenuActions), and does the same (#3405); so do Archive and Close…
  // A child can make its parent row look busy or unread. These actions target the Agent itself.
  const own = ownRow(s);
  const allowed = sessionMenuActions(own);
  const features = o.features ?? getState().features;
  const copy = (text: string) => (o.onCopy ? runControlled(() => o.onCopy!(text), o.onNotice) : void copyText(text));
  const showMoveToDirection = Boolean(onMoveToDirection && (o.canMoveToDirection ?? canFileSessionToDirection(s, { features })));
  return [
    ...(allowed.includes("stop") ? [{
      key: "stop", label: t("chat-chatview.interrupt"), icon: "stop" as const,
      onSelect: () => {
        if (o.onInterrupt) return runControlled(() => o.onInterrupt!(own), o.onNotice);
        const source = o.readSource ? o.readSource() : own;
        if (!source || !canInterruptAgentRow(source)) return;
        return interruptAgent(s.machine_id, s.session_id).then(
          () => toast(t("chat-chatview.interrupted")),
          (e) => toast(t("chat-chatview.interrupt_failed", { error: errorText(e) }), "error"),
        );
      },
    }] : []),
    ...(canMarkAgentSeen(own, o.muted) ? [{
      key: "seen", label: t("agentmenus.mark_seen"), icon: "check" as const,
      onSelect: () => {
        if (o.onMarkSeen) return runControlled(() => o.onMarkSeen!(own), o.onNotice);
        const source = o.readSource ? o.readSource() : own;
        if (source && canMarkAgentSeen(source, o.muted)) markRowSeen(source);
      },
    }] : []),
    ...(allowed.includes("attach") ? [{ key: "attach", label: t("chat-chatview.attach"), icon: "link" as const, onSelect: () => (o.onAttach ? runControlled(() => o.onAttach!(s), o.onNotice) : void import("../lib/attach-live").then((m) => m.attachLive(s))) }] : []),
    ...(isSpatialUi() ? [{ key: "open-spatial", label: t("agentmenus.open_spatial_window"), icon: "external" as const, onSelect: () => void openAgentSpatial(s.machine_id, s.session_id) }] : []),
    ...(!s.assistant ? [{
      key: "open-split",
      label: t("agentmenus.open_in_split"),
      icon: "grid" as const,
      onSelect: () => {
        void import("../lib/split-stage")
          .then((m) => {
            m.openSessionInSplitStage({ mid: s.machine_id, sid: s.session_id });
            navigate({ name: "split" });
          })
          .catch(() => {
            navigate({ name: "split" });
          });
      },
    }] : []),
    { key: "pin", label: o.pinned ? t("agentmenus.unpin") : t("agentmenus.pin"), icon: "pin", accel: "p", onSelect: () => (o.onTogglePin ? runControlled(() => o.onTogglePin!(s), o.onNotice) : void flipPin(s)) },
    // as the chat's ⋯: by capabilities.rename where the node says so (a runtime's session, #6294)
    ...(sessionCanRename(s) ? [{ key: "rename", label: t("agentmenus.rename"), icon: "pencil" as const, accel: "r", onSelect: () => onRename(s) }] : []),
    { key: "mute", label: o.muted ? t("agentmenus.unmute") : t("agentmenus.mute"), icon: o.muted ? "bell" : "bellOff", onSelect: () => (o.onToggleMute ? runControlled(() => o.onToggleMute!(s), o.onNotice) : void flipMute(s)) },
    { key: "persona", label: t("agentmenus.hand_to_persona"), icon: "spark", onSelect: () => {
      const machine = o.machineName !== undefined ? o.machineName : (o.onHandToPersona ? undefined : machineWithHub(s.machine_id, getState().machines));
      if (o.onHandToPersona) runControlled(() => o.onHandToPersona!(s, machine), o.onNotice); else void handToPersona(s, machine);
    } },
    // on a todo, the same dialog moves it to another (the hub releases the old link), so it says so (#2348)
    ...(onLinkTodo ? [{ key: "link-todo", label: s.todo ? t("agentmenus.move_to_other_todo") : t("agentmenus.link_to_todo"), icon: "todo" as const, divider: true, onSelect: () => onLinkTodo(s) }] : []),
    ...(onLinkTodo && s.todo ? [{ key: "unlink-todo", label: t("agentmenus.unlink"), icon: "x" as const, onSelect: () => (o.onUnlinkTodo ? runControlled(() => o.onUnlinkTodo!(s, s.todo!.id), o.onNotice) : void unlinkTodo(s, s.todo!.id, o.onNotice)) }] : []),
    ...(showMoveToDirection ? [{ key: "move-to-direction", label: t("agentmenus.move_to_direction"), icon: "folder" as const, ...(!onLinkTodo ? { divider: true } : {}), onSelect: () => onMoveToDirection!(s) }] : []),
    ...(s.cwd ? [{ key: "cwd", label: t("agentmenus.copy_folder"), icon: "folder" as const, accel: "c", onSelect: () => copy(s.cwd) }] : []),
    ...(allowed.includes("resume") ? [{ key: "resume", label: t("agentmenus.copy_resume"), icon: "terminal" as const, onSelect: () => copy(resumeCommand(s)) }] : []),
    ...archiveCloseItems(s, features, o),
    ...(offerSessionDelete(s, features) ? [{ key: "delete", label: t("agentmenus.delete_chat"), icon: "trash" as const, danger: true, onSelect: () => onDelete(s) }] : []),
  ];
}

async function unlinkTodo(s: Session, todo: string, onNotice?: (message: string, tone: NoticeTone) => void) {
  const notify = onNotice ?? toast;
  try {
    await unlinkAgentFromTodo(todo, s.machine_id, s.session_id);
    await refreshTodos();
    await refresh();
    notify(t("agentmenus.unlinked"), "ok");
  } catch (e) {
    notify(t("agentmenus.unlink_failed", { error: errorText(e) }), "error");
  }
}

type PinnedProps = AgentRowMenuProps & { pinned: boolean };
type MutedProps = PinnedProps & { muted: boolean };
type FeaturesProps = MutedProps & { features: readonly string[] };
type ResolvedProps = FeaturesProps & { online: boolean };

/** The row's menu, then what any pane offers (split or close it, git, copy its ids): src/lib/node-actions.ts. The path
 *  and the rename are the row's own above. `at`: where a right click opened it (the pointer); without it, beside `anchor`. */
export function AgentRowMenu(props: AgentRowMenuProps) {
  return props.pinned === undefined ? <RowWithPinned {...props} /> : <RowMuted {...props} pinned={props.pinned} />;
}
function RowWithPinned(props: AgentRowMenuProps) { return <RowMuted {...props} pinned={useStore((st) => isPinned(props.s, st.pins))} />; }
function RowMuted(props: PinnedProps) { return props.muted === undefined ? <RowWithMuted {...props} /> : <RowFeatures {...props} muted={props.muted} />; }
function RowWithMuted(props: PinnedProps) { return <RowFeatures {...props} muted={useStore((st) => isMuted(props.s, st.mutes))} />; }
function RowFeatures(props: MutedProps) { return props.features === undefined ? <RowWithFeatures {...props} /> : <RowOnline {...props} features={props.features} />; }
function RowWithFeatures(props: MutedProps) { return <RowOnline {...props} features={useStore((st) => st.features)} />; }
function RowOnline(props: FeaturesProps) { return props.online === undefined ? <RowWithOnline {...props} /> : <AgentRowMenuView {...props} online={props.online} />; }
function RowWithOnline(props: FeaturesProps) { return <AgentRowMenuView {...props} online={useStore((st) => st.machines.find((m) => m.id === props.s.machine_id)?.online !== false)} />; }

function AgentRowMenuView({ s, anchor, at, onClose, pinned, muted, features, online, nodeDeps, nodeItems, preloadDialogs, ...o }: ResolvedProps) {
  const shouldPreload = preloadDialogs ?? (nodeItems === undefined && nodeDeps === undefined);
  // its Rename… and Delete… open dialogs from a chunk of their own: on its way while the pointer moves to them (#10382)
  useEffect(() => { if (shouldPreload) preloadSessionDialogs(); }, [shouldPreload]);
  const before = agentRowMenuItems(s, { pinned, muted, features, ...o });
  const place = at ?? { anchor };
  const menuKey = `${s.machine_id}/${s.session_id}`;
  const deps = nodeItems !== undefined || nodeDeps !== undefined ? { nodeDeps, actions: nodeItems } : undefined;
  return <NodeMenu key={menuKey} node={sessionNode(s, online)} at={place} onClose={onClose} before={before} omit={["node-copy-path", "node-rename"]} deps={deps} />;
}
