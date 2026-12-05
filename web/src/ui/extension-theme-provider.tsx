import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useState, type ReactNode } from "react";
import { useDeclaredResult } from "../lib/extension-declared";
import { onDemand } from "../lib/on-demand";
import { safeUiPage } from "../lib/settings/safe-ui";
import { themeKey, type ExtensionTheme } from "./extension-theme";

const KEY = "persona.extension-theme";
const AVAILABILITY_CHECK_MS = 30_000;
const themePainter = onDemand(() => import("./apply-extension-theme"));
export interface PaletteState { available: ExtensionTheme[]; selected: string; select: (id: string) => void; want: () => void }
export const PaletteContext = createContext<PaletteState>({ available: [], selected: "", select: () => {}, want: () => {} });

export function ExtensionThemeProvider({ children }: { children: ReactNode }) {
  const [selected, setSelected] = useState(() => {
    if (safeUiPage) return "";
    try { return typeof localStorage === "undefined" ? "" : localStorage.getItem(KEY) ?? ""; } catch { return ""; }
  });
  const [wanted, setWanted] = useState(false);
  const want = useCallback(() => setWanted(true), []);
  const requested = !safeUiPage && (wanted || !!selected);
  const painter = themePainter.useModule(requested);
  const result = useDeclaredResult<ExtensionTheme>("themes", "themes", selected ? AVAILABILITY_CHECK_MS : 0, { skip: !requested });
  const available = useMemo(() => painter ? result.items.filter(painter.allowedTheme) : [], [painter, result.items]);
  const select = (id: string) => {
    if (id && !available.some((t) => themeKey(t) === id)) return;
    try {
      if (id) localStorage.setItem(KEY, id); else localStorage.removeItem(KEY);
    } catch { /* storage blocked or full: keep selection for this page only */ }
    setSelected(id);
  };
  useEffect(() => {
    if (painter && result.loaded && selected && !available.some((t) => themeKey(t) === selected)) select("");
  }, [painter, result.loaded, selected, available]);
  const current = available.find((t) => themeKey(t) === selected);
  useLayoutEffect(() => current && painter ? painter.applyExtensionTheme(current) : undefined, [current, painter]);
  return <PaletteContext.Provider value={{ available, selected, select, want }}>{children}</PaletteContext.Provider>;
}

/** The extension theme painting over the page now, if any ("Theme color" says so: its colors are under it, ui/look.ts). */
export function useActiveExtensionTheme(): ExtensionTheme | undefined {
  const { available, selected } = useContext(PaletteContext);
  return selected ? available.find((th) => themeKey(th) === selected) : undefined;
}
