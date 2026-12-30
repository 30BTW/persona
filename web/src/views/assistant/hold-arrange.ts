// Press and hold a conversation row, then drag it to another place in its list (hold-arrange-trigger.ts arms it).
// Held still for HOLD_MS the row lifts (faded, the pointer a closed hand); a line on the row under the pointer shows
// where it lands, above that row when it moves up and below when it moves down, as the saved order will put it. The
// release saves the whole order through the hub's one writer (lib/conversation-order-save.ts), so it follows on every
// device; Escape or a release outside the list puts it back, and the click that ends a move never opens the row.
// With the sidebar's groups (#25940) a row can also land in another group, through `onGroup`: on its capsule
// (`data-arrange-group-head`: "" is Recent's heading, out of every group) or anywhere in its box (`data-arrange-group`).
// That needs no hold, as a browser's tab does not: a press that moves lifts the row at once, for the groups alone, so a
// hand that slips never changes the order. It takes the place of the browser's own drag of the row's link; a press with
// a modifier key keeps that. Without groups, a press that moves before the hold is an ordinary click or drag.
// `data-group-row` marks a row with no place of its own to change (Recent sorted by time, a chat waiting for you, the
// open chat past Recent's count): it goes into groups only.
import "./hold-arrange.css";
import { errorText } from "../../lib/api";
import { conversationOrderAfterMove } from "../../lib/conversation-order-edit";
import { saveConversationOrder } from "../../lib/conversation-order-save";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";
import { canMoveConversationToAgents, endPlacementDrag } from "../../lib/conversation-placement";
import { endSplitDrag, setSplitDragPointer, startSplitDrag } from "../../lib/split-drag";

/** How long the pointer stays down and still before the row lifts; how far it may wander meanwhile. */
export const HOLD_MS = 300;
const SLOP = 5;

/** What a row dropped into another group does: the sidebar moves the chat (lib/conversation-groups-save.ts). */
export type GroupDrop = (group: string) => void;
/** What a pinned row reordered inside Pinned does: persists the new visible Pinned order (lib/leader-order-save.ts). */
export type PinReorder = (order: string[]) => void;

const TARGET = "[data-arrange-row], [data-group-row], [data-arrange-group-head], [data-arrange-group]";
const AGENTS_DROP = "[data-sidebar-agents-dropzone]";
const SPLIT_PANE = "[data-split-pane]";
const CHAT_SPLIT_DROP = "[data-chat-split-drop]";
const groupAround = (el: HTMLElement) => el.closest<HTMLElement>("[data-arrange-group]")?.dataset.arrangeGroup;
const rowId = (row: HTMLElement) => row.dataset.arrangeRow ?? row.dataset.groupRow;
const pinItemOf = (el: Element | null) => el?.closest<HTMLElement>("[data-direction-drag-item]") ?? null;

function reorderIds(ids: readonly string[], fromId: string, targetId: string, after: boolean): string[] {
  const next = [...ids];
  const fromIndex = next.indexOf(fromId);
  const targetIndex = next.indexOf(targetId);
  if (fromIndex < 0 || targetIndex < 0 || fromIndex === targetIndex) return next;
  next.splice(fromIndex, 1);
  const nextTargetIndex = next.indexOf(targetId);
  next.splice(after ? nextTargetIndex + 1 : nextTargetIndex, 0, fromId);
  return next;
}

/** Where a release would put the row: into a group (its capsule is marked, or the row under the pointer where the order
 *  counts), beside a pinned item inside Pinned (`pinTo`), or beside the row `to` of its own group. */
interface Landing { el: HTMLElement; mark: "into" | "before" | "after"; group?: string; to?: string; pinTo?: string }

/** `at`: where the pointer is by now, for a press that was there before this module (hold-arrange-trigger.ts). */
export function armHold(
  list: HTMLElement,
  row: HTMLElement,
  down: PointerEvent,
  rows: () => readonly Session[],
  onGroup?: GroupDrop,
  at?: PointerEvent,
  onPinReorder?: PinReorder,
) {
  const id = rowId(row);
  if (!id) return;
  const from = groupAround(row) ?? "";
  const sourcePinItem = pinItemOf(row);
  const sourcePinId = sourcePinItem?.dataset.directionDragItem;
  const pinContainer = sourcePinItem?.parentElement ?? null;
  let lifted = false;
  let held = false; // lifted by the hold: the order can change too
  let cancelled = false;
  let over: Landing | null = null;
  let overAgents: HTMLElement | null = null;
  let splitDragStarted = false;
  let overSplit:
    | { kind: "pane"; paneId: string; el: HTMLElement; clientX: number; clientY: number }
    | { kind: "chat-zone"; zone: "right" | "bottom"; curMid: string; curSid: string }
    | null = null;
  const capture = { capture: true } as const;
  const draggedSession = () =>
    rows().find((c) => c.session_id === id)
    ?? getState().assistant?.conversations?.find((c) => c.session_id === id);
  const clearSplitOver = () => {
    if (!overSplit) return;
    overSplit = null;
    setSplitDragPointer(null);
  };
  const markAgents = (next: HTMLElement | null) => {
    if (overAgents === next) return;
    if (overAgents) delete overAgents.dataset.placementOver;
    overAgents = next;
    if (overAgents) overAgents.dataset.placementOver = "true";
  };
  const mark = (next: Landing | null) => {
    if (over && over.el !== next?.el) delete over.el.dataset.arrangeOver;
    over = next;
    if (over) over.el.dataset.arrangeOver = over.mark;
  };
  // the side the saved order will put it on (conversationOrderAfterMove), which a group's rows drawn above Recent's
  // need: the drawn order is not the list's there
  const side = (to: string) => {
    const ids = rows().map((c) => c.session_id);
    return ids.indexOf(id) < ids.indexOf(to) ? "after" : "before";
  };
  const landing = (hit: Element | null, clientY: number): Landing | null => {
    if (onPinReorder && sourcePinId && pinContainer) {
      const targetPin = pinItemOf(hit);
      const targetId = targetPin?.dataset.directionDragItem;
      if (targetPin && targetId && targetPin.parentElement === pinContainer) {
        if (targetId === sourcePinId) return null;
        const box = targetPin.getBoundingClientRect();
        const after = clientY > box.top + box.height / 2;
        return { el: targetPin, mark: after ? "after" : "before", pinTo: targetId };
      }
    }
    const at = hit?.closest<HTMLElement>(TARGET);
    if (!at || at === row || !list.contains(at)) return null;
    const to = held && row.dataset.arrangeRow ? at.dataset.arrangeRow : undefined;
    const box = at.dataset.arrangeGroupHead ?? groupAround(at);
    if (box === undefined && !at.dataset.arrangeRow) return null; // a chat waiting for you is in no box: not a way out of a group
    const group = box ?? "";
    if (group === from) return to ? { el: at, mark: side(to), to } : null;
    if (!onGroup) return null;
    if (to) return { el: at, mark: side(to), group };
    const head = [...list.querySelectorAll<HTMLElement>("[data-arrange-group-head]")].find((h) => h.dataset.arrangeGroupHead === group);
    return head ? { el: head, mark: "into", group } : null;
  };
  const settle = () => {
    delete row.dataset.arrangeLifted;
    mark(null);
    markAgents(null);
    clearSplitOver();
    if (splitDragStarted) {
      splitDragStarted = false;
      endSplitDrag();
    }
    delete document.documentElement.dataset.arranging;
  };
  const lift = () => {
    lifted = true;
    document.getSelection()?.removeAllRanges();
    row.dataset.arrangeLifted = "";
    document.documentElement.dataset.arranging = "";
    const session = draggedSession();
    if (session && session.machine_id && session.session_id) {
      splitDragStarted = true;
      startSplitDrag({
        kind: "session",
        mid: session.machine_id,
        sid: session.session_id,
        ...(session.assistant ? { assistant: true } : {}),
        title: session.title || undefined,
      });
    }
  };
  const timer = window.setTimeout(() => { held = true; lift(); }, HOLD_MS);
  const end = () => {
    window.clearTimeout(timer);
    window.removeEventListener("pointermove", move, capture);
    window.removeEventListener("pointerup", up, capture);
    window.removeEventListener("pointercancel", cancel, capture);
    window.removeEventListener("keydown", key, capture);
    window.removeEventListener("dragstart", noDrag, capture);
    // a row that also drags to the Agents section by itself has announced that drag, which noDrag then stopped
    endPlacementDrag();
    settle();
  };
  const eligibleForAgents = () => {
    const st = getState();
    const session = rows().find((c) => c.session_id === id);
    return canMoveConversationToAgents(session, st.assistant, st.readOnlySession) ? session : undefined;
  };
  function move(e: PointerEvent) {
    if (e.pointerId !== down.pointerId) return;
    if (!lifted) {
      if (Math.hypot(e.clientX - down.clientX, e.clientY - down.clientY) <= SLOP) return;
      if (!onGroup && !(onPinReorder && sourcePinId)) return end();
      window.clearTimeout(timer);
      lift();
    }
    e.preventDefault();
    if (cancelled) return;
    const hit = document.elementFromPoint(e.clientX, e.clientY);
    const splitPane = splitDragStarted ? hit?.closest<HTMLElement>(SPLIT_PANE) ?? null : null;
    const splitPaneId = splitPane?.dataset.splitPane;
    if (splitPane && splitPaneId) {
      mark(null);
      markAgents(null);
      overSplit = { kind: "pane", paneId: splitPaneId, el: splitPane, clientX: e.clientX, clientY: e.clientY };
      setSplitDragPointer({ kind: "pane", paneId: splitPaneId, clientX: e.clientX, clientY: e.clientY });
      return;
    }
    const chatDrop = splitDragStarted ? hit?.closest<HTMLElement>(CHAT_SPLIT_DROP) ?? null : null;
    const chatZone = chatDrop?.dataset.chatSplitDrop;
    if (chatDrop && (chatZone === "right" || chatZone === "bottom")) {
      const dock = chatDrop.closest<HTMLElement>("[data-chat-split-drop-dock]");
      const curMid = dock?.dataset.chatSplitMid;
      const curSid = dock?.dataset.chatSplitSid;
      if (curMid && curSid) {
        mark(null);
        markAgents(null);
        overSplit = { kind: "chat-zone", zone: chatZone, curMid, curSid };
        setSplitDragPointer({ kind: "chat-zone", zone: chatZone });
        return;
      }
    }
    clearSplitOver();
    const agentsZone = hit?.closest<HTMLElement>(AGENTS_DROP) ?? null;
    if (agentsZone && eligibleForAgents()) {
      mark(null);
      markAgents(agentsZone);
      return;
    }
    markAgents(null);
    mark(landing(hit, e.clientY));
  }
  function up(e: PointerEvent) {
    if (e.pointerId !== down.pointerId) return;
    const landedSplit = lifted && !cancelled ? overSplit : null;
    const splitRect = landedSplit?.kind === "pane" && landedSplit.el.isConnected ? landedSplit.el.getBoundingClientRect() : null;
    const splitSession = landedSplit ? draggedSession() : undefined;
    const landedAgents = lifted && !cancelled && overAgents && overAgents.isConnected ? overAgents : null;
    const aimed = lifted && !cancelled ? over : null;
    const landed = aimed && list.contains(aimed.el) ? aimed : null;
    if (lifted) swallowClick();
    end();
    if (landedSplit && splitSession && splitSession.machine_id && splitSession.session_id) {
      const target = {
        mid: splitSession.machine_id,
        sid: splitSession.session_id,
        ...(splitSession.assistant ? { assistant: true as const } : {}),
        ...(splitSession.title ? { title: splitSession.title } : {}),
      };
      if (landedSplit.kind === "pane") {
        const { paneId, clientX, clientY } = landedSplit;
        void import("../../lib/split-stage").then((m) => {
          const current = m.getSplitStageState();
          const panes = m.collectPanes(current.layout);
          const dest = panes.find((p) => p.id === paneId);
          if (!dest || m.sameTarget(dest.target, target)) return;
          const rawRegion = splitRect
            ? m.resolveFiveRegionDropDirection(
                clientX - splitRect.left,
                clientY - splitRect.top,
                splitRect.width,
                splitRect.height,
              )
            : "center";
          const alreadyOpenElsewhere = panes.some((p) => p.id !== paneId && m.sameTarget(p.target, target));
          const region = panes.length >= m.MAX_SPLIT_PANES && !alreadyOpenElsewhere ? "center" : rawRegion;
          m.dockSessionIntoSplitPane(paneId, region, target);
        });
      } else {
        const { curMid, curSid, zone } = landedSplit;
        void Promise.all([import("../../lib/split-stage"), import("../../lib/router")]).then(([m, router]) => {
          m.splitWithTwoSessions({ mid: curMid, sid: curSid }, target, zone);
          router.navigate({ name: "split" });
        });
      }
      return;
    }
    // A sidebar update can move the source out of its group or make it temporary while the pointer is held.
    const moved = id!;
    if (landedAgents) {
      const session = eligibleForAgents();
      if (session) {
        void import("../../lib/conversation-placement-save").then((m) => m.moveConversationPlacement(session, "agents"));
      }
      return;
    }
    // the group under the pointer or the row itself went elsewhere on the way: nothing to do, and a drop that was
    // about to join a group says so
    const kept = row.isConnected && list.contains(row) && rowId(row) === moved && (groupAround(row) ?? "") === from;
    if (!landed || !kept) {
      if (aimed?.group !== undefined) void import("../../lib/conversation-groups-save").then((m) => m.sayGroupHold("changed"));
      return;
    }
    // Same-section Pinned reorder: keep existing visible IDs in order and persist via onPinReorder.
    if (landed.pinTo && sourcePinId && pinContainer && onPinReorder) {
      const currentIds = [...pinContainer.children]
        .map((child) => (child as HTMLElement).dataset?.directionDragItem)
        .filter((item): item is string => Boolean(item));
      const next = reorderIds(currentIds, sourcePinId, landed.pinTo, landed.mark === "after");
      if (next.some((item, idx) => item !== currentIds[idx])) onPinReorder(next);
      return;
    }
    // Crossing groups is one conditional operation, never a second unconditional chat-order write.
    if (landed.group !== undefined) return onGroup?.(landed.group);
    if (landed.to && landed.to !== moved && row.dataset.arrangeRow) void moveConversation(rows(), moved, landed.to);
  }
  function cancel(e: PointerEvent) {
    if (e.pointerId === down.pointerId) end();
  }
  // Escape puts the row back; the release still to come is then no click either
  function key(e: KeyboardEvent) {
    if (e.key !== "Escape" || !lifted) return;
    e.preventDefault();
    e.stopPropagation();
    cancelled = true;
    settle();
  }
  // A row (or its draggable wrapper) must not start a browser-native drag while hold-arrange owns the pointer;
  // stop propagation too so ancestor onDragStart handlers never enter a native drag state that has no dragend.
  function noDrag(e: DragEvent) {
    if (!lifted && !onGroup && !(onPinReorder && sourcePinId)) return;
    e.preventDefault();
    e.stopPropagation();
  }
  window.addEventListener("pointermove", move, capture);
  window.addEventListener("pointerup", up, capture);
  window.addEventListener("pointercancel", cancel, capture);
  window.addEventListener("keydown", key, capture);
  window.addEventListener("dragstart", noDrag, capture);
  if (at) move(at);
}

/** The click that follows the release of a moved row: it would open the row. */
function swallowClick() {
  const stop = (e: MouseEvent) => {
    e.preventDefault();
    e.stopPropagation();
  };
  window.addEventListener("click", stop, { capture: true, once: true });
  window.setTimeout(() => window.removeEventListener("click", stop, { capture: true }), 0);
}

async function moveConversation(rows: readonly Session[], from: string, to: string) {
  try {
    await saveConversationOrder(conversationOrderAfterMove(rows, getState().assistant?.conversation_order, from, to));
  } catch (error) {
    toast(t("conversation-order.order_save_failed", { error: errorText(error) }), "error");
  }
}
