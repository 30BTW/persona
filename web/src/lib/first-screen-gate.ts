import type { Route } from "./router";

// Leave room for several slow round trips without starving sidebar reads if the main transcript stalls.
const MAX_WAIT_MS = 4_000;
let release: (() => void) | undefined;
const firstMessages = new Promise<void>((resolve) => { release = resolve; });
let timer: ReturnType<typeof setTimeout> | undefined;

export function isFirstScreenGateOpen(): boolean {
  return release === undefined;
}

export function afterFirstMessages(): Promise<void> {
  if (release) timer ??= setTimeout(openFirstScreenGate, MAX_WAIT_MS);
  return firstMessages;
}

export function openFirstScreenGate(): void {
  if (!release) return;
  clearTimeout(timer);
  release();
  release = undefined;
}

export function openFirstScreenGateForRoute(route: Route): void {
  if (route.name !== "persona" || route.sid) openFirstScreenGate();
}
