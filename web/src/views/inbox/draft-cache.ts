interface CredentialApi {
  credentialOwner?: () => string;
  onCredentialChange?: (listener: (owner: string) => void) => () => void;
  subscribeCredentialOwner?: (listener: () => void) => () => void;
}

const TOKEN_KEY = "persona.token";
const EPOCH_KEY = "persona.credentialEpoch";
const VIEW_TOKEN_KEY = "persona.viewToken";

let boundApi: CredentialApi | null = null;
let binding: Promise<void> | null = null;
let observedOwner = "";
let observedStorage: string | null = null;

function readApiFn<T extends (...args: never[]) => unknown>(mod: Record<string, unknown>, name: string): T | undefined {
  try {
    const fn = mod[name];
    return typeof fn === "function" ? (fn as T) : undefined;
  } catch {
    return undefined;
  }
}

function readCredentialOwner(api: CredentialApi | null): string {
  if (!api?.credentialOwner) return "";
  try {
    return api.credentialOwner();
  } catch {
    return "";
  }
}

function readStorageSnapshot(): string {
  let token = "";
  let epoch = "";
  let viewToken = "";
  try {
    if (typeof localStorage !== "undefined") {
      token = localStorage.getItem(TOKEN_KEY) ?? "";
      epoch = localStorage.getItem(EPOCH_KEY) ?? "";
    }
  } catch {
    // Blocked localStorage falls back to in-memory credentialOwner tracking once bound.
  }
  try {
    if (typeof sessionStorage !== "undefined") {
      viewToken = sessionStorage.getItem(VIEW_TOKEN_KEY) ?? "";
    }
  } catch {
    // Blocked sessionStorage falls back to in-memory credentialOwner tracking once bound.
  }
  return `${token}\0${epoch}\0${viewToken}`;
}

function handleCredentialChange(owner?: string): void {
  const next = owner || readCredentialOwner(boundApi);
  if (next) {
    if (next === observedOwner) return;
    observedOwner = next;
  }
  observedStorage = readStorageSnapshot();
  generatedReplies.clear();
}

function ensureCredentialSubscription(): void {
  if (boundApi || binding) return;
  if (observedStorage === null) observedStorage = readStorageSnapshot();
  let fallbackStorage: (() => void) | undefined;
  if (typeof window !== "undefined") {
    fallbackStorage = () => {
      if (boundApi) return;
      const snap = readStorageSnapshot();
      if (observedStorage !== null && snap !== observedStorage) {
        observedStorage = snap;
        generatedReplies.clear();
      }
    };
    window.addEventListener("storage", fallbackStorage);
  }
  binding = import("../../lib/api")
    .then((raw) => {
      const mod = raw as unknown as Record<string, unknown>;
      const api: CredentialApi = {
        credentialOwner: readApiFn(mod, "credentialOwner"),
        onCredentialChange: readApiFn(mod, "onCredentialChange"),
        subscribeCredentialOwner: readApiFn(mod, "subscribeCredentialOwner"),
      };
      boundApi = api;
      const currentStorage = readStorageSnapshot();
      if (observedStorage !== null && currentStorage !== observedStorage) {
        generatedReplies.clear();
      }
      observedStorage = currentStorage;
      // Anchor the current credential owner before subscribing so an initial cold-start
      // credentialOwner() read never triggers a false clear.
      observedOwner = readCredentialOwner(api);
      let subscribed = false;
      if (typeof window !== "undefined" && api.subscribeCredentialOwner) {
        try {
          api.subscribeCredentialOwner(() => handleCredentialChange());
          subscribed = true;
        } catch {
          // Fall back to onCredentialChange if subscribeCredentialOwner throws in a partial mock.
        }
      }
      if (!subscribed && api.onCredentialChange) {
        try {
          api.onCredentialChange(handleCredentialChange);
        } catch {
          // Partial ../../lib/api test mocks may omit credential subscription hooks.
        }
      }
    })
    .catch(() => {
      binding = null;
    })
    .finally(() => {
      if (fallbackStorage && typeof window !== "undefined") {
        window.removeEventListener("storage", fallbackStorage);
      }
    });
}

class CredentialScopedDraftCache extends Map<string, string> {
  private syncOwner(): void {
    ensureCredentialSubscription();
    if (boundApi) {
      const next = readCredentialOwner(boundApi);
      if (next && next !== observedOwner) {
        observedOwner = next;
        observedStorage = readStorageSnapshot();
        super.clear();
      }
      return;
    }
    const snap = readStorageSnapshot();
    if (observedStorage === null) {
      observedStorage = snap;
      return;
    }
    if (snap !== observedStorage) {
      observedStorage = snap;
      super.clear();
    }
  }

  override get size(): number {
    this.syncOwner();
    return super.size;
  }

  override get(key: string): string | undefined {
    this.syncOwner();
    return super.get(key);
  }

  override has(key: string): boolean {
    this.syncOwner();
    return super.has(key);
  }

  override set(key: string, value: string): this {
    this.syncOwner();
    return super.set(key, value);
  }

  override delete(key: string): boolean {
    this.syncOwner();
    return super.delete(key);
  }

  override entries() {
    this.syncOwner();
    return super.entries();
  }

  override keys() {
    this.syncOwner();
    return super.keys();
  }

  override values() {
    this.syncOwner();
    return super.values();
  }

  override forEach(callbackfn: (value: string, key: string, map: Map<string, string>) => void, thisArg?: unknown): void {
    this.syncOwner();
    super.forEach(callbackfn, thisArg);
  }

  override [Symbol.iterator]() {
    this.syncOwner();
    return super[Symbol.iterator]();
  }
}

/** Untouched automatic generations, kept only so closing and reopening the editor does not draft again. Unlike
 *  unsentReplies these never overlay a newer AI draft on its card, and never mark that card as edited. */
export const generatedReplies: Map<string, string> = new CredentialScopedDraftCache();

// In production, subscribe eagerly as soon as the lazy Inbox chunk loads.
// Under Vitest, draft-cache.test-setup.ts imports this module in setupFiles before each
// test file's vi.mock() runs, so defer binding until the cache is first accessed.
if (import.meta.env.MODE !== "test") {
  ensureCredentialSubscription();
}
