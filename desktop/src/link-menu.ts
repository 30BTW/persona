import type { BaseWindow, BrowserWindow, ContextMenuParams } from "electron";
import { LINK } from "./shell-actions.js";
import type { DesktopStrings } from "./strings.js";
import { inHub } from "./urls.js";
import type { HubAddress } from "./urls.js";

const SAFE_LINK_SCHEMES = new Set(["http:", "https:", "mailto:", "tel:", "persona:"]);
const MAX_LINK_URL_LENGTH = 65_536;

function authorityOf(raw: string): string {
  const schemeEnd = raw.indexOf("://");
  if (schemeEnd === -1) return "";
  const rest = raw.slice(schemeEnd + 3);
  const end = rest.search(/[/?#]/);
  return end === -1 ? rest : rest.slice(0, end);
}

/** Validate a hyperlink URL before offering to copy it to the clipboard. */
export function copyableLinkURL(raw: string): string | undefined {
  if (typeof raw !== "string" || /\p{Cc}/u.test(raw)) return undefined;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > MAX_LINK_URL_LENGTH) return undefined;
  if (authorityOf(trimmed).includes("@")) return undefined;
  let url: URL;
  try {
    url = new URL(trimmed);
  } catch {
    return undefined;
  }
  if (!SAFE_LINK_SCHEMES.has(url.protocol)) return undefined;
  if (url.username || url.password) return undefined;
  if (url.protocol === "http:" || url.protocol === "https:") {
    return url.hostname && url.port !== "0" ? url.href : undefined;
  }
  if (url.protocol === "persona:") {
    return /^persona:\/\//i.test(trimmed) && url.hostname && url.port !== "0" ? url.href : undefined;
  }
  if (/^(?:mailto|tel):\/\//i.test(trimmed)) return undefined;
  if (url.protocol === "mailto:") {
    return url.pathname.trim() || url.search ? url.href : undefined;
  }
  return url.pathname.trim() ? url.href : undefined;
}

type LinkSource = Pick<ContextMenuParams, "mediaType" | "linkURL">;

/** Extract a copyable hyperlink target; signed <video> sources are never copied. */
export function linkMenuTarget(source: LinkSource): string | undefined {
  if (source.mediaType === "video") return undefined;
  return copyableLinkURL(source.linkURL);
}

type Native = Pick<typeof import("electron"), "Menu" | "clipboard">;

export function installLinkMenu(
  window: BrowserWindow,
  currentHub: () => HubAddress | undefined,
  strings: DesktopStrings,
  { Menu, clipboard }: Native,
  nativeWindow: BaseWindow = window,
): (params: ContextMenuParams) => boolean {
  const contents = window.webContents;
  let menuGeneration = 0;

  const showLinkMenu = (params: ContextMenuParams): boolean => {
    const generation = ++menuGeneration;
    const url = linkMenuTarget(params);
    if (!url || !strings[LINK.copy]) return false;
    const hub = currentHub();
    const frame = params.frame;
    if (
      !hub ||
      !frame ||
      frame !== contents.mainFrame ||
      (frame as { detached?: boolean }).detached ||
      window.isDestroyed() ||
      nativeWindow.isDestroyed() ||
      contents.isDestroyed() ||
      !inHub(hub, params.pageURL) ||
      contents.getURL() !== params.pageURL
    ) {
      return false;
    }
    const isCurrent = () =>
      generation === menuGeneration &&
      !window.isDestroyed() &&
      !nativeWindow.isDestroyed() &&
      !contents.isDestroyed() &&
      currentHub() === hub &&
      contents.mainFrame === frame &&
      !(frame as { detached?: boolean }).detached &&
      contents.getURL() === params.pageURL;
    const copyLink = () => {
      if (isCurrent()) clipboard.writeText(url);
    };
    Menu.buildFromTemplate([{ label: strings[LINK.copy]!, click: copyLink }]).popup({
      window: nativeWindow,
      x: params.x,
      y: params.y,
    });
    return true;
  };

  contents.on("context-menu", (event, params) => {
    if (event.defaultPrevented) {
      menuGeneration++;
      return;
    }
    if (showLinkMenu(params)) event.preventDefault();
  });

  return showLinkMenu;
}
