import { Suspense } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { Dialog, Loading, toast } from "../../ui/atoms";
import { OverlayBoundary } from "../LazyOverlay";
import type { Changelog } from "./hub-changelog";
import type { ChangelogOpening } from "./open-whats-new";

const WhatsNewDialog = lazyPage(() => import("./WhatsNewDialog").then((module) => module.default), { listed: false });
export const preloadWhatsNewDialog = WhatsNewDialog.preload;
let root: Root | undefined;
let active = false;
let opening = 0;

/** One overlay for both the automatic prompt and the Settings button. */
export function showWhatsNew(request: ChangelogOpening) {
  if (active) return;
  active = true;
  if (!root) {
    const host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  }
  const id = ++opening;
  const close = (data?: Changelog) => {
    if (!active || id !== opening) return;
    request.onDismiss(data);
    active = false;
    render(false);
  };
  const render = (open: boolean) => {
    root?.render(
      <OverlayBoundary key={id} open={open} ownNotice onClose={() => {
        close();
        if (!request.initial) toast(t("whats-new.load_failed"), "error");
      }}>
        <Suspense fallback={request.initial ? null : (
          <Dialog open={open} onClose={() => close()} title={t("whats-new.title")}><Loading /></Dialog>
        )}>
          <WhatsNewDialog open={open} request={request} onDismiss={close} />
        </Suspense>
      </OverlayBoundary>,
    );
  };
  // The automatic path preloads the dialog and checks for a pending refresh. Mount it in that same turn.
  if (request.initial) flushSync(() => render(true));
  else render(true);
}
