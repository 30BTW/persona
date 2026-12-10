import { useSyncExternalStore } from "react";
import { api, credentialOwner, subscribeCredentialOwner } from "./api";
import { whenFirstMessages } from "./first-screen-gate";
import { onAppSocket, onUIPlacementMessage } from "./store";
import { publicPlacementOwner, publicPlacementSource } from "./ui-placements-legacy-compat";
import type { UIPlacementLayout, UIPlacementOwnerRef, UIPlacementRecommendation } from "./ui-placements-wire";

type PublicPlacements = { layout: UIPlacementLayout; recommendation: UIPlacementRecommendation };

function ownerKey(owner: UIPlacementOwnerRef): string {
  // This cache accepts only the public owner kind.
  return JSON.stringify([owner.hub_scope, owner.manager_id]);
}

const cache = new Map<string, PublicPlacements>();
const listeners = new Set<() => void>();
let snapshot: PublicPlacements | undefined;
let liveOwner: UIPlacementOwnerRef | undefined;
let pending: AbortController | undefined;

export function publicPlacementsSnapshot() {
  return snapshot;
}

function publish(next: PublicPlacements | undefined) {
  if (snapshot === next) return;
  snapshot = next;
  listeners.forEach((listener) => listener());
}

function stopReading() {
  pending?.abort();
  pending = undefined;
  liveOwner = undefined;
}

async function read(owner: UIPlacementOwnerRef, signal: AbortSignal) {
  const key = ownerKey(owner);
  const credential = credentialOwner();
  const current = () => !signal.aborted && credential === credentialOwner();
  try {
    const answer = await api<PublicPlacements>("/navigation/placements", {
      signal, priority: "low", skipManagerSelection: true, isAuthContextCurrent: current,
    });
    const source = publicPlacementOwner(answer.layout?.owner);
    if (!current() || !source || ownerKey(source) !== key ||
      !Array.isArray(answer.layout.baseline) || !Array.isArray(answer.layout.overrides) ||
      !Array.isArray(answer.recommendation?.baseline)) return;
    const next = { layout: answer.layout, recommendation: answer.recommendation };
    cache.set(key, next);
    publish(next);
  } catch {
    // The published same-owner cache or bundled layout remains usable on a 503 or a failed read.
  }
}

function refresh(owner: UIPlacementOwnerRef) {
  pending?.abort();
  const controller = new AbortController();
  pending = controller;
  whenFirstMessages(() => {
    if (!controller.signal.aborted) void read(owner, controller.signal);
  });
}

onUIPlacementMessage((message) => {
  if (message.type === "hello") {
    stopReading();
    const { owner, readable } = publicPlacementSource(message);
    publish(owner && cache.get(ownerKey(owner)));
    if (!owner || !readable) return;
    liveOwner = owner;
    refresh(owner);
    return;
  }
  const owner = publicPlacementOwner(message.owner);
  if (liveOwner && owner && ownerKey(liveOwner) === ownerKey(owner)) refresh(liveOwner);
});

onAppSocket((connected) => {
  if (!connected) stopReading();
});

if (typeof window !== "undefined") subscribeCredentialOwner(() => {
  stopReading();
  cache.clear();
  publish(undefined);
});

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function usePublicUIPlacements() {
  return useSyncExternalStore(subscribe, publicPlacementsSnapshot, publicPlacementsSnapshot);
}
