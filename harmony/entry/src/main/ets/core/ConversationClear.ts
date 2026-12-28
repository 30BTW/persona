/**
 * A transcript and its feed can mount in either order. Relay only an authoritative
 * exclusive transcript floor between readers of the same repository and target.
 * No transcript items, profile objects or UI state are retained after unsubscribe.
 */
type ClearListener = (floor: number) => void;

export function validFeedTime(value: Object | undefined): string {
  return typeof value === 'string' && parseFeedTimeMs(value) > 0 ? value.trim() : '';
}

export function parseFeedTimeMs(value: Object | undefined): number {
  const text = typeof value === 'string' ? value.trim() : '';
  if (!text) return 0;
  const parsed = Date.parse(text.replace(/(\.\d{3})\d+/, '$1'));
  return Number.isFinite(parsed) ? parsed : 0;
}

function parseFractionalNanos(text: string): number {
  const match = /\.(\d+)(?:Z|[+-]\d{2}:?\d{2})?$/i.exec(text);
  if (!match) return 0;
  const padded = (match[1] + '000000000').slice(0, 9);
  return Number.parseInt(padded, 10);
}

export function compareFeedTimes(aValue: Object | undefined, bValue: Object | undefined): number {
  const aText = typeof aValue === 'string' ? aValue.trim() : '';
  const bText = typeof bValue === 'string' ? bValue.trim() : '';
  const aMs = parseFeedTimeMs(aText);
  const bMs = parseFeedTimeMs(bText);
  if (aMs !== bMs) return aMs > bMs ? 1 : -1;
  if (aMs === 0) return 0;
  const aNanos = parseFractionalNanos(aText);
  const bNanos = parseFractionalNanos(bText);
  if (aNanos !== bNanos) return aNanos > bNanos ? 1 : -1;
  return 0;
}

export function wireClearFloor(raw: Record<string, Object>): number | undefined {
  const value = raw['clear_floor_seq'];
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 ? value : undefined;
}

/** A complete default segment can start at a nonzero floor, even when it is empty. */
export function startsAtClearFloor(raw: Record<string, Object>): boolean {
  const floor = wireClearFloor(raw);
  const end = raw['to_seq'];
  const items = raw['items'];
  if (floor === undefined || raw['from_seq'] !== floor || typeof end !== 'number' || !Number.isSafeInteger(end) ||
    end < floor || raw['fallback'] === true || raw['more_after'] === true || raw['has_more'] === true ||
    !Array.isArray(items)) return false;
  if (!items.length) return end === floor;
  return (items as Record<string, Object>[]).every((item: Record<string, Object>): boolean => {
    const seq = item && item['seq'];
    return typeof seq === 'number' && Number.isSafeInteger(seq) && seq > floor && seq <= end;
  });
}

class ClearChannels {
  private readonly recent: Map<string, number> = new Map();
  private readonly active: Map<string, Set<ClearListener>> = new Map();

  floor(key: string): number | undefined { return this.recent.get(key); }

  publish(key: string, seq: number): void {
    const previous = this.recent.get(key);
    if (previous !== undefined && seq <= previous) return;
    this.recent.delete(key);
    this.recent.set(key, seq);
    if (this.recent.size > 24) this.recent.delete(this.recent.keys().next().value as string);
    this.active.get(key)?.forEach((listener: ClearListener): void => listener(seq));
  }

  listen(key: string, listener: ClearListener): () => void {
    const listeners = this.active.get(key) || new Set<ClearListener>();
    listeners.add(listener);
    this.active.set(key, listeners);
    const prior = this.recent.get(key);
    if (prior !== undefined) listener(prior);
    return (): void => {
      listeners.delete(listener);
      if (!listeners.size) this.active.delete(key);
    };
  }
}

const channels: WeakMap<Object, ClearChannels> = new WeakMap();

function forRepository(repository: Object): ClearChannels {
  let cache = channels.get(repository);
  if (!cache) {
    cache = new ClearChannels();
    channels.set(repository, cache);
  }
  return cache;
}

export function publishConversationClear(repository: Object, key: string, raw: Record<string, Object>): void {
  const seq = wireClearFloor(raw);
  if (key && seq !== undefined && raw['fallback'] !== true) forRepository(repository).publish(key, seq);
}

export function publishFeedFloor(repository: Object, key: string, floor: number | undefined): void {
  if (key && floor !== undefined) forRepository(repository).publish(key, floor);
}

export function observeConversationClear(repository: Object, key: string, listener: ClearListener): () => void {
  return forRepository(repository).listen(key, listener);
}

/** Once a generation has cleared, an earlier snapshot cannot replace its transcript on replay. */
export function predatesConversationClear(repository: Object, key: string, raw: Record<string, Object>): boolean {
  const floor = channels.get(repository)?.floor(key);
  if (floor === undefined) return false;
  const seq = wireClearFloor(raw);
  if (seq !== undefined) return seq < floor;
  const end = raw['to_seq'];
  return typeof end === 'number' && (floor > 0 ? end <= floor : end < 0);
}
