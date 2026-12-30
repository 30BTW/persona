import type { Event, Input } from "electron";

export const CLOSE_REQUEST_TIMEOUT_MS = 250;

export interface CloseShortcutContents {
  isDestroyed?(): boolean;
  isLoadingMainFrame?(): boolean;
  send(channel: string, ...args: unknown[]): void;
  on(event: "before-input-event", listener: (event: Event, input: Input) => void): void;
  removeListener?(event: "before-input-event", listener: (event: Event, input: Input) => void): void;
}

export interface CloseShortcutTarget {
  readonly webContents: CloseShortcutContents;
  readonly canAskRenderer: () => boolean;
  readonly closeWindow: () => void;
}

export interface CloseRequestHandle {
  handleReply(requestId: unknown, handled: unknown): void;
  cancel(fallbackClose?: boolean): void;
  dispose(): void;
}

function isDestroyed(contents: CloseShortcutContents): boolean {
  try {
    return contents.isDestroyed?.() === true;
  } catch {
    return true;
  }
}

/** True for macOS Cmd+W without extra modifiers or active IME composition, respecting layout letters (e.g. Dvorak/AZERTY). */
export function isMacCloseShortcut(
  input: Pick<Input, "type" | "key" | "code" | "meta" | "control" | "alt" | "shift" | "isComposing">,
): boolean {
  if (input.type !== "keyDown" || !input.meta || input.control || input.alt || input.shift || input.isComposing) {
    return false;
  }
  if (input.key.length === 1 && /[a-z]/i.test(input.key)) return input.key.toLowerCase() === "w";
  if (input.key.length === 1 && /^[\x20-\x7e]$/.test(input.key)) return false;
  return input.code === "KeyW";
}

const NOOP_HANDLE: CloseRequestHandle = {
  handleReply() {},
  cancel() {},
  dispose() {},
};

/**
 * Intercepts macOS Cmd+W on the foreground Hub WebContents so an open in-page right-hand pane can close first.
 * When nothing in the page handles it, or the renderer is unavailable / times out, closes the host window as usual.
 */
export class MacCloseShortcut {
  private readonly enabled: boolean;
  private readonly timeoutMs: number;

  constructor(platform: NodeJS.Platform, options?: { readonly timeoutMs?: number }) {
    this.enabled = platform === "darwin";
    this.timeoutMs = options?.timeoutMs ?? CLOSE_REQUEST_TIMEOUT_MS;
  }

  attach(target: CloseShortcutTarget): CloseRequestHandle {
    if (!this.enabled || isDestroyed(target.webContents)) return NOOP_HANDLE;

    let disposed = false;
    let nextId = 1;
    let pending: { readonly id: number; readonly timer: ReturnType<typeof setTimeout> } | undefined;

    const clearPending = () => {
      if (!pending) return;
      clearTimeout(pending.timer);
      pending = undefined;
    };

    const closeHost = () => {
      if (disposed) return;
      try {
        target.closeWindow();
      } catch {
        // Window may already be closing or destroyed.
      }
    };

    const onBeforeInput = (event: Event, input: Input) => {
      if (disposed || isDestroyed(target.webContents)) return;
      if (!isMacCloseShortcut(input)) return;
      if (input.isAutoRepeat) {
        if (pending || target.canAskRenderer()) event.preventDefault();
        return;
      }
      if (pending) {
        event.preventDefault();
        return;
      }
      if (!target.canAskRenderer() || target.webContents.isLoadingMainFrame?.() === true) {
        return;
      }
      event.preventDefault();
      const id = nextId++;
      const timer = setTimeout(() => {
        if (!pending || pending.id !== id) return;
        clearPending();
        if (!disposed && target.canAskRenderer()) closeHost();
      }, this.timeoutMs);
      timer.unref?.();
      pending = { id, timer };
      try {
        target.webContents.send("desktop:close-request", id);
      } catch {
        clearPending();
        closeHost();
      }
    };

    target.webContents.on("before-input-event", onBeforeInput);

    return {
      handleReply(requestId: unknown, handled: unknown) {
        if (disposed || !pending) return;
        if (typeof requestId !== "number" || requestId !== pending.id || typeof handled !== "boolean") return;
        clearPending();
        if (!handled) closeHost();
      },
      cancel(fallbackClose = false) {
        if (!pending) return;
        clearPending();
        if (fallbackClose && !disposed) closeHost();
      },
      dispose() {
        if (disposed) return;
        disposed = true;
        clearPending();
        if (!isDestroyed(target.webContents)) {
          try {
            target.webContents.removeListener?.("before-input-event", onBeforeInput);
          } catch {
            // Ignore teardown races.
          }
        }
      },
    };
  }
}
