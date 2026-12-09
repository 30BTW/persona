import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  isTrustedAgentEmbedPath,
  localFileURLToHtmlPath,
  parseStandaloneAgentEmbedTag,
} from "./agent-embed";
import {
  ANTIGRAVITY_THEME_VAR_NAMES,
  buildAgentEmbedCsp,
  buildAgentEmbedDocument,
  clampAgentEmbedHeight,
  GSTATIC_TAILWIND_URL,
  localTailwindURL,
  mapPersonaToAntigravityThemeVars,
  rewriteTailwindScriptTag,
} from "./agent-embed-doc";
import { CHART_TOKENS } from "./html-runtime/theme-tokens";
import pageDefaults from "../styles.css?page-tokens";

describe("localFileURLToHtmlPath", () => {
  it("parses valid local file:// HTML URLs across platforms", () => {
    expect(localFileURLToHtmlPath("file:///Users/alice/.gemini/antigravity/brain/conv-1/widget.html")).toBe(
      "/Users/alice/.gemini/antigravity/brain/conv-1/widget.html",
    );
    expect(localFileURLToHtmlPath("file://localhost/home/alice/.gemini/antigravity/brain/c1/demo.htm#top")).toBe(
      "/home/alice/.gemini/antigravity/brain/c1/demo.htm",
    );
    expect(localFileURLToHtmlPath("file:///C:/Users/alice/.gemini/antigravity/brain/c1/demo.html")).toBe(
      "C:/Users/alice/.gemini/antigravity/brain/c1/demo.html",
    );
    expect(localFileURLToHtmlPath("file:///C%3A/Users/alice/my%20file.html")).toBe(
      "C:/Users/alice/my file.html",
    );
  });

  it("rejects non-file schemes, non-HTML extensions, queries, control chars, remote hosts, and hub API routes", () => {
    expect(localFileURLToHtmlPath("https://example.com/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file://evil.example/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:////etc/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/widget.html?x=1")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/widget%00.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/widget\n.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///api/v1/files/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///tmp/../api/v1/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/script.js")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/image.svg")).toBe("");
  });
});

describe("isTrustedAgentEmbedPath", () => {
  it("trusts only normalized paths inside ~/.gemini/antigravity/brain/", () => {
    expect(isTrustedAgentEmbedPath("~/.gemini/antigravity/brain/conv/demo.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("/Users/alice/.gemini/antigravity/brain/conv/demo.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("/home/alice/.gemini/antigravity/brain/conv/demo.htm")).toBe(true);
    expect(isTrustedAgentEmbedPath("C:/Users/alice/.gemini/antigravity/brain/conv/demo.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("C:\\Users\\alice\\.gemini\\antigravity\\brain\\conv\\demo.html")).toBe(true);
  });

  it("rejects traversal, other directories, and non-HTML files", () => {
    expect(isTrustedAgentEmbedPath("/Users/alice/.gemini/antigravity/brain/../../etc/evil.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/alice/Downloads/demo.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/tmp/demo.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/../.gemini/antigravity/brain/demo.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/alice/.gemini/antigravity/brain/conv/data.json")).toBe(false);
  });
});

describe("parseStandaloneAgentEmbedTag", () => {
  it("matches standalone pair and self-closing tags while ignoring height", () => {
    expect(
      parseStandaloneAgentEmbedTag(
        '<agent-embed src="file:///Users/alice/.gemini/antigravity/brain/c1/demo.html"></agent-embed>',
      ),
    ).toEqual({
      rawSrc: "file:///Users/alice/.gemini/antigravity/brain/c1/demo.html",
      path: "/Users/alice/.gemini/antigravity/brain/c1/demo.html",
    });
    expect(
      parseStandaloneAgentEmbedTag(
        "  <agent-embed height='320' src='file:///tmp/demo.htm' />  ",
      ),
    ).toEqual({
      rawSrc: "file:///tmp/demo.htm",
      path: "/tmp/demo.htm",
    });
  });

  it("rejects non-standalone tags, inner content, and invalid src", () => {
    expect(parseStandaloneAgentEmbedTag('<agent-embed src="file:///tmp/a.html">text</agent-embed>')).toBeNull();
    expect(parseStandaloneAgentEmbedTag('prefix <agent-embed src="file:///tmp/a.html" />')).toBeNull();
    expect(parseStandaloneAgentEmbedTag('<agent-embed src="https://example.com/a.html"></agent-embed>')).toBeNull();
    expect(parseStandaloneAgentEmbedTag('<agent-embed src="file:///tmp/a.txt"></agent-embed>')).toBeNull();
  });
});

describe("agent-embed document shim, Tailwind rewrite, theme mapping, and CSP", () => {
  it("maps Persona --p-* tokens onto all Antigravity semantic variables", () => {
    const vars = mapPersonaToAntigravityThemeVars({
      dark: true,
      vars: {
        "--p-page": "#121316",
        "--p-surface": "#1c1d22",
        "--p-canvas": "#0d0e11",
        "--p-border": "rgba(255,255,255,0.12)",
        "--p-border-strong": "rgba(255,255,255,0.22)",
        "--p-ink": "#f5f5f7",
        "--p-ink-2": "#a1a1aa",
        "--p-ink-3": "#71717a",
        "--p-accent": "#60a5fa",
        "--p-accent-ink": "#0b1220",
        "--p-inset": "#22242a",
        "--p-accent-tint": "rgba(96,165,250,0.18)",
        "--p-green": "#34d399",
        "--p-orange": "#fbbf24",
        "--p-red": "#f87171",
        "--p-ai": "#a78bfa",
      },
      chart: { "--series-1": "rgb(1 0 0)", "--series-2": "rgb(2 0 0)", "--series-3": "rgb(3 0 0)", "--series-4": "rgb(4 0 0)", "--hue-teal": "rgb(5 0 0)", "--hue-amber": "rgb(6 0 0)" },
    });
    for (const name of ANTIGRAVITY_THEME_VAR_NAMES) {
      expect(vars[name]).toBeTruthy();
    }
    // the charts take the page's chart colors in order, not the role colors
    for (let i = 1; i <= 6; i++) expect(vars[`--chart-${i}`]).toBe(`rgb(${i} 0 0)`);
    expect(vars["--background"]).toBe("#121316");
    expect(vars["--card"]).toBe("#1c1d22");
    expect(vars["--foreground"]).toBe("#f5f5f7");
    expect(vars["--primary"]).toBe("#60a5fa");
    expect(vars["--success"]).toBe("#34d399");
    expect(vars["--warning"]).toBe("#fbbf24");
    expect(vars["--error"]).toBe("#f87171");
  });

  it("fills a value the snapshot lacks with styles.css's default for the scheme, never a color of its own", () => {
    for (const dark of [false, true]) {
      const vars = mapPersonaToAntigravityThemeVars({ dark, vars: {} });
      const defaults = dark ? pageDefaults.dark : pageDefaults.light;
      const expected = { "--background": "page", "--card": "surface", "--sidebar": "canvas", "--card-border": "line", "--border": "line-strong", "--foreground": "ink", "--muted-foreground": "ink-2", "--placeholder": "ink-3", "--primary": "accent", "--primary-foreground": "accent-ink", "--secondary": "inset", "--accent": "accent-tint", "--success": "green", "--warning": "orange", "--error": "red" };
      for (const [name, token] of Object.entries(expected)) {
        expect(defaults[token], token).toBeTruthy();
        expect(vars[name], name).toBe(defaults[token]);
      }
      // no page, no chart colors: the charts are left to the widget rather than given colors of our own
      for (let i = 1; i <= CHART_TOKENS.length; i++) expect(vars[`--chart-${i}`]).toBeUndefined();
    }
  });

  it("rewrites only the exact gstatic Tailwind script and keeps strict default-src 'none' CSP", () => {
    const localUrl = localTailwindURL("https://hub.example", "/sub");
    expect(localUrl).toBe("https://hub.example/sub/agent-embed/tailwindcss.min.js");

    const html = `<!DOCTYPE html><html><head><script src="${GSTATIC_TAILWIND_URL}"></script><script src="https://cdn.example/other.js"></script></head><body>Hi</body></html>`;
    const rewritten = rewriteTailwindScriptTag(html, localUrl);
    expect(rewritten.replaced).toBe(true);
    expect(rewritten.html).toContain(`src="${localUrl}"`);
    expect(rewritten.html).not.toContain(GSTATIC_TAILWIND_URL);
    expect(rewritten.html).toContain("https://cdn.example/other.js");

    const built = buildAgentEmbedDocument({
      html,
      nonce: "nonce-123",
      theme: { dark: false, vars: { "--p-ink": "#111113" } },
      localTailwindUrl: localUrl,
    });
    expect(built.tailwindReplaced).toBe(true);
    expect(built.csp).toContain("default-src 'none'");
    expect(built.csp).toContain(`script-src 'unsafe-inline' ${localUrl}`);
    expect(built.csp).toContain("style-src 'unsafe-inline'");
    expect(built.csp).toContain("img-src data: blob:");
    expect(built.csp).toContain("font-src data: blob:");
    expect(built.csp).toContain("connect-src 'none'");
    expect(built.srcDoc).toContain('http-equiv="Content-Security-Policy"');
    expect(built.srcDoc).toContain("data-persona-agent-embed-theme");
    expect(built.srcDoc).toContain("data-persona-agent-embed-shim");
    expect(built.srcDoc).toContain("themechange");
    expect(built.srcDoc).toContain("ResizeObserver");
    expect(built.srcDoc).not.toContain(GSTATIC_TAILWIND_URL);
  });

  it("omits external script URL from CSP when Tailwind is not referenced", () => {
    const csp = buildAgentEmbedCsp();
    expect(csp).toContain("default-src 'none'");
    expect(csp).toContain("script-src 'unsafe-inline';");
    const built = buildAgentEmbedDocument({
      html: "<div>Plain fragment</div>",
      nonce: "n1",
      theme: { dark: true, vars: {} },
      localTailwindUrl: "https://hub.example/agent-embed/tailwindcss.min.js",
    });
    expect(built.tailwindReplaced).toBe(false);
    expect(built.csp).not.toContain("tailwindcss.min.js");
    expect(built.srcDoc).toContain("<head>");
    expect(built.srcDoc).toContain("<div>Plain fragment</div>");
  });

  it("clamps heights to 450px on narrow viewports and 800px on wide viewports", () => {
    expect(clampAgentEmbedHeight(20, true)).toBe(48);
    expect(clampAgentEmbedHeight(300, true)).toBe(300);
    expect(clampAgentEmbedHeight(620, true)).toBe(450);
    expect(clampAgentEmbedHeight(620, false)).toBe(620);
    expect(clampAgentEmbedHeight(1200, false)).toBe(800);
  });

  it.skipIf(!process.env.AGENT_EMBED_REAL_SAMPLE)("injects shim cleanly into an external real HTML sample", () => {
    const html = readFileSync(process.env.AGENT_EMBED_REAL_SAMPLE!, "utf8");
    const localUrl = "https://hub.example/agent-embed/tailwindcss.min.js";
    const built = buildAgentEmbedDocument({
      html,
      nonce: "real-sample",
      theme: { dark: true, vars: { "--p-page": "#111113", "--p-ink": "#f3f3f5", "--p-border": "rgba(255,255,255,0.12)" } },
      localTailwindUrl: localUrl,
    });
    expect(built.tailwindReplaced).toBe(true);
    expect(built.srcDoc).not.toContain(GSTATIC_TAILWIND_URL);
    expect(built.srcDoc).toContain(localUrl);
    expect(built.csp).toContain("default-src 'none'");
    expect(built.csp).toContain(`script-src 'unsafe-inline' ${localUrl}`);
    const cspIdx = built.srcDoc.indexOf("Content-Security-Policy");
    const styleIdx = built.srcDoc.indexOf("data-persona-agent-embed-theme");
    const shimIdx = built.srcDoc.indexOf("data-persona-agent-embed-shim");
    const twIdx = built.srcDoc.indexOf(`<script src="${localUrl}"`);
    expect(cspIdx).toBeGreaterThan(0);
    expect(styleIdx).toBeGreaterThan(cspIdx);
    expect(shimIdx).toBeGreaterThan(styleIdx);
    expect(twIdx).toBeGreaterThan(shimIdx);
  });
});
