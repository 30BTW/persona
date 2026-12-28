// Pure single-flight state machine for the Admission Gate settings subpage.
// At most one operation and one live AbortController are in flight at a time.
// The production page and the seeded property/mutation tests share this reducer;
// tests can inject a policy to exercise real production paths with a single
// behavioral mutation.

export type AdmissionOperation = "initial" | "refresh" | "reload" | "save";
export type AdmissionPhase = "idle" | "loading" | "refreshing" | "saving";

export interface AdmissionMachineFlags {
  loading: boolean;
  refreshing: boolean;
  saving: boolean;
}

export interface AdmissionActiveOperation {
  generation: number;
  operation: AdmissionOperation;
  controller: AbortController;
}

export interface AdmissionMachineState {
  phase: AdmissionPhase;
  flags: AdmissionMachineFlags;
  generation: number;
  active: AdmissionActiveOperation | null;
  dirty: boolean;
  conflict: boolean;
  mounted: boolean;
  /** Monotonic counter of accepted draft edits; specs use it to detect silent overwrites. */
  draftRevision: number;
  /** Revision of the draft that matches the last applied server snapshot. */
  baseRevision: number;
}

export interface AdmissionStartContext {
  dirty?: boolean;
  readOnly?: boolean;
  valid?: boolean;
}

export type AdmissionOutcome = "success" | "conflict" | "error";

export interface AdmissionSettleDecision {
  phase: AdmissionPhase;
  flags: AdmissionMachineFlags;
}

export interface AdmissionMachinePolicy {
  allowsStart(state: AdmissionMachineState, operation: AdmissionOperation, context: AdmissionStartContext): boolean;
  abortsActiveOnStart(state: AdmissionMachineState, operation: AdmissionOperation): boolean;
  phaseOnStart(operation: AdmissionOperation): AdmissionPhase;
  flagsOnStart(operation: AdmissionOperation): AdmissionMachineFlags;
  settle(state: AdmissionMachineState, operation: AdmissionOperation, outcome: AdmissionOutcome): AdmissionSettleDecision;
  allowsEdit(state: AdmissionMachineState): boolean;
  allowsDiscard(state: AdmissionMachineState): boolean;
  appliesRead(state: AdmissionMachineState, operation: AdmissionOperation): boolean;
}

export type AdmissionMachineEvent =
  | { type: "mount" }
  | { type: "start"; operation: AdmissionOperation; controller: AbortController; context?: AdmissionStartContext }
  | { type: "resolve"; generation: number }
  | { type: "fail"; generation: number; conflict?: boolean }
  | { type: "edit" }
  | { type: "discard" }
  | { type: "sync"; dirty: boolean }
  | { type: "unmount" };

const IDLE_FLAGS: AdmissionMachineFlags = { loading: false, refreshing: false, saving: false };

function phaseForOperation(operation: AdmissionOperation): AdmissionPhase {
  switch (operation) {
    case "initial":
      return "loading";
    case "refresh":
    case "reload":
      return "refreshing";
    case "save":
      return "saving";
  }
}

function flagsForOperation(operation: AdmissionOperation): AdmissionMachineFlags {
  return {
    loading: operation === "initial",
    refreshing: operation === "refresh" || operation === "reload",
    saving: operation === "save",
  };
}

/** Product policy: dirty drafts block ordinary refresh, 409 recovery reloads even with a dirty draft,
 *  and a save may supersede an in-flight refresh. Every other start during an operation is ignored. */
export const PRODUCTION_ADMISSION_MACHINE_POLICY: AdmissionMachinePolicy = {
  allowsStart(state, operation, context = {}) {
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
  },
  abortsActiveOnStart(state) {
    return state.active !== null;
  },
  phaseOnStart: phaseForOperation,
  flagsOnStart: flagsForOperation,
  settle() {
    return { phase: "idle", flags: IDLE_FLAGS };
  },
  allowsEdit(state) {
    return state.phase === "idle";
  },
  allowsDiscard(state) {
    return state.phase === "idle";
  },
  appliesRead(state, operation) {
    if (operation === "refresh") return !state.dirty;
    return operation === "initial" || operation === "reload";
  },
};

export function initialAdmissionMachineState(): AdmissionMachineState {
  return {
    phase: "idle",
    flags: IDLE_FLAGS,
    generation: 0,
    active: null,
    dirty: false,
    conflict: false,
    mounted: true,
    draftRevision: 0,
    baseRevision: 0,
  };
}

export function stepAdmissionMachine(
  state: AdmissionMachineState,
  event: AdmissionMachineEvent,
  policy: AdmissionMachinePolicy = PRODUCTION_ADMISSION_MACHINE_POLICY,
): AdmissionMachineState {
  switch (event.type) {
    case "mount":
      return state.mounted ? state : { ...state, mounted: true };
    case "unmount": {
      if (!state.mounted && state.active === null) return state;
      if (state.active && !state.active.controller.signal.aborted) state.active.controller.abort();
      return {
        ...state,
        mounted: false,
        active: null,
        phase: "idle",
        flags: IDLE_FLAGS,
      };
    }
    case "start": {
      if (!policy.allowsStart(state, event.operation, event.context ?? {})) return state;
      if (state.active && policy.abortsActiveOnStart(state, event.operation)) {
        if (!state.active.controller.signal.aborted) state.active.controller.abort();
      }
      const generation = state.generation + 1;
      return {
        ...state,
        phase: policy.phaseOnStart(event.operation),
        flags: policy.flagsOnStart(event.operation),
        generation,
        active: { generation, operation: event.operation, controller: event.controller },
        conflict: event.operation === "save" ? false : state.conflict,
      };
    }
    case "resolve": {
      if (!state.mounted || !state.active || state.active.generation !== event.generation) return state;
      const operation = state.active.operation;
      const settled = policy.settle(state, operation, "success");
      const next: AdmissionMachineState = {
        ...state,
        phase: settled.phase,
        flags: settled.flags,
        active: null,
      };
      if (operation === "save") {
        next.conflict = false;
        next.dirty = false;
        next.baseRevision = state.draftRevision;
      } else if (policy.appliesRead(state, operation)) {
        next.conflict = false;
        next.dirty = false;
        next.baseRevision = state.draftRevision + 1;
        next.draftRevision = next.baseRevision;
      }
      return next;
    }
    case "fail": {
      if (!state.mounted || !state.active || state.active.generation !== event.generation) return state;
      const operation = state.active.operation;
      const conflict = operation === "save" && event.conflict === true;
      const settled = policy.settle(state, operation, conflict ? "conflict" : "error");
      return {
        ...state,
        phase: settled.phase,
        flags: settled.flags,
        active: null,
        conflict: conflict ? true : state.conflict,
      };
    }
    case "edit": {
      if (!policy.allowsEdit(state)) return state;
      return { ...state, dirty: true, draftRevision: state.draftRevision + 1 };
    }
    case "discard": {
      if (!policy.allowsDiscard(state)) return state;
      if (!state.dirty && !state.conflict) return state;
      return { ...state, dirty: false, conflict: false, draftRevision: state.baseRevision };
    }
    case "sync": {
      if (state.dirty === event.dirty) return state;
      return {
        ...state,
        dirty: event.dirty,
        draftRevision: event.dirty ? state.draftRevision + 1 : state.baseRevision,
      };
    }
  }
}

/** Ordinary refresh is available only when idle and the draft has no unsaved edits. */
export function canStartAdmissionRefresh(state: AdmissionMachineState, context: AdmissionStartContext = {}): boolean {
  return PRODUCTION_ADMISSION_MACHINE_POLICY.allowsStart(state, "refresh", context);
}

/** Explicit 409 recovery reload stays available with a dirty draft until the reload starts. */
export function canReloadAdmissionLatest(state: AdmissionMachineState): boolean {
  return state.mounted && state.conflict && state.phase === "idle";
}

/** A resolved read may replace the draft only when it cannot overwrite unsaved edits. */
export function shouldApplyAdmissionRead(state: AdmissionMachineState, operation: AdmissionOperation): boolean {
  return PRODUCTION_ADMISSION_MACHINE_POLICY.appliesRead(state, operation);
}
