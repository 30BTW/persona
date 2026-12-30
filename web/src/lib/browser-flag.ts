import { useSyncExternalStore } from "react";

/** A browser-only switch, off by default. Notify this tab on writes and other tabs through storage events. */
export function browserFlag(key: string) {
  const listeners = new Set<() => void>();
  const get = (): boolean => {
    try {
      return localStorage.getItem(key) === "1";
    } catch {
      return false;
    }
  };
  const set = (on: boolean): void => {
    try {
      if (on) localStorage.setItem(key, "1");
      else localStorage.removeItem(key);
    } catch {
      // storage unavailable: nothing is kept, the default (off) stays
    }
    listeners.forEach((l) => l());
  };
  const subscribe = (l: () => void) => {
    listeners.add(l);
    if (typeof window !== "undefined") window.addEventListener("storage", l);
    return () => {
      listeners.delete(l);
      if (typeof window !== "undefined") window.removeEventListener("storage", l);
    };
  };
  const use = (): boolean => useSyncExternalStore(subscribe, get, get);
  return { get, set, use };
}
