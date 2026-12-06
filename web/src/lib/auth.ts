import { storedCredentials } from "./compatibility";
import { api, ApiError, clearTemporaryViewToken, isViewLinkToken, setPairedToken, setTemporaryViewToken, setToken } from "./api";
import { formatDate, t } from "../i18n";

export { isViewLinkToken };

function browserName() {
  const ua = navigator.userAgent;
  const b = /Edg\//.test(ua) ? "Edge" : /Chrome\//.test(ua) ? "Chrome" : /Firefox\//.test(ua) ? "Firefox" : /Safari\//.test(ua) ? "Safari" : t("lib-auth.browser");
  const os = /Mac OS X/.test(ua) ? "Mac" : /Windows/.test(ua) ? "Windows" : /Linux/.test(ua) ? "Linux" : "";
  return [b, os].filter(Boolean).join(" · ");
}

/** The id of a device token this browser signed out of without the hub revoking it (lib/disconnect.ts): the next
 *  sign-in here names it in `replaces`, so the hub takes it off then. */
export const UNREVOKED_KEY = "persona.unrevokedTokenId";

export const unrevokedTokenId = (): string => {
  try {
    return localStorage.getItem(UNREVOKED_KEY) ?? "";
  } catch {
    return "";
  }
};

export function keepUnrevoked(id: string) {
  try {
    localStorage.setItem(UNREVOKED_KEY, id);
  } catch {
    // blocked or full storage must not interrupt sign-out
  }
}

export function forgetUnrevoked() {
  try {
    if (localStorage.getItem(UNREVOKED_KEY) !== null) localStorage.removeItem(UNREVOKED_KEY);
  } catch {
    // blocked storage must not interrupt sign-in
  }
}

/** The name this browser's device token goes by on the hub, with the day it signed in: two browsers of the same kind
 *  (or one browser on two days) can be told apart in Settings › Devices. */
export function deviceName(now: Date = new Date()) {
  return t("lib-auth.device_name_dated", { browser: browserName(), date: formatDate(now, { month: "short", day: "numeric" }) });
}

// pairToken turns what was pasted on the login page into the token to try: a bare token (the hub's, `jp_…`, `jd_…`)
// as it is, or the token from `?token=…` or `#token=…` in a link. For app pairing links, `url`, `alt` and `via`
// are routing hints for native clients. Browser sign-in sends the extracted token to the hub serving this page.
// Anything else comes back trimmed for the hub to validate.
export function pairToken(input: string): string {
  const t = input.trim();
  if (!/^[a-z][a-z0-9+.-]*:/i.test(t)) return t;
  let u: URL;
  try {
    u = new URL(t);
  } catch {
    return t;
  }
  // URLSearchParams undoes the percent-encoding
  const token = u.searchParams.get("token")?.trim() || new URLSearchParams(u.hash.replace(/^#/, "")).get("token")?.trim();
  return token || t;
}

// Pair with the hub's token (`personad hub pair --legacy` prints it), the app's pairing link, or a device token
// (pairToken). The pairing token is checked, then traded for this browser's own one right away (docs/protocol/protocol.md
// "Authentication"), so it can be revoked on its own and the hub's token is not kept here. The credential this browser had
// before (its id is kept when the hub turned the token down) goes in "replaces", and the hub takes it off: signing in
// again keeps one device for this browser; so does one it signed out of without the hub revoking it (UNREVOKED_KEY).
// Throws what the hub said (ApiError) when the token is wrong.
export async function pair(input: string): Promise<void> {
  const t = pairToken(input);
  await api("/machines", { token: t });
  let use = t;
  let tokenId: string | undefined;
  if (!t.startsWith("jd_")) {
    try {
      const replaces = storedCredentials().tokenId || unrevokedTokenId();
      const json = { name: deviceName(), kind: "web", ...(replaces ? { replaces } : {}) };
      const r = await api<{ token: string; id: string }>("/auth/tokens", { method: "POST", json, token: t });
      use = r.token;
      tokenId = r.id;
      forgetUnrevoked(); // the hub has had its one chance at it
    } catch (err) {
      // Only an old hub without the endpoint can keep the original credential.
      // A rejected or failed exchange must not persist a spent code or the hub's master key.
      if (!(err instanceof ApiError) || err.status !== 404) throw err;
    }
  }
  if (tokenId === undefined) setPairedToken(use);
  else setPairedToken(use, tokenId);
}

/** Validate a short-lived read-only view link token (`jv_...`) and keep it only for the current tab session without
 *  exchanging for a permanent device credential or writing to localStorage. */
export async function enterTemporaryView(input: string): Promise<void> {
  const t = pairToken(input);
  if (!isViewLinkToken(t)) throw new ApiError(401, "invalid token", { code: "invalid_token" });
  await api("/machines", { token: t });
  setTemporaryViewToken(t);
}

/** Resolve a token extracted from the page URL (`#token=…` / `?token=…`).
 *  Keeps an already-valid persistent credential intact; when a stale persistent credential is rejected
 *  and a `jv_` view link is opened, clears the rejected persistent credential so it cannot shadow
 *  the temporary view token in `getToken()`. */
export async function openLinkedToken(token: string): Promise<void> {
  const viewLink = isViewLinkToken(token);
  const persistent = storedCredentials().token;
  let persistentRejected = false;
  if (persistent) {
    try {
      await api("/machines", { token: persistent });
      return;
    } catch (err) {
      persistentRejected = err instanceof ApiError && (err.status === 401 || err.status === 403);
    }
  }
  if (!viewLink) {
    await pair(token);
    return;
  }
  if (persistentRejected) setToken("");
  await enterTemporaryView(token);
  if (storedCredentials().token) {
    // Persistent check failed with a non-401/403 error while the hub accepted the view link:
    // re-check the persistent token before clearing it so a transient glitch never discards a
    // valid sign-in, while a persistently unusable credential cannot shadow the validated view token.
    try {
      await api("/machines", { token: persistent });
      clearTemporaryViewToken();
    } catch {
      setToken("");
      setTemporaryViewToken(pairToken(token));
    }
  }
}

// takeToken finds a token in a link (`?token=…`, or `#token=…`, which never reaches the server) and returns it with
// the link it came in minus the token, to put in the address bar at once: the token stays out of history and
// bookmarks of the page, and out of anything copied from the address bar.
export function takeToken(href: string): { token: string; rest: string } | null {
  const u = new URL(href);
  let token = u.searchParams.get("token")?.trim() ?? "";
  u.searchParams.delete("token");
  const hash = new URLSearchParams(u.hash.replace(/^#/, ""));
  if (hash.has("token")) {
    token ||= hash.get("token")?.trim() ?? "";
    hash.delete("token");
    const h = hash.toString();
    u.hash = h ? "#" + h : "";
  }
  if (!token && !href.includes("token=")) return null;
  return { token, rest: u.pathname + u.search + u.hash };
}
