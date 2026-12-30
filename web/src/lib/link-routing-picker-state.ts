// Imperative open-request state and single-active-host claim for the governed link-routing overlay.
// No React or DOM here: the shell mounts LinkRoutingPickerHost in business hosts; click paths publish requests.
// The first-screen Markdown gate reads the visibility mirror in link-more to keep this registry off the startup chunk.
import { setLinkRoutingPickerVisible } from "./link-more";
import type { LinkRoutingContext } from "./link-routing-engine";

export interface LinkRoutingRequest {
  url: string;
  title?: string;
  manager?: string;
  context: LinkRoutingContext;
  /** Existing click flow for "open here" when the overlay chooses the current device. */
  openLocal?: () => void;
  /** Synchronously opened placeholder tab that preserves the click's user activation. */
  gesturePopup?: Window | null;
}

let current: LinkRoutingRequest | null = null;
const listeners = new Set<() => void>();

// Mount-ordered host IDs. Chat and the terminal panel can coexist (split view); only the first active host renders.
const hostOrder = new Set<symbol>();
const hostProjections = new Map<symbol, LinkRoutingHostProjection>();
let hostVersion = 0;

export interface LinkRoutingHostProjection {
  chooseMachine: boolean;
  rememberRule: boolean;
}

function emit(): void {
  hostVersion += 1;
  setLinkRoutingPickerVisible(getActiveLinkRoutingProjection()?.chooseMachine === true);
  listeners.forEach((listener) => listener());
}

export function openLinkRoutingRequest(request: LinkRoutingRequest): void {
  // A replacement request supersedes an earlier one. Close its still-unconsumed placeholder unless the new request
  // reuses the same window, so repeated publishes cannot leak blank tabs.
  const previousPopup = current?.gesturePopup;
  if (current !== null && previousPopup && previousPopup !== request.gesturePopup && !previousPopup.closed) {
    previousPopup.close();
  }
  current = request;
  emit();
}

export function closeLinkRoutingRequest(): void {
  if (current === null) return;
  // Published requests normally carry no popup (the visible picker closes it at publish time); this is a defensive
  // close for any request that still references an open placeholder.
  if (current.gesturePopup && !current.gesturePopup.closed) {
    current.gesturePopup.close();
  }
  current = null;
  emit();
}

export function getLinkRoutingRequest(): LinkRoutingRequest | null {
  return current;
}

export function subscribeLinkRoutingRequest(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function registerLinkRoutingHost(id: symbol): () => void {
  hostOrder.add(id);
  emit();
  return () => {
    hostOrder.delete(id);
    hostProjections.delete(id);
    emit();
  };
}

/** Publish the host's current placement projection so click paths can verify visibility before publishing. */
export function setLinkRoutingHostProjection(id: symbol, projection: LinkRoutingHostProjection): void {
  const previous = hostProjections.get(id);
  if (previous?.chooseMachine === projection.chooseMachine && previous?.rememberRule === projection.rememberRule) {
    return;
  }
  hostProjections.set(id, projection);
  emit();
}

export function getActiveLinkRoutingHost(): symbol | null {
  const first = hostOrder.values().next().value;
  return first ?? null;
}

export function getActiveLinkRoutingProjection(): LinkRoutingHostProjection | null {
  const id = getActiveLinkRoutingHost();
  return id === null ? null : hostProjections.get(id) ?? null;
}

/**
 * True only when an active, mounted host currently exposes the choose-machine entry. Click paths fall back to the
 * ordinary local open when this is false (host unmounted, placement hidden or still loading).
 */
export function canShowLinkRoutingPicker(): boolean {
  return getActiveLinkRoutingProjection()?.chooseMachine === true;
}

export function getLinkRoutingHostVersion(): number {
  return hostVersion;
}
