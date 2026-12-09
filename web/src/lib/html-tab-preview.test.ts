// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import {
  htmlTabSandbox,
  resolveRelativeMachinePath,
  rewriteHtmlForSandboxedTab,
  rewriteHtmlTabLinks,
  sandboxForTab,
} from "./html-tab-preview";
import { htmlFileViewPath, machineFileViewPath, machineLocation } from "./machine-route";

describe("HTML tab preview", () => {
  it("round-trips the machine and path through the preview route", () => {
    const path = "/reports/a #1.HTM";
    const url = new URL(htmlFileViewPath("m/1", path), "https://example.com");
    const parts = url.pathname.slice(1).split("/").map(decodeURIComponent);
    expect(parts[1]).toBe("m/1");
    expect(machineLocation(parts, url.search)).toEqual({ subview: "html", path });
  });

  it("round-trips non-HTML companion file destinations without credentials", () => {
    for (const [folder, file] of [
      ["/reports/2026", "/reports/2026/a #1.pdf"],
      [String.raw`C:\Reports`, String.raw`C:\Reports\data.json`],
    ]) {
      const target = machineFileViewPath("m/1", file);
      expect(target).not.toContain("token=");
      const url = new URL(target, "https://example.com");
      const parts = url.pathname.slice(1).split("/").map(decodeURIComponent);
      expect(parts[1]).toBe("m/1");
      expect(machineLocation(parts, url.search)).toEqual({ subview: "files", path: folder, file });
    }
  });

  it("resolves report links relative to the current file on the source machine", () => {
    expect(resolveRelativeMachinePath("/reports/daily/index.html", "../report%20one.HTM?print=1#chart")).toEqual({
      path: "/reports/report one.HTM", hash: "#chart",
    });
    expect(resolveRelativeMachinePath(String.raw`C:\Reports\daily\index.html`, "../index.html")).toEqual({
      path: String.raw`C:\Reports\index.html`, hash: "",
    });
    expect(resolveRelativeMachinePath("/reports/index.html", "#top")).toBeNull();
    expect(resolveRelativeMachinePath("/reports/index.html", "https://example.com")).toBeNull();
  });

  it("rewrites links to companion reports, downloads, and destinations outside the preview", () => {
    const raw = `<!doctype html><html><head><title>Daily report</title>
      <base href="https://example.com/"><meta http-equiv="refresh" content="0;url=https://example.com/">
      </head><body>
      <a id="report" href="daily/report.html#chart">Report</a>
      <a id="archive" href="../index.htm">Archive</a>
      <a id="pdf" href="report.pdf">PDF</a>
      <a id="section" href="#top">Jump</a>
      <a id="external" href="https://example.com/news" target="_top">News</a>
      <a id="unsafe" href="javascript:void(0)" target="_top">Invalid</a>
      </body></html>`;
    const out = rewriteHtmlForSandboxedTab(raw, "m1", "/reports/2026/index.html", (path) => `/download?path=${encodeURIComponent(path)}`);
    const doc = new DOMParser().parseFromString(out.html, "text/html");
    const link = (id: string) => doc.querySelector<HTMLAnchorElement>(`#${id}`)!;

    expect(out.title).toBe("Daily report");
    expect(doc.querySelector("base[href], meta[http-equiv=refresh]")).toBeNull();
    expect(link("report").getAttribute("href")).toBe(`${htmlFileViewPath("m1", "/reports/2026/daily/report.html")}#chart`);
    expect(link("report").target).toBe("_top");
    expect(link("archive").getAttribute("href")).toBe(htmlFileViewPath("m1", "/reports/index.htm"));
    expect(link("pdf").getAttribute("href")).toBe("/download?path=%2Freports%2F2026%2Freport.pdf");
    expect(link("pdf").target).toBe("_blank");
    expect(link("section").getAttribute("href")).toBe("about:srcdoc#top");
    expect(link("section").target).toBe("_self");
    expect(link("external").target).toBe("_blank");
    expect(link("external").rel).toBe("noopener noreferrer");
    expect(link("unsafe").hasAttribute("href")).toBe(false);
  });

  it("derives tab sandbox flags per policy while preserving top navigation and opaque origin", () => {
    expect(htmlTabSandbox).toBe(sandboxForTab({ scripts: false, network: false }));
    expect(htmlTabSandbox).toContain("allow-top-navigation-by-user-activation");
    expect(htmlTabSandbox).not.toContain("allow-scripts");
    expect(htmlTabSandbox).not.toContain("allow-same-origin");

    const withScripts = sandboxForTab({ scripts: true, network: false });
    expect(withScripts).toContain("allow-scripts");
    expect(withScripts).toContain("allow-top-navigation-by-user-activation");
    expect(withScripts).not.toContain("allow-same-origin");
  });

  it("rewrites tab links without forcing CSP headers until previewDocument applies the active policy", () => {
    const raw = `<!doctype html><html><head><title>App</title><base href="https://example.com/"></head><body><a href="next.html">Next</a><script>boot()</script></body></html>`;
    const linked = rewriteHtmlTabLinks(raw, "m1", "/app/index.html", (p) => `/dl?p=${encodeURIComponent(p)}`);
    expect(linked.html).not.toContain("Content-Security-Policy");
    expect(linked.html).toContain(htmlFileViewPath("m1", "/app/next.html"));
    expect(rewriteHtmlForSandboxedTab(raw, "m1", "/app/index.html", (p) => p, { scripts: true, network: false }).html).toContain("script-src 'unsafe-inline'");
    expect(rewriteHtmlForSandboxedTab(raw, "m1", "/app/index.html", (p) => p, { scripts: true, network: true }).html).not.toContain("Content-Security-Policy");
  });
});
