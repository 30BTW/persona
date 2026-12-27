// A deferred edge-sign-in reload uses the existing sticky global toast: it stays until the owner closes it or uses
// its action, and ordinary error toasts evict themselves before it. Each interception generation can show it again
// after a close. The action waits for durable image writes; a failed write keeps the page alive and explains why.
import { t } from "../i18n";
import { dropToastsSaying, toast } from "../ui/atoms";
import { reloadForSignIn } from "./edge-auth";
import { finishSignInPreservation, signInPreservationState, subscribeSignInPreservation } from "./sign-in-preservation";

let watchGeneration = 0;
let retireActive: (() => void) | undefined;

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
    void (async () => {
      if (signInPreservationState().required) {
        const preserved = await finishSignInPreservation();
        if (epoch !== watchGeneration || !signInPreservationState().required) return;
        if (!preserved) {
          retire();
          toast(t("app.edge_auth_save_failed"), "error");
          seenGeneration = -1; // the same failed episode may offer the action again
          show();
          return;
        }
      }
      reloadForSignIn(Date.now(), undefined, undefined, true);
    })();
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

/** Test isolation: remove the current notice and invalidate delayed close callbacks. */
export function resetEdgeAuthNoticeForTests(): void {
  watchGeneration++;
  retireActive?.();
  retireActive = undefined;
}
