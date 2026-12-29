// A deferred edge-sign-in reload uses the existing sticky global toast: it stays until the owner closes it or uses
// its action, and ordinary error toasts evict themselves before it. Each interception generation can show it again
// after a close. The action waits for durable image writes; a failed write keeps the page alive and explains why.
import { t } from "../i18n";
import { dropToastsSaying, toast } from "../ui/atoms";
import { recordReloadReason } from "./chunk-recovery";
import { reloadForSignIn } from "./edge-auth";
import { restoreImportLink } from "./import-link";
import {
  prepareSignInReload,
  signInPreservationState,
  subscribeSignInPreservation,
} from "./sign-in-preservation";

export interface PreserveAndReloadOptions {
  /** Return true if the caller (such as a stopped watcher) is no longer active. */
  isStale?: () => boolean;
  /** Called when durable persistence fails; defaults to showing the save-failed error toast. */
  onSaveFailed?: () => void;
  /** Fall back to window.location.reload() if reloadForSignIn returns false. */
  fallbackReload?: boolean;
}

let watchGeneration = 0;
let retireActive: (() => void) | undefined;
let activeSignInReload: Promise<void> | null = null;

function executeForcedSignInReload(fallbackReload: boolean): void {
  if (!reloadForSignIn(Date.now(), undefined, undefined, true) && fallbackReload) {
    restoreImportLink();
    recordReloadReason("edge-sign-in-fallback");
    window.location.reload();
  }
}

/** Shared single-flight explicit sign-in reload for both the sticky toast and chat load-error notices.
 *  Runs one preservation pass without duplicating flushAll(), coordinates concurrent clicks across
 *  entry points, and shields the async chain against unhandled rejections. */
export function preserveAndReloadForSignIn(options: PreserveAndReloadOptions = {}): Promise<void> | undefined {
  if (activeSignInReload) return activeSignInReload;
  const { isStale, onSaveFailed, fallbackReload = false } = options;
  if (isStale?.()) return undefined;

  const prepared = prepareSignInReload();
  if (prepared === "preserved") {
    if (!isStale?.()) executeForcedSignInReload(fallbackReload);
    return undefined;
  }

  let settled = false;
  const run = prepared
    .then(
      (outcome) => {
        if (activeSignInReload === run) activeSignInReload = null;
        if (isStale?.() || outcome === "recovered") return;
        if (outcome === "failed") {
          if (onSaveFailed) onSaveFailed();
          else toast(t("app.edge_auth_save_failed"), "error");
          return;
        }
        executeForcedSignInReload(fallbackReload);
      },
      () => {
        if (activeSignInReload === run) activeSignInReload = null;
        if (isStale?.()) return;
        if (onSaveFailed) onSaveFailed();
        else toast(t("app.edge_auth_save_failed"), "error");
      },
    )
    .catch(() => {
      // Never leak an unhandled rejection if the reload or failure callback throws synchronously.
    })
    .finally(() => {
      settled = true;
      if (activeSignInReload === run) activeSignInReload = null;
    });

  if (!settled) activeSignInReload = run;
  return run;
}

export function watchEdgeAuthPreservation(): () => void {
  const epoch = ++watchGeneration;
  let seenGeneration = 0;
  let toastToken = 0;
  let open = false;

  const retire = () => {
    if (!open) return;
    open = false;
    toastToken++; // the old toast's onClose must not clear a replacement's state
    dropToastsSaying(t("app.edge_auth_required"));
  };
  const show = () => {
    open = true;
    const token = ++toastToken;
    toast(t("app.edge_auth_required"), "info", {
      label: t("app.edge_auth_sign_in"),
      sticky: true,
      run: recover,
      onClose: () => { if (token === toastToken) open = false; },
    });
  };
  const recover = () => {
    void preserveAndReloadForSignIn({
      isStale: () => epoch !== watchGeneration,
      onSaveFailed: () => {
        retire();
        toast(t("app.edge_auth_save_failed"), "error");
        seenGeneration = -1; // the same failed episode may offer the action again
        show();
      },
    });
  };

  const onExpired = (ev: Event) => {
    if (epoch !== watchGeneration) return;
    ev.preventDefault();
    if (open) return;
    show();
  };
  const onRecovered = () => {
    if (epoch !== watchGeneration) return;
    retire();
  };

  const update = () => {
    if (epoch !== watchGeneration) return;
    const state = signInPreservationState();
    if (!state.required) {
      retire();
      seenGeneration = 0;
      return;
    }
    if (state.generation === seenGeneration) return;
    seenGeneration = state.generation;
    if (open) return; // repeated interceptions keep one notice instead of stacking or replacing it
    show();
  };
  retireActive = retire;
  update();
  const unsubscribe = subscribeSignInPreservation(update);
  if (typeof window !== "undefined") {
    window.addEventListener("persona:edge-auth-expired", onExpired);
    window.addEventListener("persona:edge-auth-recovered", onRecovered);
  }
  return () => {
    if (typeof window !== "undefined") {
      window.removeEventListener("persona:edge-auth-expired", onExpired);
      window.removeEventListener("persona:edge-auth-recovered", onRecovered);
    }
    unsubscribe();
    if (epoch === watchGeneration) watchGeneration++;
    retire();
    if (retireActive === retire) retireActive = undefined;
  };
}

/** Test isolation: remove the current notice, clear in-flight single-flight state, and invalidate delayed close callbacks. */
export function resetEdgeAuthNoticeForTests(): void {
  watchGeneration++;
  activeSignInReload = null;
  retireActive?.();
  retireActive = undefined;
}
