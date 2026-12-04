import { statSync } from "node:fs";
import { DatabaseSync, type StatementSync } from "node:sqlite";

const BASE_COLS = [
  "conversation_id",
  "status",
  "not_fully_idle",
  "killed",
  "step_count",
  "title",
  "workspace_uris",
  "last_modified_time",
] as const;

const OPT_COLS = ["parent_conversation_id", "nesting_depth", "agent_name"] as const;

export interface TranscriptHeadStep {
  type?: unknown;
  source?: unknown;
}

export interface RawSummaryRow {
  conversation_id: string;
  status?: string | number | null;
  not_fully_idle?: unknown;
  killed?: unknown;
  step_count?: number | null;
  title?: string | null;
  workspace_uris?: string | null;
  last_modified_time?: string | number | null;
  parent_conversation_id?: string | null;
  nesting_depth?: number | null;
  agent_name?: string | null;
  [key: string]: unknown;
}

export interface SummaryStateRow extends RawSummaryRow {
  WorkspaceURIs: string[];
}

export interface SummaryStoreStats {
  opens: number;
  closes: number;
  fullScans: number;
  pointLookups: number;
  cacheHits: number;
  reopens: number;
  probes: number;
}

export interface SummaryStateStore {
  states(): Map<string, SummaryStateRow>;
  checkedStates(): Map<string, SummaryStateRow>;
  cachedStates(): Map<string, SummaryStateRow> | undefined;
  get(rawId: string): SummaryStateRow | undefined;
  point(rawId: string): SummaryStateRow | undefined;
  probe(): void;
  invalidate(): void;
  close(): void;
  stamp(): string;
  readonly stats: SummaryStoreStats;
  readonly connected: boolean;
}

export function isAgentIntroducedHead(steps: readonly unknown[] | null | undefined): boolean {
  if (!Array.isArray(steps)) return false;
  for (const step of steps) {
    if (!step || typeof step !== "object") continue;
    const typed = step as TranscriptHeadStep;
    const type = String(typed.type || "").trim().toUpperCase();
    const source = String(typed.source || "").trim().toUpperCase();
    if (!type && !source) continue;
    return (
      type === "SYSTEM_MESSAGE" ||
      type === "CORTEX_STEP_TYPE_SYSTEM_MESSAGE" ||
      (type === "USER_INPUT" && Boolean(source) && source !== "USER_EXPLICIT" && source !== "SYSTEM")
    );
  }
  return false;
}

export function summaryFileSignature(target: string): string {
  try {
    const s = statSync(target, { bigint: true });
    return `${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}`;
  } catch {
    return "-";
  }
}

export function summaryStamp(dbPath: string): string {
  return `${summaryFileSignature(dbPath)}|wal:${summaryFileSignature(`${dbPath}-wal`)}`;
}

function shapedRow(row: RawSummaryRow): SummaryStateRow {
  let workspaceUris: string[] = [];
  if (typeof row.workspace_uris === "string") {
    try {
      const parsed: unknown = JSON.parse(row.workspace_uris);
      if (Array.isArray(parsed)) {
        workspaceUris = parsed.filter((uri): uri is string => typeof uri === "string" && Boolean(uri));
      }
    } catch {
      // Malformed workspace_uris falls back to an empty array.
    }
  }
  return { ...row, WorkspaceURIs: workspaceUris };
}

export function createSummaryStateStore(dbPath: string): SummaryStateStore {
  const stats: SummaryStoreStats = {
    opens: 0,
    closes: 0,
    fullScans: 0,
    pointLookups: 0,
    cacheHits: 0,
    reopens: 0,
    probes: 0,
  };
  let db: DatabaseSync | undefined;
  let identity: string | undefined;
  let allStmt: StatementSync | undefined;
  let oneStmt: StatementSync | undefined;
  let probeStmt: StatementSync | undefined;
  let snapshot: Map<string, SummaryStateRow> | undefined;
  let snapshotStamp: string | undefined;

  function fileIdentity(): { id: string; exists: boolean } {
    try {
      const s = statSync(dbPath, { bigint: true });
      return { id: `${s.dev}:${s.ino}`, exists: true };
    } catch {
      return { id: "", exists: false };
    }
  }

  function closeConnection(): void {
    if (db) {
      try {
        db.close();
      } catch {
        // Ignore close errors while resetting stale handles.
      }
      stats.closes++;
    }
    db = undefined;
    allStmt = undefined;
    oneStmt = undefined;
    probeStmt = undefined;
    identity = undefined;
  }

  function connection(): DatabaseSync | undefined {
    const { id, exists } = fileIdentity();
    if (!exists) {
      closeConnection();
      return undefined;
    }
    if (db && identity === id) return db;
    if (db) {
      closeConnection();
      stats.reopens++;
    }
    const opened = new DatabaseSync(dbPath, { readOnly: true });
    try {
      opened.exec("PRAGMA query_only = 1; PRAGMA busy_timeout = 50");
      const tableInfo = opened.prepare("PRAGMA table_info(conversation_summaries)").all() as Array<{ name?: string }>;
      const have = new Set(tableInfo.map((row) => row.name).filter((name): name is string => typeof name === "string"));
      const cols = [...BASE_COLS, ...OPT_COLS.filter((col) => have.has(col))];
      const allSql = `SELECT ${cols.join(", ")} FROM conversation_summaries`;
      const nextAll = opened.prepare(allSql);
      const nextOne = opened.prepare(`${allSql} WHERE conversation_id = ?`);
      const nextProbe = opened.prepare("SELECT 1 FROM conversation_summaries LIMIT 1");
      db = opened;
      identity = id;
      allStmt = nextAll;
      oneStmt = nextOne;
      probeStmt = nextProbe;
      stats.opens++;
      return db;
    } catch (error) {
      try {
        opened.close();
      } catch {
        // Ignore cleanup close error before rethrowing probe failure.
      }
      throw error;
    }
  }

  function states(): Map<string, SummaryStateRow> {
    const stamp = summaryStamp(dbPath);
    if (snapshot && stamp === snapshotStamp) {
      stats.cacheHits++;
      return snapshot;
    }
    try {
      const conn = connection();
      if (!conn || !allStmt) {
        snapshot = new Map();
        snapshotStamp = stamp;
        return snapshot;
      }
      const rows = allStmt.all() as unknown as RawSummaryRow[];
      const map = new Map(rows.map((row) => [row.conversation_id, shapedRow(row)]));
      stats.fullScans++;
      snapshot = map;
      snapshotStamp = stamp;
      return map;
    } catch (error) {
      snapshot = undefined;
      snapshotStamp = undefined;
      closeConnection();
      throw error;
    }
  }

  function cachedStates(): Map<string, SummaryStateRow> | undefined {
    if (snapshot && summaryStamp(dbPath) === snapshotStamp) return snapshot;
    return undefined;
  }

  function probe(): void {
    try {
      const conn = connection();
      if (conn && probeStmt) {
        probeStmt.get();
        stats.probes++;
      }
    } catch (error) {
      closeConnection();
      throw error;
    }
  }

  function checkedStates(): Map<string, SummaryStateRow> {
    const map = states();
    probe();
    return map;
  }

  function point(rawId: string): SummaryStateRow | undefined {
    try {
      const conn = connection();
      if (!conn || !oneStmt) return undefined;
      const row = oneStmt.get(rawId) as RawSummaryRow | undefined;
      stats.pointLookups++;
      return row ? shapedRow(row) : undefined;
    } catch (error) {
      closeConnection();
      throw error;
    }
  }

  function get(rawId: string): SummaryStateRow | undefined {
    const fresh = cachedStates();
    return fresh ? fresh.get(rawId) : point(rawId);
  }

  function invalidate(): void {
    snapshot = undefined;
    snapshotStamp = undefined;
  }

  function close(): void {
    closeConnection();
    invalidate();
  }

  return {
    states,
    checkedStates,
    cachedStates,
    get,
    point,
    probe,
    invalidate,
    close,
    stamp: () => summaryStamp(dbPath),
    stats,
    get connected(): boolean {
      return db !== undefined;
    },
  };
}
