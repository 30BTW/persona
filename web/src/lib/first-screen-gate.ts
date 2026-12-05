import type { Route } from "./router";
import { stripBase } from "./base";

// Leave room for several slow round trips without starving sidebar reads if the main transcript stalls.
const MAX_WAIT_MS = 4_000;
let release: (() => void) | undefined;
const firstMessages = new Promise<void>((resolve) => { release = resolve; });
let timer: ReturnType<typeof setTimeout> | undefined;

// A throttled transcript can outlast the sidebar's four seconds. Give it up to ten seconds after startup
// strings arrive, while bounding the wait for background lazy code if the hub never answers.
const REST_CATALOG_MAX_WAIT_MS = 10_000;
let releaseRest: (() => void) | undefined;

export function deferMainRestCatalog(): Promise<void> | undefined {
  const { pathname, hash } = window.location;
  const path = stripBase(pathname);
  if (!/^\/(?:persona\/?)?$/.test(path) || /^#\/?authorize-browser(?:\?|$)/.test(hash)) return undefined;
  return new Promise<void>((resolve) => {
    const events = new AbortController();
    const options = { capture: true, signal: events.signal };
    const deadline = setTimeout(openRestCatalogGate, REST_CATALOG_MAX_WAIT_MS);
    releaseRest = () => {
      clearTimeout(deadline);
      events.abort();
      releaseRest = undefined;
      resolve();
    };
    // Capture intent even if an overlay stops the event from bubbling.
    window.addEventListener("pointerdown", openRestCatalogGate, options);
    window.addEventListener("keydown", openRestCatalogGate, options);
  });
}

export function openRestCatalogGate(): void {
  releaseRest?.();
}

export function isFirstScreenGateOpen(): boolean {
  return release === undefined;
}

export function afterFirstMessages(): Promise<void> {
  if (release) timer ??= setTimeout(releaseSidebar, MAX_WAIT_MS);
  return firstMessages;
}

export function openFirstScreenGate(): void {
  openRestCatalogGate();
  releaseSidebar();
}

function releaseSidebar(): void {
  if (!release) return;
  clearTimeout(timer);
  release();
  release = undefined;
}

export function openFirstScreenGateForRoute(route: Route): void {
  if (route.name !== "persona" || route.sid) openFirstScreenGate();
}
