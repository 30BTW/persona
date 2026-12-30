import { safeWebURL } from "./format";
import type { DesktopBridge } from "./desktop-types";

export type DesktopOpenExternalResult = { ok: true } | { ok: false; error: "invalid" | "denied" | "unavailable" | "failed" };

/**
 * Opens an http(s) URL in the Electron system browser through the validated additive bridge. Remote-machine routing
 * never uses this method: it always calls the hub's machine open-url API.
 */
export async function openInLocalBrowser(url: string): Promise<DesktopOpenExternalResult> {
  const safe = safeWebURL(url);
  const bridge: DesktopBridge | undefined = typeof window !== "undefined" ? window.personaDesktop : undefined;
  if (!safe || !bridge?.openExternalURL) return { ok: false, error: safe ? "unavailable" : "invalid" };
  try {
    const result = await bridge.openExternalURL(safe);
    if (result?.ok) return { ok: true };
    return { ok: false, error: result?.error ?? "failed" };
  } catch {
    return { ok: false, error: "failed" };
  }
}
