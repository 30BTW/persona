// @vitest-environment jsdom
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import postcss, { parse, type ChildNode, type Container, type Rule } from "postcss";
import { describe, expect, it } from "vitest";
import { textScale } from "../lib/text-scale";
import { FONT_FALLBACKS, SERIF_LATIN_RANGE, SERIF_PROSE_CSS } from "./font-preference";

const initial = readFileSync("src/styles.css", "utf8");
const deferred = readFileSync("src/ui/font-assets/faces.css", "utf8");
const deferredSerif = readFileSync("src/ui/font-assets/serif.css", "utf8");
const streamInitial = readFileSync("src/ui/stream/stream.css", "utf8");
const css = parse(initial);
const serifCss = parse(deferredSerif);
const streamCss = parse(streamInitial);
const mono = [".font-mono", "code", "pre", "kbd", "samp", ".state-tally > span", ".cm-scroller"];
const latin = "U+0000-00FF,U+0131,U+0152-0153,U+02BB-02BC,U+02C6,U+02DA,U+02DC,U+0304,U+0308,U+0329,U+2000-206F,U+20AC,U+2122,U+2191,U+2193,U+2212,U+2215,U+FEFF,U+FFFD";

function ancestorSelectors(node: Container | ChildNode | undefined): string[] {
  const selectors: string[] = [];
  for (let current: Container | ChildNode | undefined = node; current; current = current.parent as Container | undefined) {
    if (current.type === "rule") selectors.push((current as Rule).selector);
  }
  return selectors.reverse();
}

function autospaceSelectorChains(root: ReturnType<typeof parse>): string[] {
  const chains: string[] = [];
  root.walkDecls("text-autospace", decl => {
    const chain = ancestorSelectors(decl.parent);
    if (chain.length > 0) chains.push(chain.join(" >> "));
  });
  return chains;
}

function faces(source: string) {
  const result: Record<string, string>[] = [];
  parse(source).walkAtRules("font-face", (rule) => {
    const face: Record<string, string> = {};
    rule.walkDecls(({ prop, value }) => { face[prop] = value; });
    result.push(face);
  });
  return result;
}

function propertiesIn(root: ReturnType<typeof parse>, selector: string) {
  const values: Record<string, string> = {};
  root.walkRules(rule => {
    if (rule.selectors.includes(selector)) rule.walkDecls(decl => { values[decl.prop] = decl.value; });
  });
  return values;
}

function properties(selector: string) {
  return propertiesIn(css, selector);
}

it("sets a scalable root typography baseline on body without touching html rem math", async () => {
  expect(properties("html")["font-size"]).toBeUndefined();
  expect(properties("body")).toMatchObject({
    "font-size": "var(--text-meta)",
    "line-height": "var(--text-meta--line-height)",
  });
  const scaled = await postcss([textScale()]).process(initial, { from: "src/styles.css" });
  const scaledBody = propertiesIn(scaled.root, "body");
  expect(scaledBody["font-size"]).toBe("calc(var(--text-meta) * var(--text-scale, 1))");
  expect(scaledBody["line-height"]).toBe("var(--text-meta--line-height)");
});

it("keeps non-test web sources free of phantom Tailwind utility classes", () => {
  const walk = (dir: string, out: string[] = []): string[] => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const full = join(dir, entry.name);
      if (entry.isDirectory()) {
        if (entry.name !== "__tests__") walk(full, out);
      } else if (/\.(?:ts|tsx|css)$/.test(entry.name) && !/\.(?:test|spec)\./.test(entry.name)) {
        out.push(full);
      }
    }
    return out;
  };
  const globalPhantom = /(?<![\w-])(text-body-sm|text-body|text-micro|text-title|text-muted|text-ok)(?![\w-])/;
  const globalHits: string[] = [];
  for (const file of walk("src")) {
    const match = readFileSync(file, "utf8").match(globalPhantom);
    if (match) globalHits.push(`${file}: ${match[1]}`);
  }
  expect(globalHits).toEqual([]);

  const scopedPhantom = /(?<![\w-])(text-danger|bg-bg)(?![\w-])/;
  for (const file of ["src/views/FileOpenPage.tsx", "src/views/assistant/TaskGoal.tsx"]) {
    expect(readFileSync(file, "utf8"), file).not.toMatch(scopedPhantom);
  }
});

it("keeps Inter variants out of code and preserves tabular digits", () => {
  expect(properties("html")).toMatchObject({ "text-autospace": "normal" });
  expect(properties("body")).toMatchObject({
    "text-autospace": "normal",
    "font-optical-sizing": "auto",
    "font-kerning": "normal",
    "font-synthesis": "style",
    "line-break": "strict",
    "font-feature-settings": '"cv02", "cv03", "cv04", "cv05", "cv11"',
  });
  expect(properties("body")["text-rendering"]).toBeUndefined();
  for (const selector of mono) {
    expect(properties(selector)["font-feature-settings"]).toBe('"liga" 0, "calt" 0');
    expect(properties(selector)["text-autospace"]).toBe("no-autospace");
  }
  for (const selector of ["code", "pre", "kbd", "samp", ".cm-scroller"]) {
    expect(properties(selector)["line-break"]).toBe("auto");
  }
  expect(properties(".state-tally > span")["font-variant-numeric"]).toBe("tabular-nums");
  // Global html/body autospace covers all locales and chrome without redundant :lang(zh) rules.
  // Walk full ancestor selector chains so nested rules under a :lang(zh) block cannot slip through.
  const autospaceChains = autospaceSelectorChains(css);
  expect(autospaceChains.length).toBeGreaterThan(0);
  expect(autospaceChains.filter(chain => chain.includes(":lang(zh)"))).toEqual([]);
  // Self-check that nested :lang(zh) autospace rules are detected by the chain walker.
  const nestedSample = parse(".prose-j:lang(zh) { & :is(p, li) { text-autospace: normal; } }");
  expect(autospaceSelectorChains(nestedSample).some(chain => chain.includes(":lang(zh)"))).toBe(true);
});

it("keeps antialiased smoothing and regular 400 prose weight across light and dark modes", () => {
  expect(properties("body")).toMatchObject({
    "-webkit-font-smoothing": "antialiased",
    "-moz-osx-font-smoothing": "grayscale",
  });
  // No rule should override light-mode smoothing to auto (which triggers macOS CoreText CJK dilation).
  css.walkDecls(/^(?:-webkit-font-smoothing|-moz-osx-font-smoothing)$/, decl => {
    expect(decl.value, `${ancestorSelectors(decl.parent).join(" >> ")} ${decl.prop}`).not.toBe("auto");
  });
  // Keep .prose-j at 400 Regular so discrete CJK fallback fonts (e.g. PingFang SC) never snap up to 500 Medium.
  expect(properties(".prose-j")["font-weight"]).toBe("400");
  expect(properties(".dark .prose-j")["font-weight"]).toBeUndefined();
  expect(properties(".prose-j strong")["font-weight"]).toBe("600");
  expect(properties(".prose-j :is(h1, h2, h3, h4)")["font-weight"]).toBe("600");
});

it("uses integer @theme font-size tokens with paired integer line heights and tuned tracking", () => {
  const tokens: Record<string, string> = {};
  css.walkAtRules("theme", atRule => {
    atRule.walkDecls(decl => {
      if (decl.prop.startsWith("--text-")) tokens[decl.prop] = decl.value;
    });
  });
  const sizeEntries = Object.entries(tokens).filter(([prop]) => !prop.includes("--", 2));
  expect(sizeEntries.length).toBeGreaterThanOrEqual(5);
  for (const [prop, value] of sizeEntries) {
    // Reject fractional px tokens such as 14.5px / 12.5px / 11.5px.
    expect(value, prop).toMatch(/^\d+px$/);
    const size = Number.parseInt(value, 10);
    const lh = tokens[`${prop}--line-height`];
    expect(lh, `${prop}--line-height`).toMatch(/^calc\(\d+ \/ \d+\)$/);
    const [, num, den] = lh!.match(/^calc\((\d+) \/ (\d+)\)$/)!;
    expect(Number(den), `${prop}--line-height denominator`).toBe(size);
    expect(Number(num), `${prop}--line-height numerator`).toBeGreaterThan(size);
    expect(tokens[`${prop}--letter-spacing`], `${prop}--letter-spacing`).toBeDefined();
  }
  expect(tokens).toMatchObject({
    "--text-card-title": "15px",
    "--text-card-title--line-height": "calc(22 / 15)",
    "--text-card-title--letter-spacing": "-.01em",
    "--text-meta": "13px",
    "--text-meta--line-height": "calc(20 / 13)",
    "--text-meta--letter-spacing": "-.005em",
    "--text-tree-row": "13px",
    "--text-tree-row--line-height": "calc(18 / 13)",
    "--text-tree-row--letter-spacing": "-.005em",
    "--text-label": "12px",
    "--text-label--line-height": "calc(16 / 12)",
    "--text-label--letter-spacing": "0em",
    "--text-submeta": "11px",
    "--text-submeta--line-height": "calc(16 / 11)",
    "--text-submeta--letter-spacing": ".01em",
  });
  expect(properties(".uppercase:is(.text-submeta, .text-\\[11px\\], .text-\\[10\\.5px\\])")).toMatchObject({
    "--tw-tracking": ".06em",
    "letter-spacing": ".06em",
  });
});

it("lets tracking utilities override the default monospace spacing", () => {
  for (const selector of mono) {
    expect(properties(selector)["--tw-tracking"]).toBe("normal");
    expect(properties(selector)["letter-spacing"]).toBe("normal");
    css.walkRules(rule => {
      if (!rule.selectors.includes(selector)) return;
      rule.walkDecls("letter-spacing", () => {
        expect(rule.parent).toMatchObject({ type: "atrule", name: "layer", params: "components" });
      });
    });
  }
});

it("relaxes tracking and leading from the largest prose heading to body copy", () => {
  const steps = [" h1", " h2", " h3", " h4", ""].map(suffix => {
    const rule = properties(".prose-j" + suffix);
    return [rule["letter-spacing"], rule["line-height"]];
  });
  expect(steps).toEqual([["-.025em", "1.2"], ["-.02em", "1.25"], ["-.015em", "1.3"], ["-.01em", "1.35"], ["-.01em", "1.7"]]);
});

it("measures prose without constraining the ancestors of wide blocks", () => {
  const host = document.createElement("div");
  const blocks = [
    '<div class="code-block"></div>', "<pre></pre>", '<div class="md-table"></div>', '<div class="md-table-wrap"></div>',
    "<table></table>", '<div class="katex-display"></div>', "<img>", '<div class="card-ui"></div>',
  ];
  host.innerHTML = `<div class="prose-j"><h1></h1><blockquote><p></p></blockquote><ul><li></li>
    ${blocks.map(block => `<li><ol><li><blockquote>${block}</blockquote></li></ol></li>`).join("")}
    </ul><div class="card-ui"><p></p></div></div>
    <div class="prose-j prose-compact"><p></p></div>
    <div data-export-sheet><div class="prose-j"><p></p></div></div>
    <div data-work-detail><div class="prose-j"><p></p></div></div>`;
  const measured: string[] = [];
  css.walkDecls("max-width", decl => {
    const rule = decl.parent;
    if (decl.value !== "65ch" || rule?.type !== "rule" || rule.parent?.type !== "rule") return;
    const selector = rule.selector.replace("&", rule.parent.selector);
    measured.push(...Array.from(host.querySelectorAll(selector), el => el.tagName));
  });
  expect(measured).toEqual(["H1", "BLOCKQUOTE", "P", "LI"]);
  expect(properties("&:is(h1, h2, h3, h4)")["text-wrap"]).toBe("balance");
  expect(properties("&:is(p, li, blockquote)")["text-wrap"]).toBe("pretty");
  expect(properties(".prose-j")["max-width"]).toBe("100%");
  expect(properties(".prose-j table")["overflow-x"]).toBe("auto");
});

it("uses the transcript column as the prose measure in conversations at every chat width", () => {
  const measure = css.nodes.find(node => node.type === "rule" && node.selector.startsWith(".prose-j :is(p, li, blockquote, h1"));
  const caps: { selector: string; value: string }[] = [];
  if (measure?.type === "rule") measure.walkDecls("max-width", decl => {
    if (decl.parent?.type === "rule") caps.push({ selector: decl.parent.selector, value: decl.value });
  });
  const root = document.documentElement;
  const host = document.createElement("div");
  host.innerHTML = '<div data-chat-scroll><div data-answer><div class="prose-j"><p></p></div></div></div><div class="prose-j"><p></p></div>';
  document.body.append(host);
  // Every nested override is one :where(), so they tie on specificity and the last match wins.
  const cap = (el: Element) => caps.filter(({ selector }) => selector.startsWith("&:not(") || el.matches(selector.replace("&", ""))).at(-1)?.value;
  const [reply, outside] = host.querySelectorAll("p");
  const lang = root.lang;
  try {
    for (const language of ["en", "zh-Hans"]) {
      root.lang = language;
      for (const width of [undefined, "focus", "comfort", "wide"]) {
        if (width) root.dataset.chatWidth = width; else delete root.dataset.chatWidth;
        expect(cap(reply)).toBe("none");
        expect(cap(outside)).toBe("65ch");
      }
    }
  } finally {
    delete root.dataset.chatWidth;
    root.lang = lang;
    host.remove();
  }
});

it("keeps the more specific first-child reset and later compact overrides", () => {
  const margins = ["1.5em 0 .45em", "1.4em 0 .4em", "1.2em 0 .35em", "1.15em 0 .25em"];
  const compact = ".prose-compact :is(p, ul, ol, blockquote, pre, table, h1, h2, h3, h4, h5, h6)";
  const order: string[] = [];
  css.walkRules(rule => { order.push(rule.selector); });
  margins.forEach((margin, i) => {
    const heading = `.prose-j h${i + 1}`;
    expect(properties(heading).margin).toBe(margin);
    expect(order.indexOf(heading)).toBeLessThan(order.indexOf(compact));
  });
  expect(properties(".prose-j > :first-child")["margin-top"]).toBe("0");
  expect(properties(compact).margin).toBe(".2em 0");
  expect(properties(".prose-compact :is(h1, h2, h3, h4, h5, h6)")["line-height"]).toBe("inherit");
});

it("sizes only inline code optically", () => {
  expect(properties(".prose-j code")["font-size"]).toBe(".88em");
  expect(properties(".prose-j pre code")["font-size"]).toBe("inherit");
});

it("sets fenced poetry and poem blocks in the literary face without touching default code", () => {
  expect(properties(":root")["--font-literary"]).toBe('"LXGW WenKai", "Kaiti SC", "STKaiti", "Noto Serif CJK SC", "Source Han Serif SC", Georgia, serif');
  const host = document.createElement("div");
  host.innerHTML = '<div class="prose-j"><div class="code-block"><pre><code class="language-poetry"></code></pre></div>' +
    '<pre><code class="language-poetry"></code></pre>' +
    '<div class="md-code-block"><pre><code class="language-poem"></code></pre></div></div>';
  const blockCode = host.querySelector(".code-block code")!;
  const barePoetry = host.querySelector(".prose-j > pre code")!;
  const wrappedBarePoem = host.querySelector(".md-code-block code")!;
  for (const lang of ["language-poetry", "language-poem"]) {
    const code = `.prose-j pre code.${lang}`;
    expect(properties(code)).toMatchObject({
      "font-family": "var(--font-literary)",
      "font-size": "1em",
      "font-weight": "400",
      "letter-spacing": "0.1em",
      "line-height": "2.1",
      "line-break": "strict",
      "hanging-punctuation": "allow-end",
      "font-feature-settings": '"halt" 1',
    });
    // Neither the normal nor the .prose-j.prose-j verse rule may force wrapping on a CodeBlock: its Wrap button owns
    // data-wrap, and an always-on pre-wrap/anywhere declaration would make that button lie.
    for (const selector of [code, `.prose-j.prose-j pre code.${lang}`]) {
      expect(propertiesIn(css, selector)["white-space"]).toBeUndefined();
      expect(propertiesIn(css, selector)["overflow-wrap"]).toBeUndefined();
    }
    for (const bare of [
      `.prose-j:not(.code-block) > pre code.${lang}`,
      `.prose-j :not(.code-block) > pre code.${lang}`,
    ]) {
      expect(properties(bare)).toMatchObject({ "white-space": "pre-wrap", "overflow-wrap": "anywhere" });
    }
    expect(properties(`${code} :is(strong, b, .hljs-strong)`)["font-weight"]).toBe("400");
  }
  expect(blockCode.matches(".prose-j:not(.code-block) > pre code.language-poetry")).toBe(false);
  expect(blockCode.matches(".prose-j :not(.code-block) > pre code.language-poetry")).toBe(false);
  expect(barePoetry.matches(".prose-j:not(.code-block) > pre code.language-poetry")).toBe(true);
  expect(wrappedBarePoem.matches(".prose-j :not(.code-block) > pre code.language-poem")).toBe(true);
  // stream.css supplies the two states the button switches between: unwrapped pre by default, pre-wrap/anywhere under
  // data-wrap="true", with the code inheriting both from its pre.
  expect(propertiesIn(streamCss, ".prose-j.prose-j pre")).toMatchObject({ "white-space": "pre", "overflow-x": "auto" });
  expect(propertiesIn(streamCss, ".prose-j.prose-j pre code")).toMatchObject({ "white-space": "inherit", "overflow-wrap": "inherit" });
  expect(propertiesIn(streamCss, '.prose-j.prose-j :is([data-wrap="true"] pre, pre[data-wrap="true"])'))
    .toMatchObject({ "white-space": "pre-wrap", "overflow-wrap": "anywhere", "overflow-x": "hidden" });
  expect(properties(".prose-j pre:has(> code:is(.language-poetry, .language-poem))")).toMatchObject({
    "font-size": "1em",
    "line-height": "2.1",
  });
  expect(properties(".prose-j .code-block:has(> pre > code:is(.language-poetry, .language-poem))")["border-left"]).toContain("var(--accent)");
  expect(properties(".prose-j pre code")["font-family"]).toBe("var(--font-mono)");
  expect(properties("code")["font-feature-settings"]).toBe('"liga" 0, "calt" 0');
});

describe("font loading", () => {
  it("matches local Latin metrics to the shipped fonts at first paint", () => {
    const local = faces(initial);
    expect(local).toHaveLength(7);
    expect(local.map((f) => f["font-family"])).toEqual(expect.arrayContaining(['"Inter Fallback"', '"Inter Fallback DejaVu"', '"JetBrains Mono Fallback"']));
    for (const face of local) {
      const isMono = face["font-family"] === '"JetBrains Mono Fallback"';
      const isBold = face["font-weight"] === "600 900";
      const dejavu = face["font-family"] === '"Inter Fallback DejaVu"';
      expect(face.src).toMatch(/^local\("[^"]+"\)(, local\("[^"]+"\))*$/);
      expect(face["unicode-range"]).toBe(latin);
      expect(face["font-weight"]).toBe(isMono ? "100 800" : face["font-style"] === "italic" ? "100 900" : isBold ? "600 900" : "100 500");
      expect(face["line-gap-override"]).toBe("0%");
      const expectedAdjust = isMono ? "99.7%" : dejavu ? (isBold ? "89%" : "94%") : (isBold ? "101%" : "107%");
      expect(face["size-adjust"]).toBe(expectedAdjust);
      const scale = parseFloat(face["size-adjust"]) / 100;
      expect(parseFloat(face["ascent-override"]) * scale).toBeCloseTo(isMono ? 102 : 96.88, 1);
      expect(parseFloat(face["descent-override"]) * scale).toBeCloseTo(isMono ? 30 : 24.12, 1);
    }
  });

  it("keeps the default and inline code stacks stable through deferred registration", () => {
    for (const kind of ["sans", "mono"] as const) {
      expect(initial).toContain(`--font-${kind}: ${FONT_FALLBACKS[kind]};`);
    }
    const inline = deferred.match(/--font-inline-code: ([^;]+);/)![1];
    expect(inline).toMatch(/^"JetBrains Mono", "JetBrains Mono Fallback", /);
    expect(initial).toContain(`var(--font-inline-code, ${inline})`);
  });

  it("keeps the native language name utility independent of the webfont stack", () => {
    expect(initial).toMatch(/\.font-system\s*\{\s*font-family:\s*system-ui, sans-serif;\s*\}/);
  });

  it("defers the Latin variable faces including real Inter italic", () => {
    const shipped = faces(deferred);
    expect(shipped).toHaveLength(3);
    for (const style of ["normal", "italic"]) {
      expect(shipped).toContainEqual(expect.objectContaining({
        "font-family": "Inter", "font-style": style, "font-weight": "100 900",
        src: `url("./inter-latin-wght-${style}.woff2") format("woff2")`,
      }));
      expect(existsSync(`src/ui/font-assets/inter-latin-wght-${style}.woff2`)).toBe(true);
    }
    for (const face of shipped) {
      expect(face["font-display"]).toBe("swap");
      expect(face["unicode-range"]).toBe(latin);
      expect(face["font-family"]).not.toContain("Serif");
    }
  });

  it("isolates Source Serif 4 Variable and its metric-adjusted fallbacks off default first paint", () => {
    expect(initial).not.toContain("Source Serif 4");
    expect(deferred).not.toContain("Source Serif 4");

    const serifFaces = faces(deferredSerif);
    const localFallbacks = serifFaces.filter((f) => f.src.startsWith("local("));
    const webfonts = serifFaces.filter((f) => f.src.startsWith("url("));
    expect(webfonts).toHaveLength(2);
    for (const style of ["normal", "italic"]) {
      expect(webfonts).toContainEqual(expect.objectContaining({
        "font-family": '"Source Serif 4 Variable"', "font-style": style, "font-weight": "200 900",
        "font-display": "swap",
        src: `url("./source-serif-4-latin-wght-${style}.woff2") format("woff2")`,
        "unicode-range": SERIF_LATIN_RANGE,
      }));
      expect(existsSync(`src/ui/font-assets/source-serif-4-latin-wght-${style}.woff2`)).toBe(true);
    }

    const expectedFamilies = ['"Source Serif 4 Fallback"', '"Source Serif 4 Fallback Times"', '"Source Serif 4 Fallback DejaVu"'];
    for (const source of [localFallbacks, faces(SERIF_PROSE_CSS)]) {
      expect(source).toHaveLength(9);
      expect(source.map((f) => f["font-family"])).toEqual(expect.arrayContaining(expectedFamilies));
      for (const face of source) {
        expect(face.src).toMatch(/^local\("[^"]+"\)(, local\("[^"]+"\))*$/);
        expect(face["unicode-range"]).toBe(SERIF_LATIN_RANGE);
        expect(face["line-gap-override"]).toBe("0%");
        const scale = parseFloat(face["size-adjust"]) / 100;
        expect(parseFloat(face["ascent-override"]) * scale).toBeCloseTo(103.6, 1);
        expect(parseFloat(face["descent-override"]) * scale).toBeCloseTo(33.5, 1);
      }
    }
    expect(propertiesIn(serifCss, ":root")["--font-literary"]).toContain('"Source Serif 4 Variable"');
  });
});
