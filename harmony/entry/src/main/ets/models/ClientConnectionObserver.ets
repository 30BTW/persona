import { releaseClientHook, subscribeClientHook } from './ClientBootstrap';

// Generation checks in request guards must remain plain reads. Only mounted observers of
// this particular client receive an invalidation when its transport owner or directory owners change.
const connectionListeners: WeakMap<Object, Set<() => void>> = new WeakMap();
const directoryListeners: WeakMap<Object, Set<() => void>> = new WeakMap();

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

export function observeClientDirectory(owner: Object, listener: () => void): () => void {
  const listeners = directoryListeners.get(owner) || new Set<() => void>();
  directoryListeners.set(owner, listeners);
  subscribeClientHook(listeners, listener);
  return (): void => releaseClientHook(listener);
}

export function publishClientDirectory(owner: Object): void {
  const listeners = directoryListeners.get(owner);
  if (listeners) Array.from(listeners).forEach((listener: () => void): void => listener());
}
