import { dirName, resolveRef } from "./files";
import { previewDocument, sandboxFor } from "./html-preview";
import { htmlFileViewPath, isHtmlFilePath } from "./machine-route";

// Use the file viewer's default isolation. A user click can take this tab to the next report.
const policy = { scripts: false, network: false };
export const htmlTabSandbox = `${sandboxFor(policy)} allow-top-navigation-by-user-activation`;

/** Resolves a report link on the same machine and keeps its fragment for navigation. */
export function resolveRelativeMachinePath(filePath: string, href: string): { path: string; hash: string } | null {
  const path = resolveRef(dirName(filePath), href);
  if (!path) return null;
  const hash = href.indexOf("#");
  return { path, hash: hash < 0 ? "" : href.slice(hash) };
}

/** Prepares static report HTML for the sandboxed tab, including links to companion files. */
export function rewriteHtmlForSandboxedTab(
  rawHtml: string,
  mid: string,
  filePath: string,
  downloadUrlOf: (path: string) => string,
): { html: string; title: string } {
  const doc = new DOMParser().parseFromString(rawHtml, "text/html");
  for (const node of doc.querySelectorAll('base, meta[http-equiv="refresh" i]')) node.remove();

  for (const link of doc.querySelectorAll("a[href]")) {
    const href = (link.getAttribute("href") ?? "").replace(/[\t\n\r]/g, "").trim();
    if (href.startsWith("#")) {
      link.setAttribute("href", `about:srcdoc${href}`);
      link.setAttribute("target", "_self");
      continue;
    }
    const target = resolveRelativeMachinePath(filePath, href);
    if (target) {
      const html = isHtmlFilePath(target.path);
      link.setAttribute("href", (html ? htmlFileViewPath(mid, target.path) : downloadUrlOf(target.path)) + target.hash);
      link.setAttribute("target", html ? "_top" : "_blank");
    } else if (/^(?:https?:)?\/\//i.test(href)) {
      link.setAttribute("target", "_blank");
    } else {
      link.removeAttribute("href");
      continue;
    }
    link.setAttribute("rel", "noopener noreferrer");
  }

  return { html: previewDocument(`<!doctype html>\n${doc.documentElement.outerHTML}`, policy), title: doc.title.trim() };
}
