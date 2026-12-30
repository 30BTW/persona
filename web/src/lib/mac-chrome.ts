import { useLayoutEffect, useSyncExternalStore } from "react";
import type { DesktopWindowChrome } from "./desktop-types";

export const DEFAULT_MAC_CHROME: DesktopWindowChrome = { unifiedTitlebar: false, fullScreen: false, focused: true };

const readChrome = (): DesktopWindowChrome =>
  (typeof window !== "undefined" ? window.personaDesktop?.windowChrome?.() : undefined) ?? DEFAULT_MAC_CHROME;

const sameChrome = (a: DesktopWindowChrome, b: DesktopWindowChrome): boolean =>
  a.unifiedTitlebar === b.unifiedTitlebar && a.fullScreen === b.fullScreen && a.focused === b.focused;

let bridgeRef: unknown = typeof window !== "undefined" ? window.personaDesktop : undefined;
let currentChrome: DesktopWindowChrome = readChrome();
const listeners = new Set<() => void>();
let detachBridge: (() => void) | undefined;

function syncBridge(): void {
  const bridge = typeof window !== "undefined" ? window.personaDesktop : undefined;
  if (bridge === bridgeRef) return;
  bridgeRef = bridge;
  const next = readChrome();
  if (!sameChrome(currentChrome, next)) currentChrome = next;
}

function getSnapshot(): DesktopWindowChrome {
  syncBridge();
  return currentChrome;
}

function subscribe(listener: () => void): () => void {
  syncBridge();
  listeners.add(listener);
  if (!detachBridge && typeof window !== "undefined") {
    detachBridge = window.personaDesktop?.onWindowChromeChange?.((next: DesktopWindowChrome) => {
      if (sameChrome(currentChrome, next)) return;
      currentChrome = next;
      listeners.forEach((f) => f());
    });
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && detachBridge) {
      detachBridge();
      detachBridge = undefined;
    }
  };
}

/** Subscribes to macOS unified-titlebar chrome state; returns browser-safe defaults outside macOS desktop. */
export const useMacChrome = (): DesktopWindowChrome => useSyncExternalStore(subscribe, getSnapshot, () => DEFAULT_MAC_CHROME);

/** A shell's `data-mac-chrome` (styles.css): the window under the unified titlebar, or in full screen; absent outside it. */
export const macChromeMode = (chrome: DesktopWindowChrome): "windowed" | "fullscreen" | undefined =>
  chrome.unifiedTitlebar ? (chrome.fullScreen ? "fullscreen" : "windowed") : undefined;

const getModeSnapshot = () => macChromeMode(getSnapshot());

/** Subscribes only to `"windowed" | "fullscreen" | undefined` so window focus/blur churn never re-renders the shell. */
export const useMacChromeMode = (): "windowed" | "fullscreen" | undefined =>
  useSyncExternalStore(subscribe, getModeSnapshot, () => undefined);

/** The mode for the shell itself (the app's, Hub Admin's): while windowed and shown, <html> has `data-mac-windowed`
 *  too, for the overlays outside the shell (styles.css). */
export function useShellChromeMode(): "windowed" | "fullscreen" | undefined {
  const mode = useMacChromeMode();
  useLayoutEffect(() => {
    if (mode !== "windowed") return;
    const root = document.documentElement;
    root.toggleAttribute("data-mac-windowed", true);
    return () => void root.toggleAttribute("data-mac-windowed", false);
  }, [mode]);
  return mode;
}

/** Height of the macOS unified titlebar strip (styles.css: the sidebar's drag strip, the main header's 45 px): the
 *  traffic lights draw over it and Electron treats it as the window's drag area whatever is stacked above it. */
export const MAC_TITLEBAR_PX = 44;

/** How far from the window's top a floating overlay keeps its top edge clear: the titlebar strip while windowed under
 *  the unified titlebar, nothing elsewhere (browser, full screen, other platforms). */
export const macTitlebarInset = (mode: "windowed" | "fullscreen" | undefined): number => (mode === "windowed" ? MAC_TITLEBAR_PX : 0);

/** The titlebar inset now, for placement code that runs outside React's render (a menu measuring itself). */
export const currentMacTitlebarInset = (): number => macTitlebarInset(getModeSnapshot());

/** The titlebar inset, re-rendering when the window enters or leaves full screen. */
export const useMacTitlebarInset = (): number => macTitlebarInset(useMacChromeMode());

// The bay holds the traffic lights' left gutter plus the divider, collapse toggle, Back/Forward arrows and search
// (about 215 px from the window's left edge). The cutout anchor is that slot width plus breathing room, and the
// maximum covers the hidden-sidebar state (no rail under the bay).
const BAY_ANCHOR_X = 224;
const BAY_CUTOUT_MAX = 222;
const BAY_RAMP_BX = 24;

/** Cutout depth `bx` for the macOS 44 px control bay as a function of the live sidebar width in px. */
export function sidebarBayCutout(sidebarWidth: number): number {
  return Math.min(BAY_CUTOUT_MAX, Math.max(0, Math.round(BAY_ANCHOR_X - sidebarWidth)));
}

/** Matching `<main>` top header left padding (px) ahead of a bay cutout `bx`. */
export function macHeaderInset(bx: number): number {
  if (bx <= 0) return 16;
  return Math.round(16 + Math.min(1, bx / BAY_RAMP_BX) * 18 + bx);
}
