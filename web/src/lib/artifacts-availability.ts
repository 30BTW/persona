// Lightweight availability probe for Web Publishing (`artifacts.public_origin`):
// kept tiny so SidebarParts and HtmlPreview can gate their entry without adding
// the management client or UI to the first-screen bundle.
import { useSyncExternalStore } from "react";
import { api, ApiError, onCredentialChange } from "./api";
import { whenFirstMessages } from "./first-screen-gate";
import { onHubEvent } from "./store";

let enabled: boolean | null = null;
let loading: Promise<void> | null = null;
let denied = false;
let rev = 0;
const listeners = new Set<() => void>();

function setEnabled(next: boolean | null) {
  if (next === enabled) return;
  enabled = next;
  listeners.forEach((l) => l());
}

export function getArtifactsEnabled(): boolean | null {
  return enabled;
}

export function refreshArtifactsAvailability(): Promise<void> {
  if (denied) return Promise.resolve();
  if (loading) return loading;
  const mine = ++rev;
  loading = (async () => {
    try {
      const r = await api<{ enabled?: boolean }>("/artifacts/config", { lane: "background" });
      if (mine === rev) setEnabled(r.enabled === true);
    } catch (e) {
      if (mine === rev) {
        // Remember 403 refusals that require a new credential; keep self-healing codes retryable.
        if (e instanceof ApiError && e.status === 403 && e.code && e.code !== "owner_enrollment_required" && e.code !== "edge_auth") {
          denied = true;
        }
        setEnabled(false);
      }
    } finally {
      loading = null;
    }
  })();
  return loading;
}

onHubEvent("hello", () => {
  if (denied) return;
  rev++;
  loading = null;
  whenFirstMessages(() => void refreshArtifactsAvailability());
});

onCredentialChange(() => {
  rev++;
  loading = null;
  denied = false;
  setEnabled(null);
});

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  if (enabled === null && !loading) {
    whenFirstMessages(() => {
      if (enabled === null && !loading) void refreshArtifactsAvailability();
    });
  }
  return () => { listeners.delete(listener); };
};

const subscribePassive = (listener: () => void) => {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
};

const serverSnapshot = () => null;

/** Whether Web Publishing is configured on this Hub (`null` until known). */
export function useArtifactsEnabled(): boolean | null {
  return useSyncExternalStore(subscribe, getArtifactsEnabled, serverSnapshot);
}

/** Side-effect-free read of the already-loaded Web Publishing flag (never triggers a network fetch). */
export function useLoadedArtifactsEnabled(): boolean | null {
  return useSyncExternalStore(subscribePassive, getArtifactsEnabled, serverSnapshot);
}
