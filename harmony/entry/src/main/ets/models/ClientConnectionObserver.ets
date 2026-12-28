import { releaseClientHook, subscribeClientHook } from './ClientBootstrap';

// Generation checks in request guards must remain plain reads. Only mounted observers of
// this particular client receive an invalidation when its transport owner changes.
const connectionListeners: WeakMap<Object, Set<() => void>> = new WeakMap();

export function observeClientConnection(owner: Object, listener: () => void): () => void {
  const listeners = connectionListeners.get(owner) || new Set<() => void>();
  connectionListeners.set(owner, listeners);
  subscribeClientHook(listeners, listener);
  return (): void => releaseClientHook(listener);
}

export function publishClientConnection(owner: Object): void {
  const listeners = connectionListeners.get(owner);
  if (listeners) Array.from(listeners).forEach((listener: () => void): void => listener());
}
