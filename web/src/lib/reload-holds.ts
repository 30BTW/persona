// What holds this page's own reloads (lib/new-version.ts, "New versions" in docs/web/web.md), apart from the checks that
// reload it: a chat's transcript holds the reload while a reply streams, so this is on the first screen, and the checks
// load after it.

const holds = new Map<symbol, () => string>();

/** Holds this page's own reloads (a new build's, a language another tab picked) while something live would be lost,
 *  `why` saying so in the update's toast; returns the release. The newest hold's words are shown. */
export function holdReload(why: () => string): () => void {
  const key = Symbol("hold");
  holds.set(key, why);
  return () => void holds.delete(key);
}

/** The newest hold's words, none without a hold. */
export function reloadHeld(): string | undefined {
  const last = [...holds.values()].at(-1);
  return last?.();
}
