import { posix } from "node:path";
import { externalBrowserURL, inHub } from "./urls.js";
import type { HubAddress } from "./urls.js";

/** Hub Admin: the hub's own `/admin` pages, with their own sign-in (docs/operations/admin.md). Letter case and
 *  percent-encoding do not matter, matching the hub's `adminPath` on decoded `r.URL.Path`. */
export function isHubAdmin(hub: HubAddress, candidate: string): boolean {
  let url: URL;
  try { url = new URL(candidate); } catch { return false; }
  if (!inHub(hub, url)) return false;
  const rawRelative = url.pathname.slice(hub.url.pathname.length);
  let decoded = rawRelative;
  try { decoded = decodeURIComponent(rawRelative); } catch { /* malformed escape: fall back to raw path */ }
  const cleaned = posix.normalize(`/${decoded}`).toLowerCase();
  return cleaned === "/admin" || cleaned.startsWith("/admin/");
}

/** Where a hub window sends a link of its page (#16992). */
export interface HubLinkTargets {
  /** Hub Admin's own window. Absent in that window itself, whose admin links stay in it. */
  readonly admin?: ((url: string) => void) | undefined;
  /** The system browser, for any other HTTP(S) address. */
  readonly browser: (url: string) => void;
}

/** New-window links stay here unless the Assistant has an auxiliary window for Hub Admin or the exact Hub `/file`
 *  route. Other HTTP(S) addresses go to the system browser; other schemes go nowhere. */
export function openNewWindowLink(hub: HubAddress | undefined, url: string, to: HubLinkTargets & {
  readonly here: (url: string) => void;
  readonly preview?: ((url: string) => void) | undefined;
}): void {
  if (hub && inHub(hub, url)) {
    if (to.admin && isHubAdmin(hub, url)) to.admin(url);
    else if (to.preview && new URL(url).pathname === `${hub.url.pathname}file`) to.preview(url);
    else to.here(url);
    return;
  }
  const external = externalBrowserURL(url);
  if (external) to.browser(external);
}

/** A navigation of the window's own page (`will-navigate`, `will-redirect`): true when it goes on. A page of the hub
 *  stays in the window, except Hub Admin when the window has an admin window to send it to. Anything else is refused,
 *  an HTTP(S) address handed to the system browser. */
export function keepNavigation(hub: HubAddress | undefined, url: string, to: HubLinkTargets): boolean {
  if (hub && inHub(hub, url)) {
    if (!to.admin || !isHubAdmin(hub, url)) return true;
    to.admin(url);
    return false;
  }
  const external = externalBrowserURL(url);
  if (external) to.browser(external);
  return false;
}

/** What the admin window needs of an Electron `BrowserWindow`. */
export interface AdminWindowLike {
  isDestroyed(): boolean;
  isVisible(): boolean;
  show(): void;
  focus(): void;
  destroy(): void;
  loadURL(url: string): Promise<void>;
  once(event: "closed", listener: () => void): unknown;
  readonly webContents: { getURL(): string; isDestroyed?(): boolean };
}

/** A navigation that a later one replaced: no failure of the window. */
const aborted = (error: unknown): boolean => (error as { code?: unknown } | undefined)?.code === "ERR_ABORTED";

/** Hub Admin's one window beside an Assistant window (#16992). An admin link opens it, or shows the one already open
 *  (on the link's page when it is another one); the Assistant window is never navigated. `close` goes with the
 *  Assistant window, whose hub and session the admin window shares. */
export class AdminWindow<W extends AdminWindowLike> {
  #window: W | undefined;
  #pendingUrl: string | undefined;
  #loadSeq = 0;

  constructor(private readonly create: () => W) {}

  get window(): W | undefined {
    return this.#window && !this.#window.isDestroyed() ? this.#window : undefined;
  }

  #safeURL(target: W): string | undefined {
    if (target.isDestroyed() || target.webContents.isDestroyed?.()) return undefined;
    try { return target.webContents.getURL(); } catch { return undefined; }
  }

  #safeDestroy(target: W): void {
    try { if (!target.isDestroyed()) target.destroy(); } catch { /* window already torn down */ }
  }

  #startLoad(target: W, url: string): void {
    const seq = ++this.#loadSeq;
    this.#pendingUrl = url;
    let loading: Promise<void>;
    try {
      loading = target.loadURL(url);
    } catch (error) {
      loading = Promise.reject(error);
    }
    loading.then(
      () => {
        if (this.#window === target && this.#loadSeq === seq) this.#pendingUrl = undefined;
      },
      error => {
        if (this.#window !== target || this.#loadSeq !== seq) return;
        this.#pendingUrl = undefined;
        // A failed load while the window is still hidden leaves no hidden window behind.
        if (!aborted(error) && !target.isDestroyed() && !target.isVisible()) this.#safeDestroy(target);
      },
    );
  }

  open(url: string): W {
    const open = this.window;
    if (open) {
      const currentTarget = open.webContents.isDestroyed?.() ? undefined : (this.#pendingUrl ?? this.#safeURL(open));
      if (currentTarget !== undefined) {
        if (currentTarget !== url) this.#startLoad(open, url);
        if (!open.isDestroyed()) {
          open.show();
          open.focus();
          return open;
        }
      } else {
        this.close();
      }
    }
    const created = this.create();
    this.#window = created;
    created.once("closed", () => {
      if (this.#window === created) {
        this.#window = undefined;
        this.#pendingUrl = undefined;
        this.#loadSeq++;
      }
    });
    this.#startLoad(created, url);
    return created;
  }

  close(): void {
    const open = this.window;
    this.#window = undefined;
    this.#pendingUrl = undefined;
    this.#loadSeq++;
    if (open) this.#safeDestroy(open);
  }
}

interface ImagePreviewOwner {
  on(event: "close", listener: () => void): unknown;
  readonly webContents: {
    on(event: "did-start-navigation", listener: (details: { isMainFrame: boolean; isSameDocument: boolean }) => void): unknown;
  };
}

/** A preview belongs to the visible top-level document, not the retained Hub session. */
export function bindImagePreviewCleanup(owner: ImagePreviewOwner, preview: { close(): void }): void {
  owner.webContents.on("did-start-navigation", details => {
    if (details.isMainFrame && !details.isSameDocument) preview.close();
  });
  // Close-to-tray prevents destruction, so the owner may never emit "closed".
  owner.on("close", () => preview.close());
}

/** One file preview per Assistant view. Only the latest load can show or close it. */
export class ImagePreviewWindow<W extends AdminWindowLike> {
  #window: W | undefined;
  #request: { readonly url: string } | undefined;

  constructor(private readonly create: () => W) {}

  open(url: string): void {
    let window = this.#window;
    if (!window || window.isDestroyed() || window.webContents.isDestroyed?.()) {
      this.close();
      window = this.create();
      this.#window = window;
      const created = window;
      created.once("closed", () => {
        if (this.#window === created) {
          this.#window = undefined;
          this.#request = undefined;
        }
      });
    }
    if (this.#request?.url === url) {
      if (window.isVisible()) window.focus();
      return;
    }
    const request = { url };
    this.#request = request;
    void this.#load(window, request);
  }

  async #load(window: W, request: { readonly url: string }): Promise<void> {
    try {
      await window.loadURL(request.url);
      if (this.#request !== request || window.isDestroyed()) return;
      window.show();
      if (!window.isDestroyed()) window.focus();
    } catch {
      if (this.#request === request) this.close();
    }
  }

  close(): void {
    const window = this.#window;
    this.#window = undefined;
    this.#request = undefined;
    if (window && !window.isDestroyed()) window.destroy();
  }
}
