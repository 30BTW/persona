export interface SignInPreserver {
  /** Persist what can be written synchronously. Called before the reload decision. */
  flush?: () => void;
  /** Whether this owner still has unsent work after its synchronous flush. */
  hasWork: () => boolean;
  /** Asynchronous durability work started by `flush` (for example an IndexedDB image write). */
  pending?: () => Promise<unknown> | undefined;
}

export interface SignInPreservationState {
  required: boolean;
  saving: boolean;
  /** A durable image write failed; the explicit reload must not silently discard that payload. */
  persistenceFailed: boolean;
  /** Each new interception episode increments this so a closed notice can be shown again. */
  generation: number;
}

export type SignInPreservationOutcome = "preserved" | "failed" | "recovered";

interface FlushResult {
  work: boolean;
  pending: Promise<unknown>[];
  writeFailed: boolean;
}

const preservers = new Set<SignInPreserver>();
const listeners = new Set<() => void>();
let generation = 0;
let recoveryEpoch = 0;
let snapshot: SignInPreservationState = { required: false, saving: false, persistenceFailed: false, generation: 0 };

function publish(next: Partial<SignInPreservationState>) {
  const merged = { ...snapshot, ...next };
  if (snapshot.required === merged.required && snapshot.saving === merged.saving
    && snapshot.persistenceFailed === merged.persistenceFailed && snapshot.generation === merged.generation) return;
  snapshot = merged;
  listeners.forEach((listener) => listener());
}

export function registerSignInPreserver(preserver: SignInPreserver): () => void {
  preservers.add(preserver);
  return () => { preservers.delete(preserver); };
}

export function subscribeSignInPreservation(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function signInPreservationState(): SignInPreservationState {
  return snapshot;
}

export function dismissSignInRequired(): void {
  if (!snapshot.required && !snapshot.persistenceFailed) return;
  generation++;
  recoveryEpoch++;
  publish({ required: false, saving: false, persistenceFailed: false, generation });
}

/** A successful hub request, recovered socket or completed probe can clear the notice without a reload. */
export function noteSignInRecovered(): void {
  dismissSignInRequired();
}

function flushAll(): FlushResult {
  const all = [...preservers];
  let flushFailed = false;
  // Flush every owner first: one owner's synchronous write (for example the composer saving its debounced text) can
  // become another owner's stored-work signal.
  for (const preserver of all) {
    try {
      preserver.flush?.();
    } catch {
      // A broken storage path is a reason not to reload, not to lose the in-memory payload.
      flushFailed = true;
    }
  }
  let work = flushFailed;
  let writeFailed = flushFailed;
  const pending: Promise<unknown>[] = [];
  for (const preserver of all) {
    try {
      if (preserver.hasWork()) work = true;
    } catch {
      work = true;
    }
    try {
      const write = preserver.pending?.();
      if (write) pending.push(write);
    } catch {
      writeFailed = true;
    }
  }
  return { work, pending, writeFailed };
}

function pendingWriteFailed(results: PromiseSettledResult<unknown>[], writeFailed: boolean): boolean {
  if (writeFailed) return true;
  return results.some((result) => {
    if (result.status === "rejected") return true;
    if (result.value === false) return true;
    return Boolean(result.value && typeof result.value === "object" && "failed" in result.value
      && (result.value as { failed?: unknown }).failed);
  });
}

async function settlePreservation(startRecovery: number, initial: FlushResult): Promise<SignInPreservationOutcome> {
  let seenGen = generation;
  let current = initial;
  let failed = current.writeFailed;

  for (let pass = 0; pass < 8; pass++) {
    const results = current.pending.length ? await Promise.allSettled(current.pending) : [];
    if (startRecovery !== recoveryEpoch || !snapshot.required) return "recovered";
    if (pendingWriteFailed(results, current.writeFailed)) {
      failed = true;
      break;
    }
    if (generation === seenGen) break;
    // A concurrent edge interception bumped generation while writes were settling: re-flush and wait for any new work.
    seenGen = generation;
    current = flushAll();
    if (current.writeFailed) {
      failed = true;
      break;
    }
  }

  if (startRecovery !== recoveryEpoch || !snapshot.required) return "recovered";
  publish({ required: true, saving: false, persistenceFailed: failed });
  return failed ? "failed" : "preserved";
}

/** Flushes every owner and returns true only when an immediate document reload cannot lose local work. */
export function preserveForSignInReload(): boolean {
  const { work, pending, writeFailed } = flushAll();
  if (!work) return true;
  const epoch = ++generation;
  publish({ required: true, saving: pending.length > 0, persistenceFailed: writeFailed, generation: epoch });
  if (pending.length) {
    void Promise.allSettled(pending).then((results) => {
      if (epoch !== generation || !snapshot.required || snapshot.generation !== epoch) return;
      publish({ saving: false, persistenceFailed: pendingWriteFailed(results, writeFailed) });
    });
  }
  return false;
}

/** Runs one preservation pass for an explicit user-initiated sign-in reload without duplicating flushAll().
 *  Returns "preserved" synchronously when no unsent work exists, or a Promise resolving to the settled outcome. */
export function prepareSignInReload(): "preserved" | Promise<SignInPreservationOutcome> {
  const initial = flushAll();
  if (!snapshot.required) {
    if (!initial.work) return "preserved";
    const epoch = ++generation;
    publish({ required: true, saving: initial.pending.length > 0, persistenceFailed: initial.writeFailed, generation: epoch });
    if (!snapshot.required) return Promise.resolve("recovered");
  }
  return settlePreservation(recoveryEpoch, initial);
}

/** For the notice's explicit action: finish durable writes. False means a write failed and reload must stay blocked. */
export async function finishSignInPreservation(): Promise<boolean> {
  const startRecovery = recoveryEpoch;
  const initial = flushAll();
  const outcome = await settlePreservation(startRecovery, initial);
  return outcome !== "failed";
}

/** Test isolation: remove registrations started by a module's previous test environment. */
export function resetSignInPreservationForTests(): void {
  preservers.clear();
  generation++;
  recoveryEpoch++;
  snapshot = { required: false, saving: false, persistenceFailed: false, generation: 0 };
  listeners.clear();
}
