import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useState, type ReactNode } from "react";
import { useDeclaredResult } from "../lib/extension-declared";
import { allowedTheme, extensionThemeTokens, scopedThemeCSS, themeKey, type ExtensionTheme } from "./extension-theme";
import { setExtensionThemeActive } from "./look";
import { tone } from "./tone";

const KEY = "persona.extension-theme";
const AVAILABILITY_CHECK_MS = 30_000;
export interface PaletteState { available: ExtensionTheme[]; selected: string; select: (id: string) => void; want: () => void }
export const PaletteContext = createContext<PaletteState>({ available: [], selected: "", select: () => {}, want: () => {} });

export function ExtensionThemeProvider({ children }: { children: ReactNode }) {
  const [selected, setSelected] = useState(() => {
    try { return typeof localStorage === "undefined" ? "" : localStorage.getItem(KEY) ?? ""; } catch { return ""; }
  });
  const [wanted, setWanted] = useState(false);
  const want = useCallback(() => setWanted(true), []);
  const result = useDeclaredResult<ExtensionTheme>("themes", "themes", selected ? AVAILABILITY_CHECK_MS : 0, { skip: !wanted && !selected });
  const available = useMemo(() => result.items.filter(allowedTheme), [result.items]);
  const select = (id: string) => {
    if (id && !available.some((t) => themeKey(t) === id)) return;
    try {
      if (id) localStorage.setItem(KEY, id); else localStorage.removeItem(KEY);
    } catch { /* storage blocked or full: keep selection for this page only */ }
    setSelected(id);
  };
  useEffect(() => {
    if (result.loaded && selected && !available.some((t) => themeKey(t) === selected)) select("");
  }, [result.loaded, selected, available]);
  const current = available.find((t) => themeKey(t) === selected);
  useLayoutEffect(() => {
    if (!current) return;
    const root = document.documentElement;
    const tokens = { light: extensionThemeTokens(current, "light"), dark: extensionThemeTokens(current, "dark") };
    const keys = new Set([...Object.keys(tokens.light), ...Object.keys(tokens.dark)]);
    const before = [...keys].map((key) => ({ key, value: root.style.getPropertyValue(key), priority: root.style.getPropertyPriority(key) }));
    const restore = () => before.forEach(({ key, value, priority }) => value ? root.style.setProperty(key, value, priority) : root.style.removeProperty(key));
    const apply = () => {
      restore();
      const scheme = root.classList.contains("dark") ? "dark" : "light";
      const page = extensionThemeTokens(current, scheme, tone(scheme));
      Object.entries(page).forEach(([key, value]) => root.style.setProperty(key, value));
      root.dataset.extensionTheme = themeKey(current);
    };
    apply();
    // the terminal's own scheme (its Appearance) reads the theme's colors of that scheme
    const scoped = document.createElement("style");
    scoped.textContent = scopedThemeCSS(tokens);
    document.head.appendChild(scoped);
    setExtensionThemeActive(true);
    const observer = new MutationObserver(apply);
    observer.observe(root, { attributes: true, attributeFilter: ["class", "data-light-theme", "data-dark-theme"] });
    return () => { observer.disconnect(); restore(); scoped.remove(); delete root.dataset.extensionTheme; setExtensionThemeActive(false); };
  }, [current]);
  return <PaletteContext.Provider value={{ available, selected, select, want }}>{children}</PaletteContext.Provider>;
}

/** The extension theme painting over the page now, if any ("Theme color" says so: its colors are under it, ui/look.ts). */
export function useActiveExtensionTheme(): ExtensionTheme | undefined {
  const { available, selected } = useContext(PaletteContext);
  return selected ? available.find((th) => themeKey(th) === selected) : undefined;
}
