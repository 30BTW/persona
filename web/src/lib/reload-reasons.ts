/** Ring of automatic reload reasons (entry + running build only, no user content) so the restart live test can tell
 *  which navigation entry fired (#45541). Never throws: diagnostics must not block the reload itself. */
const RELOAD_REASONS = "persona.reloadReasons";
const RELOAD_REASONS_MAX = 8;

export function recordReloadReason(entry: string, detail?: string): void {
  try {
    let build: string | null = null;
    const src = document.querySelector<HTMLScriptElement>('script[type="module"][src]')?.getAttribute("src") ?? "";
    const m = /\/assets\/([^"?#]+)/.exec(src);
    if (m) build = m[1];
    const raw = sessionStorage.getItem(RELOAD_REASONS);
    const list: Array<{ at: number; entry: string; build: string | null; detail?: string }> = raw
      ? (JSON.parse(raw) as Array<{ at: number; entry: string; build: string | null; detail?: string }>)
      : [];
    list.push({ at: Date.now(), entry, build, ...(detail ? { detail } : {}) });
    sessionStorage.setItem(RELOAD_REASONS, JSON.stringify(list.slice(-RELOAD_REASONS_MAX)));
  } catch {
    // storage unavailable: the reload path still proceeds
  }
}

export function readReloadReasons(): unknown[] {
  try {
    return JSON.parse(sessionStorage.getItem(RELOAD_REASONS) ?? "[]") as unknown[];
  } catch {
    return [];
  }
}
