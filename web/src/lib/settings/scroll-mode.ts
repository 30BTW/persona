// Continuous Settings scroll is a browser preference, with paginated Settings as the default.
const KEY = "persona.settings.scroll-mode";
const listeners = new Set<() => void>();

export function readSettingsScrollMode(): boolean {
  try {
    return localStorage.getItem(KEY) === "1";
  } catch {
    return false;
  }
}

export function writeSettingsScrollMode(enabled: boolean): boolean {
  try {
    const value = enabled ? "1" : null;
    if (localStorage.getItem(KEY) === value) return true;
    if (enabled) localStorage.setItem(KEY, "1");
    else localStorage.removeItem(KEY);
  } catch {
    return false;
  }
  listeners.forEach((listener) => listener());
  return true;
}

export function subscribeSettingsScrollMode(listener: () => void): () => void {
  listeners.add(listener);
  const storageChanged = ({ key }: StorageEvent) => {
    if (key === KEY || key === null) listener();
  };
  window.addEventListener("storage", storageChanged);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", storageChanged);
  };
}
