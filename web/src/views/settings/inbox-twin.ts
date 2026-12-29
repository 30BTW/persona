import {
  createContext,
  createElement,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import { api, ApiError, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";

const path = "/settings/inbox-twin";

export const DEFAULT_AUTO_START_DELAY_MINUTES = 5;
export const MAX_AUTO_START_DELAY_MINUTES = 60;
export const DEFAULT_AUTO_START_DELAY_SECONDS = DEFAULT_AUTO_START_DELAY_MINUTES * 60;
export const MAX_AUTO_START_DELAY_SECONDS = MAX_AUTO_START_DELAY_MINUTES * 60;
export const AUTO_START_DELAY_PRESETS = [0, 3, 5, 10, 15, 30] as const;
export const AUTO_START_DELAY_SECONDS_PRESETS = [0, 30, 60, 180, 300, 600, 900, 1800] as const;
export const OFF_HOURS_DELAY_PRESETS = [0, 1, 3, 5, 10] as const;
export const DEFAULT_CONCURRENCY = 1;
export const MIN_CONCURRENCY = 1;
export const MAX_CONCURRENCY = 5;
export const CONCURRENCY_OPTIONS = [1, 2, 3, 4, 5] as const;
export const DEFAULT_GROUP_DEBOUNCE_SECONDS = 0;
export const MAX_GROUP_DEBOUNCE_SECONDS = 120;
export const GROUP_DEBOUNCE_PRESETS = [0, 15, 30, 60] as const;
export const DEFAULT_DM_DEBOUNCE_SECONDS = 0;
export const MAX_DM_DEBOUNCE_SECONDS = 120;
export const DM_DEBOUNCE_PRESETS = [0, 10, 15, 30, 60] as const;
export const DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS = 180;
export const MAX_ACTIVE_CHAT_COOLDOWN_SECONDS = 1800;
export const ACTIVE_CHAT_COOLDOWN_PRESETS = [0, 60, 180, 300, 600] as const;
export const DEFAULT_SESSION_REUSE_MINUTES = 20;
export const MAX_SESSION_REUSE_MINUTES = 60;
export const SESSION_REUSE_PRESETS = [0, 15, 20, 30] as const;

type TwinView = {
  machine?: string;
  enabled?: boolean;
  auto_start_agent?: boolean;
  auto_start_delay_minutes?: number;
  auto_start_delay_seconds?: number;
  auto_start_off_hours_only?: boolean;
  auto_start_off_hours_delay_minutes?: number | null;
  concurrency?: number;
  group_debounce_seconds?: number;
  dm_debounce_seconds?: number;
  active_chat_cooldown_seconds?: number;
  session_reuse_window_minutes?: number;
  writable?: boolean;
};

export type TwinPatch = {
  machine?: string;
  enabled?: boolean;
  auto_start_agent?: boolean;
  auto_start_delay_minutes?: number;
  auto_start_delay_seconds?: number;
  auto_start_off_hours_only?: boolean;
  auto_start_off_hours_delay_minutes?: number | null;
  concurrency?: number;
  group_debounce_seconds?: number;
  dm_debounce_seconds?: number;
  active_chat_cooldown_seconds?: number;
  session_reuse_window_minutes?: number;
};

const TWIN_FIELDS = [
  "enabled",
  "machine",
  "auto_start_agent",
  "auto_start_delay_minutes",
  "auto_start_delay_seconds",
  "auto_start_off_hours_only",
  "auto_start_off_hours_delay_minutes",
  "concurrency",
  "group_debounce_seconds",
  "dm_debounce_seconds",
  "active_chat_cooldown_seconds",
  "session_reuse_window_minutes",
] as const;

export type TwinState =
  | {
      kind: "ready";
      machine?: string;
      enabled: boolean;
      autoStartAgent: boolean;
      autoStartDelayMinutes: number;
      autoStartDelaySeconds: number;
      autoStartOffHoursOnly: boolean;
      autoStartOffHoursDelayMinutes: number | null;
      concurrency: number;
      groupDebounceSeconds: number;
      dmDebounceSeconds: number;
      activeChatCooldownSeconds: number;
      sessionReuseWindowMinutes: number;
      supportsAutoStart: boolean;
      supportsAutoStartSeconds: boolean;
      supportsOffHours: boolean;
      supportsConcurrency: boolean;
      supportsGroupDebounce: boolean;
      supportsDMDebounce: boolean;
      supportsActiveChatCooldown: boolean;
      supportsSessionReuse: boolean;
      writable: boolean;
    }
  | { kind: "legacy" }
  | { kind: "unavailable" };

export function inboxTwinReadOnly(error: unknown): boolean {
  return error instanceof ApiError &&
    (error.status === 404 || error.status === 405 || error.code === "inbox_twin_read_only");
}

function normalizeDelay(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_AUTO_START_DELAY_MINUTES) {
    return DEFAULT_AUTO_START_DELAY_MINUTES;
  }
  return raw;
}

function normalizeDelaySeconds(raw: unknown, fallbackMinutes: number): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_AUTO_START_DELAY_SECONDS) {
    return fallbackMinutes * 60;
  }
  return raw;
}

function normalizeOffHoursDelay(raw: unknown): number | null {
  if (raw === null || raw === undefined) return null;
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_AUTO_START_DELAY_MINUTES) {
    return null;
  }
  return raw;
}

function normalizeConcurrency(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < MIN_CONCURRENCY || raw > MAX_CONCURRENCY) {
    return DEFAULT_CONCURRENCY;
  }
  return raw;
}

function normalizeDebounce(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_GROUP_DEBOUNCE_SECONDS) {
    return DEFAULT_GROUP_DEBOUNCE_SECONDS;
  }
  return raw;
}

function normalizeDMDebounce(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_DM_DEBOUNCE_SECONDS) {
    return DEFAULT_DM_DEBOUNCE_SECONDS;
  }
  return raw;
}

function normalizeActiveChatCooldown(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_ACTIVE_CHAT_COOLDOWN_SECONDS) {
    return DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS;
  }
  return raw;
}

function normalizeSessionReuse(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_SESSION_REUSE_MINUTES) {
    return DEFAULT_SESSION_REUSE_MINUTES;
  }
  return raw;
}

function twinState(view: TwinView): TwinState {
  if (typeof view?.enabled !== "boolean") return { kind: "legacy" };
  const supportsAutoStart = typeof view.auto_start_agent === "boolean";
  const supportsAutoStartSeconds = typeof view.auto_start_delay_seconds === "number";
  const supportsOffHours = typeof view.auto_start_off_hours_only === "boolean";
  const supportsConcurrency = typeof view.concurrency === "number";
  const supportsGroupDebounce = typeof view.group_debounce_seconds === "number";
  const supportsDMDebounce = typeof view.dm_debounce_seconds === "number";
  const supportsActiveChatCooldown = typeof view.active_chat_cooldown_seconds === "number";
  const supportsSessionReuse = typeof view.session_reuse_window_minutes === "number";
  const autoStartDelayMinutes = normalizeDelay(view.auto_start_delay_minutes);
  const autoStartDelaySeconds = supportsAutoStartSeconds
    ? normalizeDelaySeconds(view.auto_start_delay_seconds, autoStartDelayMinutes)
    : autoStartDelayMinutes * 60;
  return {
    kind: "ready",
    machine: typeof view.machine === "string" ? view.machine : undefined,
    enabled: view.enabled,
    autoStartAgent: supportsAutoStart ? view.auto_start_agent === true : false,
    autoStartDelayMinutes,
    autoStartDelaySeconds,
    autoStartOffHoursOnly: supportsOffHours ? view.auto_start_off_hours_only === true : false,
    autoStartOffHoursDelayMinutes: supportsOffHours ? normalizeOffHoursDelay(view.auto_start_off_hours_delay_minutes) : null,
    concurrency: normalizeConcurrency(view.concurrency),
    groupDebounceSeconds: normalizeDebounce(view.group_debounce_seconds),
    dmDebounceSeconds: normalizeDMDebounce(view.dm_debounce_seconds),
    activeChatCooldownSeconds: normalizeActiveChatCooldown(view.active_chat_cooldown_seconds),
    sessionReuseWindowMinutes: normalizeSessionReuse(view.session_reuse_window_minutes),
    supportsAutoStart,
    supportsAutoStartSeconds,
    supportsOffHours,
    supportsConcurrency,
    supportsGroupDebounce,
    supportsDMDebounce,
    supportsActiveChatCooldown,
    supportsSessionReuse,
    writable: view.writable === true,
  };
}

const TWIN_RESPONSE_FIELDS = [...TWIN_FIELDS, "writable"] as const;

function mergeTwinState(current: TwinState | undefined, view: TwinView, accepted: readonly string[]): TwinState {
  const next = twinState(view);
  if (!current || current.kind !== "ready" || next.kind !== "ready") return next;
  const fields = new Set(accepted);
  return {
    ...current,
    ...(fields.has("machine") ? { machine: next.machine } : {}),
    ...(fields.has("enabled") ? { enabled: next.enabled } : {}),
    ...(fields.has("auto_start_agent")
      ? { autoStartAgent: next.autoStartAgent, supportsAutoStart: next.supportsAutoStart }
      : {}),
    ...(fields.has("auto_start_delay_minutes") ? { autoStartDelayMinutes: next.autoStartDelayMinutes } : {}),
    ...(fields.has("auto_start_delay_seconds")
      ? { autoStartDelaySeconds: next.autoStartDelaySeconds, supportsAutoStartSeconds: next.supportsAutoStartSeconds }
      : {}),
    ...(fields.has("auto_start_off_hours_only")
      ? { autoStartOffHoursOnly: next.autoStartOffHoursOnly, supportsOffHours: next.supportsOffHours }
      : {}),
    ...(fields.has("auto_start_off_hours_delay_minutes")
      ? { autoStartOffHoursDelayMinutes: next.autoStartOffHoursDelayMinutes }
      : {}),
    ...(fields.has("concurrency")
      ? { concurrency: next.concurrency, supportsConcurrency: next.supportsConcurrency }
      : {}),
    ...(fields.has("group_debounce_seconds")
      ? { groupDebounceSeconds: next.groupDebounceSeconds, supportsGroupDebounce: next.supportsGroupDebounce }
      : {}),
    ...(fields.has("dm_debounce_seconds")
      ? { dmDebounceSeconds: next.dmDebounceSeconds, supportsDMDebounce: next.supportsDMDebounce }
      : {}),
    ...(fields.has("active_chat_cooldown_seconds")
      ? {
        activeChatCooldownSeconds: next.activeChatCooldownSeconds,
        supportsActiveChatCooldown: next.supportsActiveChatCooldown,
      }
      : {}),
    ...(fields.has("session_reuse_window_minutes")
      ? {
        sessionReuseWindowMinutes: next.sessionReuseWindowMinutes,
        supportsSessionReuse: next.supportsSessionReuse,
      }
      : {}),
    ...(fields.has("writable") ? { writable: next.writable } : {}),
  };
}

export type WriteFenceTicket = {
  owner: string;
  manager: string;
  seq: number;
};

export type WriteTicket = WriteFenceTicket & {
  key: string;
  token: number;
};

export type WriteFenceStamp = WriteFenceTicket & {
  mounted: boolean;
};

export type WriteLockState = {
  token: number;
  key: string;
  scope: string;
};

export type WriteLockRef = { current: WriteLockState | null };

export type FieldWriteClaim = {
  token: number;
  revision: number;
};

export type FieldAuthorityState = {
  ownerToken: number | null;
  revision: number;
};

export type FieldRollbackCheck = {
  claim: FieldWriteClaim | null;
  state: FieldAuthorityState;
};

export type FieldAuthoritySnapshot = Readonly<Record<string, number>>;

export type FieldMergeCheck = {
  baseRevision: number;
  currentRevision: number;
  ownedByRequest: boolean;
  ownedByOtherRequest: boolean;
};

export interface WriteFencePolicy {
  tryAcquire(lock: WriteLockRef, ticket: WriteTicket): WriteTicket | null;
  release(lock: WriteLockRef, ticket: WriteTicket): void;
  accepts(ticket: WriteFenceTicket, stamp: WriteFenceStamp): boolean;
  shouldRollback(current: unknown, optimistic: unknown, check?: FieldRollbackCheck | null): boolean;
  shouldMergeField(check: FieldMergeCheck): boolean;
}

export const productionWriteFencePolicy: WriteFencePolicy = {
  tryAcquire(lock, ticket) {
    if (lock.current !== null) return null;
    lock.current = {
      token: ticket.token,
      key: ticket.key,
      scope: `${ticket.manager}\0${ticket.owner}`,
    };
    return ticket;
  },
  release(lock, ticket) {
    if (lock.current?.token === ticket.token) lock.current = null;
  },
  accepts(ticket, stamp) {
    return stamp.mounted
      && ticket.owner === stamp.owner
      && ticket.manager === stamp.manager
      && ticket.seq === stamp.seq;
  },
  shouldRollback(current, optimistic, check) {
    if (!check?.claim) return false;
    return check.state.ownerToken === check.claim.token
      && check.state.revision === check.claim.revision
      && Object.is(current, optimistic);
  },
  shouldMergeField(check) {
    return check.baseRevision === check.currentRevision
      && (check.ownedByRequest || !check.ownedByOtherRequest);
  },
};

const WriteFencePolicyContext = createContext<WriteFencePolicy>(productionWriteFencePolicy);

export function WriteFencePolicyProvider({
  policy,
  children,
}: {
  policy?: WriteFencePolicy;
  children: ReactNode;
}) {
  return createElement(WriteFencePolicyContext.Provider, { value: policy ?? productionWriteFencePolicy }, children);
}

export function useWriteFencePolicy(): WriteFencePolicy {
  return useContext(WriteFencePolicyContext);
}

type FieldAuthorityRecord = {
  ownerToken: number | null;
  claimRevision: number;
  authorityRevision: number;
};

export type WriteFence = {
  begin: (key: string, fields?: readonly string[]) => WriteTicket | null;
  accepts: (ticket: WriteFenceTicket) => boolean;
  finish: (ticket: WriteTicket) => void;
  stamp: () => WriteFenceStamp;
  currentSeq: () => number;
  invalidate: () => void;
  confirmFields: (fields: readonly string[]) => void;
  snapshotAuthorities: () => FieldAuthoritySnapshot;
  filterAuthoritativeFields: (
    snapshot: FieldAuthoritySnapshot,
    fields: readonly string[],
    ticket?: WriteTicket,
  ) => string[];
  ownsField: (token: number, field: string) => boolean;
  shouldRollback: (current: unknown, optimistic: unknown, ticket?: WriteTicket, field?: string) => boolean;
  owner: string;
  scope: string;
};

export function useWriteFence(manager: string, policyOverride?: WriteFencePolicy): WriteFence {
  const contextPolicy = useWriteFencePolicy();
  const policy = policyOverride ?? contextPolicy;
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const mountedRef = useRef(false);
  const lockRef = useRef<WriteLockState | null>(null);
  const seqRef = useRef(0);
  const tokenRef = useRef(0);
  const managerRef = useRef(manager);
  const fieldsRef = useRef<Record<string, FieldAuthorityRecord>>({});
  const activeTokensRef = useRef<Set<number>>(new Set());
  const scope = `${manager}\0${owner}`;
  const scopeRef = useRef(scope);

  if (scopeRef.current !== scope) {
    scopeRef.current = scope;
    seqRef.current += 1;
    lockRef.current = null;
    fieldsRef.current = {};
    activeTokensRef.current.clear();
  }
  managerRef.current = manager;

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      seqRef.current += 1;
      lockRef.current = null;
      fieldsRef.current = {};
      activeTokensRef.current.clear();
    };
  }, []);

  const begin = useCallback((key: string, fields: readonly string[] = []): WriteTicket | null => {
    const seq = seqRef.current + 1;
    const token = tokenRef.current + 1;
    const ticket: WriteTicket = {
      key,
      token,
      owner: credentialOwner(),
      manager: managerRef.current,
      seq,
    };
    const acquired = policy.tryAcquire(lockRef, ticket);
    if (!acquired) return null;
    tokenRef.current = token;
    seqRef.current = seq;
    activeTokensRef.current.add(token);
    for (const field of fields) {
      const current = fieldsRef.current[field];
      const authorityRevision = current?.authorityRevision ?? 0;
      fieldsRef.current[field] = {
        ownerToken: token,
        claimRevision: authorityRevision,
        authorityRevision,
      };
    }
    return acquired;
  }, [policy]);

  const stamp = useCallback((): WriteFenceStamp => ({
    mounted: mountedRef.current,
    owner: credentialOwner(),
    manager: managerRef.current,
    seq: seqRef.current,
  }), []);

  const accepts = useCallback((ticket: WriteFenceTicket): boolean => {
    return policy.accepts(ticket, stamp());
  }, [policy, stamp]);

  const finish = useCallback((ticket: WriteTicket) => {
    activeTokensRef.current.delete(ticket.token);
    const held = lockRef.current?.token === ticket.token;
    policy.release(lockRef, ticket);
    if (held && seqRef.current === ticket.seq) seqRef.current += 1;
  }, [policy]);

  const invalidate = useCallback(() => {
    seqRef.current += 1;
    lockRef.current = null;
    activeTokensRef.current.clear();
  }, []);

  const confirmFields = useCallback((fields: readonly string[]) => {
    for (const field of fields) {
      const current = fieldsRef.current[field];
      fieldsRef.current[field] = {
        ownerToken: null,
        claimRevision: current?.claimRevision ?? 0,
        authorityRevision: (current?.authorityRevision ?? 0) + 1,
      };
    }
  }, []);

  const snapshotAuthorities = useCallback((): FieldAuthoritySnapshot => {
    const snapshot: Record<string, number> = {};
    for (const [field, record] of Object.entries(fieldsRef.current)) {
      snapshot[field] = record.authorityRevision;
    }
    return snapshot;
  }, []);

  const filterAuthoritativeFields = useCallback((
    snapshot: FieldAuthoritySnapshot,
    fields: readonly string[],
    ticket?: WriteTicket,
  ): string[] => {
    const accepted: string[] = [];
    for (const field of fields) {
      const baseRevision = snapshot[field] ?? 0;
      const record = fieldsRef.current[field];
      const currentRevision = record?.authorityRevision ?? 0;
      const ownerToken = record?.ownerToken ?? null;
      const activeOwner = ownerToken !== null && activeTokensRef.current.has(ownerToken);
      const ownedByRequest = ticket !== undefined && ownerToken === ticket.token && activeOwner;
      const ownedByOtherRequest = activeOwner && ownerToken !== ticket?.token;
      if (policy.shouldMergeField({ baseRevision, currentRevision, ownedByRequest, ownedByOtherRequest })) {
        accepted.push(field);
      }
    }
    return accepted;
  }, [policy]);

  const ownsField = useCallback((token: number, field: string) => {
    return fieldsRef.current[field]?.ownerToken === token;
  }, []);

  const currentSeq = useCallback(() => seqRef.current, []);
  const shouldRollback = useCallback((current: unknown, optimistic: unknown, ticket?: WriteTicket, field?: string) => {
    if (!ticket || !field) return policy.shouldRollback(current, optimistic, null);
    const record = fieldsRef.current[field];
    const check: FieldRollbackCheck = {
      claim: { token: ticket.token, revision: record?.claimRevision ?? -1 },
      state: {
        ownerToken: record?.ownerToken ?? null,
        revision: record?.authorityRevision ?? 0,
      },
    };
    return policy.shouldRollback(current, optimistic, check);
  }, [policy]);

  return useMemo(() => ({
    begin,
    accepts,
    finish,
    stamp,
    currentSeq,
    invalidate,
    confirmFields,
    snapshotAuthorities,
    filterAuthoritativeFields,
    ownsField,
    shouldRollback,
    owner,
    scope,
  }), [begin, accepts, finish, stamp, currentSeq, invalidate, confirmFields, snapshotAuthorities, filterAuthoritativeFields, ownsField, shouldRollback, owner, scope]);
}

export type InboxTwinSaveOperation = {
  accepted: boolean;
  token: number;
  done: Promise<void>;
};

export function useInboxTwin(manager: string) {
  const fence = useWriteFence(manager);
  const [result, setResult] = useState<{ manager: string; owner: string; state: TwinState }>();
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    if (!manager) return;
    const abort = new AbortController();
    const readTicket = fence.stamp();
    const readSnapshot = fence.snapshotAuthorities();
    api<TwinView>(path, { headers: { [MANAGER_HEADER]: manager }, signal: abort.signal }).then(
      (view) => {
        if (abort.signal.aborted || !fence.accepts(readTicket)) return;
        const accepted = fence.filterAuthoritativeFields(readSnapshot, TWIN_RESPONSE_FIELDS);
        fence.confirmFields(accepted);
        setResult((cur) => ({
          manager: readTicket.manager,
          owner: readTicket.owner,
          state: mergeTwinState(
            cur && cur.manager === readTicket.manager && cur.owner === readTicket.owner ? cur.state : undefined,
            view,
            accepted,
          ),
        }));
      },
      (error) => {
        if (abort.signal.aborted || !fence.accepts(readTicket)) return;
        const accepted = fence.filterAuthoritativeFields(readSnapshot, TWIN_RESPONSE_FIELDS);
        fence.confirmFields(accepted);
        setResult({
          manager: readTicket.manager,
          owner: readTicket.owner,
          state: { kind: inboxTwinReadOnly(error) ? "legacy" : "unavailable" },
        });
      },
    );
    return () => abort.abort();
  }, [manager, revision, fence]);

  const retry = useCallback(() => {
    fence.invalidate();
    setResult(undefined);
    setRevision((n) => n + 1);
  }, [fence]);

  const save = useCallback((patch: TwinPatch): InboxTwinSaveOperation | null => {
    const snapshot = fence.snapshotAuthorities();
    const ticket = fence.begin("inbox-twin", Object.keys(patch));
    if (!ticket) return null;
    const operation: InboxTwinSaveOperation = { accepted: false, token: ticket.token, done: Promise.resolve() };
    operation.done = (async () => {
      try {
        const view = await api<TwinView>(path, {
          method: "PUT",
          headers: { [MANAGER_HEADER]: ticket.manager },
          json: patch,
        });
        const live = fence.accepts(ticket);
        operation.accepted = live;
        if (live) {
          const accepted = fence.filterAuthoritativeFields(snapshot, TWIN_RESPONSE_FIELDS, ticket);
          fence.confirmFields(accepted);
          setResult((cur) => ({
            manager: ticket.manager,
            owner: ticket.owner,
            state: mergeTwinState(
              cur && cur.manager === ticket.manager && cur.owner === ticket.owner ? cur.state : undefined,
              view,
              accepted,
            ),
          }));
        }
      } catch (error) {
        const live = fence.accepts(ticket);
        operation.accepted = live;
        if (live) throw error;
      } finally {
        fence.finish(ticket);
      }
    })();
    return operation;
  }, [fence]);

  const readOnly = useCallback(() => {
    const ticket = fence.stamp();
    if (!fence.accepts(ticket)) return;
    fence.confirmFields(TWIN_RESPONSE_FIELDS);
    setResult((cur) => {
      if (!cur || cur.manager !== ticket.manager || cur.owner !== ticket.owner || cur.state.kind !== "ready") return cur;
      return { ...cur, state: { ...cur.state, writable: false } };
    });
  }, [fence]);

  return {
    state: result && result.manager === manager && result.owner === fence.owner ? result.state : undefined,
    retry,
    save,
    readOnly,
    ownsField: fence.ownsField,
    owner: fence.owner,
    scope: fence.scope,
  };
}
