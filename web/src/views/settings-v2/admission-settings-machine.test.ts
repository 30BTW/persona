// @vitest-environment node
// Unit and seeded bounded property tests for the Admission Gate single-flight machine.
import { describe, expect, it } from "vitest";
import {
  PRODUCTION_ADMISSION_MACHINE_POLICY,
  canReloadAdmissionLatest,
  canStartAdmissionRefresh,
  initialAdmissionMachineState,
  shouldApplyAdmissionRead,
  stepAdmissionMachine,
  type AdmissionMachineEvent,
  type AdmissionMachineFlags,
  type AdmissionMachinePolicy,
  type AdmissionMachineState,
  type AdmissionOperation,
  type AdmissionPhase,
  type AdmissionSettleDecision,
  type AdmissionStartContext,
} from "./admission-settings-machine";

const IDLE: AdmissionMachineFlags = { loading: false, refreshing: false, saving: false };

function flagsFor(operation: AdmissionOperation): AdmissionMachineFlags {
  return {
    loading: operation === "initial",
    refreshing: operation === "refresh" || operation === "reload",
    saving: operation === "save",
  };
}

function phaseFor(operation: AdmissionOperation): AdmissionPhase {
  if (operation === "initial") return "loading";
  if (operation === "save") return "saving";
  return "refreshing";
}

function startEvent(
  operation: AdmissionOperation,
  controller: AbortController,
  context?: AdmissionStartContext,
): AdmissionMachineEvent {
  return { type: "start", operation, controller, context };
}

describe("admission settings single-flight machine", () => {
  it("aborts an in-flight refresh when save starts and clears refreshing on save settle", () => {
    let state = initialAdmissionMachineState();
    const initial = new AbortController();
    state = stepAdmissionMachine(state, startEvent("initial", initial));
    expect(state.phase).toBe("loading");
    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });
    expect(state.phase).toBe("idle");
    expect(state.flags).toEqual(IDLE);

    const refresh = new AbortController();
    state = stepAdmissionMachine(state, startEvent("refresh", refresh));
    expect(state.phase).toBe("refreshing");
    expect(state.flags).toEqual({ loading: false, refreshing: true, saving: false });

    // A draft edit that raced before the disabled render makes save eligible while the refresh is in flight.
    state = stepAdmissionMachine(state, { type: "sync", dirty: true });
    expect(state.dirty).toBe(true);

    const save = new AbortController();
    const refreshingGeneration = state.active!.generation;
    state = stepAdmissionMachine(state, startEvent("save", save, { dirty: true, valid: true }));
    expect(refresh.signal.aborted).toBe(true);
    expect(state.phase).toBe("saving");
    expect(state.flags).toEqual({ loading: false, refreshing: false, saving: true });
    expect(state.active?.controller).toBe(save);
    expect(state.active?.generation).toBeGreaterThan(refreshingGeneration);
    expect(state.dirty).toBe(true);

    // Late refresh completion and failure are stale and cannot change the save state.
    const beforeStale = state;
    expect(stepAdmissionMachine(state, { type: "resolve", generation: refreshingGeneration })).toBe(beforeStale);
    expect(stepAdmissionMachine(state, { type: "fail", generation: refreshingGeneration })).toBe(beforeStale);

    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });
    expect(state.phase).toBe("idle");
    expect(state.flags).toEqual(IDLE);
    expect(state.active).toBeNull();
    expect(state.dirty).toBe(false);
    expect(save.signal.aborted).toBe(false);
  });

  it("preserves a draft that becomes dirty while an ordinary refresh is in flight", () => {
    let state = initialAdmissionMachineState();
    const load = new AbortController();
    state = stepAdmissionMachine(state, startEvent("initial", load));
    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });

    const refresh = new AbortController();
    state = stepAdmissionMachine(state, startEvent("refresh", refresh));
    state = stepAdmissionMachine(state, { type: "sync", dirty: true });
    expect(state.dirty).toBe(true);
    const beforeResolve = state;
    expect(shouldApplyAdmissionRead(beforeResolve, "refresh")).toBe(false);

    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });
    expect(state.phase).toBe("idle");
    expect(state.flags).toEqual(IDLE);
    expect(state.active).toBeNull();
    expect(state.dirty).toBe(true);
    expect(state.draftRevision).toBe(beforeResolve.draftRevision);
    expect(state.baseRevision).toBe(beforeResolve.baseRevision);
  });

  it("blocks ordinary refresh while dirty and allows it after discard", () => {
    let state = initialAdmissionMachineState();
    const load = new AbortController();
    state = stepAdmissionMachine(state, startEvent("initial", load));
    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });
    state = stepAdmissionMachine(state, { type: "edit" });
    expect(state.dirty).toBe(true);
    expect(canStartAdmissionRefresh(state)).toBe(false);

    const blocked = new AbortController();
    const before = state;
    expect(stepAdmissionMachine(state, startEvent("refresh", blocked))).toBe(before);
    expect(blocked.signal.aborted).toBe(false);

    state = stepAdmissionMachine(state, { type: "discard" });
    expect(state.dirty).toBe(false);
    expect(canStartAdmissionRefresh(state)).toBe(true);
    const refresh = new AbortController();
    state = stepAdmissionMachine(state, startEvent("refresh", refresh));
    expect(state.active?.controller).toBe(refresh);
    expect(state.phase).toBe("refreshing");
  });

  it("keeps Reload latest recoverable after 409 even with a dirty draft, including a failed reload retry", () => {
    let state = initialAdmissionMachineState();
    const load = new AbortController();
    state = stepAdmissionMachine(state, startEvent("initial", load));
    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });
    state = stepAdmissionMachine(state, { type: "edit" });

    const save = new AbortController();
    state = stepAdmissionMachine(state, startEvent("save", save, { dirty: true, valid: true }));
    state = stepAdmissionMachine(state, { type: "fail", generation: state.generation, conflict: true });
    expect(state.phase).toBe("idle");
    expect(state.flags).toEqual(IDLE);
    expect(state.conflict).toBe(true);
    expect(state.dirty).toBe(true);
    expect(canReloadAdmissionLatest(state)).toBe(true);
    expect(canStartAdmissionRefresh(state, { dirty: true })).toBe(false);

    // Reload latest is not blocked by the dirty draft; its failure keeps conflict recovery available.
    const firstReload = new AbortController();
    state = stepAdmissionMachine(state, startEvent("reload", firstReload, { dirty: true }));
    expect(state.phase).toBe("refreshing");
    expect(state.active?.controller).toBe(firstReload);
    expect(canReloadAdmissionLatest(state)).toBe(false);
    state = stepAdmissionMachine(state, { type: "fail", generation: state.generation });
    expect(state.conflict).toBe(true);
    expect(state.dirty).toBe(true);
    expect(state.phase).toBe("idle");
    expect(canReloadAdmissionLatest(state)).toBe(true);

    const secondReload = new AbortController();
    state = stepAdmissionMachine(state, startEvent("reload", secondReload, { dirty: true }));
    expect(state.active?.controller).toBe(secondReload);
    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });
    expect(state.conflict).toBe(false);
    expect(state.dirty).toBe(false);
    expect(state.phase).toBe("idle");
    expect(canReloadAdmissionLatest(state)).toBe(false);
  });

  it("ignores concurrent starts while saving or refreshing except save superseding refresh", () => {
    let state = initialAdmissionMachineState();
    const load = new AbortController();
    state = stepAdmissionMachine(state, startEvent("initial", load));
    state = stepAdmissionMachine(state, { type: "resolve", generation: state.generation });

    const refresh = new AbortController();
    state = stepAdmissionMachine(state, startEvent("refresh", refresh));
    const duringRefresh = state;
    for (const operation of ["refresh", "initial", "reload"] as const) {
      expect(stepAdmissionMachine(state, startEvent(operation, new AbortController()))).toBe(duringRefresh);
    }
    expect(refresh.signal.aborted).toBe(false);
    // Edit and discard are disabled during refresh.
    expect(stepAdmissionMachine(state, { type: "edit" })).toBe(duringRefresh);
    expect(stepAdmissionMachine(state, { type: "discard" })).toBe(duringRefresh);

    const save = new AbortController();
    state = stepAdmissionMachine(state, startEvent("save", save, { dirty: true, valid: true }));
    const duringSave = state;
    for (const operation of ["save", "refresh", "initial", "reload"] as const) {
      expect(stepAdmissionMachine(state, startEvent(operation, new AbortController(), { dirty: true }))).toBe(duringSave);
    }
    expect(save.signal.aborted).toBe(false);
    expect(stepAdmissionMachine(state, { type: "edit" })).toBe(duringSave);
    expect(stepAdmissionMachine(state, { type: "discard" })).toBe(duringSave);
  });

  it("aborts the active controller on unmount and ignores late completions", () => {
    let state = initialAdmissionMachineState();
    const load = new AbortController();
    state = stepAdmissionMachine(state, startEvent("initial", load));
    state = stepAdmissionMachine(state, { type: "unmount" });
    expect(load.signal.aborted).toBe(true);
    expect(state.active).toBeNull();
    expect(state.mounted).toBe(false);
    const afterUnmount = state;
    expect(stepAdmissionMachine(state, { type: "resolve", generation: 1 })).toBe(afterUnmount);
    expect(stepAdmissionMachine(state, { type: "fail", generation: 1 })).toBe(afterUnmount);
    expect(stepAdmissionMachine(state, startEvent("refresh", new AbortController()))).toBe(afterUnmount);
  });
});

// ---------------------------------------------------------------------------
// Independent specification oracle for the bounded seeded property test.
// ---------------------------------------------------------------------------

interface OracleState {
  phase: AdmissionPhase;
  flags: AdmissionMachineFlags;
  generation: number;
  active: { generation: number; operation: AdmissionOperation; controller: AbortController } | null;
  dirty: boolean;
  conflict: boolean;
  mounted: boolean;
  draftRevision: number;
  baseRevision: number;
}

interface ControllerRecord {
  controller: AbortController;
  operation: AdmissionOperation;
  generation: number;
  status: "live" | "settled" | "superseded" | "unmounted";
}

interface Violation {
  code: string;
  step: number;
  kind: string;
  detail: string;
}

function initialOracle(): OracleState {
  return {
    phase: "idle",
    flags: { ...IDLE },
    generation: 0,
    active: null,
    dirty: false,
    conflict: false,
    mounted: true,
    draftRevision: 0,
    baseRevision: 0,
  };
}

function oracleAllows(state: OracleState, operation: AdmissionOperation, context: AdmissionStartContext): boolean {
  if (!state.mounted) return false;
  const dirty = context.dirty ?? state.dirty;
  switch (operation) {
    case "initial":
      return (state.phase === "idle" || state.phase === "loading") && !dirty;
    case "refresh":
      return state.phase === "idle" && !dirty;
    case "reload":
      return state.phase === "idle" && state.conflict;
    case "save":
      return (
        (state.phase === "idle" || state.phase === "refreshing") &&
        dirty &&
        !context.readOnly &&
        context.valid !== false
      );
  }
}

function sameFlags(a: AdmissionMachineFlags, b: AdmissionMachineFlags): boolean {
  return a.loading === b.loading && a.refreshing === b.refreshing && a.saving === b.saving;
}

function sameStateFields(a: AdmissionMachineState, b: AdmissionMachineState): boolean {
  return (
    a.phase === b.phase &&
    sameFlags(a.flags, b.flags) &&
    a.generation === b.generation &&
    (a.active?.controller ?? null) === (b.active?.controller ?? null) &&
    (a.active?.operation ?? null) === (b.active?.operation ?? null) &&
    (a.active?.generation ?? null) === (b.active?.generation ?? null) &&
    a.dirty === b.dirty &&
    a.conflict === b.conflict &&
    a.mounted === b.mounted &&
    a.draftRevision === b.draftRevision &&
    a.baseRevision === b.baseRevision
  );
}

function pushViolation(violations: Violation[], code: string, step: number, kind: string, detail: string) {
  if (violations.length < 200) violations.push({ code, step, kind, detail });
}

function compareToOracle(
  actual: AdmissionMachineState,
  oracle: OracleState,
  step: number,
  kind: string,
  violations: Violation[],
) {
  const problems: string[] = [];
  if (actual.phase !== oracle.phase) problems.push(`phase ${actual.phase} != ${oracle.phase}`);
  if (!sameFlags(actual.flags, oracle.flags)) problems.push(`flags ${JSON.stringify(actual.flags)} != ${JSON.stringify(oracle.flags)}`);
  if (actual.generation !== oracle.generation) problems.push(`generation ${actual.generation} != ${oracle.generation}`);
  if ((actual.active?.controller ?? null) !== (oracle.active?.controller ?? null)) problems.push("active controller differs");
  if ((actual.active?.operation ?? null) !== (oracle.active?.operation ?? null)) problems.push("active operation differs");
  if ((actual.active?.generation ?? null) !== (oracle.active?.generation ?? null)) problems.push("active generation differs");
  if (actual.dirty !== oracle.dirty) problems.push(`dirty ${actual.dirty} != ${oracle.dirty}`);
  if (actual.conflict !== oracle.conflict) problems.push(`conflict ${actual.conflict} != ${oracle.conflict}`);
  if (actual.mounted !== oracle.mounted) problems.push(`mounted ${actual.mounted} != ${oracle.mounted}`);
  if (actual.draftRevision !== oracle.draftRevision) problems.push(`draftRevision ${actual.draftRevision} != ${oracle.draftRevision}`);
  if (actual.baseRevision !== oracle.baseRevision) problems.push(`baseRevision ${actual.baseRevision} != ${oracle.baseRevision}`);
  if (problems.length > 0) pushViolation(violations, "SPEC:state", step, kind, problems.join("; "));
}

function checkActualInvariants(
  actual: AdmissionMachineState,
  oracle: OracleState,
  records: ControllerRecord[],
  step: number,
  kind: string,
  violations: Violation[],
) {
  const flags = actual.flags;
  // I1: refreshing and saving never overlap; at most one busy flag is set.
  if (flags.refreshing && flags.saving) pushViolation(violations, "I1", step, kind, "refreshing and saving both true");
  if (flags.loading && flags.saving) pushViolation(violations, "I1", step, kind, "loading and saving both true");
  if (flags.loading && flags.refreshing) pushViolation(violations, "I1", step, kind, "loading and refreshing both true");
  if (actual.active?.operation === "save" && flags.refreshing) {
    pushViolation(violations, "I1", step, kind, "save active while refreshing is true");
  }
  if ((actual.active?.operation === "refresh" || actual.active?.operation === "reload") && flags.saving) {
    pushViolation(violations, "I1", step, kind, "read active while saving is true");
  }

  // I2: refreshing is false whenever no read is in flight (and no operation means all flags false).
  const readActive = actual.active?.operation === "refresh" || actual.active?.operation === "reload";
  if (!readActive && flags.refreshing) pushViolation(violations, "I2", step, kind, "refreshing true without an in-flight read");
  if (actual.active === null && (flags.loading || flags.refreshing || flags.saving)) {
    pushViolation(violations, "I2", step, kind, `busy flag set with no active operation: ${JSON.stringify(flags)}`);
  }

  // I4: at most one un-aborted controller; every superseded or unmounted request is aborted.
  const live = records.filter((record) => record.status === "live");
  if (live.length > 1) pushViolation(violations, "I4", step, kind, `${live.length} live controllers`);
  for (const record of records) {
    if ((record.status === "superseded" || record.status === "unmounted") && !record.controller.signal.aborted) {
      pushViolation(violations, "I4", step, kind, `${record.operation} controller ${record.status} without abort`);
    }
    if (record.status === "live" && record.controller.signal.aborted) {
      pushViolation(violations, "I4", step, kind, `live ${record.operation} controller is already aborted`);
    }
  }
  const pendingUnAborted = records.filter(
    (record) => (record.status === "live" || record.status === "superseded") && !record.controller.signal.aborted,
  );
  if (pendingUnAborted.length > 1) {
    pushViolation(violations, "I4", step, kind, `${pendingUnAborted.length} un-aborted controllers in flight`);
  }

  // I5: a 409 conflict always leaves Reload latest recoverable while idle.
  if (oracle.conflict && oracle.mounted && oracle.phase === "idle" && !canReloadAdmissionLatest(actual)) {
    pushViolation(violations, "I5", step, kind, "Reload latest is not available after a 409 conflict");
  }
}

function applyOracleStep(
  oracle: OracleState,
  records: ControllerRecord[],
  actualBefore: AdmissionMachineState,
  actualAfter: AdmissionMachineState,
  event: AdmissionMachineEvent,
  step: number,
  kind: string,
  violations: Violation[],
) {
  const dirtyBefore = oracle.dirty;
  const conflictBefore = oracle.conflict;
  switch (event.type) {
    case "mount": {
      oracle.mounted = true;
      break;
    }
    case "unmount": {
      if (oracle.active) {
        const record = records.find((entry) => entry.controller === oracle.active!.controller);
        if (record) record.status = "unmounted";
        if (!oracle.active.controller.signal.aborted) {
          pushViolation(violations, "I4", step, kind, "unmount did not abort the active controller");
        }
        oracle.active = null;
      }
      oracle.mounted = false;
      oracle.phase = "idle";
      oracle.flags = { ...IDLE };
      break;
    }
    case "start": {
      const allowed = oracleAllows(oracle, event.operation, event.context ?? {});
      if (allowed) {
        if (oracle.active) {
          const previous = records.find((entry) => entry.controller === oracle.active!.controller);
          if (previous) previous.status = "superseded";
          if (!oracle.active.controller.signal.aborted) {
            pushViolation(violations, "I4", step, kind, `${event.operation} superseded a controller without aborting it`);
          }
        }
        oracle.generation += 1;
        oracle.active = { generation: oracle.generation, operation: event.operation, controller: event.controller };
        oracle.phase = phaseFor(event.operation);
        oracle.flags = flagsFor(event.operation);
        if (event.operation === "save") oracle.conflict = false;
        records.push({
          controller: event.controller,
          operation: event.operation,
          generation: oracle.generation,
          status: "live",
        });
        if (actualAfter.active?.controller !== event.controller) {
          if (event.operation === "reload" && oracle.conflict && oracle.dirty) {
            pushViolation(violations, "I5", step, kind, "Reload latest was blocked by a dirty draft");
          } else {
            pushViolation(violations, "SPEC:start", step, kind, `${event.operation} should start but did not`);
          }
        }
      } else {
        if (!sameStateFields(actualBefore, actualAfter)) {
          if (event.operation === "refresh" && (event.context?.dirty ?? oracle.dirty)) {
            pushViolation(violations, "I3", step, kind, "ordinary refresh started or changed state while draft is dirty");
          } else if (event.operation === "reload" && oracle.conflict && oracle.dirty) {
            pushViolation(violations, "I5", step, kind, "Reload latest was blocked by a dirty draft");
          } else if (oracle.phase === "saving" || oracle.phase === "refreshing") {
            pushViolation(
              violations,
              "SPEC:concurrent-start",
              step,
              kind,
              `${event.operation} was accepted during ${oracle.phase}`,
            );
          } else {
            pushViolation(violations, "SPEC:start", step, kind, `${event.operation} should be rejected but changed state`);
          }
        }
      }
      break;
    }
    case "resolve": {
      const active = oracle.active;
      if (oracle.mounted && active && active.generation === event.generation) {
        const record = records.find((entry) => entry.controller === active.controller);
        if (record) record.status = "settled";
        oracle.active = null;
        oracle.phase = "idle";
        oracle.flags = { ...IDLE };
        if (active.operation === "save") {
          oracle.conflict = false;
          oracle.dirty = false;
          oracle.baseRevision = oracle.draftRevision;
        } else if (active.operation === "refresh" && dirtyBefore) {
          // Spec: an ordinary refresh never overwrites a dirty draft; its result is discarded.
          if (!actualAfter.dirty) {
            pushViolation(violations, "I3", step, kind, "ordinary refresh cleared a dirty draft");
          }
        } else {
          oracle.conflict = false;
          oracle.dirty = false;
          oracle.baseRevision = oracle.draftRevision + 1;
          oracle.draftRevision = oracle.baseRevision;
        }
      } else if (!sameStateFields(actualBefore, actualAfter)) {
        if (actualBefore.active?.operation === "refresh" && dirtyBefore && !actualAfter.dirty) {
          pushViolation(violations, "I3", step, kind, "stale refresh overwrote a dirty draft");
        } else {
          pushViolation(violations, "SPEC:resolve", step, kind, "stale resolve changed state");
        }
      }
      if (actualBefore.active?.operation === "refresh" && dirtyBefore && !actualAfter.dirty) {
        pushViolation(violations, "I3", step, kind, "ordinary refresh cleared dirty draft");
      }
      break;
    }
    case "fail": {
      const active = oracle.active;
      if (oracle.mounted && active && active.generation === event.generation) {
        const record = records.find((entry) => entry.controller === active.controller);
        if (record) record.status = "settled";
        const conflict = active.operation === "save" && event.conflict === true;
        oracle.active = null;
        oracle.phase = "idle";
        oracle.flags = { ...IDLE };
        if (conflict) oracle.conflict = true;
      } else if (!sameStateFields(actualBefore, actualAfter)) {
        pushViolation(violations, "SPEC:fail", step, kind, "stale fail changed state");
      }
      break;
    }
    case "edit": {
      if (oracle.phase === "idle") {
        oracle.dirty = true;
        oracle.draftRevision += 1;
      } else if (!sameStateFields(actualBefore, actualAfter)) {
        pushViolation(violations, "SPEC:edit", step, kind, "edit changed state while busy");
      }
      break;
    }
    case "discard": {
      if (oracle.phase === "idle") {
        if (oracle.dirty || oracle.conflict) {
          oracle.dirty = false;
          oracle.conflict = false;
          oracle.draftRevision = oracle.baseRevision;
        }
      } else if (!sameStateFields(actualBefore, actualAfter)) {
        pushViolation(violations, "SPEC:discard", step, kind, "discard changed state while busy");
      }
      break;
    }
    case "sync": {
      if (oracle.dirty !== event.dirty) {
        oracle.dirty = event.dirty;
        oracle.draftRevision = event.dirty ? oracle.draftRevision + 1 : oracle.baseRevision;
      }
      break;
    }
  }
  if (oracle.conflict !== conflictBefore && oracle.conflict && !actualAfter.conflict) {
    pushViolation(violations, "I5", step, kind, "409 conflict was not retained");
  }
}

const RANDOM_KINDS = [
  "load",
  "refresh",
  "save",
  "discard",
  "edit",
  "sync",
  "resolve",
  "fail",
  "conflict409",
  "reloadLatest",
  "unmount",
  "mount",
] as const;
type RandomKind = (typeof RANDOM_KINDS)[number];
type TransitionCounts = Record<RandomKind, number>;

const KEY_TRANSITIONS: readonly RandomKind[] = [
  "load",
  "refresh",
  "save",
  "conflict409",
  "reloadLatest",
  "discard",
  "edit",
  "sync",
  "unmount",
  "mount",
];

const WEIGHTS: Record<RandomKind, number> = {
  load: 5,
  refresh: 10,
  save: 12,
  discard: 6,
  edit: 14,
  sync: 12,
  resolve: 20,
  fail: 12,
  conflict409: 8,
  reloadLatest: 6,
  unmount: 2,
  mount: 5,
};

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function chooseKind(rng: () => number): RandomKind {
  const total = RANDOM_KINDS.reduce((sum, kind) => sum + WEIGHTS[kind], 0);
  let roll = rng() * total;
  for (const kind of RANDOM_KINDS) {
    roll -= WEIGHTS[kind];
    if (roll < 0) return kind;
  }
  return "resolve";
}

function makeRandomEvent(kind: RandomKind, actual: AdmissionMachineState, rng: () => number): AdmissionMachineEvent {
  const targetGeneration = (): number => {
    if (actual.active && rng() < 0.85) return actual.active.generation;
    if (rng() < 0.3) return Math.max(0, actual.generation - 1);
    return actual.generation + 1;
  };
  switch (kind) {
    case "load":
      return startEvent("initial", new AbortController(), { dirty: actual.dirty });
    case "refresh":
      return startEvent("refresh", new AbortController(), { dirty: actual.dirty });
    case "save":
      return startEvent("save", new AbortController(), { dirty: actual.dirty, readOnly: false, valid: true });
    case "reloadLatest":
      return startEvent("reload", new AbortController(), { dirty: actual.dirty });
    case "discard":
      return { type: "discard" };
    case "edit":
      return { type: "edit" };
    case "sync":
      return { type: "sync", dirty: rng() < 0.7 ? !actual.dirty : actual.dirty };
    case "resolve":
      return { type: "resolve", generation: targetGeneration() };
    case "fail":
      return { type: "fail", generation: targetGeneration(), conflict: false };
    case "conflict409":
      return { type: "fail", generation: targetGeneration(), conflict: true };
    case "unmount":
      return { type: "unmount" };
    case "mount":
      return { type: "mount" };
  }
}

function isAcceptedStart(
  event: AdmissionMachineEvent,
  before: AdmissionMachineState,
  after: AdmissionMachineState,
): boolean {
  return (
    event.type === "start" &&
    after.generation === before.generation + 1 &&
    after.active?.generation === after.generation &&
    after.active?.operation === event.operation &&
    after.active?.controller === event.controller
  );
}

function effectiveTransition(
  kind: RandomKind,
  event: AdmissionMachineEvent,
  before: AdmissionMachineState,
  after: AdmissionMachineState,
): boolean {
  const contextDirty = event.type === "start" ? (event.context?.dirty ?? before.dirty) : before.dirty;
  switch (kind) {
    case "load":
      return (
        event.type === "start" &&
        isAcceptedStart(event, before, after) &&
        before.mounted &&
        (before.phase === "idle" || before.phase === "loading") &&
        !contextDirty
      );
    case "refresh":
      return (
        event.type === "start" &&
        isAcceptedStart(event, before, after) &&
        before.mounted &&
        before.phase === "idle" &&
        !contextDirty
      );
    case "save":
      return (
        event.type === "start" &&
        isAcceptedStart(event, before, after) &&
        before.mounted &&
        (before.phase === "idle" || before.phase === "refreshing") &&
        contextDirty &&
        !event.context?.readOnly &&
        event.context?.valid !== false
      );
    case "reloadLatest":
      return (
        event.type === "start" &&
        isAcceptedStart(event, before, after) &&
        before.mounted &&
        before.phase === "idle" &&
        before.conflict
      );
    case "conflict409":
      return (
        event.type === "fail" &&
        event.conflict === true &&
        before.mounted &&
        before.active?.operation === "save" &&
        before.active.generation === event.generation &&
        after.active === null &&
        after.phase === "idle" &&
        after.conflict
      );
    case "discard":
      return (
        event.type === "discard" &&
        before.mounted &&
        before.phase === "idle" &&
        (before.dirty || before.conflict) &&
        !after.dirty &&
        !after.conflict &&
        after.active === null
      );
    case "edit":
      return (
        event.type === "edit" &&
        before.mounted &&
        before.phase === "idle" &&
        after.dirty &&
        after.draftRevision > before.draftRevision
      );
    case "sync":
      return (
        event.type === "sync" &&
        before.mounted &&
        after.mounted &&
        after.dirty !== before.dirty
      );
    case "resolve":
      return (
        event.type === "resolve" &&
        before.mounted &&
        before.active?.generation === event.generation &&
        after.active === null &&
        after.phase === "idle"
      );
    case "fail":
      return (
        event.type === "fail" &&
        before.mounted &&
        before.active?.generation === event.generation &&
        after.active === null &&
        after.phase === "idle"
      );
    case "unmount":
      return (
        event.type === "unmount" &&
        before.mounted &&
        !after.mounted &&
        after.active === null &&
        after.phase === "idle" &&
        !after.flags.loading &&
        !after.flags.refreshing &&
        !after.flags.saving
      );
    case "mount":
      return event.type === "mount" && !before.mounted && after.mounted;
  }
}

function emptyCounts(): TransitionCounts {
  return Object.fromEntries(RANDOM_KINDS.map((kind) => [kind, 0])) as TransitionCounts;
}

const SEEDS = [0x51a7e5, 0x2c1b3d4e, 0x7f4a7c15, 0x9e3779b9, 0x12345678, 0xdeadbeef, 0x0badf00d, 0x5eed1234];
const STEPS_PER_SEED = 1200;

function runBounded(policy: AdmissionMachinePolicy): {
  violations: Violation[];
  generated: TransitionCounts;
  effective: TransitionCounts;
  startsAfterRemount: number;
} {
  const violations: Violation[] = [];
  const generated = emptyCounts();
  const effective = emptyCounts();
  let startsAfterRemount = 0;
  for (const seed of SEEDS) {
    const rng = mulberry32(seed);
    let actual = initialAdmissionMachineState();
    const oracle = initialOracle();
    const records: ControllerRecord[] = [];
    let remounted = false;
    for (let step = 0; step < STEPS_PER_SEED; step++) {
      const kind = chooseKind(rng);
      generated[kind] += 1;
      const event = makeRandomEvent(kind, actual, rng);
      const before = actual;
      actual = stepAdmissionMachine(actual, event, policy);
      if (effectiveTransition(kind, event, before, actual)) {
        effective[kind] += 1;
        if (kind === "mount") remounted = true;
        if (remounted && (kind === "load" || kind === "refresh" || kind === "save" || kind === "reloadLatest")) {
          startsAfterRemount += 1;
        }
      }
      applyOracleStep(oracle, records, before, actual, event, step, kind, violations);
      compareToOracle(actual, oracle, step, kind, violations);
      checkActualInvariants(actual, oracle, records, step, kind, violations);
    }
  }
  return { violations, generated, effective, startsAfterRemount };
}

function codes(violations: Violation[]): Set<string> {
  return new Set(violations.map((violation) => violation.code));
}

describe("admission settings seeded bounded property test", () => {
  it("production policy satisfies I1-I5 and the independent specification oracle for every seeded step", () => {
    const { violations, generated, effective, startsAfterRemount } = runBounded(
      PRODUCTION_ADMISSION_MACHINE_POLICY,
    );
    expect(violations).toEqual([]);
    for (const kind of RANDOM_KINDS) expect(generated[kind]).toBeGreaterThan(0);
    for (const kind of KEY_TRANSITIONS) expect(effective[kind]).toBeGreaterThan(0);
    expect(startsAfterRemount).toBeGreaterThan(0);
  });

  it("catches a save that does not abort an in-flight refresh (I4)", () => {
    const mutant: AdmissionMachinePolicy = {
      ...PRODUCTION_ADMISSION_MACHINE_POLICY,
      abortsActiveOnStart(state, operation) {
        if (operation === "save") return false;
        return PRODUCTION_ADMISSION_MACHINE_POLICY.abortsActiveOnStart(state, operation);
      },
    };
    const { violations } = runBounded(mutant);
    expect(violations.length).toBeGreaterThan(0);
    expect(codes(violations).has("I4")).toBe(true);
  });

  it("catches a save finally that leaves refreshing true (I2)", () => {
    const staleRefresh: AdmissionSettleDecision = {
      phase: "refreshing",
      flags: { loading: false, refreshing: true, saving: false },
    };
    const mutant: AdmissionMachinePolicy = {
      ...PRODUCTION_ADMISSION_MACHINE_POLICY,
      settle(state, operation, outcome) {
        if (operation === "save") return staleRefresh;
        return PRODUCTION_ADMISSION_MACHINE_POLICY.settle(state, operation, outcome);
      },
    };
    const { violations } = runBounded(mutant);
    expect(violations.length).toBeGreaterThan(0);
    expect(codes(violations).has("I2")).toBe(true);
  });

  it("catches an ordinary refresh allowed to overwrite a dirty draft (I3)", () => {
    const mutant: AdmissionMachinePolicy = {
      ...PRODUCTION_ADMISSION_MACHINE_POLICY,
      allowsStart(state, operation, context) {
        if (operation === "refresh") return state.mounted && state.phase === "idle";
        return PRODUCTION_ADMISSION_MACHINE_POLICY.allowsStart(state, operation, context);
      },
    };
    const { violations } = runBounded(mutant);
    expect(violations.length).toBeGreaterThan(0);
    expect(codes(violations).has("I3")).toBe(true);
  });

  it("catches concurrent starts allowed during saving or refreshing", () => {
    const mutant: AdmissionMachinePolicy = {
      ...PRODUCTION_ADMISSION_MACHINE_POLICY,
      allowsStart(state, operation, context) {
        if (state.phase === "saving" || state.phase === "refreshing") return state.mounted;
        return PRODUCTION_ADMISSION_MACHINE_POLICY.allowsStart(state, operation, context);
      },
    };
    const { violations } = runBounded(mutant);
    expect(violations.length).toBeGreaterThan(0);
    expect(codes(violations).has("SPEC:concurrent-start")).toBe(true);
  });

  it("catches a Reload latest that is blocked by a dirty draft after 409 (I5)", () => {
    const mutant: AdmissionMachinePolicy = {
      ...PRODUCTION_ADMISSION_MACHINE_POLICY,
      allowsStart(state, operation, context) {
        if (operation === "reload") {
          const dirty = context.dirty ?? state.dirty;
          return state.mounted && state.phase === "idle" && state.conflict && !dirty;
        }
        return PRODUCTION_ADMISSION_MACHINE_POLICY.allowsStart(state, operation, context);
      },
    };
    const { violations } = runBounded(mutant);
    expect(violations.length).toBeGreaterThan(0);
    expect(codes(violations).has("I5")).toBe(true);
  });
});
