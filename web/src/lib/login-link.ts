// Shape check for the sign-in field before any request (UX review G3): a typo or a foreign page is explained on the
// spot instead of being sent to the hub and reported as "link invalid or already used", which is the right message only
// for a link the hub actually rejected. A well-formed Persona sign-in link always carries a `token` parameter
// (`<hub>/#token=jp_…` from Settings › Devices, or `?token=…`); bare credentials (the hub's master key is 48 hex
// chars, device/pairing tokens start `jd_`/`jp_` and are long) are accepted as before.

export type SignInInputCheck =
  | { kind: "ready"; value: string }
  | { kind: "malformed" }
  | { kind: "not_signin_link" };

// A bare credential pasted into the link field: long enough to be a token, no spaces or punctuation beyond _-.
const BARE_TOKEN = /^[A-Za-z0-9_-]{16,}$/;

export function checkSignInInput(raw: string): SignInInputCheck {
  const value = raw.trim();
  if (!value || /\s/.test(value)) return { kind: "malformed" };
  const scheme = /^([a-z][a-z0-9+.-]*):/i.exec(value)?.[1]?.toLowerCase();
  if (!scheme) {
    return BARE_TOKEN.test(value) ? { kind: "ready", value } : { kind: "malformed" };
  }
  // The app-pairing scheme carries its token in the query and pairToken extracts it.
  if (scheme === "persona") return { kind: "ready", value };
  if (scheme !== "http" && scheme !== "https") return { kind: "malformed" };
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return { kind: "malformed" };
  }
  const hashParams = new URLSearchParams(url.hash.replace(/^#/, ""));
  const hasToken = url.searchParams.has("token") || hashParams.has("token");
  return hasToken ? { kind: "ready", value } : { kind: "not_signin_link" };
}
