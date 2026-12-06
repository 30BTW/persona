import { isPagePrompt, page, type PageParams, type PageResult, type RuntimeItem } from "../../runtime-sdk/index.js";

const MAX_HISTORY_BYTES = 24 * 1024 * 1024;
const MAX_ENTRY_BYTES = 1024 * 1024;
const MAX_ENTRIES = 256;
// A tip is what an unchanged conversation's history ends with (its history token and last seq), kept apart from the
// tails and for every transcript size: a read after the tip of a transcript that has not changed (the Hub probes
// each conversation's tail every 30 s) is answered from it without reading or parsing the transcript again.
const MAX_TIPS = 4096;
const MAX_TIP_BYTES = 16 * 1024;

export interface ColdMappedSnapshot {
  items: RuntimeItem[];
  history: string;
  toSeq: number;
}

export interface ColdHistoryEntry {
  bytes: number;
  tail?: RuntimeItem[];
  complete?: boolean;
  history: string;
  toSeq: number;
  minSeq?: number;
  prefixMaxSeq?: number;
  item?: RuntimeItem;
  [key: string]: unknown;
}

export interface ColdHistoryMetadata {
  history: string;
  toSeq: number;
  [key: string]: unknown;
}

function retainedSize(json: string): number {
  // Include room for parsed objects as well as the serialized payload.
  return 256 + json.length * 3;
}

function countPagePrompts(items: readonly RuntimeItem[]): number {
  let turns = 0;
  for (let i = items.length - 1; i >= 0; i--) {
    const it = items[i];
    if (!it) continue;
    const prev = items[i - 1];
    if (
      it.role === "user" &&
      (it.kind === "text" || it.kind === "image") &&
      !(prev?.role === "user" && (prev?.kind === "text" || prev?.kind === "image") && prev?.seq === it.seq) &&
      isPagePrompt(it)
    ) {
      turns++;
    }
  }
  return turns;
}

export interface ColdHistoryTip {
  history: string;
  toSeq: number;
  lastSeq: number;
  minSeq: number;
  [key: string]: unknown;
}

export interface ColdHistoryCache {
  get(key: string): ColdHistoryEntry | undefined;
  tip(key: string): ColdHistoryTip | undefined;
  saveTip(key: string, entry: ColdHistoryMetadata, mapped: ColdMappedSnapshot): void;
  readonly tips: number;
  saveTail(key: string, entry: ColdHistoryMetadata, mapped: ColdMappedSnapshot): void;
  saveItem(key: string, entry: ColdHistoryMetadata, item: RuntimeItem): void;
  clear(): void;
}

export function createColdHistoryCache(): ColdHistoryCache {
  const entries = new Map<string, ColdHistoryEntry>();
  const tips = new Map<string, ColdHistoryTip>();
  let bytes = 0;

  function remove(key: string): void {
    const entry = entries.get(key);
    if (!entry) return;
    bytes -= entry.bytes;
    entries.delete(key);
  }

  function save(key: string, entry: ColdHistoryEntry): void {
    remove(key);
    while (entries.size >= MAX_ENTRIES || bytes + entry.bytes > MAX_HISTORY_BYTES) {
      const oldest = entries.keys().next();
      if (oldest.done) break;
      remove(oldest.value);
    }
    entries.set(key, entry);
    bytes += entry.bytes;
  }

  return {
    get(key: string): ColdHistoryEntry | undefined {
      const entry = entries.get(key);
      if (entry) {
        entries.delete(key);
        entries.set(key, entry);
      }
      return entry;
    },
    tip(key: string): ColdHistoryTip | undefined {
      const entry = tips.get(key);
      if (entry) {
        tips.delete(key);
        tips.set(key, entry);
      }
      return entry;
    },
    saveTip(key: string, entry: ColdHistoryMetadata, mapped: ColdMappedSnapshot): void {
      let lastSeq = 0;
      let minSeq = Infinity;
      for (const item of mapped.items) {
        if (!item) continue;
        if (item.seq > lastSeq) lastSeq = item.seq;
        if (item.seq < minSeq) minSeq = item.seq;
      }
      const tip: ColdHistoryTip = {
        ...entry,
        history: mapped.history,
        toSeq: mapped.toSeq,
        lastSeq,
        minSeq: Number.isFinite(minSeq) ? minSeq : 1,
      };
      tips.delete(key);
      let size = 0;
      try {
        // The revision is the transcript's shared revision record, held elsewhere too: it is not the tip's own size.
        size = JSON.stringify(tip, (name: string, value: unknown) => (name === "revision" ? undefined : value)).length;
      } catch {
        return;
      }
      if (size > MAX_TIP_BYTES) return;
      while (tips.size >= MAX_TIPS) {
        const oldest = tips.keys().next();
        if (oldest.done) break;
        tips.delete(oldest.value);
      }
      tips.set(key, tip);
    },
    get tips(): number {
      return tips.size;
    },
    saveTail(key: string, entry: ColdHistoryMetadata, mapped: ColdMappedSnapshot): void {
      const { items, history, toSeq } = mapped;
      const tail: RuntimeItem[] = [];
      let first = items.length;
      let entryBytes = 512 + history.length * 2;
      // Keep complete step groups so page() can still honor sequence boundaries.
      while (first > 0 && tail.length <= 500) {
        const lastItem = items[first - 1];
        if (!lastItem) break;
        const seq = lastItem.seq;
        let start = first;
        let groupBytes = 0;
        const group: string[] = [];
        while (start > 0) {
          const candidate = items[start - 1];
          if (!candidate || candidate.seq !== seq) break;
          --start;
          const json = JSON.stringify(candidate);
          groupBytes += retainedSize(json);
          if (entryBytes + groupBytes > MAX_ENTRY_BYTES) break;
          group.push(json);
        }
        if (entryBytes + groupBytes > MAX_ENTRY_BYTES) break;
        for (const json of group) {
          tail.push(JSON.parse(json) as RuntimeItem);
        }
        first = start;
        entryBytes += groupBytes;
      }
      if (tail.length || !first) {
        let minSeq = Infinity;
        let prefixMaxSeq = 0;
        for (let i = 0; i < first; i++) {
          const item = items[i];
          if (!item) continue;
          const s = item.seq;
          if (s < minSeq) minSeq = s;
          if (s > prefixMaxSeq) prefixMaxSeq = s;
        }
        tail.reverse();
        for (const tailItem of tail) {
          if (tailItem.seq < minSeq) minSeq = tailItem.seq;
        }
        save(key, {
          ...entry,
          bytes: entryBytes,
          tail,
          complete: first === 0,
          history,
          toSeq,
          minSeq: Number.isFinite(minSeq) ? minSeq : 0,
          prefixMaxSeq,
        });
      }
    },
    saveItem(key: string, entry: ColdHistoryMetadata, item: RuntimeItem): void {
      const json = JSON.stringify(item);
      const entryBytes = retainedSize(json);
      if (entryBytes <= MAX_ENTRY_BYTES) {
        save(key, { ...entry, bytes: entryBytes, item: JSON.parse(json) as RuntimeItem });
      }
    },
    clear(): void {
      entries.clear();
      tips.clear();
      bytes = 0;
    },
  };
}

export function coldTailPage(
  entry: ColdHistoryEntry | undefined,
  params: PageParams,
): PageResult | undefined {
  if (!entry || !Array.isArray(entry.tail)) return undefined;
  if (typeof params.through_seq === "number" && params.through_seq > 0) {
    const from = typeof params.from_seq === "number" ? params.from_seq : 1;
    if (entry.complete || (typeof entry.prefixMaxSeq === "number" && from > entry.prefixMaxSeq)) {
      return page(entry.tail, params, entry);
    }
    return undefined;
  }
  if (params.after_seq != null) {
    if (params.after_seq >= entry.toSeq) return page([], params, entry);
    if (
      entry.complete ||
      (typeof entry.prefixMaxSeq === "number" && params.after_seq >= entry.prefixMaxSeq)
    ) {
      return page(entry.tail, params, entry);
    }
    return undefined;
  }
  if (typeof params.before_seq === "number" && params.before_seq > 0) {
    if (entry.complete) return page(entry.tail, params, entry);
    if (params.before_seq === 1 && typeof entry.minSeq === "number" && entry.minSeq >= 1) {
      return { items: [], has_more: false, history: entry.history, to_seq: 0 };
    }
    return undefined;
  }
  const result = page(entry.tail, params, entry);
  // A partial tail can answer only when page() finds its start inside the retained suffix.
  if (entry.complete) return result;
  if (!(typeof params.turns === "number" && params.turns > 0)) {
    return result.has_more ? result : undefined;
  }
  const want = Math.min(params.turns, 10);
  if (result.has_more && countPagePrompts(result.items) >= want) return result;
  return undefined;
}

// coldTipPage answers, from the tip of an unchanged transcript, the reads that end past it: after_seq at or beyond the
// last seq (the Hub's tail probe; page() would find nothing after it), or the empty older page before seq 1 (the
// history-token probe). Anything that needs items is left to the full read.
export function coldTipPage(entry: ColdHistoryTip | undefined, params: PageParams): PageResult | undefined {
  if (!entry) return undefined;
  if (typeof params.through_seq === "number" && params.through_seq > 0) return undefined;
  if (params.after_seq != null) {
    return params.after_seq >= entry.toSeq && params.after_seq >= entry.lastSeq ? page([], params, entry) : undefined;
  }
  if (params.before_seq === 1 && entry.minSeq >= 1) return page([], params, entry);
  return undefined;
}
