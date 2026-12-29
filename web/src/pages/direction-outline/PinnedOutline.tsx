// The outline pinned to the top of a conversation (#38708), drawn only with Settings › Labs › Question outline on
// (ChatView never loads this chunk otherwise). A direction's conversation shows that direction's outline, the main
// conversation its own with "Show all". It stays above the messages as they scroll, closes with its ×, and the slim
// bar it leaves behind ("Open outline") brings it back; the choice is kept per conversation (outline-pin.ts).
//
// Until the owner chooses, the outline opens only when it has items: the first read decides, and while it runs, or
// when the outline is empty or cannot be read, only the slim bar shows, so no blank panel covers the messages.
import { useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import type { OutlineClient, OutlineCounts } from "../../lib/overview-outline";
import { useStore } from "../../lib/store";
import { Icon } from "../../ui/icons";
import { DirectionOutline, type OutlineOpenTarget } from "./DirectionOutline";
import { markOutlinePinned, useOutlinePin, useOutlineRefresh } from "./outline-pin";
import { openOutlineRow } from "./outline-routes";

const subscribeAuthOwner = (listener: () => void) =>
  typeof window !== "undefined" && typeof window.addEventListener === "function"
    ? subscribeCredentialOwner(listener)
    : onCredentialChange(listener);

export interface PinnedOutlineProps {
  /** The placement it is drawn for (`core/conversation.question-outline`), marked on the bar and the panel. */
  "data-ui-placement"?: string;
  /** The conversation the pin belongs to: a direction's or the main one; undefined draws nothing (any other chat). */
  conversation?: string;
  /** The main conversation's outline is its own ("" direction) with "Show all"; a direction's is that direction's. */
  main: boolean;
  /** The manager the conversation belongs to: the outline reads and changes its rows, and a row opens its conversations. */
  manager?: string;
  /** Tests: where a row leads. */
  onOpen?: (target: OutlineOpenTarget) => void;
  client?: OutlineClient;
}

export function PinnedOutline(props: PinnedOutlineProps) {
  const owner = useSyncExternalStore(subscribeAuthOwner, credentialOwner, credentialOwner);
  // A new conversation or credential owner starts its own "auto" decision.
  return props.conversation ? (
    <Pinned key={`${owner}\u0000${props.conversation}`} {...props} owner={owner} conversation={props.conversation} />
  ) : null;
}

function Pinned({
  "data-ui-placement": placement,
  owner,
  conversation,
  main,
  manager,
  onOpen,
  client,
}: PinnedOutlineProps & { owner: string; conversation: string }) {
  const [pin, setOpen] = useOutlinePin(conversation);
  // Opening the panel and adding a message of this conversation read the outline again (outline-pin.ts).
  const refresh = useOutlineRefresh(conversation);
  // A row with no conversation of its own opens the main conversation.
  const shownMain = useStore((s) => s.assistant?.main);
  const mainConversation = main ? conversation : shownMain;
  // "auto": whether the first read found any item. Decided once, so clearing the last read item never snaps the
  // panel shut under the owner's hands.
  const [hasItems, setHasItems] = useState<boolean | null>(null);
  useEffect(() => markOutlinePinned(conversation), [conversation]);
  const open = pin === "open" || (pin === "auto" && hasItems === true);
  // An explicit close reads nothing; "auto" reads once and stays mounted, hidden. Opening it, or adding a message of
  // this conversation, reads it again (`refresh`), so the panel never opens on stale rows.
  const mounted = pin !== "closed";
  const onCounts = (c: OutlineCounts) => {
    if (credentialOwner() !== owner) return;
    setHasItems((v) => v ?? c.all > 0);
  };
  const setOpenGuarded = (next: boolean) => {
    if (credentialOwner() !== owner) return;
    setOpen(next);
  };
  return (
    <>
      {!open && (
        <div data-pinned-outline="closed" data-ui-placement={placement} className="flex shrink-0 items-center gap-1 border-b border-line px-5 py-0.5 sm:px-8">
          <button type="button" data-open-outline="" onClick={() => setOpenGuarded(true)}
            className="flex items-center gap-1 rounded-control px-1.5 py-0.5 text-submeta text-ink-3 transition-colors hover:bg-hover hover:text-ink">
            <Icon name="list-tree" size={13} aria-hidden />
            {t("direction-outline.open")}
          </button>
        </div>
      )}
      {mounted && (
        <div data-pinned-outline={open ? "open" : undefined} data-ui-placement={open ? placement : undefined} hidden={!open}
          className="max-h-[45vh] shrink-0 overflow-y-auto border-b border-line bg-page px-5 pt-2 pb-2 sm:px-8">
          <DirectionOutline place={main ? "main-chat" : "direction-chat"} direction={main ? "" : conversation} manager={manager}
            onOpen={onOpen ?? ((target) => openOutlineRow(target, mainConversation, manager))} onClose={() => setOpenGuarded(false)}
            onCounts={pin === "auto" ? onCounts : undefined} refresh={refresh} {...(client ? { client } : {})} />
        </div>
      )}
    </>
  );
}

// ChatView's lazy import (a default export keeps its first-screen stub smallest).
export default PinnedOutline;
