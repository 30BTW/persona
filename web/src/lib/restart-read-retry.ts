// One bounded timer per independent list. Keep it with the reader so recovery never depends on an old asset.
import { isRestartGapError, jitteredDelay } from "./api";

const BASE_MS = 1_000;
const MAX_MS = 10_000;
const MAX_ATTEMPTS = 5;
/** Retries one restart-gap read with capped jittered backoff; a non-gap failure or the cap returns false. */
export class RestartReadRetry {
  private timer?: ReturnType<typeof setTimeout>;
  private attempts = 0;

  get waiting(): boolean {
    return this.timer !== undefined;
  }

  failed(error: unknown, retry: () => void): boolean {
    if (!isRestartGapError(error)) return false;
    if (this.waiting) return true;
    if (this.attempts >= MAX_ATTEMPTS) {
      this.reset();
      return false;
    }
    const delay = jitteredDelay(Math.min(MAX_MS, BASE_MS * 2 ** this.attempts));
    this.attempts += 1;
    this.timer = setTimeout(() => {
      this.timer = undefined;
      retry();
    }, delay);
    return true;
  }

  reset(): void {
    clearTimeout(this.timer);
    this.timer = undefined;
    this.attempts = 0;
  }
}
