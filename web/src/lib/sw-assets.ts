import { ASSET_CACHE } from "./sw-routes";
import type { CacheLike } from "./sw-shell";

// A slow cache must leave room for a network request and one last cache lookup.
const CACHE_MS = 500;
const NETWORK_MS = 8_000;
const WRITE_MS = 8_000;

export async function bounded<T>(work: Promise<T>, ms = CACHE_MS): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([work, new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error("Service worker operation stalled")), ms);
    })]);
  } finally {
    clearTimeout(timer);
  }
}

// Read a separate branch to keep the original response URL and headers for native module loading.
async function waitForBody(response: Response, progress?: () => void): Promise<void> {
  if (!response.body) return;
  const reader = response.clone().body!.getReader();
  let deadline = Date.now() + NETWORK_MS;
  let next = 0;
  for (;;) {
    const { done, value } = await bounded(reader.read(), deadline - Date.now());
    if (done) return;
    if (!value.length) continue;
    const now = Date.now();
    deadline = now + NETWORK_MS;
    if (progress && now >= next) {
      next = now + 1000;
      progress();
    }
  }
}

// Reject on a timeout. Treating a timeout as a miss during verification would evict a usable shell.
export async function openCache(name: string): Promise<CacheLike> {
  const cache = await bounded(caches.open(name));
  return {
    match: (key, options) => bounded(cache.match(key, options)),
    keys: () => bounded(cache.keys()),
    delete: (key, options) => bounded(cache.delete(key, options)),
    async put(key, response) {
      // Cache.put consumes the body. Its storage deadline starts only after the last byte.
      await waitForBody(response);
      await bounded(cache.put(key, response), WRITE_MS);
    },
  };
}

// Abort a stalled download even when CacheStorage is unavailable.
export async function fetchAsset(req: RequestInfo, progress?: () => void): Promise<Response> {
  const controller = new AbortController();
  try {
    const response = await bounded(fetch(req, { signal: controller.signal }), NETWORK_MS);
    void waitForBody(response, progress).catch(() => controller.abort());
    return response;
  } catch (error) {
    controller.abort();
    throw error;
  }
}

export async function cachedAsset(req: Request): Promise<Response | undefined> {
  try {
    return await (await openCache(ASSET_CACHE)).match(req, { ignoreVary: true });
  } catch {
    return undefined;
  }
}
