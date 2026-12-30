// Clear per-account browser storage entries that live outside the feed cache and auth credentials on sign-out.
// Imported only from the lazy disconnect flow so first-screen bundles stay unchanged.

const PRIVATE_LOCAL_PREFIXES = ["draft:", "quote:", "persona.cardDraft.v1:"] as const;
const PRIVATE_LOCAL_KEYS = ["persona.ownSendsRestored"] as const;
const PRIVATE_SESSION_KEYS = ["persona.ownSends"] as const;

function readStorage(getStore: () => Storage | null): Storage | null {
  try {
    return getStore();
  } catch {
    return null;
  }
}

function isPrivateLocalKey(key: string): boolean {
  return PRIVATE_LOCAL_PREFIXES.some((prefix) => key.startsWith(prefix));
}

function removeKeySafely(storage: Storage, key: string): void {
  try {
    storage.removeItem(key);
  } catch {
    // Storage errors on one key must not block cleaning remaining keys or signing out.
  }
}

function snapshotPrivateLocalKeys(storage: Storage): string[] {
  const keys = new Set<string>(PRIVATE_LOCAL_KEYS);
  let length = 0;
  try {
    length = typeof storage.length === "number" && Number.isFinite(storage.length) ? storage.length : 0;
  } catch {
    length = 0;
  }
  if (typeof storage.key === "function") {
    for (let i = 0; i < length; i++) {
      let key: string | null = null;
      try {
        key = storage.key(i);
      } catch {
        continue;
      }
      if (typeof key === "string" && isPrivateLocalKey(key)) {
        keys.add(key);
      }
    }
  }
  return [...keys];
}

/** Synchronously removes unsent drafts, quotes, and tab send history before leaving the signed-in session. */
export function clearPrivateBrowserStorage(): void {
  const local = readStorage(() => (typeof localStorage === "undefined" ? null : localStorage));
  if (local) {
    // Snapshot matching keys before removing any entry so live index shifts cannot skip adjacent keys.
    for (const key of snapshotPrivateLocalKeys(local)) {
      removeKeySafely(local, key);
    }
  }

  const session = readStorage(() => (typeof sessionStorage === "undefined" ? null : sessionStorage));
  if (session) {
    for (const key of PRIVATE_SESSION_KEYS) {
      removeKeySafely(session, key);
    }
  }
}
