import { readFileSync as fsReadFileSync } from "node:fs";
import { freemem as osFreemem, totalmem as osTotalmem } from "node:os";
import { performance } from "node:perf_hooks";
import { setTimeout as delay } from "node:timers/promises";

export const SHARED_ACP_MIN = 1;
export const SHARED_ACP_MAX = 64;
export const SHARED_ACP_FALLBACK = 4;
export const SHARED_ACP_BYTES_PER_WORKER = 2 * 1024 * 1024 * 1024;
export const DEFAULT_COLD_START_GATE_MS = 3_000;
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
}

export interface SharedAcpMaxResolution {
  limit: number;
  source: "option" | "env" | "memory" | "fallback";
  availableBytes: number;
}

export interface WaitForColdStartOptions {
  busy: (startedAt?: number) => boolean;
  signal: AbortSignal;
  log?: (line: string) => void;
  maxMs?: number;
  pollMs?: number;
}

export type ColdStartOutcome = "skipped" | "idle" | "timeout" | "skipped_sustained";

export interface ColdStartGate {
  wait(options: WaitForColdStartOptions): Promise<ColdStartOutcome>;
  reset(): void;
}

export function boundedOption(value: unknown, fallback: number, max: number): number {
  if (value === undefined || value === "") return fallback;
  const n = Number(value);
  return Number.isFinite(n) && n >= 0 ? Math.min(Math.floor(n), max) : fallback;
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
  if (Number.isFinite(available) && available > 0) return available;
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
  const safeTotal = (): number => {
    try {
      const n = Number(totalmem());
      return Number.isFinite(n) && n > 0 ? n : NaN;
    } catch {
      return NaN;
    }
  };
  const safeFree = (): number => {
    try {
      const n = Number(freemem());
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
      // Ignore unreadable /proc/meminfo; fallback below uses safeTotal/cgroup.
    }
    const total = safeTotal();
    if (!Number.isFinite(available) || available <= 0) available = total;
    const cgroupV2Max = readIntFile("/sys/fs/cgroup/memory.max", readFileSync);
    if (Number.isFinite(cgroupV2Max) && cgroupV2Max > 0) {
      const current = readIntFile("/sys/fs/cgroup/memory.current", readFileSync);
      const remaining = Number.isFinite(current) ? Math.max(0, cgroupV2Max - current) : cgroupV2Max;
      available = Number.isFinite(available) ? Math.min(available, remaining) : remaining;
    } else {
      const cgroupV1Max = readIntFile("/sys/fs/cgroup/memory/memory.limit_in_bytes", readFileSync);
      const cap = Number.isFinite(total) && total > 0 ? total * 2 : 1e15;
      if (Number.isFinite(cgroupV1Max) && cgroupV1Max > 0 && cgroupV1Max < cap) {
        const usage = readIntFile("/sys/fs/cgroup/memory/memory.usage_in_bytes", readFileSync);
        const remaining = Number.isFinite(usage) ? Math.max(0, cgroupV1Max - usage) : cgroupV1Max;
        available = Number.isFinite(available) ? Math.min(available, remaining) : remaining;
      }
    }
    return Number.isFinite(available) && available > 0 ? available : NaN;
  }
  if (platform === "win32") {
    const free = safeFree();
    return Number.isFinite(free) ? free : safeTotal();
  }
  return safeTotal();
}

export function estimateSharedAcpMax(availableBytes: number): number {
  if (!Number.isFinite(availableBytes) || availableBytes <= 0) return SHARED_ACP_FALLBACK;
  return Math.max(
    SHARED_ACP_MIN,
    Math.min(SHARED_ACP_MAX, Math.floor(availableBytes / SHARED_ACP_BYTES_PER_WORKER)),
  );
}

export function resolveSharedAcpMax({
  option,
  env,
  availableBytes,
  readAvailable = readAvailableMemoryBytes,
}: ResolveSharedAcpMaxOptions = {}): SharedAcpMaxResolution {
  const hasOption = option !== undefined && option !== "";
  const raw = hasOption ? option : env;
  if (raw !== undefined && raw !== "") {
    const n = Number(raw);
    if (Number.isFinite(n) && n >= 0) {
      return {
        limit: Math.max(SHARED_ACP_MIN, Math.min(SHARED_ACP_MAX, Math.floor(n))),
        source: hasOption ? "option" : "env",
        availableBytes: NaN,
      };
    }
  }
  const bytes = availableBytes !== undefined ? availableBytes : readAvailable();
  const known = Number.isFinite(bytes) && bytes > 0;
  return {
    limit: estimateSharedAcpMax(bytes),
    source: known ? "memory" : "fallback",
    availableBytes: known ? bytes : NaN,
  };
}

// This is a courtesy window, not an inter-process lock. Never extend the deadline
// when activity changes: a new user message must eventually start even if busy.
export async function waitForColdStart({
  busy,
  signal,
  log = () => {},
  maxMs = DEFAULT_COLD_START_GATE_MS,
  pollMs = 250,
}: WaitForColdStartOptions): Promise<ColdStartOutcome> {
  if (!(maxMs > 0)) {
    signal?.throwIfAborted?.();
    return "skipped";
  }
  const deadline = performance.now() + maxMs;
  let waiting = false;
  while (!signal.aborted && performance.now() < deadline && busy()) {
    if (!waiting) {
      waiting = true;
      log(JSON.stringify({ event: "agy_cold_start_gate", outcome: "waiting", maxMs }));
    }
    await delay(Math.min(pollMs, Math.max(0, deadline - performance.now())), undefined, { signal });
  }
  signal.throwIfAborted();
  if (!waiting) return "idle";
  const outcome: ColdStartOutcome = performance.now() >= deadline && busy() ? "timeout" : "idle";
  log(JSON.stringify({ event: "agy_cold_start_gate", outcome }));
  return outcome;
}

// Coalesces concurrent cold starts onto one courtesy window and skips repeated full-window waits
// while sustained long-running work remains active until an idle check clears the cooldown.
export function createColdStartGate({
  cooldownMs = 60_000,
  now = () => performance.now(),
}: { cooldownMs?: number; now?: () => number } = {}): ColdStartGate {
  let sustainedUntil = 0;
  let activeDeadline = 0;
  return {
    async wait({
      busy,
      signal,
      log = () => {},
      maxMs = DEFAULT_COLD_START_GATE_MS,
      pollMs = 250,
    }: WaitForColdStartOptions): Promise<ColdStartOutcome> {
      signal?.throwIfAborted?.();
      if (!(maxMs > 0)) return "skipped";
      const gateStartedAt = Date.now();
      if (!busy(gateStartedAt)) {
        sustainedUntil = 0;
        activeDeadline = 0;
        return "idle";
      }
      const startAt = now();
      if (sustainedUntil > startAt) {
        log(JSON.stringify({ event: "agy_cold_start_gate", outcome: "skipped_sustained", maxMs }));
        return "skipped_sustained";
      }
      const deadline = activeDeadline > startAt ? Math.min(activeDeadline, startAt + maxMs) : startAt + maxMs;
      if (deadline > activeDeadline) activeDeadline = deadline;
      let waiting = false;
      while (!signal.aborted && now() < deadline && busy(gateStartedAt)) {
        if (!waiting) {
          waiting = true;
          log(JSON.stringify({ event: "agy_cold_start_gate", outcome: "waiting", maxMs }));
        }
        await delay(Math.min(pollMs, Math.max(0, deadline - now())), undefined, { signal });
      }
      signal.throwIfAborted();
      const stillBusy = busy(gateStartedAt);
      if (!stillBusy) {
        sustainedUntil = 0;
        activeDeadline = 0;
        if (waiting) log(JSON.stringify({ event: "agy_cold_start_gate", outcome: "idle" }));
        return "idle";
      }
      sustainedUntil = now() + cooldownMs;
      if (activeDeadline <= deadline) activeDeadline = 0;
      if (waiting) log(JSON.stringify({ event: "agy_cold_start_gate", outcome: "timeout" }));
      return "timeout";
    },
    reset(): void {
      sustainedUntil = 0;
      activeDeadline = 0;
    },
  };
}
