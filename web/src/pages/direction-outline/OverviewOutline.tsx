// The Overview's outline (#38708): every active direction, grouped by direction by default, each header leading to its
// direction's detail page (which opens on the daily feed), each row to its source conversation.
import { sameManager, useChosenManager, useKnownDefault } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { DirectionOutline } from "./DirectionOutline";
import { openOutlineDirection, openOutlineRow } from "./outline-routes";

/** The manager the Overview's outline names: the switcher's pick, else the roster's default once the roster has said
 *  which it is. Before that it names none (undefined), so no request carries the placeholder default (`assistant`),
 *  which is not the default when the hub is set to another manager; the hub answers for its own default meanwhile,
 *  and the outline reads again, scoped to the real one, once the roster names it (manager-choice.ts, useKnownDefault). */
export function useOutlineManager(): string | undefined {
  const picked = useChosenManager();
  const known = useKnownDefault();
  return picked ?? (known || undefined);
}

/** Main conversation id only when the store's assistant snapshot belongs to `manager`. */
function useScopedMain(manager: string | undefined): string | undefined {
  return useStore((s) => (s.assistant && sameManager(s.assistant.manager, manager) ? s.assistant.main : undefined));
}

// The Overview shows the current assistant's outline: its reads and changes name that manager, a switch to another
// reads afresh, and a row or header opens that manager's conversation or direction (not the default's).
export default function OverviewOutline() {
  const manager = useOutlineManager();
  const main = useScopedMain(manager);
  return (
    <DirectionOutline place="overview" manager={manager}
      onOpen={(target) => openOutlineRow(target, main, manager)} onOpenDirection={(d) => openOutlineDirection(d, main, manager)} />
  );
}

/** A direction's detail page embeds its outline as the daily feed (today / yesterday / earlier). */
export function DirectionDetailOutline({ direction, manager }: { direction: string; manager?: string }) {
  // the page's manager (`?manager=`, else the current assistant), never just the switcher's pick, nor the placeholder
  // default before the roster names the real one
  const shown = useOutlineManager();
  const owner = manager || shown;
  const main = useScopedMain(owner);
  return <DirectionOutline place="direction-detail" direction={direction} manager={owner} onOpen={(target) => openOutlineRow(target, main, owner)} />;
}
