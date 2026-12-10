import { useSyncExternalStore } from "react";
import { ApiError, HubTimeoutError, READ_TIMEOUT_MS, api, credentialOwner, isNetworkFailure, subscribeCredentialOwner } from "./api";
import { whenFirstMessages } from "./first-screen-gate";
import { onAppSocket, onUIPlacementMessage } from "./store";
import { canReplayPlacementEdits, scopePlacementEdit, type UIPlacementEdit } from "./ui-placements-edits";
import { publicPlacementOwner, publicPlacementSource } from "./ui-placements-legacy-compat";
import { webUIPlacementScope, type UIPlacementFormFactor } from "./ui-placements-projection";
import {
  uIPlacementScope, type UIPlacementLayout, type UIPlacementOp, type UIPlacementOwnerRef, type UIPlacementPatch,
  type UIPlacementReceipt, type UIPlacementRecommendation, type UIPlacementRevision, type UIPlacementScope,
} from "./ui-placements-wire";

export type PublicPlacements = { layout: UIPlacementLayout; recommendation: UIPlacementRecommendation };

export type PublicPlacementReadOnlyReason = "not_ready" | "unsupported" | "owner_unavailable" | "owner_changed";
type ReadOnly = PublicPlacementReadOnlyReason;
type Conflict = "conflict" | "revision_conflict" | "recommendation_conflict" | "anchor_unavailable" | "outcome_unknown";

export type PublicPlacementPatchResult =
  | { status: "saved"; revision: UIPlacementRevision }
  | { status: "read_only"; reason: ReadOnly }
  | { status: "conflict"; reason: Conflict; latest?: PublicPlacements; refreshError?: unknown };

type Connection = {
  owner: UIPlacementOwnerRef;
  credential: string;
  lifetime: AbortController;
  observation: number;
};

const path = "/navigation/placements";

function ownerKey(owner: UIPlacementOwnerRef): string {
  // This cache accepts only the public owner kind.
  return JSON.stringify([owner.hub_scope, owner.manager_id]);
}

const cache = new Map<string, PublicPlacements>();
const listeners = new Set<() => void>();
let snapshot: PublicPlacements | undefined;
let live: Connection | undefined;
let pending: AbortController | undefined;
let readOnly: ReadOnly | undefined = "not_ready";
let observation = 0;

export function publicPlacementsSnapshot() {
  return snapshot;
}

export function publicPlacementsReadOnly(): PublicPlacementReadOnlyReason | undefined {
  return readOnly;
}

function notify() {
  listeners.forEach((listener) => listener());
}

function setReadOnly(reason: ReadOnly | undefined, silent = false) {
  if (readOnly === reason) return false;
  readOnly = reason;
  if (!silent) notify();
  return true;
}

function publish(next: PublicPlacements | undefined, forceNotify = false) {
  if (snapshot === next) {
    if (forceNotify) notify();
    return;
  }
  snapshot = next;
  notify();
}

function retire(reason: ReadOnly = "not_ready", silent = false) {
  pending?.abort();
  pending = undefined;
  live?.lifetime.abort();
  live = undefined;
  return setReadOnly(reason, silent);
}

function isCurrent(connection: Connection) {
  return connection.credential === credentialOwner() && live === connection;
}

function boundLayout(layout: UIPlacementLayout | undefined, key: string) {
  const source = publicPlacementOwner(layout?.owner);
  return layout && source && ownerKey(source) === key && typeof layout.revision === "string" && layout.revision !== ""
    && Array.isArray(layout.baseline) && Array.isArray(layout.overrides);
}

function isUnavailable(error: unknown) {
  return error instanceof ApiError && error.status === 503;
}

async function read(connection: Connection, signal = connection.lifetime.signal) {
  const key = ownerKey(connection.owner);
  const current = () => !signal.aborted && isCurrent(connection);
  const started = ++observation;
  try {
    const answer = await api<PublicPlacements>(path, {
      signal, priority: "low", skipManagerSelection: true, isAuthContextCurrent: current,
    });
    if (!current()) return;
    if (!boundLayout(answer.layout, key) || !Array.isArray(answer.recommendation?.baseline)
      || typeof answer.recommendation.digest !== "string" || answer.recommendation.digest === "") {
      throw new Error("Invalid public UI placements response");
    }
    if (started < connection.observation) return snapshot;
    const next = { layout: answer.layout, recommendation: answer.recommendation };
    connection.observation = started;
    const statusChanged = setReadOnly(undefined, true);
    cache.set(key, next);
    publish(next, statusChanged);
    return next;
  } catch (error) {
    if (current() && started >= connection.observation && isUnavailable(error)) {
      connection.observation = started;
      setReadOnly("owner_unavailable");
    }
    throw error;
  }
}

function refresh(connection: Connection) {
  pending?.abort();
  const controller = new AbortController();
  pending = controller;
  whenFirstMessages(() => {
    // The published same-owner cache or bundled layout remains usable on a failed background read.
    if (!controller.signal.aborted) void read(connection, controller.signal).catch(() => {});
  });
}

onUIPlacementMessage((message) => {
  if (message.type === "hello") {
    const { owner, readable } = publicPlacementSource(message);
    const statusChanged = retire(readable ? "not_ready" : owner ? "owner_unavailable" : "unsupported", true);
    if (owner && readable) {
      live = { owner, credential: credentialOwner(), lifetime: new AbortController(), observation: 0 };
      refresh(live);
    }
    publish(owner && cache.get(ownerKey(owner)), statusChanged);
    return;
  }
  const owner = publicPlacementOwner(message.owner);
  if (live && owner && ownerKey(live.owner) === ownerKey(owner)) refresh(live);
});

onAppSocket((connected) => {
  if (!connected) retire();
});

if (typeof window !== "undefined") subscribeCredentialOwner(() => {
  const statusChanged = retire("not_ready", true);
  cache.clear();
  publish(undefined, statusChanged);
});

function blocked(reason: ReadOnly): PublicPlacementPatchResult {
  return { status: "read_only", reason };
}

function patchConflict(error: unknown): Conflict | undefined {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "revision_conflict":
      case "recommendation_conflict":
      case "anchor_unavailable":
        return error.code;
    }
    if (error.status === 409) return "conflict";
    if (error.status >= 500) return "outcome_unknown";
  }
  if (error instanceof HubTimeoutError || isNetworkFailure(error)) return "outcome_unknown";
}

async function sendPatch(connection: Connection, patch: UIPlacementPatch): Promise<PublicPlacementPatchResult> {
  if (!isCurrent(connection)) return blocked("owner_changed");
  if (readOnly) return blocked(readOnly);
  try {
    const receipt = await api<UIPlacementReceipt>(path, {
      method: "PATCH", json: patch, skipManagerSelection: true, signal: connection.lifetime.signal, timeout: READ_TIMEOUT_MS,
      isAuthContextCurrent: () => isCurrent(connection),
    });
    if (!isCurrent(connection)) return blocked("owner_changed");
    if (!boundLayout(receipt.layout, ownerKey(connection.owner)) || receipt.layout.revision === patch.revision) {
      return { status: "conflict", reason: "outcome_unknown" };
    }
    // Acknowledgements can arrive out of order. Only GET publishes the canonical state used by the editor.
    refresh(connection);
    return { status: "saved", revision: receipt.layout.revision };
  } catch (error) {
    if (!isCurrent(connection)) return blocked("owner_changed");
    if (isUnavailable(error)) {
      connection.observation = ++observation;
      setReadOnly("owner_unavailable");
      return blocked("owner_unavailable");
    }
    const reason = patchConflict(error);
    if (reason) return { status: "conflict", reason };
    throw error;
  }
}

function previewConflict(
  base: PublicPlacements, current: PublicPlacements, operations: readonly UIPlacementOp[],
): PublicPlacementPatchResult | undefined {
  for (const op of operations) {
    if (op.op !== "adopt_recommendation") continue;
    if (op.revision !== base.layout.revision || op.revision !== current.layout.revision) {
      return { status: "conflict", reason: "revision_conflict" };
    }
    if (op.recommendation_digest !== base.recommendation.digest || op.recommendation_digest !== current.recommendation.digest) {
      return { status: "conflict", reason: "recommendation_conflict" };
    }
  }
}

/** Submit the batch against the snapshot the editor used. A write acknowledgement identifies its commit. The
 * shared snapshot follows a canonical GET, independently of when that acknowledgement arrived. */
export async function patchPublicUIPlacements({ base, formFactor, operations, scope }: {
  base: PublicPlacements | undefined;
  formFactor: UIPlacementFormFactor;
  operations: readonly UIPlacementEdit[];
  scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
}): Promise<PublicPlacementPatchResult> {
  const connection = live;
  if (readOnly || !connection || !base || !snapshot) return blocked(readOnly ?? "not_ready");
  const baseOwner = publicPlacementOwner(base.layout.owner);
  if (!isCurrent(connection) || !baseOwner || ownerKey(baseOwner) !== ownerKey(connection.owner)) return blocked("owner_changed");

  const target = scope === undefined ? webUIPlacementScope(formFactor) : uIPlacementScope(scope);
  const scoped = operations.map((edit) => scopePlacementEdit(edit, target));
  const patch = { owner: connection.owner, revision: base.layout.revision, operations: scoped };
  let result = previewConflict(base, snapshot, scoped) ?? await sendPatch(connection, patch);
  for (let replays = 0; result.status === "conflict"; replays++) {
    let latest: PublicPlacements | undefined;
    try {
      latest = await read(connection);
    } catch (refreshError) {
      if (!isCurrent(connection)) return blocked("owner_changed");
      if (isUnavailable(refreshError)) return blocked("owner_unavailable");
      return { ...result, refreshError };
    }
    if (!isCurrent(connection)) return blocked("owner_changed");
    if (readOnly || !latest) return blocked(readOnly ?? "not_ready");
    if (replays > 0 || result.reason === "outcome_unknown" || result.reason === "recommendation_conflict"
      || !canReplayPlacementEdits(base, latest, scoped)) return { ...result, latest };
    result = await sendPatch(connection, { ...patch, revision: latest.layout.revision });
  }
  return result;
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function usePublicUIPlacements() {
  return useSyncExternalStore(subscribe, publicPlacementsSnapshot, publicPlacementsSnapshot);
}

export function usePublicUIPlacementsReadOnly() {
  return useSyncExternalStore(subscribe, publicPlacementsReadOnly, publicPlacementsReadOnly);
}
