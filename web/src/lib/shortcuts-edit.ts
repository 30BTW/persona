// Lazy shortcut editing and conflict helpers for Settings › Shortcuts and ShortcutHelp.
// Keeping these out of lib/shortcuts.ts avoids shipping Settings-only rebinding code in the first screen.
import { useSyncExternalStore } from "react";
import {
  applyShortcutPrefs,
  bindingsOf,
  canonChord,
  EMPTY_PREFS,
  expandChord,
  getShortcutPrefs,
  SHORTCUTS,
  STORAGE_KEY,
  shortcutDef,
  subscribeShortcuts,
  type Bindings,
  type EscapeMode,
  type LocalShortcut,
  type ShortcutDef,
  type ShortcutPrefs,
} from "./shortcuts";

export const LOCAL_SHORTCUTS: readonly LocalShortcut[] = [
  { id: "terminal-find", chord: { mac: "Mod+F", other: "Mod+Shift+F" } },
];

/** The settings show all bindings, including disabled ones. */
export const getConfigured = (): Bindings => bindingsOf(getShortcutPrefs().overrides);

export function isEmptyShortcutPrefs(p: ShortcutPrefs) {
  return !Object.keys(p.overrides).length && !p.disabled.length && !p.off && (p.escape ?? "single") === "single";
}

function commitShortcutPrefs(next: ShortcutPrefs) {
  try {
    if (isEmptyShortcutPrefs(next)) localStorage.removeItem(STORAGE_KEY);
    else localStorage.setItem(STORAGE_KEY, JSON.stringify(next));
  } catch {
    // Storage full or blocked: the bindings last until the page is closed.
  }
  applyShortcutPrefs(next);
}

export function setEscapeMode(mode: EscapeMode) {
  commitShortcutPrefs({ ...getShortcutPrefs(), escape: mode === "single" ? undefined : mode });
}

/** The command that has `chord` (or one of the digits it stands for), other than `id`; chords set count, on or off. */
export function conflictOf(id: string, chord: string, bindings: Bindings): ShortcutDef | undefined {
  const mine = new Set(expandChord(chord));
  return SHORTCUTS.find((other) => other.id !== id && expandChord(bindings[other.id] ?? other.chord).some((c) => mine.has(c)));
}

/** Binds a command to a chord (the caller has checked it), or clears it with ""; the default chord drops the override. */
export function setBinding(id: string, chord: string) {
  const def = shortcutDef(id);
  const canon = chord === "" ? "" : canonChord(chord);
  if (!def || canon === null) return;
  const prefs = getShortcutPrefs();
  const overrides = { ...prefs.overrides };
  if (canon === canonChord(def.chord)) delete overrides[id];
  else overrides[id] = canon;
  commitShortcutPrefs({ ...prefs, overrides });
}

/** Clears a command's chord: its key does nothing, and it does not fall back to its default. */
export const clearBinding = (id: string) => setBinding(id, "");

/** Binds `id` to `chord` and clears the command that had it (the settings' "Replace"). */
export function replaceBinding(id: string, chord: string, other: string) {
  const def = shortcutDef(id);
  const canon = canonChord(chord);
  if (!def || !canon || !shortcutDef(other) || other === id) return;
  const prefs = getShortcutPrefs();
  const overrides = { ...prefs.overrides, [other]: "" };
  if (canon === canonChord(def.chord)) delete overrides[id];
  else overrides[id] = canon;
  commitShortcutPrefs({ ...prefs, overrides });
}

/** Turns one command on or off; off keeps its chord. */
export function setShortcutEnabled(id: string, on: boolean) {
  const prefs = getShortcutPrefs();
  if (!shortcutDef(id) || on === !prefs.disabled.includes(id)) return;
  commitShortcutPrefs({ ...prefs, disabled: on ? prefs.disabled.filter((d) => d !== id) : [...prefs.disabled, id] });
}

/** The modifier shortcuts keep their bindings while disabled. */
export function setShortcutsOn(on: boolean) {
  const prefs = getShortcutPrefs();
  if (on === !prefs.off) return;
  commitShortcutPrefs({ ...prefs, off: !on });
}

/** Whether a command is as it came: its default chord, and on. */
export const isDefault = (id: string, p: ShortcutPrefs = getShortcutPrefs()) => !(id in p.overrides) && !p.disabled.includes(id);

/** Back to the default chord, and on. The caller checks the default is free (conflictOf), or the other one is cleared. */
export function resetBinding(id: string) {
  const prefs = getShortcutPrefs();
  if (isDefault(id, prefs)) return;
  const overrides = { ...prefs.overrides };
  delete overrides[id];
  commitShortcutPrefs({ ...prefs, overrides, disabled: prefs.disabled.filter((d) => d !== id) });
}

/** Every command back to its default chord and on, and the switch for all on. */
export function resetAllBindings() {
  if (!isEmptyShortcutPrefs(getShortcutPrefs())) commitShortcutPrefs({ ...EMPTY_PREFS });
}

/** Everything the user set, live (the settings page). */
export function useShortcutPrefs(): ShortcutPrefs {
  return useSyncExternalStore(subscribeShortcuts, getShortcutPrefs, getShortcutPrefs);
}

/** Settings › Keyboard shortcuts (also when Settings is the page already: its category follows the address). */
export function openShortcutSettings(go: (to: string) => void) {
  go("/settings?tab=shortcuts");
  dispatchEvent(new PopStateEvent("popstate"));
}
