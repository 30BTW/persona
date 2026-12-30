import { readFileSync as fsReadFileSync } from "node:fs";
import { availableParallelism as osAvailableParallelism, cpus as osCpus, freemem as osFreemem, totalmem as osTotalmem } from "node:os";
import { performance } from "node:perf_hooks";
import { setTimeout as delay } from "node:timers/promises";

const GiB = 1024 ** 3;
const SHARED_ACP_MIN = 1;
const SHARED_ACP_MAX = 64;
const SHARED_ACP_FALLBACK = 4;
const SHARED_ACP_BYTES_PER_WORKER = 2 * GiB;
const ASSISTANT_ACP_AUTO_MAX = 24;
// SHARED_ACP_WORKERS_PER_CORE bounds the default cap by CPU as well as memory (#23413): a worker mostly waits on the
// model, so two per core keep a computer with plenty of memory and few cores responsive.
const SHARED_ACP_WORKERS_PER_CORE = 2;
export const DEFAULT_COLD_START_GATE_MS = 1_000;
export const MAX_COLD_START_GATE_MS = 15_000;
export const DEFAULT_SHARED_ADMISSION_WAIT_MS = 5_000;
export const MAX_SHARED_ADMISSION_WAIT_MS = 30_000;

export interface ReadAvailableMemoryOptions {
  platform?: string;
  readFileSync?: (path: string, encoding: BufferEncoding) => string;
  totalmem?: () => number;
  freemem?: () => number;
}

export interface ResolveSharedAcpMaxOptions {
  option?: number | string;
  env?: string;
  availableBytes?: number;
  readAvailable?: () => number;
  cores?: number;
  readCores?: () => number;
}

export interface ResolveAssistantAcpMaxIdleOptions extends ResolveSharedAcpMaxOptions {
  platform?: string;
}

export interface SharedAcpMaxResolution {
  limit: number;
  source: "option" | "env" | "memory" | "cpu" | "fallback";
  availableBytes: number;
  cores: number;
}

export interface AssistantIdlePolicyOptions {
  graceMs?: number;
  idleMs?: number;
  liveMemory?: boolean;
  readAvailable?: () => number;
  platform?: string;
}

export interface AssistantIdlePolicy {
  softCap: number;
  hardCap: number;
  graceMs: number;
  underPressure: boolean;
}

export interface ReadCpuCoresOptions {
  platform?: string;
  readFileSync?: (path: string, encoding: BufferEncoding) => string;
  availableParallelism?: () => number;
  cpus?: () => unknown[];
}

export type ColdStartBusyResult = boolean | string;

export interface WaitForColdStartOptions {
  busy: (startedAt?: number) => ColdStartBusyResult;
  signal?: AbortSignal;
  log?: (line: string) => void;
  maxMs?: number;
  pollMs?: number;
}

export type ColdStartOutcome = "skipped" | "idle" | "timeout" | "skipped_sustained";

export interface CreateColdStartGateOptions {
  cooldownMs?: number;
  maxCooldownMs?: number;
  now?: () => number;
}

export interface ColdStartGate {
  wait(options: WaitForColdStartOptions): Promise<ColdStartOutcome>;
  reset(): void;
}

function parseNonNegativeOption(value: unknown): number | undefined {
  if (typeof value === "number") return Number.isFinite(value) && value >= 0 ? value : undefined;
  if (typeof value === "string") {
    const trimmed = value.trim();
    if (!trimmed) return undefined;
    const n = Number(trimmed);
    return Number.isFinite(n) && n >= 0 ? n : undefined;
  }
  return undefined;
}

export function boundedOption(value: unknown, fallback: number, max: number): number {
  const n = parseNonNegativeOption(value);
  return n !== undefined ? Math.min(Math.floor(n), max) : fallback;
}

function readIntFile(
  path: string,
  readFileSync: (path: string, encoding: BufferEncoding) => string,
): number {
  try {
    const text = String(readFileSync(path, "utf8")).trim();
    if (!text || text === "max") return NaN;
    const value = Number(text);
    return Number.isFinite(value) && value >= 0 ? value : NaN;
  } catch {
    return NaN;
  }
}

function parseLinuxMeminfoBytes(text: string): number {
  const field = (name: string): number => {
    const match = new RegExp(`^${name}:\\s+(\\d+)\\s+kB\\b`, "m").exec(text);
    return match ? Number(match[1]) * 1024 : NaN;
  };
  const available = field("MemAvailable");
  if (Number.isFinite(available) && available >= 0) return available;
  const parts = [field("MemFree"), field("Buffers"), field("Cached")].filter(
    (v) => Number.isFinite(v) && v >= 0,
  );
  return parts.length ? parts.reduce((sum, v) => sum + v, 0) : NaN;
}

export function readAvailableMemoryBytes({
  platform = process.platform,
  readFileSync = fsReadFileSync,
  totalmem = osTotalmem,
  freemem = osFreemem,
}: ReadAvailableMemoryOptions = {}): number {
  const safeMem = (fn: () => number): number => {
    try {
      const n = Number(fn());
      return Number.isFinite(n) && n > 0 ? n : NaN;
    } catch {
      return NaN;
    }
  };
  if (platform === "linux") {
    let available = NaN;
    try {
      available = parseLinuxMeminfoBytes(String(readFileSync("/proc/meminfo", "utf8")));
    } catch {
      // Ignore unreadable /proc/meminfo; fallback below uses totalmem/cgroup.
    }
    const total = safeMem(totalmem);
    if (!Number.isFinite(available) || available < 0) available = total;
    const clampCgroup = (max: number, usagePath: string) => {
      const used = readIntFile(usagePath, readFileSync);
      const remaining = Number.isFinite(used) ? Math.max(0, max - used) : max;
      available = Number.isFinite(available) ? Math.min(available, remaining) : remaining;
    };
    const cgroupV2Max = readIntFile("/sys/fs/cgroup/memory.max", readFileSync);
    if (Number.isFinite(cgroupV2Max) && cgroupV2Max > 0) {
      clampCgroup(cgroupV2Max, "/sys/fs/cgroup/memory.current");
    } else {
      const cgroupV1Max = readIntFile("/sys/fs/cgroup/memory/memory.limit_in_bytes", readFileSync);
      const cap = Number.isFinite(total) && total > 0 ? total * 2 : 1e15;
      if (Number.isFinite(cgroupV1Max) && cgroupV1Max > 0 && cgroupV1Max < cap) {
        clampCgroup(cgroupV1Max, "/sys/fs/cgroup/memory/memory.usage_in_bytes");
      }
    }
    return Number.isFinite(available) && available >= 0 ? available : NaN;
  }
  if (platform === "win32") {
    const free = safeMem(freemem);
    return Number.isFinite(free) ? free : safeMem(totalmem);
  }
  return safeMem(totalmem);
}

function scaleMemoryCap(availableBytes: number, perWorker: number, max: number): number {
  return !Number.isFinite(availableBytes) || availableBytes <= 0
    ? SHARED_ACP_FALLBACK
    : Math.max(SHARED_ACP_MIN, Math.min(max, Math.floor(availableBytes / perWorker)));
}

export function estimateSharedAcpMax(availableBytes: number): number {
  return scaleMemoryCap(availableBytes, SHARED_ACP_BYTES_PER_WORKER, SHARED_ACP_MAX);
}

function estimateAssistantAcpMaxIdle(availableBytes: number, platform: string = process.platform): number {
  return scaleMemoryCap(availableBytes, (platform === "darwin" ? 3 : 1.5) * GiB, ASSISTANT_ACP_AUTO_MAX);
}

// readCpuCores is the CPUs this process may use: the scheduler's parallelism (CPU affinity), narrowed on Linux by a
// cgroup v2 CPU quota (cpu.max "<quota> <period>", rounded up) such as a container's --cpus. NaN when unknown.
export function readCpuCores({
  platform = process.platform,
  readFileSync = fsReadFileSync as (path: string, encoding: BufferEncoding) => string,
  availableParallelism = osAvailableParallelism,
  cpus = osCpus,
}: ReadCpuCoresOptions = {}): number {
  let cores = NaN;
  try {
    const n = Number(availableParallelism());
    if (Number.isFinite(n) && n > 0) cores = Math.floor(n);
  } catch {}
  if (!(cores > 0)) {
    try {
      const n = cpus().length;
      if (n > 0) cores = n;
    } catch {}
  }
  if (platform === "linux") {
    try {
      const [quota, period] = String(readFileSync("/sys/fs/cgroup/cpu.max", "utf8")).trim().split(/\s+/);
      const q = Number(quota), p = Number(period);
      if (quota !== "max" && Number.isFinite(q) && q > 0 && Number.isFinite(p) && p > 0) {
        const limit = Math.max(1, Math.ceil(q / p));
        cores = cores > 0 ? Math.min(cores, limit) : limit;
      }
    } catch {}
  }
  return cores > 0 ? cores : NaN;
}

// estimateSharedAcpCpuMax is the CPU side of the default cap: SHARED_ACP_WORKERS_PER_CORE per usable core, clamped to
// 1..64; NaN when the core count is unknown (the CPU side then imposes nothing).
export function estimateSharedAcpCpuMax(cores: number): number {
  if (!Number.isFinite(cores) || cores <= 0) return NaN;
  return Math.max(SHARED_ACP_MIN, Math.min(SHARED_ACP_MAX, Math.floor(cores) * SHARED_ACP_WORKERS_PER_CORE));
}

function resolveAcpCap(
  {
    option,
    env,
    availableBytes,
    readAvailable = readAvailableMemoryBytes,
    cores,
    readCores = readCpuCores,
  }: ResolveSharedAcpMaxOptions,
  explicitMin: number,
  autoMax: number,
  estimateMemory: (bytes: number) => number,
): SharedAcpMaxResolution {
  const optVal = parseNonNegativeOption(option);
  if (optVal !== undefined) {
    return {
      limit: Math.max(explicitMin, Math.min(SHARED_ACP_MAX, Math.floor(optVal))),
      source: "option",
      availableBytes: NaN,
      cores: NaN,
    };
  }
  const envVal = parseNonNegativeOption(env);
  if (envVal !== undefined) {
    return {
      limit: Math.max(explicitMin, Math.min(SHARED_ACP_MAX, Math.floor(envVal))),
      source: "env",
      availableBytes: NaN,
      cores: NaN,
    };
  }
  const bytes = availableBytes !== undefined ? availableBytes : readAvailable();
  const known = Number.isFinite(bytes) && bytes > 0;
  const cpuCount = cores !== undefined ? cores : readCores();
  const knownCores = Number.isFinite(cpuCount) && cpuCount > 0;
  const memoryLimit = estimateMemory(bytes);
  const rawCpuLimit = estimateSharedAcpCpuMax(cpuCount);
  const cpuLimit = Number.isFinite(rawCpuLimit) ? Math.min(autoMax, rawCpuLimit) : NaN;
  const cpuBound = Number.isFinite(cpuLimit) && cpuLimit < memoryLimit;
  return {
    limit: cpuBound ? cpuLimit : memoryLimit,
    source: cpuBound ? "cpu" : known ? "memory" : "fallback",
    availableBytes: known ? bytes : NaN,
    cores: knownCores ? Math.floor(cpuCount) : NaN,
  };
}

export function resolveSharedAcpMax(options: ResolveSharedAcpMaxOptions = {}): SharedAcpMaxResolution {
  // The default is the smaller of the memory estimate (one worker per 2 GiB available, 4 when unknown) and the CPU
  // estimate (two per core); PERSONA_AGY_SHARED_MAX above always overrides both (#23413).
  return resolveAcpCap(options, SHARED_ACP_MIN, SHARED_ACP_MAX, estimateSharedAcpMax);
}

export function resolveAssistantAcpMaxIdle(
  options: ResolveAssistantAcpMaxIdleOptions = {},
): SharedAcpMaxResolution {
  const platform = options.platform ?? process.platform;
  return resolveAcpCap(
    { ...options, readAvailable: options.readAvailable ?? (() => readAvailableMemoryBytes({ platform })) },
    0,
    ASSISTANT_ACP_AUTO_MAX,
    (bytes) => estimateAssistantAcpMaxIdle(bytes, platform),
  );
}

export function assistantIdlePolicy(
  config: SharedAcpMaxResolution,
  {
    graceMs,
    idleMs = 25 * 60_000,
    liveMemory = false,
    readAvailable,
    platform = process.platform,
  }: AssistantIdlePolicyOptions = {},
): AssistantIdlePolicy {
  const explicit = config.source === "option" || config.source === "env";
  let softCap = config.limit;
  const fallbackGrace = explicit ? 0 : idleMs > 0 ? Math.min(60_000, Math.floor(idleMs / 4)) : 60_000;
  let effectiveGrace = boundedOption(graceMs, fallbackGrace, 600_000);
  let underPressure = false;
  const reader = typeof readAvailable === "function"
    ? readAvailable
    : liveMemory && platform !== "darwin"
      ? () => readAvailableMemoryBytes({ platform })
      : undefined;
  if (!explicit && reader) {
    const liveBytes = reader();
    if (Number.isFinite(liveBytes) && liveBytes >= 0) {
      const floor = Number.isFinite(config.availableBytes) && config.availableBytes > 0
        ? Math.min(3 * GiB, Math.max(GiB, config.availableBytes * 0.25))
        : 2 * GiB;
      if (liveBytes < GiB) {
        softCap = 0;
        effectiveGrace = 0;
        underPressure = true;
      } else if (liveBytes < floor) {
        softCap = Math.min(softCap, estimateAssistantAcpMaxIdle(liveBytes, platform));
        effectiveGrace = 0;
        underPressure = true;
      }
    }
  }
  const hardCap = effectiveGrace > 0 && !underPressure
    ? Math.min(SHARED_ACP_MAX, softCap + Math.max(2, Math.floor(softCap / 4)))
    : softCap;
  return { softCap, hardCap, graceMs: effectiveGrace, underPressure };
}

function busySourceOf(value: ColdStartBusyResult): string {
  return typeof value === "string" ? value : "";
}

function abortErrorOf(signal: AbortSignal): unknown {
  if (signal.reason !== undefined) return signal.reason;
  const err = new Error("The operation was aborted");
  err.name = "AbortError";
  return err;
}

// This is a courtesy window, not an inter-process lock. Never extend the deadline
// when activity changes: a new user message must eventually start even if busy.
//
// Coalesces concurrent cold starts onto one single-flight courtesy window and backs off repeated
// full-window waits while sustained long-running work remains active until an idle check clears it.
export function createColdStartGate({
  cooldownMs = 60_000,
  maxCooldownMs,
  now = () => performance.now(),
}: CreateColdStartGateOptions = {}): ColdStartGate {
  const baseCooldownMs = Number.isFinite(cooldownMs) && cooldownMs >= 0 ? cooldownMs : 60_000;
  const capCooldownMs = Number.isFinite(maxCooldownMs) ? Math.max(baseCooldownMs, maxCooldownMs!) : baseCooldownMs * 15;
  let sustainedUntil = 0;
  let consecutiveTimeouts = 0;
  let generation = 0;
  let inFlight: {
    deadline: number;
    controller: AbortController;
    waiters: Set<symbol>;
    promise: Promise<ColdStartOutcome>;
  } | null = null;
  return {
    async wait({
      busy,
      signal,
      log = () => {},
      maxMs = DEFAULT_COLD_START_GATE_MS,
      pollMs = 100,
    }: WaitForColdStartOptions): Promise<ColdStartOutcome> {
      signal?.throwIfAborted?.();
      if (!(maxMs > 0)) return "skipped";
      const gateStartedAt = Date.now();
      const firstBusy = busy(gateStartedAt);
      if (!firstBusy) {
        if (!inFlight) {
          sustainedUntil = 0;
          consecutiveTimeouts = 0;
        }
        return "idle";
      }
      const logGate = (outcome: string, extra?: Record<string, unknown>) =>
        log(JSON.stringify({ event: "agy_cold_start_gate", outcome, ...extra }));
      const source = busySourceOf(firstBusy);
      const startAt = now();
      if (sustainedUntil > startAt) {
        logGate("skipped_sustained", { maxMs, ...(source ? { source } : {}) });
        return "skipped_sustained";
      }
      let flight = inFlight;
      if (!flight) {
        const gen = generation;
        const controller = new AbortController();
        const deadline = startAt + maxMs;
        const stepMs = Number.isFinite(pollMs) && pollMs > 0 ? pollMs : 100;
        const waiters = new Set<symbol>();
        const created: NonNullable<typeof inFlight> = {
          deadline,
          controller,
          waiters,
          promise: Promise.resolve("idle"),
        };
        flight = created;
        inFlight = created;
        created.promise = (async (): Promise<ColdStartOutcome> => {
          let waiting = false;
          let lastSource = source;
          try {
            let curBusy: ColdStartBusyResult = firstBusy;
            while (!controller.signal.aborted && now() < deadline && curBusy) {
              lastSource = busySourceOf(curBusy) || lastSource;
              if (!waiting) {
                waiting = true;
                logGate("waiting", { maxMs, ...(lastSource ? { source: lastSource } : {}) });
              }
              await delay(Math.min(stepMs, Math.max(0, deadline - now())), undefined, { signal: controller.signal });
              curBusy = busy(gateStartedAt);
            }
            if (controller.signal.aborted) return "idle";
            const stillBusy = waiting ? curBusy : busy(gateStartedAt);
            if (!stillBusy) {
              if (gen === generation) {
                sustainedUntil = 0;
                consecutiveTimeouts = 0;
              }
              if (waiting) logGate("idle");
              return "idle";
            }
            lastSource = busySourceOf(stillBusy) || lastSource;
            if (gen === generation) {
              const backoffMs = Math.min(capCooldownMs, baseCooldownMs * 2 ** Math.min(consecutiveTimeouts, 6));
              consecutiveTimeouts++;
              sustainedUntil = now() + backoffMs;
            }
            if (waiting) logGate("timeout", lastSource ? { source: lastSource } : undefined);
            return "timeout";
          } catch (err) {
            if (controller.signal.aborted) return "idle";
            throw err;
          } finally {
            if (inFlight === created) inFlight = null;
          }
        })();
        created.promise.catch(() => {});
      }
      const token = Symbol();
      flight.waiters.add(token);
      const callerDeadline = startAt + maxMs;
      const ownCapMs = callerDeadline < flight.deadline ? Math.max(0, callerDeadline - now()) : -1;
      let onAbort: (() => void) | undefined;
      let capTimer: ReturnType<typeof setTimeout> | undefined;
      const detach = () => {
        clearTimeout(capTimer);
        if (onAbort && signal) signal.removeEventListener("abort", onAbort);
        flight.waiters.delete(token);
        if (flight.waiters.size === 0 && !flight.controller.signal.aborted) {
          if (inFlight === flight) inFlight = null;
          flight.controller.abort();
        }
      };
      try {
        if (signal?.aborted) {
          detach();
          signal.throwIfAborted();
        }
        const races: Promise<ColdStartOutcome>[] = [flight.promise];
        if (signal) {
          races.push(new Promise<ColdStartOutcome>((_, reject) => {
            onAbort = () => {
              detach();
              reject(abortErrorOf(signal));
            };
            signal.addEventListener("abort", onAbort, { once: true });
          }));
        }
        if (ownCapMs >= 0) {
          races.push(new Promise<ColdStartOutcome>((resolve) => {
            capTimer = setTimeout(() => resolve("timeout"), ownCapMs);
            capTimer.unref?.();
          }));
        }
        const outcome = await Promise.race(races);
        signal?.throwIfAborted?.();
        return outcome;
      } finally {
        detach();
      }
    },
    reset(): void {
      generation++;
      sustainedUntil = 0;
      consecutiveTimeouts = 0;
      const prev = inFlight;
      inFlight = null;
      prev?.controller.abort();
    },
  };
}
