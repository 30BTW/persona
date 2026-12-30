import { useCallback, useLayoutEffect, useRef, useState } from "react";
import { useEscapeMode, type EscapeMode } from "./shortcuts";

const WINDOW_MS = 1500;

/** Called only for a fresh Escape left over after the focused controls and overlays. */
export function escapeAction(mode: EscapeMode, first: number | null, now: number) {
  if (mode === "off") return "ignore";
  if (mode === "double" && (first === null || now - first >= WINDOW_MS)) return "prompt";
  return "interrupt";
}

/** Keep the deadline local to the pane, including two presses before React paints. */
export function useEscapeInterrupt(mid: string, sid: string, turn: string | undefined, enabled: boolean) {
  const mode = useEscapeMode();
  const first = useRef<number | null>(null);
  const [prompt, setPrompt] = useState(false);
  const timer = useRef(0);
  const reset = useCallback(() => {
    clearTimeout(timer.current);
    first.current = null;
    setPrompt(false);
  }, []);

  useLayoutEffect(() => {
    if (!enabled || mode !== "double") return;
    window.addEventListener("blur", reset, true);
    return () => {
      window.removeEventListener("blur", reset, true);
      reset();
    };
  }, [mid, sid, turn, enabled, mode, reset]);

  const press = useCallback((e: KeyboardEvent) => {
    const now = performance.now();
    const action = escapeAction(mode, first.current, now);
    if (action === "ignore") return false;
    e.preventDefault();
    if (mode === "single") return true;
    reset();
    if (action === "interrupt") return true;
    if (enabled) {
      first.current = now;
      timer.current = window.setTimeout(reset, WINDOW_MS);
      setPrompt(true);
    }
    return false;
  }, [mode, reset, enabled]);
  return { prompt, press };
}
