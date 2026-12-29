/**
 * Pure TypeScript memoization, O(1) index projection, stable key, and template
 * classification helpers for `AgentListPage.ets`.
 *
 * Zero `@kit.*`, `@ohos.*`, ArkUI, or runtime imports so Node host tests can import directly.
 */

export const DEFAULT_INTERACTION_TIME_CACHE_CAPACITY: number = 64;

export type AgentSessionRowTemplateId =
  | 'session_needs'
  | 'session_activity'
  | 'session_row';

export type AgentSpaceLineTemplateId =
  | 'quiet'
  | 'header_quiet'
  | 'header'
  | 'session_needs'
  | 'session_activity'
  | 'session_row'
  | 'more';

/**
 * Immutable snapshot of deduplicated visible session rows for `AgentListPage`, computed
 * once inside a `@Computed` getter so repeated focus, batch selection, keyboard navigation,
 * and render lookups perform pure O(1) array/Map access instead of O(N) re-scans per row.
 */
export class AgentVisibleRowsSnapshot<TRow> {
  readonly rows: TRow[];
  readonly keys: string[];
  private readonly indexByKey: Map<string, number>;
  private readonly scannedCount: number;

  constructor(
    rows: TRow[],
    keys: string[],
    indexByKey: Map<string, number>,
    scannedCount: number
  ) {
    this.rows = rows;
    this.keys = keys;
    this.indexByKey = indexByKey;
    this.scannedCount = scannedCount;
  }

  keyAt(index: number): string {
    if (index < 0 || index >= this.keys.length) return '';
    return this.keys[index];
  }

  indexOfKey(key: string): number {
    const idx = this.indexByKey.get(key);
    return idx === undefined ? -1 : idx;
  }

  hasKey(key: string): boolean {
    return this.indexByKey.has(key);
  }

  scannedRowCount(): number {
    return this.scannedCount;
  }
}

export function buildAgentVisibleRowsSnapshot<TRow>(
  candidates: ReadonlyArray<TRow>,
  isSession: (row: TRow) => boolean,
  getKey: (row: TRow) => string
): AgentVisibleRowsSnapshot<TRow> {
  const rows: TRow[] = [];
  const keys: string[] = [];
  const indexByKey = new Map<string, number>();
  for (let i = 0; i < candidates.length; i++) {
    const row = candidates[i];
    if (!isSession(row)) continue;
    const key = getKey(row);
    if (!key || indexByKey.has(key)) continue;
    indexByKey.set(key, rows.length);
    rows.push(row);
    keys.push(key);
  }
  return new AgentVisibleRowsSnapshot<TRow>(rows, keys, indexByKey, candidates.length);
}

/**
 * Immutable machine filter index built once per reactive machine-roster change.
 * Preserves exact first-match precedence for `machineIdentity(row) === key || row.id === key`
 * while replacing per-render O(N) `filter`/`find`/`findIndex` scans with O(1) `Map.get()`.
 */
export class AgentMachineOptionsIndex<TRow> {
  readonly options: TRow[];
  readonly multiHub: boolean;
  private readonly indexByKey: Map<string, number>;
  private readonly scannedCount: number;

  constructor(
    options: TRow[],
    multiHub: boolean,
    indexByKey: Map<string, number>,
    scannedCount: number
  ) {
    this.options = options;
    this.multiHub = multiHub;
    this.indexByKey = indexByKey;
    this.scannedCount = scannedCount;
  }

  findIndexForKey(key: string): number {
    if (!key) return -1;
    const idx = this.indexByKey.get(key);
    return idx === undefined ? -1 : idx;
  }

  findRowForKey(key: string): TRow | undefined {
    const idx = this.findIndexForKey(key);
    return idx >= 0 ? this.options[idx] : undefined;
  }

  rowAtSelectIndex(selectIndex: number): TRow | undefined {
    const idx = selectIndex - 1;
    if (idx < 0 || idx >= this.options.length) return undefined;
    return this.options[idx];
  }

  scannedMachineCount(): number {
    return this.scannedCount;
  }
}

export function buildAgentMachineOptionsIndex<TRow>(
  machines: ReadonlyArray<TRow>,
  includesHub: (group: string) => boolean,
  getGroup: (row: TRow) => string,
  getIdentity: (row: TRow) => string,
  getId: (row: TRow) => string
): AgentMachineOptionsIndex<TRow> {
  const options: TRow[] = [];
  const indexByKey = new Map<string, number>();
  let firstGroup: string = '';
  let hasGroup: boolean = false;
  let multiHub: boolean = false;

  for (let i = 0; i < machines.length; i++) {
    const row = machines[i];
    const group = getGroup(row);
    if (!includesHub(group)) continue;
    const outIdx = options.length;
    options.push(row);
    if (!hasGroup) {
      firstGroup = group;
      hasGroup = true;
    } else if (!multiHub && group !== firstGroup) {
      multiHub = true;
    }
    // Preserve exact first-match precedence of `machineIdentity(item) === key || item.id === key`.
    const identity = getIdentity(row);
    if (identity && !indexByKey.has(identity)) {
      indexByKey.set(identity, outIdx);
    }
    const id = getId(row);
    if (id && !indexByKey.has(id)) {
      indexByKey.set(id, outIdx);
    }
  }
  return new AgentMachineOptionsIndex<TRow>(options, multiHub, indexByKey, machines.length);
}

/**
 * O(1) index map for rows inside the `pinned` group so pinned reorder keys never call
 * `binding.rows.findIndex(...)` inside `Repeat.key(...)`.
 */
export class AgentPinnedRowIndex {
  private readonly indexByKey: Map<string, number>;

  constructor(indexByKey: Map<string, number>) {
    this.indexByKey = indexByKey;
  }

  indexOf(rowKey: string): number {
    const idx = this.indexByKey.get(rowKey);
    return idx === undefined ? -1 : idx;
  }

  size(): number {
    return this.indexByKey.size;
  }
}

export function buildAgentPinnedRowIndex(rowKeys: ReadonlyArray<string>): AgentPinnedRowIndex {
  const indexByKey = new Map<string, number>();
  for (let i = 0; i < rowKeys.length; i++) {
    const key = rowKeys[i];
    if (!indexByKey.has(key)) {
      indexByKey.set(key, i);
    }
  }
  return new AgentPinnedRowIndex(indexByKey);
}

/**
 * O(1) membership set built once per `batchSelection.selectedIds` update to replace
 * per-row `selectedIds.includes(key)` linear scans inside list builders.
 */
export function buildSelectedIdSet(selectedIds: ReadonlyArray<string>): ReadonlySet<string> {
  return new Set<string>(selectedIds);
}

/**
 * Bounded LRU cache for parsed decision-card wait-time models keyed on `card.request.raw`.
 * Prevents `cardWaitLine()` (called 3x per decision card per render) from re-running
 * `Wire.parse(card.request.raw)` on every render and minute tick.
 */
export class AgentInteractionTimeCache<TModel> {
  private readonly capacity: number;
  private readonly entries: Map<string, TModel> = new Map<string, TModel>();
  private hitCount: number = 0;
  private missCount: number = 0;

  constructor(capacity: number = DEFAULT_INTERACTION_TIME_CACHE_CAPACITY) {
    this.capacity = capacity > 0 ? capacity : DEFAULT_INTERACTION_TIME_CACHE_CAPACITY;
  }

  getOrCompute(raw: string, compute: (input: string) => TModel): TModel {
    if (this.entries.has(raw)) {
      const cached = this.entries.get(raw) as TModel;
      this.entries.delete(raw);
      this.entries.set(raw, cached);
      this.hitCount++;
      return cached;
    }
    this.missCount++;
    const value = compute(raw);
    if (this.entries.size >= this.capacity) {
      const oldest = this.entries.keys().next();
      if (!oldest.done) {
        this.entries.delete(oldest.value);
      }
    }
    this.entries.set(raw, value);
    return value;
  }

  clear(): void {
    this.entries.clear();
  }

  size(): number {
    return this.entries.size;
  }

  hits(): number {
    return this.hitCount;
  }

  misses(): number {
    return this.missCount;
  }
}

/**
 * Homogeneous template classifier for session rows in both `groupBindings` and `space` mode
 * so `Repeat.virtualScroll({ reusable: true })` pools identical subtree shapes together.
 */
export function classifySessionRowTemplate(
  compactRoot: boolean,
  rail: boolean,
  groupId: string,
  hasDecisions: boolean,
  hasActivity: boolean
): AgentSessionRowTemplateId {
  if (compactRoot && !rail && groupId === 'state/needs' && hasDecisions) {
    return 'session_needs';
  }
  if (compactRoot && !rail && hasActivity) {
    return 'session_activity';
  }
  return 'session_row';
}

export function classifySpaceLineTemplate(
  kind: string,
  isQuietGroup: boolean,
  compactRoot: boolean,
  rail: boolean,
  groupId: string,
  hasDecisions: boolean,
  hasActivity: boolean
): AgentSpaceLineTemplateId {
  if (kind === 'quiet') return 'quiet';
  if (kind === 'header') return isQuietGroup ? 'header_quiet' : 'header';
  if (kind === 'session') {
    return classifySessionRowTemplate(compactRoot, rail, groupId, hasDecisions, hasActivity);
  }
  return 'more';
}

/**
 * Stable keys for `AgentListPage` virtualized lists: volatile UI highlight state
 * (`batchSelection`, `focusedRowIndex`, `dropTargetAgentKey`, `selectedRow`) is driven
 * reactively inside the row builders and NEVER baked into keys so toggling selection,
 * moving keyboard focus, or dragging across rows triggers 0 row or group teardowns.
 */
export function buildRailAvatarKey(rowKey: string): string {
  return rowKey;
}

export function buildSpaceLineKey(
  lineKey: string,
  isPinnedGroup: boolean,
  pinnedReordering: boolean,
  pinnedIndex: number,
  pinMoveFlags: string
): string {
  if (!isPinnedGroup) return lineKey;
  return lineKey + ':' + (pinnedReordering ? 'r' : 'v') + ':' + (pinMoveFlags || String(pinnedIndex));
}

export function buildGroupRowKey(
  rowKey: string,
  isPinnedGroup: boolean,
  pinnedReordering: boolean,
  pinnedIndex: number,
  pinMoveFlags: string
): string {
  if (!isPinnedGroup) return rowKey;
  return rowKey + ':' + (pinnedReordering ? 'r' : 'v') + ':' + String(pinnedIndex) + ':' + pinMoveFlags;
}

export function buildAgentGroupKey(groupKey: string, pinnedSuffix: string): string {
  return pinnedSuffix ? groupKey + pinnedSuffix : groupKey;
}

export function buildTaskSectionKey(sectionKey: string): string {
  return sectionKey;
}
