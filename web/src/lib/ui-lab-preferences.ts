import { useCallback, useSyncExternalStore } from "react";
import type { UILabId } from "./labs-catalog";
import { sameManager } from "./manager-choice";
import { useStore } from "./store";

// Keep old-manager preferences in the lazy feature and Settings chunks.
const key = (id: UILabId) => `persona.labs.${id}`;

export function localUILabEnabled(id: UILabId) {
  try { return localStorage.getItem(key(id)) === "1"; }
  catch { return false; }
}

export function writeLocalUILab(id: UILabId, enabled: boolean) {
  try {
    if (enabled) localStorage.setItem(key(id), "1");
    else localStorage.removeItem(key(id));
    if (localStorage.getItem(key(id)) !== (enabled ? "1" : null)) return false;
  } catch {
    return false;
  }
  window.dispatchEvent(new Event(key(id)));
  return true;
}

export function subscribeLocalUILab(id: UILabId, changed: () => void) {
  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === key(id)) changed();
  };
  window.addEventListener(key(id), changed);
  window.addEventListener("storage", onStorage);
  return () => {
    window.removeEventListener(key(id), changed);
    window.removeEventListener("storage", onStorage);
  };
}

export function useUILab(id: UILabId, manager?: string) {
  const saved = useStore(({ assistant }) => sameManager(assistant?.manager, manager) ? assistant?.[id] : undefined);
  const subscribe = useCallback((changed: () => void) => subscribeLocalUILab(id, changed), [id]);
  const local = useSyncExternalStore(subscribe, () => localUILabEnabled(id), () => false);
  return saved ?? local;
}
