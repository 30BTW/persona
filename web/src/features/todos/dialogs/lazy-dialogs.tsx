import { Suspense, type ComponentType } from "react";

import { useCloseOnBack } from "../../../lib/back-close";
import { lazyPage } from "../../../lib/lazy-page";
import { SHEET_QUERY, useEscapeClose, useMedia } from "../../../ui/overlay";
import { OverlayBoundary, useOpened } from "../../../views/LazyOverlay";

type DialogState = { open: boolean; onClose: () => void };

function PendingDialog({ open, onClose }: DialogState) {
  const sheet = useMedia(SHEET_QUERY);
  useCloseOnBack(open, onClose, sheet);
  useEscapeClose(open, onClose);
  // The narrow detail page leaves Escape to this dialog while its controls load.
  return open ? <div role="dialog" hidden /> : null;
}

function lazyTodoDialog<P extends DialogState>(load: () => Promise<ComponentType<P>>) {
  const Content = lazyPage(load);
  function TodoDialog(props: P) {
    if (!useOpened(props.open)) return null;
    return (
      <OverlayBoundary open={props.open} onClose={props.onClose}>
        <Suspense fallback={<PendingDialog open={props.open} onClose={props.onClose} />}>
          <Content {...props} />
        </Suspense>
      </OverlayBoundary>
    );
  }
  return Object.assign(TodoDialog, { preload: Content.preload });
}

const LazyHandoverDialog = lazyTodoDialog(() => import("./HandoverDialog").then((m) => m.HandoverDialog));

export const NewTodoDialog = lazyTodoDialog(() => import("./NewTodoDialog").then((m) => m.NewTodoDialog));
export const DecisionQueuePanel = lazyTodoDialog(() => import("./DecisionQueuePanel").then((m) => m.DecisionQueuePanel));

// New agent's computer is New Agent's own choice (#26246), so nothing is held here before the form loads.
export const HandoverDialog = LazyHandoverDialog;
