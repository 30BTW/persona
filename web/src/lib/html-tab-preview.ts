import { dirName, resolveRef } from "./files";
import { previewDocument, sandboxFor, type PreviewPolicy } from "./html-preview";
import { htmlFileViewPath, isHtmlFilePath } from "./machine-route";

const DEFAULT_TAB_POLICY: PreviewPolicy = { scripts: false, network: false };

/** Returns the sandbox flags for the dedicated machine HTML tab viewer under the active policy. */
export function sandboxForTab(policy: PreviewPolicy): string {
  // Keep the same opaque-origin isolation as HtmlPreview while letting top-level report links navigate the tab.
  return `${sandboxFor(policy)} allow-top-navigation-by-user-activation`;
}

export const htmlTabSandbox = sandboxForTab(DEFAULT_TAB_POLICY);

/** Resolves a report link on the same machine and keeps its fragment for navigation. */
export function resolveRelativeMachinePath(filePath: string, href: string): { path: string; hash: string } | null {
  const path = resolveRef(dirName(filePath), href);
  if (!path) return null;
  const hash = href.indexOf("#");
  return { path, hash: hash < 0 ? "" : href.slice(hash) };
}

/** Sanitizes redirects/schemes and rewrites links inside a machine HTML file without baking in CSP/policy headers yet. */
export function rewriteHtmlTabLinks(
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

  return { html: `<!doctype html>\n${doc.documentElement.outerHTML}`, title: doc.title.trim() };
}

/** Prepares report HTML for the sandboxed tab under the requested script/network policy, including links to companion files. */
export function rewriteHtmlForSandboxedTab(
  rawHtml: string,
  mid: string,
  filePath: string,
  downloadUrlOf: (path: string) => string,
  policy: PreviewPolicy = DEFAULT_TAB_POLICY,
): { html: string; title: string } {
  const rewritten = rewriteHtmlTabLinks(rawHtml, mid, filePath, downloadUrlOf);
  return { html: previewDocument(rewritten.html, policy), title: rewritten.title };
}
