import { loadFontFaces, loadSerifFontFaces } from "./font-faces";
import { fontPreference } from "./font-preference";
import { startFontSync } from "./font-sync";

const CHAT_ROUTE_RE = /^(?:$|persona(?:\/|$)|s\/|t\/)/;

/** Prefetches post-paint chat chunks on idle for chat routes only, respecting Data Saver and deduplicating by href. */
export function warmPrefetch(files?: readonly string[]): void {
  const list = files ?? (window as { __personaWarm?: readonly string[] }).__personaWarm;
  if (!list?.length) return;
  const conn = (navigator as { connection?: { saveData?: boolean } }).connection;
  if (conn?.saveData) return;
  const path = location.pathname.slice(new URL(document.baseURI).pathname.length);
  if (!CHAT_ROUTE_RE.test(path)) return;
  const existing = document.querySelectorAll<HTMLLinkElement>('link[rel="modulepreload"]');
  for (const file of list) {
    const href = new URL(`./${file}`, document.baseURI).href;
    let found = false;
    for (let i = 0; i < existing.length; i++) {
      if (existing[i].href === href) {
        found = true;
        break;
      }
    }
    if (found) continue;
    const link = document.createElement("link");
    link.rel = "modulepreload";
    link.crossOrigin = "";
    link.href = href;
    document.head.appendChild(link);
  }
}

// Vite may share this chunk with Settings. Wait for the after-paint signal even if Settings loaded it first.
addEventListener("persona-font-startup", () => {
  void loadFontFaces();
  if (fontPreference().sans.preset === "serif") void loadSerifFontFaces();
  startFontSync();
  const ric = (window as { requestIdleCallback?: (cb: () => void, opts?: { timeout: number }) => number }).requestIdleCallback;
  if (typeof ric === "function") ric(() => warmPrefetch(), { timeout: 1500 });
  else setTimeout(() => warmPrefetch(), 150);
}, { once: true });
