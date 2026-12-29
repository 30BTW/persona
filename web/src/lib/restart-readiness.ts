// Loaded with the post-render version checker so a missing old asset cannot disable the gate.
import { isTasksContractsUnavailableError } from "../features/tasks/errors";
import { api } from "./api";
import type { Calm } from "./new-version";

/** Short probe timeout: the new slot answers fast once its managers and indexes are back. */
const PROBE_TIMEOUT_MS = 5_000;
/** How long "no Core Tasks here" must hold, with every other read answering, before it counts as the manager's own state
 *  (an older one, or the setting is off) and not a restart: a restart gives the same 409, for about nine seconds when
 *  measured. */
const NO_TASKS_MS = 300_000;

/** Whether the lists answer; "no-tasks" when only the task list refuses, because no connected manager offers it. */
export type ListsAnswer = boolean | "no-tasks";

/** The page's own reader: the hub takes the bearer token, not a cookie, so a bare fetch is answered 401 for ever and
 *  the reload never comes (#45542 live test 2026-12-29). It also reports a mandatory-upgrade refusal by itself. */
function probe(path: string): Promise<unknown> {
  return api(path, { timeout: PROBE_TIMEOUT_MS, dedupe: false, cache: "no-store" });
}

/**
 * Probe the exact first-screen reads the held lists will need after reload.
 *
 * The bare `/sessions?limit=1` and `/tasks/revision` probes answered 200 while the real federation queries were still
 * cold: the sidebar reads sessions with cross-machine hierarchy/roots/counts, the task page reads its filtered list,
 * and the Assistant task bar reads `/assistant/tasks` (observed ~10 s after the new slot served). Use the same
 * aggregation flags with one row so the probe exercises the manager fan-out without pulling the full pages, and
 * include the Assistant task bar endpoint (#45542 live test 2026-12-29).
 */
const READINESS_PATHS = [
  "/tasks?limit=1",
  "/sessions?limit=1&cross_machine_hierarchy=1&roots=1&summary=1&with_counts=1",
  "/assistant/tasks",
] as const;

export async function listsRecovered(): Promise<ListsAnswer> {
  const [tasks, ...others] = await Promise.allSettled(READINESS_PATHS.map((path) => probe(path)));
  if (others.some((r) => r.status === "rejected")) return false;
  if (tasks.status === "fulfilled") return true;
  return isTasksContractsUnavailableError(tasks.reason) && "no-tasks";
}

// The old shell and its rows stay mounted. Hidden Chromium tabs can coalesce timers to one tick per minute.
export function createReadinessGate(now: () => number, probeFn: () => Promise<ListsAnswer> = listsRecovered) {
  let generation = -1;
  let since: number | undefined;
  let last = 0;
  let answer: ListsAnswer = false;
  let probing = false;
  return {
    async gate(calm: Calm, version = 0): Promise<boolean> {
      if (generation !== version) {
        generation = version;
        since = undefined;
      }
      if (probing || calm.draft || calm.overlay || calm.held) return false;
      probing = true;
      try {
        const ok = await probeFn();
        if (generation !== version) return false;
        const time = now();
        // another answer starts the wait again: time spent on a restart's 409 never counts toward recovered lists
        if (!ok || ok !== answer || time - last > (calm.hidden ? 65_000 : 30_000) || time < last) since = undefined;
        last = time;
        answer = ok;
        if (!ok) return false;
        since ??= time;
        return time - since >= (ok === "no-tasks" ? NO_TASKS_MS : calm.hidden ? 60_000 : 90_000);
      } catch {
        since = undefined;
        return false;
      } finally {
        probing = false;
      }
    },
  };
}

// Serialize the read/write across same-origin tabs. Only a timestamp is shared, never the lists.
export async function reserveReload(now: number): Promise<boolean> {
  const key = "persona.lastBuildReload";
  const claim = () => {
    const previous = Number(localStorage.getItem(key));
    if (previous > 0 && now >= previous && now - previous < 10_000) return false;
    localStorage.setItem(key, String(now));
    return true;
  };
  try {
    return navigator.locks ? await navigator.locks.request(key, { ifAvailable: true }, lock => !!lock && claim()) : claim();
  } catch {
    // Storage may be disabled. Spread navigations without blocking the manual action.
    await new Promise(resolve => setTimeout(resolve, Math.random() * 8_000));
    return true;
  }
}

const gate = createReadinessGate(() => performance.now());
export async function readinessGate(calm: Calm, reload: () => void, version: number): Promise<void> {
  if (await gate.gate(calm, version) && await reserveReload(Date.now())) reload();
}
