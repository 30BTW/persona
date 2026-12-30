import { BASE } from "./base";

// Persistent, bounded delivery for unauthenticated web diagnostics. Entries stay in browser storage until the hub
// acknowledges them; permanent client rejections are dropped so one bad entry cannot block the queue forever.

export const WEB_BOOT_ERROR_ENDPOINT = `${BASE}/api/v1/web-boot-errors`;
export const WEB_REPORT_QUEUE_STORAGE_KEY = "persona.web.boot-report-queue.v1";
export const WEB_REPORT_QUEUE_MAX_ENTRIES = 20;
export const WEB_REPORT_MAX_PAYLOAD_BYTES = 7 * 1024;

const RETRY_DELAY_MS = 15_000;
const PERMANENT_CLIENT_STATUS = new Set([400, 413, 415]);

export type DiagnosticPayload = Record<string, unknown>;

export interface PendingDiagnostic {
  id: string;
  dedupeKey: string;
  queuedAt: number;
  payload: DiagnosticPayload;
}

interface storedQueue {
  version: 1;
  entries: PendingDiagnostic[];
}

export interface DiagnosticReportQueueOptions {
  storage?: Storage | null;
  fetchImpl?: typeof fetch;
  now?: () => number;
  retryDelayMs?: number;
  maxEntries?: number;
}

function browserStorage(): Storage | null {
  try {
    return globalThis.localStorage ?? null;
  } catch {
    return null;
  }
}

function browserFetch(): typeof fetch | undefined {
  try {
    return globalThis.fetch?.bind(globalThis);
  } catch {
    return undefined;
  }
}

function payloadBytes(json: string): number {
  try {
    return new TextEncoder().encode(json).byteLength;
  } catch {
    return json.length;
  }
}

function isPlainPayload(value: unknown): value is DiagnosticPayload {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const prototype = Object.getPrototypeOf(value);
  return prototype === Object.prototype || prototype === null;
}

function validEntry(value: unknown): value is PendingDiagnostic {
  if (!value || typeof value !== "object") return false;
  const entry = value as Partial<PendingDiagnostic>;
  if (typeof entry.id !== "string" || !entry.id || typeof entry.dedupeKey !== "string" || !entry.dedupeKey) return false;
  if (typeof entry.queuedAt !== "number" || !Number.isFinite(entry.queuedAt)) return false;
  if (!isPlainPayload(entry.payload)) return false;
  try {
    return payloadBytes(JSON.stringify(entry.payload)) <= WEB_REPORT_MAX_PAYLOAD_BYTES;
  } catch {
    return false;
  }
}

function mergeEntries(maxEntries: number, ...lists: PendingDiagnostic[][]): PendingDiagnostic[] {
  const byIdentity = new Map<string, PendingDiagnostic>();
  const byDedupe = new Map<string, PendingDiagnostic>();
  for (const list of lists) {
    for (const entry of list) {
      if (byIdentity.has(entry.id) || byDedupe.has(entry.dedupeKey)) continue;
      byIdentity.set(entry.id, entry);
      byDedupe.set(entry.dedupeKey, entry);
    }
  }
  return [...byIdentity.values()].slice(-maxEntries);
}

export class DiagnosticReportQueue {
  private readonly storage: Storage | null;
  private readonly fetchImpl: typeof fetch | undefined;
  private readonly now: () => number;
  private readonly retryDelayMs: number;
  private readonly maxEntries: number;
  private pending: PendingDiagnostic[] = [];
  private inFlight: Promise<void> | null = null;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private nextID = 1;
  private disposed = false;

  constructor(options: DiagnosticReportQueueOptions = {}) {
    this.storage = options.storage === undefined ? browserStorage() : options.storage;
    this.fetchImpl = options.fetchImpl === undefined ? browserFetch() : options.fetchImpl;
    this.now = options.now ?? (() => Date.now());
    this.retryDelayMs = options.retryDelayMs ?? RETRY_DELAY_MS;
    this.maxEntries = Math.max(1, options.maxEntries ?? WEB_REPORT_QUEUE_MAX_ENTRIES);
    this.pending = this.readStored() ?? [];
  }

  get size(): number {
    return this.pending.length;
  }

  private newID(): string {
    try {
      if (globalThis.crypto?.randomUUID) return globalThis.crypto.randomUUID();
    } catch {
      // Fall through to the time/random form.
    }
    return `${this.now().toString(36)}-${this.nextID++}-${Math.random().toString(36).slice(2, 10)}`;
  }

  /** Adds one report unless the same dedupe key is already pending, then attempts delivery. */
  enqueue(payload: DiagnosticPayload, dedupeKey?: string): boolean {
    if (this.disposed) return false;
    const json = JSON.stringify(payload);
    if (payloadBytes(json) > WEB_REPORT_MAX_PAYLOAD_BYTES) return false;
    this.refreshFromStorage();
    const key = dedupeKey ?? json;
    if (this.pending.some((entry) => entry.dedupeKey === key)) return false;

    this.pending.push({
      id: this.newID(),
      dedupeKey: key,
      queuedAt: this.now(),
      payload,
    });
    this.pending = mergeEntries(this.maxEntries, this.pending);
    this.persist();
    void this.flush();
    return true;
  }

  /** Sends entries in order. Transient failures retain the current entry; permanent 4xx entries are discarded. */
  flush(): Promise<void> {
    if (this.disposed) return Promise.resolve();
    if (this.inFlight) return this.inFlight;
    this.inFlight = this.sendAll().finally(() => {
      this.inFlight = null;
    });
    return this.inFlight;
  }

  dispose(): void {
    this.disposed = true;
    this.clearRetry();
  }

  private async sendAll(): Promise<void> {
    this.clearRetry();
    while (!this.disposed) {
      this.refreshFromStorage();
      const entry = this.pending[0];
      if (!entry) return;
      if (!this.fetchImpl) {
        this.scheduleRetry();
        return;
      }
      let status = 0;
      try {
        const response = await this.fetchImpl(WEB_BOOT_ERROR_ENDPOINT, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(entry.payload),
          credentials: "same-origin",
          cache: "no-store",
          redirect: "error",
          keepalive: true,
        });
        status = response.status;
        if (response.ok) {
          if (this.disposed) return;
          this.pending = this.pending.filter((candidate) => candidate.id !== entry.id);
          this.persist(entry.id);
          continue;
        }
      } catch {
        status = 0;
      }
      if (this.disposed) return;
      if (PERMANENT_CLIENT_STATUS.has(status)) {
        this.pending = this.pending.filter((candidate) => candidate.id !== entry.id);
        this.persist(entry.id);
        continue;
      }
      this.scheduleRetry();
      return;
    }
  }

  private scheduleRetry(): void {
    if (this.disposed || this.retryTimer !== null || this.pending.length === 0) return;
    this.retryTimer = setTimeout(() => {
      this.retryTimer = null;
      void this.flush();
    }, this.retryDelayMs);
  }

  private clearRetry(): void {
    if (this.retryTimer !== null) {
      clearTimeout(this.retryTimer);
      this.retryTimer = null;
    }
  }

  private refreshFromStorage(): void {
    const stored = this.readStored();
    if (stored === null) return;
    this.pending = mergeEntries(this.maxEntries, stored, this.pending);
  }

  /** Returns null when storage cannot be read; an empty array means no valid pending entries. */
  private readStored(): PendingDiagnostic[] | null {
    if (!this.storage) return null;
    try {
      const raw = this.storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY);
      if (!raw) return [];
      const parsed = JSON.parse(raw) as Partial<storedQueue>;
      if (parsed?.version !== 1 || !Array.isArray(parsed.entries)) return [];
      return parsed.entries.filter(validEntry).slice(-this.maxEntries);
    } catch {
      return [];
    }
  }

  /** Re-reads before every write so another tab's additions are not overwritten. */
  private persist(removedID?: string): void {
    if (!this.storage) return;
    const stored = this.readStored() ?? [];
    const withoutRemoved = (entry: PendingDiagnostic) => entry.id !== removedID;
    const merged = mergeEntries(
      this.maxEntries,
      stored.filter(withoutRemoved),
      this.pending.filter(withoutRemoved),
    );
    this.pending = merged;
    try {
      const value: storedQueue = { version: 1, entries: merged };
      this.storage.setItem(WEB_REPORT_QUEUE_STORAGE_KEY, JSON.stringify(value));
    } catch {
      // Storage can be unavailable or full. In-memory delivery still works for this page.
    }
  }
}

/** Flushes on startup, when the network returns, in another tab, and when the page becomes visible. */
export function startDiagnosticReportQueue(queue: DiagnosticReportQueue): () => void {
  if (typeof window === "undefined") return () => {};
  const online = () => void queue.flush();
  const visible = () => {
    if (document.visibilityState === "visible") void queue.flush();
  };
  const storage = (event: StorageEvent) => {
    if (event.key === WEB_REPORT_QUEUE_STORAGE_KEY) void queue.flush();
  };
  const pageHide = () => void queue.flush();
  window.addEventListener("online", online);
  window.addEventListener("storage", storage);
  document.addEventListener("visibilitychange", visible);
  window.addEventListener("pagehide", pageHide);
  void queue.flush();
  return () => {
    window.removeEventListener("online", online);
    window.removeEventListener("storage", storage);
    document.removeEventListener("visibilitychange", visible);
    window.removeEventListener("pagehide", pageHide);
    queue.dispose();
  };
}
